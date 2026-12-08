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
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestDomainEventStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	for _, test := range []struct {
		name     string
		decorate func(*testing.T, *SQLStore) store.Store
	}{
		{"SQL", func(_ *testing.T, s *SQLStore) store.Store { return s }},
		{"LocalCache", newLocalCacheConformanceStore}, {"Retry", newRetryConformanceStore}, {"Timer", newTimerConformanceStore},
	} {
		t.Run(test.name, func(t *testing.T) {
			resetTestStore(t, persistence)
			storetest.TestDomainEventStore(t, test.decorate(t, persistence))
		})
	}
}

func TestExamSubmissionSealWritesOneDomainEvent(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestExamSubmissionDomainEvents(t, persistence, func(t *testing.T, ctx context.Context) (int, int) {
		t.Helper()
		// A seal also ends the Participation. Count only the submission fact.
		var events, jobs int
		require.NoError(t, persistence.GetMaster().Get(ctx, &events, `SELECT count(*) FROM domain_events WHERE topic=?`,
			string(model.DomainEventTopicExamAttemptSubmitted)))
		require.NoError(t, persistence.GetMaster().Get(ctx, &jobs, `SELECT count(*) FROM jobs j
			JOIN domain_events e ON e.id = j.command->>'event_id'
			WHERE j.type=? AND e.topic=?`,
			string(model.JobTypeDomainEventDispatch), string(model.DomainEventTopicExamAttemptSubmitted)))
		return events, jobs
	})
}

func TestLifecycleWritesDomainEvents(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestLifecycleDomainEvents(t, persistence, func(t *testing.T, ctx context.Context, topic model.DomainEventTopic,
		member, value string,
	) []storetest.LifecycleDomainEvent {
		t.Helper()
		var rows []struct {
			domainEventRow
			JobID string `db:"job_id"`
		}
		require.NoError(t, persistence.GetMaster().Select(ctx, &rows, `SELECT e.id, e.topic, e.data, e.occurred_at, j.id AS job_id
			FROM domain_events e
			JOIN jobs j ON j.type = ? AND j.dedupe_key = e.id
			WHERE e.topic = ? AND e.data->>? = ?
			ORDER BY e.occurred_at, e.id`, string(model.JobTypeDomainEventDispatch), string(topic), member, value))
		found := make([]storetest.LifecycleDomainEvent, 0, len(rows))
		for _, row := range rows {
			event, err := row.model()
			require.NoError(t, err)
			require.True(t, model.JobID(row.JobID).IsValid(), "dispatch Job id %q", row.JobID)
			found = append(found, storetest.LifecycleDomainEvent{Event: event, JobID: model.JobID(row.JobID)})
		}
		return found
	})
}

func TestDomainEventSchemaRejectsInvalidRows(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "unknown outbox topic", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		event := &model.DomainEvent{ID: model.NewDomainEventID(), Topic: "exam.attempt.started", OccurredAt: model.NowUTC(), Data: []byte(`{}`)}
		return struct{}{}, insertDomainEvent(ctx, tx, event, model.NewJobID())
	})
	var fieldErr *model.ValidationError
	require.ErrorAs(t, err, &fieldErr)
	require.Equal(t, "topic", fieldErr.Field)

	data := `{"submission_id":"` + model.NewSubmissionID().String() + `"}`
	tests := []struct {
		name       string
		id         string
		topic      string
		data       string
		constraint string
	}{
		{name: "noncanonical id", id: "bad", topic: "exam.attempt.submitted", data: data, constraint: "domain_events_id_canonical_check"},
		{name: "non-object data", id: model.NewDomainEventID().String(), topic: "exam.attempt.submitted", data: `[]`, constraint: "domain_events_data_check"},
		{name: "oversized data", id: model.NewDomainEventID().String(), topic: "exam.attempt.submitted",
			data: `{"padding":"` + strings.Repeat("a", 4096) + `"}`, constraint: "domain_events_data_check"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := persistence.GetMaster().Exec(ctx, `INSERT INTO domain_events (id,topic,data,occurred_at) VALUES (?,?,?::jsonb,clock_timestamp())`,
				test.id, test.topic, test.data)
			var postgresErr *pq.Error
			require.ErrorAs(t, err, &postgresErr, "constraint error")
			require.Equal(t, "23514", string(postgresErr.Code), "constraint error")
			require.Equal(t, test.constraint, postgresErr.Constraint, "constraint error")
		})
	}
}

func TestDomainEventRecoveryRequeuesFailedAndMissingDispatches(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetPristineTestStore(t, persistence)
	ctx := t.Context()
	now := storetest.DatabaseNow(t, persistence)
	create := func(occurred time.Time) (model.DomainEventID, model.JobID) {
		t.Helper()
		event, err := model.NewExamAttemptSubmittedEvent(model.ExamAttemptSubmittedEvent{
			ID: model.NewDomainEventID(), OccurredAt: occurred, ExamID: model.NewExamID(), SittingID: model.NewExamSittingID(),
			AttemptID: model.NewExamAttemptID(), SubmissionID: model.NewSubmissionID(),
		})
		require.NoError(t, err)
		id := model.NewJobID()
		_, err = runSQLTransaction(ctx, persistence.GetMaster().Begin, "seed dispatch", func(ctx context.Context, tx *sqlxTxWrapper) (bool, error) {
			return true, insertDomainEvent(ctx, tx, event, id)
		})
		require.NoError(t, err)
		return event.ID, id
	}
	failedEvent, failedJob := create(now.Add(-3 * time.Hour))
	missingEvent, missingJob := create(now.Add(-2 * time.Hour))
	_, recentJob := create(now.Add(-2 * time.Hour))
	_, activeJob := create(now.Add(-2 * time.Hour))
	checkpoint := `{"delivered":["plugin:exam.attempt.submitted"]}`
	_, err := persistence.GetMaster().Exec(ctx, `UPDATE jobs SET status='failed', completed_at=?, public_error_code='dependency.unavailable',
		attempt_count=maximum_attempts, checkpoint=CAST(? AS jsonb) WHERE id=?`, now.Add(-2*time.Hour), checkpoint, failedJob.String())
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `UPDATE jobs SET status='canceled', completed_at=?, public_error_code='job.canceled' WHERE id=?`,
		now.Add(-time.Minute), recentJob.String())
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `DELETE FROM jobs WHERE id=?`, missingJob.String())
	require.NoError(t, err)

	for _, expected := range []int{1, 1, 0} {
		got, recoverErr := persistence.DomainEvent().RecoverDispatches(ctx, 1)
		require.NoError(t, recoverErr)
		require.Equal(t, expected, got.Queued)
	}
	unknown := model.NewDomainEventID()
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO domain_events (id, topic, data, occurred_at) VALUES (?, ?, '{}'::jsonb, ?)`,
		unknown.String(), "historical.event", now.Add(-4*time.Hour))
	require.NoError(t, err)
	_, stranded := create(now.Add(-3 * time.Hour))
	_, err = persistence.GetMaster().Exec(ctx, `DELETE FROM jobs WHERE id=?`, stranded.String())
	require.NoError(t, err)
	recovery, err := persistence.DomainEvent().RecoverDispatches(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, 1, recovery.Queued)
	require.EqualValues(t, 1, recovery.Parked)
	require.WithinDuration(t, now.Add(-4*time.Hour), recovery.OldestAt, time.Millisecond)

	job, err := persistence.Job().Get(ctx, failedJob)
	require.NoError(t, err)
	require.Equal(t, model.JobStatusQueued, job.Status)
	require.Equal(t, 1, job.MaximumAttempts-job.AttemptCount)
	require.JSONEq(t, checkpoint, string(job.Checkpoint))
	_, err = persistence.DomainEvent().Get(ctx, failedEvent)
	require.NoError(t, err)
	var queued int
	require.NoError(t, persistence.GetMaster().Get(ctx, &queued, `SELECT COUNT(*) FROM jobs WHERE type=? AND dedupe_key=? AND status='queued'`,
		string(model.JobTypeDomainEventDispatch), missingEvent.String()))
	require.Equal(t, 1, queued)
	job, err = persistence.Job().Get(ctx, recentJob)
	require.NoError(t, err)
	require.Equal(t, model.JobStatusCanceled, job.Status)
	job, err = persistence.Job().Get(ctx, activeJob)
	require.NoError(t, err)
	require.EqualValues(t, 1, job.Revision)
}
