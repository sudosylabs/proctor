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
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/internal/testdb"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

func TestMFARekeyJobResealsEveryLiveSecretAndProvesRetirement(t *testing.T) {
	t.Setenv(testdb.Variable, testdb.Isolated(t, func(string) error { return nil }))
	persistence := openClusteredJobIntegrationStore(t)
	ctx := t.Context()
	at := model.NowUTC().Add(-time.Second)
	institution, err := persistence.SeedInstitution(ctx, &model.Institution{Name: "mfa-rekey", DisplayName: "MFA Rekey"})
	require.NoError(t, err)
	operator := createMFARekeyIntegrationUser(t, ctx, persistence, "mfa-rekey-operator", at)

	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	wrapping, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	_, err = persistence.Settings().Seed(ctx, &store.SettingsSeed{WrappingKey: wrapping, OSUser: "test-operator"})
	require.NoError(t, err)
	load := func() (*configuration.Service, *secretseal.Sealer) {
		t.Helper()
		sealer, loadErr := runtime.OpenDataKey(ctx, persistence.Settings(), wrapping)
		require.NoError(t, loadErr)
		head, loadErr := runtime.Load(ctx, persistence.Settings(), sealer)
		require.NoError(t, loadErr)
		require.Empty(t, head.Fallbacks)
		keys, loadErr := secretseal.NewMFASealer(head.Config.Authentication.MFA)
		require.NoError(t, loadErr)
		require.NotNil(t, keys)
		return configuration.New(persistence.Settings(), sealer, nil, time.Now), keys
	}
	configure, oldSealer := load()
	secrets := map[model.UserID]string{}
	for index := range 3 {
		user := createMFARekeyIntegrationUser(t, ctx, persistence, fmt.Sprintf("mfa-rekey-user-%d", index), at)
		secret := fmt.Sprintf("JBSWY3DPEHPK3PX%d", index)
		envelope, sealErr := oldSealer.Seal(secretseal.Binding{Purpose: jobs.MFASealingPurpose, Owner: user.ID.String()}, []byte(secret))
		require.NoError(t, sealErr)
		encoded, encodeErr := json.Marshal(envelope)
		require.NoError(t, encodeErr)
		_, err = persistence.SeedPendingMFA(ctx, &model.MFACredential{UserID: user.ID, State: model.MFAStatePending,
			EncryptedSecret: string(encoded), EncryptionKeyID: envelope.KeyID, CreatedAt: model.NowUTC(),
			PendingExpiresAt: model.OptionalTimeFrom(model.NowUTC().Add(10 * time.Minute))})
		require.NoError(t, err)
		secrets[user.ID] = secret
	}

	host := invocation.Operator("test-operator")
	_, err = configure.RotateMFAKey(ctx, host, "")
	require.NoError(t, err)
	configure, newSealer := load()
	require.NotEqual(t, oldSealer.PrimaryKeyID(), newSealer.PrimaryKeyID())
	require.True(t, newSealer.HasKey(oldSealer.PrimaryKeyID()))
	_, err = configure.RotateMFAKey(ctx, host, oldSealer.PrimaryKeyID())
	require.ErrorContains(t, err, "retirement proof")

	command, err := json.Marshal(jobs.MFARekeyCommand{PrimaryKeyID: newSealer.PrimaryKeyID(), RetiringKeyID: oldSealer.PrimaryKeyID()})
	require.NoError(t, err)
	rekeyJob, err := model.NewJob(model.NewJobID(), model.JobTypeMFARekey, command,
		"mfa-rekey:"+newSealer.PrimaryKeyID()+":"+oldSealer.PrimaryKeyID(), at, at, 10)
	require.NoError(t, err)
	attempt, err := persistence.Audit().Save(ctx, &model.AuditEvent{ActorID: operator.ID, Action: string(model.ActionMFARekey),
		Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
		ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(), Status: model.AuditStatusAttempt,
		NodeID: "mfa-rekey-node", ClientType: string(model.SessionClientWeb), AuthMethod: "password"})
	require.NoError(t, err)
	_, err = persistence.MFA().StartRekey(ctx, &store.MFARekeyStart{PrimaryKeyID: newSealer.PrimaryKeyID(),
		RetiringKeyID: oldSealer.PrimaryKeyID(), Job: rekeyJob, AuditEventID: attempt.ID, AuditAt: model.NowUTC()})
	require.NoError(t, err)

	descriptor := jobs.NewMFARekey(persistence.MFA(), newSealer).Descriptor
	node, err := job.New(job.Dependencies{Store: persistence.Job(), Descriptors: []job.Descriptor{descriptor},
		NodeID: "mfa-rekey-node", Diagnostics: newDiscardLogger(t), Policy: job.Policy{BackstopInterval: 5 * time.Millisecond}})
	require.NoError(t, err)
	require.NoError(t, node.Start(ctx))
	defer func() { _ = node.Close(context.Background()) }()
	waitForMailRekeyJob(t, persistence.Job(), rekeyJob.ID, func(job *model.Job, _ []model.JobAttempt) bool {
		return job.Status == model.JobStatusSucceeded
	})

	completed, err := persistence.Job().Get(ctx, rekeyJob.ID)
	require.NoError(t, err)
	result, err := jobs.DecodeMFARekeyResult(completed.Result)
	require.NoError(t, err)
	require.Equal(t, jobs.MFARekeyResult{PrimaryKeyID: newSealer.PrimaryKeyID(), RetiringKeyID: oldSealer.PrimaryKeyID(),
		Processed: 3, Resealed: 3, RetirementSafe: true}, result)
	_, err = configure.RotateMFAKey(ctx, host, oldSealer.PrimaryKeyID())
	require.NoError(t, err)
	_, retiredRing := load()
	require.False(t, retiredRing.HasKey(oldSealer.PrimaryKeyID()))
	require.Equal(t, newSealer.PrimaryKeyID(), retiredRing.PrimaryKeyID())
	for userID, secret := range secrets {
		credential, getErr := persistence.MFA().GetByUser(ctx, userID)
		require.NoError(t, getErr)
		require.Equal(t, newSealer.PrimaryKeyID(), credential.EncryptionKeyID)
		var envelope secretseal.Envelope
		require.NoError(t, json.Unmarshal([]byte(credential.EncryptedSecret), &envelope))
		plaintext, openErr := retiredRing.Open(secretseal.Binding{Purpose: jobs.MFASealingPurpose, Owner: userID.String()}, envelope)
		require.NoError(t, openErr, "the secret opens without the retired key")
		require.Equal(t, secret, string(plaintext))
	}
	state, err := persistence.MFA().InspectKeyState(ctx)
	require.NoError(t, err)
	require.Equal(t, []store.MFASecretKeyUsage{{KeyID: newSealer.PrimaryKeyID(), Credentials: 3}}, state.Active)
	require.Equal(t, newSealer.PrimaryKeyID(), state.RequiredPrimaryKeyID)
}

func createMFARekeyIntegrationUser(t *testing.T, ctx context.Context, persistence *sqlstore.SQLStore, username string, at time.Time) *model.User {
	t.Helper()
	account, err := user.PrepareNew(&model.User{Username: username, Email: username + "@example.test"}, at)
	require.NoError(t, err)
	settings, err := user.PrepareInitialSettingsDocument(account)
	require.NoError(t, err)
	created, err := persistence.User().Create(ctx, &store.UserCreation{User: account, Settings: settings})
	require.NoError(t, err)
	return created.User
}
