// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLDomainEventStore is the PostgreSQL adapter for the domain-event outbox.
type SQLDomainEventStore struct{ *SQLStore }

func newSQLDomainEventStore(sqlStore *SQLStore) store.DomainEventStore {
	return &SQLDomainEventStore{SQLStore: sqlStore}
}

type domainEventRow struct {
	ID         string    `db:"id"`
	Topic      string    `db:"topic"`
	Data       jsonValue `db:"data"`
	OccurredAt time.Time `db:"occurred_at"`
}

func (row domainEventRow) model() (*model.DomainEvent, error) {
	id, err := model.ParseDomainEventID(row.ID)
	if err != nil {
		return nil, invalidPersistedState("domain_event", "id", err)
	}
	event := &model.DomainEvent{ID: id, Topic: model.DomainEventTopic(row.Topic), OccurredAt: model.TimeUTC(row.OccurredAt),
		Data: append([]byte(nil), row.Data...)}
	if err = event.Validate(); err != nil {
		return nil, invalidPersistedState("domain_event", "value", err)
	}
	return event, nil
}

// Get returns one undelivered domain event.
func (s *SQLDomainEventStore) Get(ctx context.Context, id model.DomainEventID) (*model.DomainEvent, error) {
	if !id.IsValid() {
		return nil, store.NewErrInvalidInput("domain_event", "id", nil)
	}
	row, readErr := getOne[domainEventRow](
		ctx, s.GetMaster(), "domain_event", id.String(),
		`SELECT id,topic,data,occurred_at FROM domain_events WHERE id=?`, id.String(),
	)
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// Delete retires a delivered domain event; an absent row is already retired.
func (s *SQLDomainEventStore) Delete(ctx context.Context, id model.DomainEventID) error {
	if !id.IsValid() {
		return store.NewErrInvalidInput("domain_event", "id", nil)
	}
	if _, err := s.GetMaster().Exec(ctx, `DELETE FROM domain_events WHERE id=?`, id.String()); err != nil {
		return fmt.Errorf("delete domain event: %w", err)
	}
	return nil
}

const domainEventRecoveryLimit = 24

// RecoverDispatches isolates unreadable facts, retains their bytes and
// checkpoint, and gives later facts an independent chance to recover.
func (s *SQLDomainEventStore) RecoverDispatches(ctx context.Context, limit int) (store.DomainEventRecovery, error) {
	if limit < 1 || limit > 100 {
		return store.DomainEventRecovery{}, store.NewErrInvalidInput("domain_event", "recovery_limit", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "recover domain event dispatches", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (store.DomainEventRecovery, error) {
		var result store.DomainEventRecovery
		now, err := databaseWallTime(ctx, tx)
		if err != nil {
			return result, err
		}
		var rows []struct {
			domainEventRow
			JobID      sql.NullString `db:"job_id"`
			Recoveries int            `db:"recovery_attempts"`
		}
		err = tx.Select(ctx, &rows, `SELECT e.id, e.topic, e.data, e.occurred_at, e.recovery_attempts, latest.id AS job_id
			FROM domain_events e
			LEFT JOIN LATERAL (
				SELECT j.id, j.status, j.completed_at FROM jobs j
				WHERE j.type = 'domain_event.dispatch' AND j.dedupe_key = e.id
				ORDER BY j.created_at DESC, j.id DESC LIMIT 1
			) latest ON TRUE
			WHERE (e.parked_at IS NULL OR (e.park_reason = 'unreadable_event' AND e.parked_at <= ?))
				AND (latest.id IS NULL OR (
					latest.status IN ('failed', 'canceled') AND latest.completed_at <= ?
				))
			ORDER BY e.parked_at NULLS FIRST, COALESCE(latest.completed_at, e.occurred_at), e.id LIMIT ?
			FOR UPDATE OF e SKIP LOCKED`, now.Add(-24*time.Hour), now.Add(-time.Hour), limit)
		if err != nil {
			return result, err
		}
		for _, row := range rows {
			event, decodeErr := row.model()
			reason := ""
			switch {
			case errors.Is(decodeErr, store.ErrInvalidState):
				reason = "unreadable_event"
			case decodeErr != nil:
				return result, decodeErr
			case row.Recoveries >= domainEventRecoveryLimit:
				reason = "recovery_limit"
			}
			if reason != "" {
				if _, err = tx.Exec(ctx, `UPDATE domain_events SET parked_at=?, park_reason=? WHERE id=?`, now, reason, row.ID); err != nil {
					return result, fmt.Errorf("park domain event: %w", err)
				}
				continue
			}
			changed, recoverErr := recoverDomainEventDispatch(ctx, tx, event, row.JobID, now)
			if recoverErr != nil {
				return result, recoverErr
			}
			if changed {
				if _, err = tx.Exec(ctx, `UPDATE domain_events SET recovery_attempts=recovery_attempts+1,
					parked_at=NULL, park_reason='' WHERE id=?`, row.ID); err != nil {
					return result, fmt.Errorf("record domain event recovery: %w", err)
				}
				result.Queued++
			}
		}
		var oldest sql.NullTime
		if err = tx.Get(ctx, &oldest, `SELECT MIN(occurred_at) FROM domain_events`); err != nil {
			return result, fmt.Errorf("read oldest domain event: %w", err)
		}
		if err = tx.Get(ctx, &result.Parked, `SELECT COUNT(*) FROM domain_events WHERE parked_at IS NOT NULL`); err != nil {
			return result, fmt.Errorf("count parked domain events: %w", err)
		}
		result.OldestAt = model.TimeUTC(oldest.Time)
		return result, nil
	})
}

func recoverDomainEventDispatch(ctx context.Context, tx *sqlxTxWrapper, event *model.DomainEvent, jobID sql.NullString, now time.Time) (bool, error) {
	if jobID.Valid {
		current, err := getJob(ctx, tx, model.JobID(jobID.String), true)
		if err == nil {
			if (current.Status != model.JobStatusFailed && current.Status != model.JobStatusCanceled) ||
				current.CompletedAt.Time.After(now.Add(-time.Hour)) {
				return false, nil
			}
			queued, retryErr := current.ExplicitRetry(latestTime(current.UpdatedAt, now))
			if retryErr != nil {
				return false, retryErr
			}
			return true, updateJob(ctx, tx, queued)
		}
		if !store.IsNotFound(err) {
			return false, err
		}
	}
	proposed, err := model.NewDomainEventDispatchJob(model.NewJobID(), event)
	if err != nil {
		return false, err
	}
	result, err := insertQueuedJob(ctx, tx, proposed, true)
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	return inserted == 1, err
}

// domainEventIdentities is the application-proposed identity of one outbox
// row and its dispatch job.
type domainEventIdentities struct {
	EventID model.DomainEventID
	JobID   model.JobID
}

func (ids domainEventIdentities) valid() bool { return ids.EventID.IsValid() && ids.JobID.IsValid() }

// insertExamAttemptSubmittedEvent writes the exam.attempt.submitted outbox
// row for a newly sealed submission and its queued dispatch job, inside the
// sealing transaction and at its PostgreSQL time.
func insertExamAttemptSubmittedEvent(ctx context.Context, tx *sqlxTxWrapper, ids domainEventIdentities,
	submission *model.ExamSubmission, sittingID model.ExamSittingID, examID model.ExamID, at time.Time,
) error {
	event, err := model.NewExamAttemptSubmittedEvent(model.ExamAttemptSubmittedEvent{ID: ids.EventID, OccurredAt: at,
		SubmissionID: submission.ID, AttemptID: submission.AttemptID, SittingID: sittingID, ExamID: examID})
	if err != nil {
		return store.NewErrInvalidInput("domain_event", "value", nil).Wrap(err)
	}
	return insertDomainEvent(ctx, tx, event, ids.JobID)
}

// insertDomainEventAt records a fact in the transaction that made it true, so
// subscribers hear of every committed change and of no rolled-back one.
func insertDomainEventAt(ctx context.Context, tx *sqlxTxWrapper, topic model.DomainEventTopic, at time.Time, data any) error {
	event, err := model.NewDomainEvent(topic, at, data)
	if err != nil {
		return fmt.Errorf("build %s event: %w", topic, err)
	}
	return insertDomainEvent(ctx, tx, event, model.NewJobID())
}

// insertDomainEvent records the fact and its dispatch job in the mutation's transaction.
func insertDomainEvent(ctx context.Context, tx *sqlxTxWrapper, event *model.DomainEvent, jobID model.JobID) error {
	if err := event.Validate(); err != nil {
		return store.NewErrInvalidInput("domain_event", "value", nil).Wrap(err)
	}
	job, err := model.NewDomainEventDispatchJob(jobID, event)
	if err != nil {
		return store.NewErrInvalidInput("job", "domain_event_dispatch", nil).Wrap(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO domain_events (id,topic,data,occurred_at) VALUES (?,?,?,?)`,
		event.ID.String(), string(event.Topic), jsonValue(event.Data), event.OccurredAt); err != nil {
		return fmt.Errorf("insert domain event: %w", err)
	}
	if _, err = insertQueuedJob(ctx, tx, job, false); err != nil {
		return fmt.Errorf("insert domain event dispatch Job: %w", err)
	}
	return nil
}

type participationEventScope struct {
	SittingID  model.ExamSittingID  `db:"exam_sitting_id"`
	ExamID     model.ExamID         `db:"exam_id"`
	RevisionID model.ExamRevisionID `db:"admission_revision_id"`
}

func recordParticipationStarted(ctx context.Context, tx *sqlxTxWrapper, attemptID model.ExamAttemptID,
	participationID model.AttemptParticipationID, generation int64, at time.Time,
) error {
	scope, err := readParticipationEventScope(ctx, tx, attemptID)
	if err != nil {
		return err
	}
	event, err := model.NewAttemptParticipationStartedEvent(model.NewDomainEventID(), at,
		model.AttemptParticipationEventData{AttemptID: attemptID, ParticipationID: participationID, Generation: generation,
			SittingID: scope.SittingID, ExamID: scope.ExamID, ExamRevisionID: scope.RevisionID})
	if err != nil {
		return fmt.Errorf("build Attempt Participation started fact: %w", err)
	}
	return insertDomainEvent(ctx, tx, event, model.NewJobID())
}

func readParticipationEventScope(ctx context.Context, tx *sqlxTxWrapper, attemptID model.ExamAttemptID) (participationEventScope, error) {
	return getOne[participationEventScope](ctx, tx, "exam_attempt", attemptID.String(),
		`SELECT exam_sitting_id, exam_id, admission_revision_id FROM exam_attempts WHERE id = ?`, attemptID.String())
}
