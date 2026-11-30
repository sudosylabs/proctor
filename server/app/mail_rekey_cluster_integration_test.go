//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestMailRekeyOldPrimaryRelinquishesOnceAndNewPrimaryCompletes(t *testing.T) {
	persistence := openClusteredJobIntegrationStore(t)
	ctx := context.Background()
	at := model.NowUTC().Add(-time.Second)
	institution, err := persistence.SeedInstitution(ctx, &model.Institution{Name: "mail-rekey-cluster", DisplayName: "Mail Rekey Cluster"})
	require.NoError(t, err)
	account, defaultJob, err := prepareUserDefaultProfilePictureJob(&model.User{Username: "mail-rekey-operator", Email: "mail-rekey-operator@example.test"}, at)
	require.NoError(t, err)
	settings, err := user.PrepareInitialSettingsDocument(account)
	require.NoError(t, err)
	_, err = persistence.User().Create(ctx, &store.UserCreation{User: account, Settings: settings, DefaultProfilePictureJob: defaultJob})
	require.NoError(t, err)

	oldKey := base64.StdEncoding.EncodeToString([]byte("old-mail-rekey-key-material-0001"))
	newKey := base64.StdEncoding.EncodeToString([]byte("new-mail-rekey-key-material-0001"))
	oldSealer, err := secretseal.New(secretseal.Settings{EncryptionKey: oldKey, DecryptionKeys: []string{newKey}, MaximumPlaintext: 1024})
	require.NoError(t, err)
	newSealer, err := secretseal.New(secretseal.Settings{EncryptionKey: newKey, DecryptionKeys: []string{oldKey}, MaximumPlaintext: 1024})
	require.NoError(t, err)
	command, _ := json.Marshal(mail.RekeyCommand{PrimaryKeyID: newSealer.PrimaryKeyID(), RetiringKeyID: oldSealer.PrimaryKeyID()})
	rekeyJob, err := model.NewJob(model.NewJobID(), model.JobTypeMailRekey, command,
		"mail-rekey:"+newSealer.PrimaryKeyID()+":"+oldSealer.PrimaryKeyID(), at, at, 10)
	require.NoError(t, err)
	audit, err := persistence.Audit().Save(ctx, &model.AuditEvent{ActorID: account.ID, Action: string(model.ActionMailRekey),
		Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
		ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(), Status: model.AuditStatusAttempt,
		NodeID: "new-primary-node", ClientType: string(model.SessionClientWeb), AuthMethod: "password"})
	require.NoError(t, err)
	_, err = persistence.Mail().StartRekey(ctx, &store.MailRekeyStart{PrimaryKeyID: newSealer.PrimaryKeyID(),
		RetiringKeyID: oldSealer.PrimaryKeyID(), Job: rekeyJob, AuditEventID: audit.ID, AuditAt: model.NowUTC()})
	require.NoError(t, err)

	oldDescriptor := jobs.NewMailRekey(persistence.Mail(), oldSealer).Descriptor
	oldDescriptor.BaseRetryDelay, oldDescriptor.MaximumRetryDelay = 10*time.Millisecond, 10*time.Millisecond
	oldDescriptor.LeaseDuration, oldDescriptor.HeartbeatInterval = mailRekeyClusterLease, mailRekeyClusterHeartbeat
	oldNode, err := job.New(job.Dependencies{Store: persistence.Job(), Descriptors: []job.Descriptor{oldDescriptor},
		NodeID: "old-primary-node", Diagnostics: newDiscardLogger(t), Policy: job.Policy{BackstopInterval: 5 * time.Millisecond}})
	require.NoError(t, err)
	err = oldNode.Start(ctx)
	require.NoError(t, err)
	defer func() { _ = oldNode.Close(context.Background()) }()
	waitForMailRekeyJob(t, persistence.Job(), rekeyJob.ID, func(job *model.Job, attempts []model.JobAttempt) bool {
		return job.Status == model.JobStatusQueued && job.AttemptCount == 1 && job.MaximumAttempts == 11 &&
			len(attempts) == 1 && attempts[0].Status == model.JobAttemptStatusIncompatible
	})

	// The old node stays fenced even after the persisted retry delay.
	queued, err := persistence.Job().Get(ctx, rekeyJob.ID)
	require.NoError(t, err)
	storetest.AdvanceClock(t, persistence, max(time.Microsecond, queued.AvailableAt.Sub(storetest.DatabaseNow(t, persistence))+time.Microsecond))
	claimToken, err := model.NewJobClaimToken()
	require.NoError(t, err)
	_, err = persistence.Job().ClaimNext(ctx, &store.JobClaimRequest{
		Types: []model.JobType{model.JobTypeMailRekey}, NodeID: "old-primary-node",
		ClaimToken: claimToken, LeaseDuration: time.Minute,
	})
	require.True(t, store.IsNotFound(err), "the old node reclaimed its relinquished job: %v", err)
	attempts, err := storetest.JobAttempts(t, ctx, persistence.Job(), rekeyJob.ID)
	require.NoError(t, err, "no-compatible-node attempts")
	require.Len(t, attempts, 1, "no-compatible-node attempts")
	require.Equal(t, "old-primary-node", attempts[0].NodeID, "no-compatible-node attempts")

	newDescriptor := jobs.NewMailRekey(persistence.Mail(), newSealer).Descriptor
	newDescriptor.BaseRetryDelay, newDescriptor.MaximumRetryDelay = 10*time.Millisecond, 10*time.Millisecond
	newDescriptor.LeaseDuration, newDescriptor.HeartbeatInterval = mailRekeyClusterLease, mailRekeyClusterHeartbeat
	newNode, err := job.New(job.Dependencies{Store: persistence.Job(), Descriptors: []job.Descriptor{newDescriptor},
		NodeID: "new-primary-node", Diagnostics: newDiscardLogger(t), Policy: job.Policy{BackstopInterval: 5 * time.Millisecond}})
	require.NoError(t, err)
	err = newNode.Start(ctx)
	require.NoError(t, err)
	defer func() { _ = newNode.Close(context.Background()) }()
	waitForMailRekeyJob(t, persistence.Job(), rekeyJob.ID, func(job *model.Job, attempts []model.JobAttempt) bool {
		return job.Status == model.JobStatusSucceeded && len(attempts) == 2 &&
			attempts[0].Status == model.JobAttemptStatusIncompatible && attempts[1].Status == model.JobAttemptStatusSucceeded
	})

	completed, err := persistence.Job().Get(ctx, rekeyJob.ID)
	require.NoError(t, err)
	var proof mail.RekeyResult
	err = json.Unmarshal(completed.Result, &proof)
	require.NoError(t, err, "completed retirement proof = %#v", proof)
	require.True(t, proof.RetirementSafe, "completed retirement proof = %#v", proof)
	require.Equal(t, int64(0), proof.NonPrimaryReferences, "completed retirement proof = %#v", proof)
	require.Equal(t, int64(0), proof.RetiringReferences, "completed retirement proof = %#v", proof)
}

// Neither node dies here, so leases only have to survive scheduling delay on a
// loaded host: a missed heartbeat must not expire a live claim and add an
// attempt. Convergence is polled against a generous bound for the same reason.
const (
	mailRekeyClusterLease       = 10 * time.Second
	mailRekeyClusterHeartbeat   = time.Second
	mailRekeyClusterConvergence = 30 * time.Second
)

func waitForMailRekeyJob(t *testing.T, jobStore store.JobStore, jobID model.JobID,
	ready func(*model.Job, []model.JobAttempt) bool,
) {
	t.Helper()
	deadline := time.Now().Add(mailRekeyClusterConvergence)
	for {
		job, err := jobStore.Get(context.Background(), jobID)
		require.NoError(t, err)
		attempts, err := storetest.JobAttempts(t, context.Background(), jobStore, jobID)
		require.NoError(t, err)
		if ready(job, attempts) {
			return
		}
		require.False(t, time.Now().After(deadline), "mail rekey Job did not converge: job=%#v attempts=%#v", job, attempts)
		time.Sleep(5 * time.Millisecond)
	}
}
