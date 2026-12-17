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
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestJobRunnerRecoversNodeLossAroundADurableDomainCommit(t *testing.T) {
	// This is module-level PostgreSQL recovery evidence, not an alternate
	// production composition path. Root wiring is covered separately through
	// testlib; direct Engine construction is required here to control the exact
	// loss point around the domain commit.
	for _, phase := range []string{"before_commit", "during_commit", "after_commit"} {
		t.Run(phase, func(t *testing.T) {
			persistence := openClusteredJobIntegrationStore(t)
			at := model.NowUTC().Add(-time.Second)
			account, err := user.PrepareNew(&model.User{
				Username: "recovery-" + phase,
				Email:    "recovery-" + phase + "@example.test",
			}, at)
			require.NoError(t, err)
			settings, settingsErr := user.PrepareInitialSettingsDocument(account)
			require.NoError(t, settingsErr)
			_, err = persistence.User().Create(context.Background(), &store.UserCreation{User: account, Settings: settings})
			require.NoError(t, err)
			record, err := model.NewJob(model.NewJobID(), model.JobTypeSettingsApply, json.RawMessage(`{}`), account.ID.String(), at, at, 8)
			require.NoError(t, err)
			_, _, err = persistence.Job().Enqueue(context.Background(), &store.JobEnqueue{Job: record})
			require.NoError(t, err)

			commitEntered := make(chan struct{})
			continueCommit := make(chan struct{})
			if phase != "during_commit" {
				close(continueCommit)
			}
			const renamed = "Recovered"
			realHandler := &recoveryRenameHandler{
				persistence: persistence, userID: account.ID, name: renamed,
				commitEntered: commitEntered, continueCommit: continueCommit,
			}
			entered := make(chan struct{})
			canceled := make(chan struct{})
			handler := &recoveryCommitHandler{
				phase: phase, next: realHandler, entered: entered, canceled: canceled,
			}
			descriptor := clusteredRecoveryJobDescriptor(handler)
			nodeA, err := job.New(job.Dependencies{
				Store: persistence.Job(), Descriptors: []job.Descriptor{descriptor}, NodeID: "node-a",
				Diagnostics: newDiscardLogger(t), Policy: job.Policy{BackstopInterval: 5 * time.Millisecond},
			})
			require.NoError(t, err)
			err = nodeA.Start(context.Background())
			require.NoError(t, err)
			if phase == "during_commit" {
				select {
				case <-commitEntered:
				case <-time.After(time.Second):
					require.FailNow(t, "first worker did not reach its domain commit")
				}
			} else {
				select {
				case <-entered:
				case <-time.After(time.Second):
					require.FailNow(t, "first worker did not reach the requested loss point")
				}
			}
			closedA := make(chan error, 1)
			go func() { closedA <- nodeA.Close(context.Background()) }()
			select {
			case <-canceled:
			case <-time.After(time.Second):
				require.FailNow(t, "first worker did not observe node shutdown")
			}
			if phase == "during_commit" {
				close(continueCommit)
			}
			err = <-closedA
			require.NoError(t, err)
			afterShutdown, err := persistence.Job().Get(context.Background(), record.ID)
			require.NoError(t, err)
			// A worker stopped before its domain commit releases the claim
			// without spending an attempt, and another node takes it at once.
			// One whose commit already landed records the outcome it earned.
			if phase != "before_commit" {
				require.Equal(t, model.JobStatusSucceeded, afterShutdown.Status)
			} else {
				require.Equal(t, model.JobStatusQueued, afterShutdown.Status)
				recoverOnAnotherNode(t, persistence, descriptor, record.ID)
			}
			persistedUser, err := persistence.User().Get(context.Background(), account.ID)
			require.NoError(t, err)
			require.Equal(t, renamed, persistedUser.DisplayName, "recovered handler did not durably commit the rename")
			attempts, err := storetest.JobAttempts(t, context.Background(), persistence.Job(), record.ID)
			require.NoError(t, err)
			if phase != "before_commit" {
				require.Equal(t, int64(1), handler.calls.Load(), "handler calls")
				require.Len(t, attempts, 1)
				require.Equal(t, model.JobAttemptStatusSucceeded, attempts[0].Status)
			} else {
				require.Equal(t, int64(2), handler.calls.Load(), "handler calls")
				require.Len(t, attempts, 2)
				require.Equal(t, model.JobAttemptStatusCanceled, attempts[0].Status)
				require.Equal(t, model.JobAttemptStatusSucceeded, attempts[1].Status)
			}
			_, err = persistence.Job().Complete(context.Background(), &store.JobCompletion{
				AttemptID: attempts[0].ID, ClaimToken: attempts[0].ClaimToken,
				Kind: store.JobCompletionSucceeded, Result: json.RawMessage(`{}`),
			})
			require.True(t, store.IsConflict(err), "stale worker completion error")
		})
	}
}

// recoverOnAnotherNode runs the released Job to success on a second node.
// The recovering worker has a normal lease so host load can't cause a second
// simulated crash.
func recoverOnAnotherNode(t *testing.T, persistence store.Store, descriptor job.Descriptor, jobID model.JobID) {
	t.Helper()
	recovery := descriptor
	recovery.LeaseDuration = 5 * time.Second
	recovery.HeartbeatInterval = 500 * time.Millisecond
	recovery.Timeout = 5 * time.Second
	nodeB, err := job.New(job.Dependencies{
		Store: persistence.Job(), Descriptors: []job.Descriptor{recovery}, NodeID: "node-b",
		Diagnostics: newDiscardLogger(t), Policy: job.Policy{BackstopInterval: 5 * time.Millisecond},
	})
	require.NoError(t, err)
	require.NoError(t, nodeB.Start(context.Background()))
	deadline := time.Now().Add(8 * time.Second)
	for {
		current, err := persistence.Job().Get(context.Background(), jobID)
		require.NoError(t, err)
		if current.Status == model.JobStatusSucceeded {
			break
		}
		require.False(t, time.Now().After(deadline), "recovered job did not succeed: %#v", current)
		time.Sleep(5 * time.Millisecond)
	}
	require.NoError(t, nodeB.Close(context.Background()))
}

// recoveryRenameHandler renames one User, a small durable domain commit. Like
// a real handler's, the commit ignores cancellation once it starts, and a rerun
// finds the name already set and succeeds without committing again.
type recoveryRenameHandler struct {
	persistence    store.Store
	userID         model.UserID
	name           string
	commitEntered  chan struct{}
	continueCommit chan struct{}
	once           sync.Once
}

func (h *recoveryRenameHandler) Run(ctx context.Context, _ job.Execution) job.Outcome {
	current, err := h.persistence.User().Get(ctx, h.userID)
	if err != nil {
		return job.RetryableFailure("dependency.unavailable", err)
	}
	if current.DisplayName != h.name {
		h.once.Do(func() {
			close(h.commitEntered)
			<-h.continueCommit
		})
		commit := context.WithoutCancel(ctx)
		attempt, err := h.persistence.Audit().Save(commit, &model.AuditEvent{
			Action: string(model.ActionUserManage), Resource: model.Resource{Type: model.ResourceUser, ID: h.userID.String()},
			ScopeType: model.RoleScopeInstitution, ScopeID: model.NewID(), Status: model.AuditStatusAttempt, NodeID: "recovery",
		})
		if err != nil {
			return job.RetryableFailure("dependency.unavailable", err)
		}
		_, err = h.persistence.User().UpdateProfile(commit, &store.UserProfileUpdate{
			UserID: h.userID, Changes: model.UserProfileChanges{DisplayName: &h.name},
			ExpectedRevision: current.Revision, AuditEventID: attempt.ID, AuditAt: model.NowUTC(),
		})
		if err != nil {
			return job.RetryableFailure("dependency.unavailable", err)
		}
	}
	return job.Outcome{Kind: job.OutcomeSucceeded, Result: json.RawMessage(`{}`)}
}

type recoveryCommitHandler struct {
	phase    string
	next     job.Handler
	entered  chan struct{}
	canceled chan struct{}
	calls    atomic.Int64
}

func (h *recoveryCommitHandler) Run(ctx context.Context, execution job.Execution) job.Outcome {
	call := h.calls.Add(1)
	if call != 1 {
		return h.next.Run(ctx, execution)
	}
	switch h.phase {
	case "before_commit":
		close(h.entered)
		<-ctx.Done()
		close(h.canceled)
		return job.RetryableFailure("dependency.unavailable", ctx.Err())
	case "during_commit":
		go func() {
			<-ctx.Done()
			close(h.canceled)
		}()
		return h.next.Run(ctx, execution)
	case "after_commit":
		outcome := h.next.Run(ctx, execution)
		close(h.entered)
		<-ctx.Done()
		close(h.canceled)
		return outcome
	default:
		panic("unknown recovery phase")
	}
}

func clusteredRecoveryJobDescriptor(handler job.Handler) job.Descriptor {
	return job.Descriptor{
		Type: model.JobTypeSettingsApply, PublicErrorCodes: []string{"dependency.unavailable"}, Timeout: 2 * time.Second, Concurrency: 1,
		LeaseDuration: 250 * time.Millisecond, HeartbeatInterval: 50 * time.Millisecond,
		BaseRetryDelay: time.Millisecond, MaximumRetryDelay: 10 * time.Millisecond,
		Visibility: job.VisibilityOperator, SuccessRetention: 24 * time.Hour, FailureRetention: 48 * time.Hour,
		Handler: handler,
	}
}

func openClusteredJobIntegrationStore(t *testing.T) *sqlstore.SQLStore {
	t.Helper()
	dataSource := os.Getenv("PROCTOR_TEST_DATABASE_URL")
	require.NotEmpty(t, dataSource, "PROCTOR_TEST_DATABASE_URL is not set")
	database := config.Default().Database
	settings := sqlstore.SettingsFromConfig(dataSource, database)
	settings.ClockOffset = &sqlstore.TestClockOffset{}
	migrator, err := sqlstore.NewMigrator(context.Background(), settings)
	require.NoError(t, err)
	if err = migrator.Up(); err != nil {
		_ = migrator.Close()
		require.NoError(t, err)
	}
	err = migrator.Close()
	require.NoError(t, err)
	persistence, err := sqlstore.New(context.Background(), settings)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, persistence.Close())
	})
	_, err = persistence.GetMaster().Exec(context.Background(), `TRUNCATE TABLE
		mail_key_state, mfa_key_state, mail_fanout_bundles, mail_payload_keys, mail_deliveries, mail_occurrences,
		audit_events, institutions, users, file_entries, job_permanent_occurrences, jobs CASCADE`)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(context.Background(), `INSERT INTO mail_key_state(
		singleton, required_primary_key_id, active_rekey_job_id, updated_at
	) VALUES (TRUE, NULL, NULL, clock_timestamp())`)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(context.Background(), `INSERT INTO mfa_key_state(singleton, required_primary_key_id, active_rekey_job_id, updated_at) VALUES (TRUE, NULL, NULL, clock_timestamp())`)
	require.NoError(t, err)
	// Truncating institutions cascades to the access policy, which every
	// session the suites create is checked against. A second node opening
	// the same database finds it already there.
	policy := model.NewInitialAccessPolicy(model.NewAccessPolicyID(), model.NowUTC())
	_, err = persistence.GetMaster().Exec(context.Background(), `INSERT INTO access_policies (
		singleton, id, revision, created_at, updated_at, local_login_enabled,
		public_registration_enabled, invitation_admission_enabled,
		invitation_local_credential_enabled, desktop_authorization_enabled,
		provider_admissions
	) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, '{}'::jsonb)
	ON CONFLICT (singleton) DO NOTHING`, policy.ID.String(), policy.Revision,
		policy.CreatedAt, policy.UpdatedAt, policy.LocalLoginEnabled,
		policy.PublicRegistrationEnabled, policy.InvitationAdmissionEnabled,
		policy.InvitationLocalCredentialEnabled, policy.DesktopAuthorizationEnabled)
	require.NoError(t, err)
	return persistence
}
