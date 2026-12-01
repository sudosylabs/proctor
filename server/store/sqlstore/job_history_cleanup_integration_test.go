//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestJobHistoryCleanupContinuesAcrossNodesPastOneDailyBatch(t *testing.T) {
	t.Parallel()
	ss := openTestStore(t)
	resetTestStore(t, ss)
	ctx := context.Background()
	for range 237 {
		insertTerminalJobHistoryFixture(t, ss, model.JobTypeProfilePictureGenerateDefault, model.JobStatusSucceeded, 31*24*time.Hour, true)
	}
	registered := []job.Descriptor{jobs.NewDefaultProfilePicture(nil).Descriptor}
	historyCleanup := jobs.NewJobHistoryCleanup(ss.Job(), ss.Job(), time.Now, registered)
	descriptor, proposer := historyCleanup.Descriptor, historyCleanup.Recurrence.Proposer
	require.NotNil(t, descriptor.Handler, "history cleanup catalog is incomplete")
	require.NotNil(t, proposer, "history cleanup catalog is incomplete")
	occurrence := model.NowUTC()
	for range 2 {
		require.NoError(t, proposer.Propose(ctx, occurrence))
	}
	logger, logs := newTestLogger(t)
	for _, nodeID := range []string{"cleanup-node-a", "cleanup-node-b"} {
		engine, err := job.New(job.Dependencies{Store: ss.Job(), Descriptors: []job.Descriptor{descriptor}, NodeID: nodeID,
			Diagnostics: logger, Policy: job.Policy{BackstopInterval: 5 * time.Millisecond}})
		require.NoError(t, err)
		err = engine.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			assert.NoError(t, engine.Close(context.Background()))
		})
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var remaining, completed int
		require.NoError(t, ss.GetMaster().Get(ctx, &remaining, `SELECT COUNT(*) FROM jobs WHERE type=?`, string(model.JobTypeProfilePictureGenerateDefault)))
		require.NoError(t, ss.GetMaster().Get(ctx, &completed, `SELECT COUNT(*) FROM jobs WHERE type=? AND status='succeeded' AND work_reserved=100`, string(model.JobTypeCleanup)))
		if remaining == 0 && completed == 3 {
			break
		}
		require.False(t, time.Now().After(deadline), "cleanup did not converge: retained Jobs=%d succeeded bounded passes=%d", remaining, completed)
		time.Sleep(10 * time.Millisecond)
	}
	var attempts, occurrences int
	require.NoError(t, ss.GetMaster().Get(ctx, &attempts, `SELECT COUNT(*) FROM job_attempts a JOIN jobs j ON j.id=a.job_id WHERE j.type=?`, string(model.JobTypeProfilePictureGenerateDefault)))
	require.NoError(t, ss.GetMaster().Get(ctx, &occurrences, `SELECT COUNT(*) FROM job_permanent_occurrences WHERE type=?`, string(model.JobTypeCleanup)))
	require.Equal(t, 0, attempts, "cleanup left attempts or forked occurrences: attempts")
	require.Equal(t, 3, occurrences, "cleanup left attempts or forked occurrences: attempts")
	// The engines still run, so any error record is a failure of a live pass and
	// not shutdown noise.
	require.NotContains(t, logs.String(), `"level":"error"`, "engine diagnostics")
}

// newTestLogger returns a real logger writing JSON records to a buffer the test
// may read.
func newTestLogger(tb testing.TB) (*logging.Logger, *logging.Buffer) {
	tb.Helper()
	var logs logging.Buffer
	logger, err := logging.New()
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = logger.Shutdown() })
	require.NoError(tb, logger.Configure(logging.Config{
		MaxFieldBytes: 1024,
		Targets: []logging.Target{{
			Name: "test", Type: "console", Level: "debug", Format: "json", Writer: &logs,
		}},
	}))
	return logger, &logs
}

func TestJobHistoryCleanupHonorsStateRetentionAndSelfPreservation(t *testing.T) {
	t.Parallel()
	ss := openTestStore(t)
	resetTestStore(t, ss)
	ctx := context.Background()

	oldSuccess := insertTerminalJobHistoryFixture(t, ss, model.JobTypeProfilePictureGenerateDefault, model.JobStatusSucceeded, 31*24*time.Hour, true)
	oldFailure := insertTerminalJobHistoryFixture(t, ss, model.JobTypeProfilePictureGenerateDefault, model.JobStatusFailed, 91*24*time.Hour, true)
	recentSuccess := insertTerminalJobHistoryFixture(t, ss, model.JobTypeProfilePictureGenerateDefault, model.JobStatusSucceeded, 29*24*time.Hour, false)
	recentFailure := insertTerminalJobHistoryFixture(t, ss, model.JobTypeProfilePictureGenerateDefault, model.JobStatusFailed, 89*24*time.Hour, false)
	queued := insertQueuedJobHistoryFixture(t, ss, 120*24*time.Hour)
	self := insertTerminalJobHistoryFixture(t, ss, model.JobTypeCleanup, model.JobStatusSucceeded, 120*24*time.Hour, true)

	request := &store.JobHistoryCleanup{
		ExcludeJobID: self,
		Policies: []store.JobRetentionPolicy{
			{Type: model.JobTypeProfilePictureGenerateDefault, SucceededCanceledAge: 30 * 24 * time.Hour, FailedAge: 90 * 24 * time.Hour},
			{Type: model.JobTypeCleanup, SucceededCanceledAge: 30 * 24 * time.Hour, FailedAge: 90 * 24 * time.Hour},
		},
		Limit: 1,
	}
	first, err := ss.Job().DeleteTerminalHistory(ctx, request)
	require.NoError(t, err)
	require.Equal(t, int64(1), first.Deleted)
	require.False(t, first.Done)
	request.AfterCompletedAt, request.AfterJobID = first.LastCompletedAt, first.LastJobID
	second, err := ss.Job().DeleteTerminalHistory(ctx, request)
	require.NoError(t, err)
	require.Equal(t, int64(1), second.Deleted)

	for _, id := range []model.JobID{oldSuccess, oldFailure} {
		_, err = ss.Job().Get(ctx, id)
		require.True(t, store.IsNotFound(err), "expired terminal job %s remains", id)
	}
	for _, id := range []model.JobID{recentSuccess, recentFailure, queued, self} {
		_, err = ss.Job().Get(ctx, id)
		require.NoError(t, err, "protected job %s was removed", id)
	}
}

// A terminal Job that a mail delivery still references must survive cleanup:
// its NO ACTION foreign key would fail every page that reached it, and the
// cleanup chain would retry forever without deleting any history.
func TestJobHistoryCleanupSkipsReferencedJobs(t *testing.T) {
	t.Parallel()
	ss := openTestStore(t)
	resetTestStore(t, ss)
	ctx := context.Background()
	institution, err := ss.SeedInstitution(ctx, &model.Institution{Name: "history-reference", DisplayName: "History Reference"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, ss, &model.User{Username: "history-reference", Email: "history-reference@example.edu", DisplayName: "History Reference"})
	enqueue := storetest.MailTestEnqueueFixtureForSQLTest(t, user, institution, model.NowUTC())
	delivery, err := ss.Mail().EnqueueTest(ctx, enqueue)
	require.NoError(t, err)
	_, err = ss.GetMaster().Exec(ctx, `UPDATE jobs SET status='canceled', public_error_code='job.canceled', created_at=clock_timestamp()-interval '32 days',
		updated_at=clock_timestamp()-interval '31 days', available_at=clock_timestamp()-interval '32 days', completed_at=clock_timestamp()-interval '31 days' WHERE id=?`, delivery.JobID.String())
	require.NoError(t, err)
	expired := insertTerminalJobHistoryFixture(t, ss, model.JobTypeMailDeliver, model.JobStatusSucceeded, 40*24*time.Hour, true)
	mailRekey := insertTerminalJobHistoryFixture(t, ss, model.JobTypeMailRekey, model.JobStatusSucceeded, 40*24*time.Hour, true)
	mfaRekey := insertTerminalJobHistoryFixture(t, ss, model.JobTypeMFARekey, model.JobStatusSucceeded, 40*24*time.Hour, true)
	const keyID = "11111111111111111111111111111111"
	_, err = ss.GetMaster().Exec(ctx, `UPDATE mail_key_state SET active_rekey_job_id = ?, required_primary_key_id = ? WHERE singleton`, mailRekey.String(), keyID)
	require.NoError(t, err)
	_, err = ss.GetMaster().Exec(ctx, `UPDATE mfa_key_state SET active_rekey_job_id = ?, required_primary_key_id = ? WHERE singleton`, mfaRekey.String(), keyID)
	require.NoError(t, err)
	self := insertTerminalJobHistoryFixture(t, ss, model.JobTypeCleanup, model.JobStatusSucceeded, time.Hour, false)
	result, err := ss.Job().DeleteTerminalHistory(ctx, &store.JobHistoryCleanup{ExcludeJobID: self, Limit: 10,
		Policies: []store.JobRetentionPolicy{
			{Type: model.JobTypeMailDeliver, SucceededCanceledAge: 30 * 24 * time.Hour, FailedAge: 90 * 24 * time.Hour},
			{Type: model.JobTypeMailRekey, SucceededCanceledAge: 30 * 24 * time.Hour, FailedAge: 90 * 24 * time.Hour},
			{Type: model.JobTypeMFARekey, SucceededCanceledAge: 30 * 24 * time.Hour, FailedAge: 90 * 24 * time.Hour},
		}})
	require.NoError(t, err, "cleanup reached a referenced Job")
	require.Equal(t, int64(1), result.Deleted)
	require.True(t, result.Done)
	_, err = ss.Job().Get(ctx, expired)
	require.True(t, store.IsNotFound(err), "unreferenced expired Job remains")
	_, err = ss.Job().Get(ctx, delivery.JobID)
	require.NoError(t, err, "referenced Job was removed")
	var active string
	require.NoError(t, ss.GetMaster().Get(ctx, &active, `SELECT active_rekey_job_id FROM mail_key_state WHERE singleton`))
	require.Equal(t, mailRekey.String(), active)
	require.NoError(t, ss.GetMaster().Get(ctx, &active, `SELECT active_rekey_job_id FROM mfa_key_state WHERE singleton`))
	require.Equal(t, mfaRekey.String(), active)
}

func insertTerminalJobHistoryFixture(t *testing.T, ss *SQLStore, jobType model.JobType, status model.JobStatus, age time.Duration, withAttempt bool) model.JobID {
	t.Helper()
	id := model.NewJobID()
	completedAt := model.NowUTC().Add(-age)
	createdAt := completedAt.Add(-time.Minute)
	_, err := ss.GetMaster().Exec(context.Background(), `INSERT INTO jobs (id, type, status, created_at, updated_at, available_at, started_at, completed_at, command, dedupe_key, dedupe_policy, attempt_count, maximum_attempts, revision) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '{}'::jsonb, ?, ?, ?, 3, 1)`, id.String(), string(jobType), string(status), createdAt, completedAt, createdAt, createdAt, completedAt, id.String(), model.JobDedupeActive, boolInt(withAttempt))
	require.NoError(t, err)
	if withAttempt {
		attemptStatus := model.JobAttemptStatusFailed
		if status == model.JobStatusSucceeded {
			attemptStatus = model.JobAttemptStatusSucceeded
		}
		_, err := ss.GetMaster().Exec(context.Background(), `INSERT INTO job_attempts (id, job_id, number, status, node_id, claim_token, started_at, heartbeat_at, lease_expires_at, completed_at) VALUES (?, ?, 1, ?, 'node-a', ?, ?, ?, ?, ?)`, model.NewJobAttemptID().String(), id.String(), string(attemptStatus), string(mustClaimTokenForHistory(t)), createdAt, createdAt, createdAt.Add(time.Minute), completedAt)
		require.NoError(t, err)
	}
	return id
}

func insertQueuedJobHistoryFixture(t *testing.T, ss *SQLStore, age time.Duration) model.JobID {
	t.Helper()
	id := model.NewJobID()
	at := model.NowUTC().Add(-age)
	_, err := ss.GetMaster().Exec(context.Background(), `INSERT INTO jobs (id, type, status, created_at, updated_at, available_at, command, dedupe_key, dedupe_policy, maximum_attempts, revision) VALUES (?, ?, 'queued', ?, ?, ?, '{}'::jsonb, ?, ?, 3, 1)`, id.String(), string(model.JobTypeProfilePictureGenerateDefault), at, at, at, id.String(), model.JobDedupeActive)
	require.NoError(t, err)
	return id
}

func mustClaimTokenForHistory(t *testing.T) model.JobClaimToken {
	t.Helper()
	token, err := model.NewJobClaimToken()
	require.NoError(t, err)
	return token
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestJobHistoryCleanupRollsBackReservationAndReplaysCommit(t *testing.T) {
	t.Parallel()
	ss := openTestStore(t)
	resetTestStore(t, ss)
	ctx := t.Context()
	old := insertTerminalJobHistoryFixture(t, ss, model.JobTypeProfilePictureGenerateDefault, model.JobStatusSucceeded, 31*24*time.Hour, true)
	other := insertTerminalJobHistoryFixture(t, ss, model.JobTypeProfilePictureGenerateDefault, model.JobStatusSucceeded, 30*24*time.Hour, true)
	at := storetest.DatabaseNow(t, ss)
	parent, err := model.NewJob(model.NewJobID(), model.JobTypeCleanup, json.RawMessage(`{"batch_size":1}`), "test:atomic-cleanup", at, at, 3)
	require.NoError(t, err)
	_, _, err = ss.Job().Enqueue(ctx, &store.JobEnqueue{Job: parent})
	require.NoError(t, err)
	token := mustClaimTokenForHistory(t)
	claim, err := ss.Job().ClaimNext(ctx, &store.JobClaimRequest{Types: []model.JobType{parent.Type}, NodeID: "cleanup-node",
		ClaimToken: token, LeaseDuration: time.Minute})
	require.NoError(t, err)
	request := &store.JobHistoryCleanup{AttemptID: claim.Attempt.ID, ClaimToken: token, ExcludeJobID: parent.ID, Limit: 1,
		Policies: []store.JobRetentionPolicy{{Type: model.JobTypeProfilePictureGenerateDefault, SucceededCanceledAge: 24 * time.Hour, FailedAge: 48 * time.Hour}}}
	_, err = ss.GetMaster().Exec(ctx, `CREATE FUNCTION refuse_cleanup_delete() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture rollback'; END;
		$$`)
	require.NoError(t, err)
	_, err = ss.GetMaster().Exec(ctx, `CREATE TRIGGER refuse_cleanup_delete BEFORE DELETE ON jobs
		FOR EACH STATEMENT EXECUTE FUNCTION refuse_cleanup_delete()`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := ss.GetMaster().Exec(context.Background(), `DROP FUNCTION IF EXISTS refuse_cleanup_delete() CASCADE`)
		require.NoError(t, dropErr)
	})
	_, err = ss.Job().DeleteTerminalHistory(ctx, request)
	require.ErrorContains(t, err, "fixture rollback")
	current, err := ss.Job().Get(ctx, parent.ID)
	require.NoError(t, err)
	require.Zero(t, current.WorkReserved)
	require.Empty(t, current.Checkpoint)
	_, err = ss.GetMaster().Exec(ctx, `DROP TRIGGER refuse_cleanup_delete ON jobs`)
	require.NoError(t, err)

	result, err := ss.Job().DeleteTerminalHistory(ctx, request)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Deleted)
	require.Equal(t, old, result.LastJobID)
	current, err = ss.Job().Get(ctx, parent.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, current.WorkReserved)
	var checkpoint model.JobHistoryCleanupCheckpoint
	require.NoError(t, json.Unmarshal(current.Checkpoint, &checkpoint))
	require.Equal(t, old, checkpoint.AfterJobID)
	require.EqualValues(t, 1, current.Progress.Current)
	replayed, err := ss.Job().DeleteTerminalHistory(ctx, request)
	require.NoError(t, err)
	require.Equal(t, result, replayed)
	_, err = ss.Job().Get(ctx, other)
	require.NoError(t, err, "replaying a committed page must never delete the next page")
}
