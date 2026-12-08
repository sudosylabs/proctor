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
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLJobStore implements store.JobStore over jobs and job_attempts, fencing
// every progress write by the attempt's claim token.
type SQLJobStore struct{ *SQLStore }

type permanentJobEnqueueOutcome struct {
	job     *model.Job
	row     *jobRow
	created bool
}

type jobClaimTransactionOutcome struct {
	claim *store.JobClaim
}

type jobHistoryCleanupOutcome struct {
	result *store.JobHistoryCleanupResult
	empty  bool
}

func permanentJobTransactionPolicy() sqlTransactionPolicy[*permanentJobEnqueueOutcome] {
	return sqlTransactionPolicy[*permanentJobEnqueueOutcome]{
		beginError: func(err error) error { return fmt.Errorf("begin permanent job enqueue: %w", err) },
		commit:     true,
		commitError: func(outcome *permanentJobEnqueueOutcome, err error) error {
			if outcome != nil && outcome.created {
				return fmt.Errorf("commit permanent job enqueue: %w", err)
			}
			return fmt.Errorf("commit deduplicated permanent job enqueue: %w", err)
		},
	}
}

func jobClaimSQLTransactionPolicy() sqlTransactionPolicy[*jobClaimTransactionOutcome] {
	return sqlTransactionPolicy[*jobClaimTransactionOutcome]{
		beginError: func(err error) error { return fmt.Errorf("begin job claim: %w", err) },
		commit:     true,
		commitError: func(_ *jobClaimTransactionOutcome, err error) error {
			return fmt.Errorf("commit job claim: %w", err)
		},
	}
}

func jobHistorySQLTransactionPolicy() sqlTransactionPolicy[*jobHistoryCleanupOutcome] {
	return sqlTransactionPolicy[*jobHistoryCleanupOutcome]{
		beginError: func(err error) error { return fmt.Errorf("begin job history cleanup: %w", err) },
		commit:     true,
		commitError: func(outcome *jobHistoryCleanupOutcome, err error) error {
			if outcome != nil && outcome.empty {
				return fmt.Errorf("commit empty job history cleanup: %w", err)
			}
			return fmt.Errorf("commit job history cleanup: %w", err)
		},
	}
}

type jobRow struct {
	ID              string         `db:"id"`
	Type            string         `db:"type"`
	Status          string         `db:"status"`
	CreatedAt       time.Time      `db:"created_at"`
	UpdatedAt       time.Time      `db:"updated_at"`
	AvailableAt     time.Time      `db:"available_at"`
	StartedAt       sql.NullTime   `db:"started_at"`
	CompletedAt     sql.NullTime   `db:"completed_at"`
	Command         jsonValue      `db:"command"`
	Checkpoint      jsonValue      `db:"checkpoint"`
	Result          jsonValue      `db:"result"`
	PublicErrorCode string         `db:"public_error_code"`
	DedupeKey       string         `db:"dedupe_key"`
	DedupePolicy    string         `db:"dedupe_policy"`
	AttemptCount    int            `db:"attempt_count"`
	MaximumAttempts int            `db:"maximum_attempts"`
	WorkReserved    int            `db:"work_reserved"`
	ProgressCurrent sql.NullInt64  `db:"progress_current"`
	ProgressTotal   sql.NullInt64  `db:"progress_total"`
	ProgressStage   sql.NullString `db:"progress_stage"`
	Revision        int64          `db:"revision"`
	CreatedByUserID sql.NullString `db:"created_by_user_id"`
}

type jobAttemptRow struct {
	ID              string       `db:"id"`
	JobID           string       `db:"job_id"`
	Number          int          `db:"number"`
	Status          string       `db:"status"`
	NodeID          string       `db:"node_id"`
	ClaimToken      string       `db:"claim_token"`
	StartedAt       time.Time    `db:"started_at"`
	HeartbeatAt     time.Time    `db:"heartbeat_at"`
	LeaseExpiresAt  time.Time    `db:"lease_expires_at"`
	CompletedAt     sql.NullTime `db:"completed_at"`
	PublicErrorCode string       `db:"public_error_code"`
}

const jobColumns = `id, type, status, created_at, updated_at, available_at, started_at,
		completed_at, command, checkpoint, result, public_error_code, dedupe_key, dedupe_policy,
		attempt_count, maximum_attempts, work_reserved, progress_current, progress_total,
		progress_stage, revision, created_by_user_id`
const jobAttemptColumns = `id, job_id, number, status, node_id, claim_token, started_at,
		heartbeat_at, lease_expires_at, completed_at, public_error_code`

func newSQLJobStore(sqlStore *SQLStore) store.JobStore { return &SQLJobStore{SQLStore: sqlStore} }

func (s SQLJobStore) Enqueue(ctx context.Context, input *store.JobEnqueue) (*model.Job, bool, error) {
	if input == nil || input.Job == nil {
		return nil, false, store.NewErrInvalidInput("job", "enqueue", nil)
	}
	if err := input.Job.Validate(); err != nil || input.Job.Status != model.JobStatusQueued || input.Job.AttemptCount != 0 {
		return nil, false, store.NewErrInvalidInput("job", "enqueue", err)
	}
	if input.Job.DedupePolicy == model.JobDedupePermanent {
		return s.enqueuePermanent(ctx, input.Job)
	}

	// A conflicting active Job can finish between insertion and lookup.
	// Try the insert again if there is no longer an active owner of the key.
	master := s.GetMaster()
	for range 8 {
		result, err := insertQueuedJob(ctx, master, input.Job, true)
		if err != nil {
			return nil, false, fmt.Errorf("enqueue job: %w", translateError("job", input.Job.ID.String(), err))
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return nil, false, fmt.Errorf("read enqueued job rows: %w", err)
		}
		if affected == 1 {
			copy := *input.Job
			return &copy, true, nil
		}

		row, err := getOne[jobRow](ctx, master, "job", input.Job.DedupeKey, `SELECT `+jobColumns+`
			FROM jobs WHERE type = ? AND dedupe_key = ? AND dedupe_policy = 'active'
				AND status IN ('queued', 'running', 'cancel_requested')`, string(input.Job.Type), input.Job.DedupeKey)
		if store.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		job, err := row.model()
		return job, false, err
	}
	return nil, false, errors.New("active Job changed repeatedly during enqueue")
}

func (s SQLJobStore) enqueuePermanent(ctx context.Context, proposed *model.Job) (*model.Job, bool, error) {
	outcome, err := executeSQLTransaction(ctx, s.GetMaster().Begin, permanentJobTransactionPolicy(), func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*permanentJobEnqueueOutcome, error) {
		result, err := tx.Exec(
			ctx,
			`INSERT INTO job_permanent_occurrences (type, dedupe_key, job_id, created_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (type, dedupe_key) DO NOTHING`,
			string(proposed.Type),
			proposed.DedupeKey,
			proposed.ID.String(),
			proposed.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("reserve permanent job occurrence: %w", err)
		}

		affected, err := result.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("read permanent job occurrence rows: %w", err)
		}

		if affected == 1 {
			if _, err = insertQueuedJob(ctx, tx, proposed, false); err != nil {
				return nil, fmt.Errorf("enqueue permanent job: %w", translateError("job", proposed.ID.String(), err))
			}

			copy := *proposed
			return &permanentJobEnqueueOutcome{job: &copy, created: true}, nil
		}

		var row jobRow
		err = tx.Get(
			ctx,
			&row,
			`SELECT `+jobColumns+` FROM jobs
			WHERE id = (
				SELECT job_id
				FROM job_permanent_occurrences
				WHERE type = ?
					AND dedupe_key = ?
			)`,
			string(proposed.Type),
			proposed.DedupeKey,
		)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read permanent job occurrence: %w", err)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return &permanentJobEnqueueOutcome{}, nil
		}

		return &permanentJobEnqueueOutcome{row: &row}, nil
	})
	if err != nil {
		return nil, false, err
	}
	if outcome.job != nil {
		return outcome.job, outcome.created, nil
	}
	if outcome.row == nil {
		return nil, false, nil
	}

	job, err := outcome.row.model()
	return job, false, err
}

func insertQueuedJob(ctx context.Context, executor sqlxExecutor, job *model.Job, deduplicate bool) (sql.Result, error) {
	conflict := ""
	if deduplicate {
		switch job.DedupePolicy {
		case model.JobDedupeActive:
			conflict = " ON CONFLICT (type, dedupe_key) WHERE dedupe_policy = 'active' AND status IN ('queued', 'running', 'cancel_requested') DO NOTHING"
		case model.JobDedupePermanent:
			conflict = " ON CONFLICT (type, dedupe_key) WHERE dedupe_policy = 'permanent' DO NOTHING"
		}
	}
	result, err := executor.Exec(
		ctx,
		`INSERT INTO jobs (`+jobColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, NULL, NULL, ?, NULL, NULL, '', ?, ?, 0, ?, 0, NULL, NULL, NULL, ?,
			?)`+conflict,
		job.ID.String(),
		string(job.Type),
		string(job.Status),
		job.CreatedAt,
		job.UpdatedAt,
		job.AvailableAt,
		job.Command,
		job.DedupeKey,
		string(job.DedupePolicy),
		job.MaximumAttempts,
		job.Revision,
		jobInitiator(job),
	)
	if err != nil || job.Status != model.JobStatusQueued {
		return result, err
	}
	created, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("read inserted Job count: %w", err)
	}
	if created > 0 {
		if err := notifyJobsQueued(ctx, executor, job.Type); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// jobInitiator is the persisted spelling of a job's optional initiator.
func jobInitiator(job *model.Job) sql.NullString {
	return sql.NullString{String: job.CreatedByUserID.String(), Valid: !job.CreatedByUserID.IsZero()}
}

// leaseExpiryBackoff delays a job whose attempt lost its lease, which usually
// means its worker died. The delay starts at the expired lease's duration and
// doubles with each attempt up to an hour, so work that crashes its worker
// does not take down the next node at once.
const leaseExpiryBackoff = `LEAST(COALESCE((
		SELECT a.lease_expires_at - a.heartbeat_at
		FROM job_attempts a
		WHERE a.job_id = jobs.id
			AND a.status = 'lease_expired'
		ORDER BY a.number DESC
		LIMIT 1
	), interval '0') * power(2, LEAST(GREATEST(attempt_count - 1, 0), 10)), interval '1 hour')`

func (s SQLJobStore) ClaimNext(ctx context.Context, request *store.JobClaimRequest) (*store.JobClaim, error) {
	if request == nil ||
		len(request.Types) == 0 ||
		strings.TrimSpace(request.NodeID) == "" ||
		!request.ClaimToken.IsValid() ||
		request.LeaseDuration <= 0 ||
		request.LeaseDuration > time.Hour {
		return nil, store.NewErrInvalidInput("job", "claim", nil)
	}

	types := make([]string, len(request.Types))
	for index, jobType := range request.Types {
		types[index] = string(jobType)
	}

	outcome, err := executeSQLTransaction(ctx, s.GetMaster().Begin, jobClaimSQLTransactionPolicy(), func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*jobClaimTransactionOutcome, error) {
		databaseNow, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}

		leaseExpiresAt := databaseNow.Add(request.LeaseDuration)
		var row jobRow
		if err = tx.Get(
			ctx,
			&row,
			`SELECT `+jobColumns+` FROM jobs
			WHERE status = 'queued'
				AND available_at <= ?
				AND attempt_count < maximum_attempts
				AND `+claimTypeCondition(types)+`
				AND `+jobCompatibleNode+`
			ORDER BY available_at, created_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1`,
			databaseNow,
			claimTypeArgument(types),
			strings.TrimSpace(request.NodeID),
		); err != nil {
			return nil, translateError("job", "claimable", err)
		}

		job, err := row.model()
		if err != nil {
			return nil, err
		}

		// The scan cutoff decides claimability. The recorded transition never
		// precedes the enqueueing node's clock or a later committed transition.
		running, err := job.Start(latestTime(job.UpdatedAt, databaseNow))
		if err != nil {
			return nil, store.NewErrConflict("job", "not_claimable", err)
		}
		if err = updateJob(ctx, tx, running); err != nil {
			return nil, err
		}

		attempt, err := model.NewJobAttempt(
			model.NewJobAttemptID(),
			running.ID,
			running.AttemptCount,
			request.NodeID,
			request.ClaimToken,
			databaseNow,
			leaseExpiresAt,
		)
		if err != nil {
			return nil, store.NewErrInvalidInput("job_attempt", "claim", err)
		}

		if _, err = tx.Exec(
			ctx,
			`INSERT INTO job_attempts (`+jobAttemptColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '')`,
			attempt.ID.String(),
			attempt.JobID.String(),
			attempt.Number,
			string(attempt.Status),
			attempt.NodeID,
			string(attempt.ClaimToken),
			attempt.StartedAt,
			attempt.HeartbeatAt,
			attempt.LeaseExpiresAt,
		); err != nil {
			return nil, fmt.Errorf("create job attempt: %w", translateError("job_attempt", attempt.ID.String(), err))
		}

		return &jobClaimTransactionOutcome{claim: &store.JobClaim{Job: running, Attempt: attempt}}, nil
	})
	if err != nil {
		return nil, err
	}
	return outcome.claim, nil
}

const jobCompatibleNode = `NOT EXISTS (
	SELECT 1 FROM job_attempts
	WHERE job_attempts.job_id = jobs.id AND job_attempts.node_id = ? AND job_attempts.status = 'incompatible'
)`

type jobNextDueRow struct {
	Type        string    `db:"type"`
	AvailableAt time.Time `db:"available_at"`
}

// NextDue reads each type's earliest claimable Job in one statement over the
// type-first claim index, so a dispatcher can sleep until work is due.
func (s SQLJobStore) NextDue(ctx context.Context, types []model.JobType, nodeID string) (map[model.JobType]time.Time, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, store.NewErrInvalidInput("job", "node_id", nil)
	}
	if len(types) == 0 {
		return map[model.JobType]time.Time{}, nil
	}
	names := make([]string, len(types))
	for index, jobType := range types {
		names[index] = string(jobType)
	}
	rows, readErr2 := list[jobNextDueRow](ctx, s.GetMaster(), "job", "", `SELECT type, min(available_at) AS available_at
		FROM jobs
		WHERE status = 'queued'
			AND attempt_count < maximum_attempts
			AND type = ANY(?)
			AND `+jobCompatibleNode+`
		GROUP BY type`, pq.Array(names), nodeID)
	if readErr2 != nil {
		return nil, fmt.Errorf("read next due jobs: %w", readErr2)
	}
	due := make(map[model.JobType]time.Time, len(rows))
	for _, row := range rows {
		due[model.JobType(row.Type)] = row.AvailableAt.UTC()
	}
	return due, nil
}

type jobQueueDepthRow struct {
	Type      string `db:"type"`
	Due       int    `db:"due"`
	Scheduled int    `db:"scheduled"`
}

// QueueDepth counts the queue for metrics. It reads every queued Job of the
// listed types, so its callers read it seldom.
func (s SQLJobStore) QueueDepth(ctx context.Context, types []model.JobType) (map[model.JobType]store.JobQueueDepth, error) {
	if len(types) == 0 {
		return map[model.JobType]store.JobQueueDepth{}, nil
	}
	names := make([]string, len(types))
	for index, jobType := range types {
		names[index] = string(jobType)
	}
	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	rows, readErr3 := list[jobQueueDepthRow](ctx, s.GetMaster(), "job", "", `SELECT type,
			count(*) FILTER (WHERE available_at <= ?) AS due,
			count(*) FILTER (WHERE available_at > ?) AS scheduled
		FROM jobs
		WHERE status = 'queued' AND type = ANY(?)
		GROUP BY type`, at, at, pq.Array(names))
	if readErr3 != nil {
		return nil, fmt.Errorf("count queued jobs: %w", readErr3)
	}
	depth := make(map[model.JobType]store.JobQueueDepth, len(rows))
	for _, row := range rows {
		depth[model.JobType(row.Type)] = store.JobQueueDepth{Due: row.Due, Scheduled: row.Scheduled}
	}
	return depth, nil
}

// claimTypeCondition matches the claimed types. A single type is an equality,
// which lets the planner read jobs_claim_type_idx in claim order; an array
// would make it merge the due Jobs of every type instead.
func claimTypeCondition(types []string) string {
	if len(types) == 1 {
		return `type = ?`
	}
	return `type = ANY(?)`
}

func claimTypeArgument(types []string) any {
	if len(types) == 1 {
		return types[0]
	}
	return pq.Array(types)
}

// lostAttemptSweepLockKey admits one sweeping node at a time. The rows are
// also taken with SKIP LOCKED, so two sweeps never wait on each other even
// without it; the lock only spares the others the work.
var lostAttemptSweepLockKey = advisoryLockKey("job-lost-attempt-sweep")

// MaximumLostAttemptRecovery bounds one RecoverLostAttempts call.
const MaximumLostAttemptRecovery = 1000

// RecoverLostAttempts ends up to limit attempts whose lease expired without a
// heartbeat and requeues their Jobs with growing backoff, or fails a Job
// whose attempts are exhausted. It returns how many it recovered, and zero
// when another node is sweeping.
func (s SQLJobStore) RecoverLostAttempts(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > MaximumLostAttemptRecovery {
		return 0, store.NewErrInvalidInput("job_attempt", "recover_limit", nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy(true, func(_ int, err error) error {
		return fmt.Errorf("commit lost job attempt recovery: %w", err)
	}), func(ctx context.Context, tx *sqlxTxWrapper) (int, error) {
		var sweeping bool
		if err := tx.Get(ctx, &sweeping, `SELECT pg_try_advisory_xact_lock(hashtextextended(?, 0))`, lostAttemptSweepLockKey); err != nil {
			return 0, fmt.Errorf("lock lost job attempt sweep: %w", err)
		}
		if !sweeping {
			return 0, nil
		}
		databaseNow, err := databaseWallTime(ctx, tx)
		if err != nil {
			return 0, err
		}

		var expiredJobIDs []string
		if err = tx.Select(
			ctx,
			&expiredJobIDs,
			`UPDATE job_attempts
			SET status = 'lease_expired', completed_at = ?
			WHERE id IN (
				SELECT id FROM job_attempts
				WHERE status = 'running' AND lease_expires_at <= ?
				ORDER BY lease_expires_at, id
				LIMIT ?
				FOR UPDATE SKIP LOCKED
			)
			RETURNING job_id`,
			databaseNow,
			databaseNow,
			limit,
		); err != nil {
			return 0, fmt.Errorf("expire lost job attempts: %w", err)
		}
		if len(expiredJobIDs) == 0 {
			return 0, nil
		}

		var recovered []struct {
			ID        model.JobID     `db:"id"`
			Type      model.JobType   `db:"type"`
			Status    model.JobStatus `db:"status"`
			StartedBy sql.NullString  `db:"created_by_user_id"`
		}
		if err = tx.Select(
			ctx,
			&recovered,
			`UPDATE jobs
			SET status = CASE
					WHEN status = 'cancel_requested' THEN 'canceled'
					WHEN attempt_count >= maximum_attempts THEN 'failed'
					ELSE 'queued'
				END,
				completed_at = CASE
					WHEN status = 'cancel_requested' OR attempt_count >= maximum_attempts THEN CAST(? AS timestamptz)
					ELSE NULL
				END,
				public_error_code = CASE
					WHEN status = 'cancel_requested' THEN 'job.canceled'
					WHEN attempt_count >= maximum_attempts THEN 'job.lease_expired'
					ELSE public_error_code
				END,
				available_at = CAST(? AS timestamptz) + `+leaseExpiryBackoff+`,
				updated_at = GREATEST(updated_at, ?),
				revision = revision + 1
			WHERE id = ANY(?)
				AND status IN ('running', 'cancel_requested')
			RETURNING id, type, status, created_by_user_id`,
			databaseNow,
			databaseNow,
			databaseNow,
			pq.Array(expiredJobIDs),
		); err != nil {
			return 0, fmt.Errorf("recover expired jobs: %w", err)
		}
		types := make([]model.JobType, 0, len(recovered))
		for _, job := range recovered {
			if job.Status == model.JobStatusQueued {
				types = append(types, job.Type)
			}
			if job.Status == model.JobStatusFailed && job.StartedBy.Valid {
				if err = insertJobFailedEvent(ctx, tx, job.ID, job.Type, model.UserID(job.StartedBy.String), databaseNow); err != nil {
					return 0, err
				}
			}
		}
		if err = notifyJobsQueued(ctx, tx, types...); err != nil {
			return 0, err
		}

		return len(expiredJobIDs), nil
	})
}

func (s SQLJobStore) Heartbeat(ctx context.Context, input *store.JobHeartbeat) (*model.JobAttempt, error) {
	if input == nil ||
		!input.AttemptID.IsValid() ||
		!input.ClaimToken.IsValid() ||
		input.LeaseDuration <= 0 ||
		input.LeaseDuration > time.Hour {
		return nil, store.NewErrInvalidInput("job_attempt", "heartbeat", nil)
	}

	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.JobAttempt](true, func(
		_ *model.JobAttempt,
		err error,
	) error {
		return err
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.JobAttempt, error) {
		attempt, _, databaseNow, err := getFencedAttempt(ctx, tx, input.AttemptID, input.ClaimToken)
		if err != nil {
			return nil, err
		}

		heartbeatAt := latestTime(attempt.HeartbeatAt, databaseNow)
		heartbeat, err := attempt.Heartbeat(heartbeatAt, heartbeatAt.Add(input.LeaseDuration))
		if err != nil {
			return nil, store.NewErrConflict("job_attempt", "not_running", err)
		}

		if _, err = tx.Exec(
			ctx,
			`UPDATE job_attempts
			SET heartbeat_at = ?, lease_expires_at = ?
			WHERE id = ?
				AND claim_token = ?
				AND status = 'running'`,
			heartbeat.HeartbeatAt,
			heartbeat.LeaseExpiresAt,
			heartbeat.ID.String(),
			string(heartbeat.ClaimToken),
		); err != nil {
			return nil, err
		}

		return heartbeat, nil
	})
}

func (s SQLJobStore) Checkpoint(ctx context.Context, input *store.JobCheckpoint) (*model.Job, error) {
	if input == nil || !input.AttemptID.IsValid() || !input.ClaimToken.IsValid() {
		return nil, store.NewErrInvalidInput("job", "checkpoint", nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.Job](true, func(
		_ *model.Job,
		err error,
	) error {
		return err
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.Job, error) {
		_, job, databaseNow, err := getFencedAttempt(ctx, tx, input.AttemptID, input.ClaimToken)
		if err != nil {
			return nil, err
		}

		updated, err := job.UpdateProgress(input.Progress, input.Checkpoint, latestTime(job.UpdatedAt, databaseNow))
		if err != nil {
			return nil, store.NewErrInvalidInput("job", "checkpoint", err)
		}
		if err = updateJob(ctx, tx, updated); err != nil {
			return nil, err
		}

		return updated, nil
	})
}

func (s SQLJobStore) ReserveWork(ctx context.Context, input *store.JobWorkReservation) (*store.JobWorkReservationResult, error) {
	if input == nil ||
		!input.AttemptID.IsValid() ||
		!input.ClaimToken.IsValid() ||
		input.Units <= 0 ||
		input.Limit <= 0 ||
		input.Units > input.Limit ||
		input.Limit > 1_000_000 {
		return nil, store.NewErrInvalidInput("job", "reserve_work", nil)
	}

	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*store.JobWorkReservationResult](true, func(
		_ *store.JobWorkReservationResult,
		err error,
	) error {
		return fmt.Errorf("commit job work reservation: %w", err)
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*store.JobWorkReservationResult, error) {
		attempt, _, databaseNow, err := getFencedAttempt(ctx, tx, input.AttemptID, input.ClaimToken)
		if err != nil {
			return nil, err
		}

		var consumed int
		err = tx.Get(
			ctx,
			&consumed,
			`UPDATE jobs
			SET work_reserved = work_reserved + ?, updated_at = GREATEST(updated_at, ?),
				revision = revision + 1
			WHERE id = ?
				AND work_reserved + ? <= ?
			RETURNING work_reserved`,
			input.Units,
			databaseNow,
			attempt.JobID.String(),
			input.Units,
			input.Limit,
		)
		reserved := err == nil
		if errors.Is(err, sql.ErrNoRows) {
			err = tx.Get(ctx, &consumed, `SELECT work_reserved FROM jobs WHERE id = ?`, attempt.JobID.String())
		}
		if err != nil {
			return nil, fmt.Errorf("reserve job work: %w", translateError("job", attempt.JobID.String(), err))
		}

		return &store.JobWorkReservationResult{Reserved: reserved, Consumed: consumed}, nil
	})
}

func (s SQLJobStore) Complete(ctx context.Context, input *store.JobCompletion) (*model.Job, error) {
	if input == nil || !input.AttemptID.IsValid() || !input.ClaimToken.IsValid() || input.RetryDelay < 0 || input.RetryDelay > 24*time.Hour {
		return nil, store.NewErrInvalidInput("job", "completion", nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.Job](true, func(
		_ *model.Job,
		err error,
	) error {
		return err
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.Job, error) {
		attempt, job, databaseNow, err := getFencedAttempt(ctx, tx, input.AttemptID, input.ClaimToken)
		if err != nil {
			return nil, err
		}

		// The lease fence used database wall time after both locks. The recorded transition
		// never precedes the job's enqueueing node clock or a transition that a
		// later-starting transaction committed before this one locked the rows.
		jobAt := latestTime(job.UpdatedAt, databaseNow)
		var attemptStatus model.JobAttemptStatus
		var updated *model.Job
		kind, code := input.Kind, input.PublicErrorCode
		if job.Status == model.JobStatusCancelRequested {
			switch kind {
			case store.JobCompletionRetryableFailure, store.JobCompletionRelinquished, store.JobCompletionReleased,
				store.JobCompletionPermanentFailure:
				kind, code = store.JobCompletionCanceled, "job.canceled"
			}
		}

		switch kind {
		case store.JobCompletionSucceeded:
			attemptStatus = model.JobAttemptStatusSucceeded
			updated, err = job.Succeed(input.Result, jobAt)
		case store.JobCompletionRetryableFailure:
			attemptStatus = model.JobAttemptStatusFailed
			if job.AttemptCount < job.MaximumAttempts {
				updated, err = job.Retry(code, jobAt.Add(input.RetryDelay), jobAt)
			} else {
				updated, err = job.Fail(code, jobAt)
			}
		case store.JobCompletionRelinquished:
			attemptStatus = model.JobAttemptStatusIncompatible
			updated, err = job.Relinquish(code, jobAt.Add(input.RetryDelay), jobAt)
		case store.JobCompletionReleased:
			attemptStatus = model.JobAttemptStatusCanceled
			updated, err = job.Release(jobAt)
		case store.JobCompletionPermanentFailure:
			attemptStatus = model.JobAttemptStatusFailed
			updated, err = job.Fail(code, jobAt)
		case store.JobCompletionCanceled:
			attemptStatus = model.JobAttemptStatusCanceled
			updated, err = job.Cancel(code, jobAt)
		default:
			err = fmt.Errorf("unknown completion kind %q", kind)
		}

		if err != nil {
			return nil, store.NewErrInvalidInput("job", "completion", err)
		}

		completedAttempt, err := attempt.Complete(attemptStatus, code, latestTime(attempt.HeartbeatAt, databaseNow))
		if err != nil {
			return nil, store.NewErrInvalidInput("job_attempt", "completion", err)
		}

		if _, err = tx.Exec(
			ctx,
			`UPDATE job_attempts
			SET status = ?, completed_at = ?, public_error_code = ?
			WHERE id = ?
				AND claim_token = ?
				AND status = 'running'`,
			string(completedAttempt.Status),
			completedAttempt.CompletedAt.Time,
			completedAttempt.PublicErrorCode,
			completedAttempt.ID.String(),
			string(completedAttempt.ClaimToken),
		); err != nil {
			return nil, err
		}

		if err = updateJob(ctx, tx, updated); err != nil {
			return nil, err
		}
		if updated.Status == model.JobStatusFailed {
			if err = insertJobFailedEvent(ctx, tx, updated.ID, updated.Type, updated.CreatedByUserID, jobAt); err != nil {
				return nil, err
			}
		}
		return updated, nil
	})
}

// insertJobFailedEvent records the failure of a job a person started. A
// system job records nothing: domain event dispatch is itself a system job,
// so its failure must not queue another dispatch.
func insertJobFailedEvent(ctx context.Context, tx *sqlxTxWrapper, id model.JobID, jobType model.JobType, startedBy model.UserID, at time.Time) error {
	if startedBy.IsZero() {
		return nil
	}
	return insertDomainEventAt(ctx, tx, model.DomainEventTopicJobFailed, at, model.JobFailed{JobID: id, JobType: jobType, UserID: startedBy})
}

func (s SQLJobStore) Get(ctx context.Context, id model.JobID) (*model.Job, error) {
	return getJob(ctx, s.GetMaster(), id, false)
}

func (s SQLJobStore) List(ctx context.Context, options store.JobListOptions) ([]*model.Job, error) {
	if !validJobListOptions(options) {
		return nil, store.NewErrInvalidInput("job", "list", nil)
	}
	filter, arguments, err := jobListFilter(ctx, s.GetMaster(), options)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + jobColumns + ` FROM jobs WHERE ` + filter
	order := keysetOrder{first: "created_at", second: "id", descending: !options.Ascending}
	var cursor *keysetCursor
	if !options.BeforeID.IsZero() {
		cursor = &keysetCursor{options.BeforeCreatedAt, options.BeforeID.String()}
	}
	query, arguments = order.appendPage(query, arguments, cursor, options.Limit)
	rows, readErr4 := list[jobRow](ctx, s.GetMaster(), "job", "", query, arguments...)
	if readErr4 != nil {
		return nil, fmt.Errorf("list jobs: %w", readErr4)
	}
	result := make([]*model.Job, 0, len(rows))
	for _, row := range rows {
		job, err := row.model()
		if err != nil {
			return nil, err
		}
		result = append(result, job)
	}
	return result, nil
}

// Count counts through the same filter as List, without its keyset, order,
// or limit, reading at most one row past maximum.
func (s SQLJobStore) Count(ctx context.Context, options store.JobListOptions, maximum int) (int, error) {
	options.Ascending, options.BeforeCreatedAt, options.BeforeID, options.Limit = false, time.Time{}, "", 1
	if !validJobListOptions(options) || !store.ValidCountMaximum(maximum) {
		return 0, store.NewErrInvalidInput("job", "count", nil)
	}
	filter, arguments, err := jobListFilter(ctx, s.GetMaster(), options)
	if err != nil {
		return 0, err
	}
	return countBoundedSQL(ctx, s.GetMaster(), `SELECT 1 FROM jobs WHERE `+filter, arguments, maximum, "jobs")
}

func validJobListOptions(options store.JobListOptions) bool {
	return options.Limit >= 1 &&
		options.Limit <= 201 &&
		len(options.Types) > 0 &&
		options.UpdatedWithin >= 0 &&
		(options.BeforeID.IsZero() || (options.BeforeID.IsValid() && !options.BeforeCreatedAt.IsZero()))
}

// jobListFilter is every List filter but the keyset: the allowed types, the
// statuses, and the recent-update window. List and Count share it so a total
// always counts the listed rows.
func jobListFilter(ctx context.Context, db sqlxExecutor, options store.JobListOptions) (string, []any, error) {
	types := make([]string, len(options.Types))
	for index, jobType := range options.Types {
		types[index] = string(jobType)
	}
	arguments := []any{pq.Array(types)}
	filter := `type = ANY(?)`
	if len(options.Statuses) > 0 {
		statuses := make([]string, len(options.Statuses))
		for index, status := range options.Statuses {
			statuses[index] = string(status)
		}
		filter += ` AND status = ANY(?)`
		arguments = append(arguments, pq.Array(statuses))
	}
	if options.UpdatedWithin > 0 {
		at, err := databaseWallTime(ctx, db)
		if err != nil {
			return "", nil, err
		}
		filter += ` AND updated_at > ?`
		arguments = append(arguments, at.Add(-options.UpdatedWithin))
	}
	return filter, arguments, nil
}

func (s SQLJobStore) ListAttemptsPage(ctx context.Context, options store.JobAttemptListOptions) ([]model.JobAttempt, error) {
	if !options.JobID.IsValid() || options.BeforeNumber < 0 || options.Limit < 1 || options.Limit > 201 {
		return nil, store.NewErrInvalidInput("job_attempt", "list", nil)
	}
	query := `SELECT ` + jobAttemptColumns + ` FROM job_attempts WHERE job_id = ?`
	arguments := []any{options.JobID.String()}
	if options.BeforeNumber > 0 {
		query += ` AND number < ?`
		arguments = append(arguments, options.BeforeNumber)
	}
	query += ` ORDER BY number DESC LIMIT ?`
	arguments = append(arguments, options.Limit)
	rows, readErr5 := list[jobAttemptRow](ctx, s.GetMaster(), "job", "", query, arguments...)
	if readErr5 != nil {
		return nil, fmt.Errorf("list job attempts: %w", readErr5)
	}
	result := make([]model.JobAttempt, 0, len(rows))
	for _, row := range rows {
		attempt, err := row.model()
		if err != nil {
			return nil, err
		}
		result = append(result, *attempt)
	}
	return result, nil
}

func (s SQLJobStore) CancellationRequested(ctx context.Context, attemptID model.JobAttemptID, token model.JobClaimToken) (bool, error) {
	if !attemptID.IsValid() || !token.IsValid() {
		return false, store.NewErrInvalidInput("job_attempt", "observe_cancellation", nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[bool](
		false,
		nil,
	), func(ctx context.Context, tx *sqlxTxWrapper) (bool, error) {
		_, job, _, err := getFencedAttempt(ctx, tx, attemptID, token)
		if err != nil {
			return false, err
		}

		return job.Status == model.JobStatusCancelRequested, nil
	})
}

// Cancel requests cancellation of the job for an operator and completes the
// operator audit event. The job must still be at ExpectedRevision, and a job
// whose status cannot be canceled is a conflict.
func (s SQLJobStore) Cancel(ctx context.Context, input *store.JobMutation) (*model.Job, error) {
	return s.mutateOperatorJob(ctx, input, "cancel", func(
		job *model.Job,
		at time.Time,
	) (*model.Job, error) {
		return job.RequestCancellation(at)
	})
}

// Retry explicitly retries the job for an operator and completes the operator
// audit event, with the same revision fencing as Cancel.
func (s SQLJobStore) Retry(ctx context.Context, input *store.JobMutation) (*model.Job, error) {
	return s.mutateOperatorJob(ctx, input, "retry", func(job *model.Job, at time.Time) (*model.Job, error) { return job.ExplicitRetry(at) })
}

func (s SQLJobStore) mutateOperatorJob(
	ctx context.Context,
	input *store.JobMutation,
	operation string,
	mutate func(*model.Job, time.Time) (*model.Job, error),
) (*model.Job, error) {
	if input == nil || !input.ID.IsValid() || input.ExpectedRevision <= 0 || !input.AuditEventID.IsValid() || input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("job", operation, nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.Job](true, func(
		_ *model.Job,
		err error,
	) error {
		return err
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.Job, error) {
		job, err := getJob(ctx, tx, input.ID, true)
		if err != nil {
			return nil, err
		}
		if job.Revision != input.ExpectedRevision {
			return nil, store.NewErrConflict("job", "job_changed", nil)
		}

		databaseNow, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}

		updated, err := mutate(job, latestTime(job.UpdatedAt, databaseNow))
		if err != nil {
			return nil, store.NewErrConflict("job", operation+"_unsupported", err)
		}
		if err = updateJob(ctx, tx, updated); err != nil {
			return nil, err
		}

		result, err := model.EncodeAuditData(map[string]any{
			"job_id": updated.ID.String(),
			"type":   string(updated.Type),
			"status": string(updated.Status),
		})
		if err != nil {
			return nil, err
		}
		if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", result, input.AuditAt); err != nil {
			return nil, err
		}

		return updated, nil
	})
}

const unreferencedJob = `
			AND NOT EXISTS (SELECT 1 FROM onboarding_imports WHERE parse_job_id = jobs.id)
			AND NOT EXISTS (SELECT 1 FROM onboarding_imports WHERE execution_job_id = jobs.id)
			AND NOT EXISTS (SELECT 1 FROM mail_deliveries WHERE job_id = jobs.id)
			AND NOT (jobs.type = 'domain_event.dispatch' AND EXISTS (
				SELECT 1 FROM domain_events WHERE id = jobs.dedupe_key
			))`

func (s SQLJobStore) DeleteTerminalHistory(ctx context.Context, input *store.JobHistoryCleanup) (*store.JobHistoryCleanupResult, error) {
	if input == nil ||
		!input.ExcludeJobID.IsValid() ||
		((input.AttemptID != "" || input.ClaimToken != "") && (!input.AttemptID.IsValid() || !input.ClaimToken.IsValid())) ||
		input.Limit < 1 ||
		input.Limit > 200 ||
		len(input.Policies) == 0 ||
		(input.AfterCompletedAt.IsZero() != input.AfterJobID.IsZero()) ||
		(!input.AfterJobID.IsZero() && !input.AfterJobID.IsValid()) {
		return nil, store.NewErrInvalidInput("job", "history_cleanup", nil)
	}

	outcome, err := executeSQLTransaction(ctx, s.GetMaster().Begin, jobHistorySQLTransactionPolicy(), func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*jobHistoryCleanupOutcome, error) {
		var parent *model.Job
		var databaseNow time.Time
		var err error
		if input.AttemptID.IsValid() {
			_, parent, databaseNow, err = getFencedAttempt(ctx, tx, input.AttemptID, input.ClaimToken)
			if err != nil {
				return nil, err
			}
			if parent.ID != input.ExcludeJobID || parent.Type != model.JobTypeCleanup || !input.AfterJobID.IsZero() {
				return nil, store.NewErrInvalidInput("job", "history_cleanup", nil)
			}
			if len(parent.Checkpoint) != 0 {
				var cp model.JobHistoryCleanupCheckpoint
				if err = model.DecodeStrictJobDocument(parent.Checkpoint, &cp); err != nil || !cp.Valid() {
					return nil, invalidPersistedState("job", "history_cleanup_checkpoint", err)
				}
				return &jobHistoryCleanupOutcome{result: &store.JobHistoryCleanupResult{Deleted: cp.Deleted,
					LastCompletedAt: cp.AfterCompletedAt, LastJobID: cp.AfterJobID, Done: cp.Done}}, nil
			}
			if parent.WorkReserved != 0 || parent.Status != model.JobStatusRunning {
				return nil, store.NewErrConflict("job", "history_cleanup_unavailable", nil)
			}
		} else if databaseNow, err = databaseWallTime(ctx, tx); err != nil {
			return nil, err
		}
		finish := func(result *store.JobHistoryCleanupResult, empty bool) (*jobHistoryCleanupOutcome, error) {
			if parent != nil {
				if checkpointErr := checkpointJobHistoryCleanup(ctx, tx, parent, result, input.Limit, databaseNow); checkpointErr != nil {
					return nil, checkpointErr
				}
			}
			return &jobHistoryCleanupOutcome{result: result, empty: empty}, nil
		}

		conditions := make([]string, 0, len(input.Policies))
		arguments := []any{input.ExcludeJobID.String()}
		if !input.AfterCompletedAt.IsZero() {
			arguments = append(arguments, model.TimeUTC(input.AfterCompletedAt), input.AfterJobID.String())
		}

		seenTypes := make(map[model.JobType]struct{}, len(input.Policies))
		for _, policy := range input.Policies {
			if _, exists := seenTypes[policy.Type]; exists || policy.SucceededCanceledAge <= 0 || policy.FailedAge < policy.SucceededCanceledAge {
				return nil, store.NewErrInvalidInput("job", "retention_policy", nil)
			}

			seenTypes[policy.Type] = struct{}{}
			conditions = append(
				conditions,
				`(
					type = ?
					AND (
						(status IN ('succeeded', 'canceled') AND completed_at <= ?)
						OR (status = 'failed' AND completed_at <= ?)
					)
				)`,
			)
			arguments = append(arguments, string(policy.Type), databaseNow.Add(-policy.SucceededCanceledAge), databaseNow.Add(-policy.FailedAge))
		}

		// Keep Job history while an import or delivery holds its foreign key,
		// or an undelivered outbox fact still needs its subscriber checkpoint.
		query := `SELECT id, completed_at FROM jobs WHERE id <> ? AND status IN ('succeeded', 'failed', 'canceled') AND completed_at IS NOT NULL
			AND id <> COALESCE((SELECT active_rekey_job_id FROM mail_key_state WHERE singleton = TRUE), '')
			AND id <> COALESCE((SELECT active_rekey_job_id FROM mfa_key_state WHERE singleton = TRUE), '')` + unreferencedJob
		order := keysetOrder{first: "completed_at", second: "id"}
		if !input.AfterCompletedAt.IsZero() {
			query += ` AND ` + order.predicate()
		}

		query += ` AND (` + strings.Join(conditions, ` OR `) + `) ORDER BY ` +
			strings.Join(order.orderColumns(), ", ") + ` FOR UPDATE SKIP LOCKED LIMIT ?`
		arguments = append(arguments, input.Limit)
		var rows []struct {
			ID          string    `db:"id"`
			CompletedAt time.Time `db:"completed_at"`
		}
		if err = tx.Select(ctx, &rows, query, arguments...); err != nil {
			return nil, fmt.Errorf("select job history cleanup page: %w", err)
		}

		result := &store.JobHistoryCleanupResult{Done: len(rows) < input.Limit}
		if len(rows) == 0 {
			return finish(result, true)
		}

		ids := make([]string, len(rows))
		for index, row := range rows {
			ids[index] = row.ID
		}

		if _, err = tx.Exec(ctx, `DELETE FROM job_attempts WHERE job_id = ANY(?)`, pq.Array(ids)); err != nil {
			return nil, fmt.Errorf("delete retained job attempts: %w", err)
		}

		deleted, err := tx.Exec(
			ctx,
			`DELETE FROM jobs WHERE id = ANY(?) AND id <> ? AND status IN ('succeeded', 'failed', 'canceled')
			AND id <> COALESCE((SELECT active_rekey_job_id FROM mail_key_state WHERE singleton = TRUE), '')
			AND id <> COALESCE((SELECT active_rekey_job_id FROM mfa_key_state WHERE singleton = TRUE), '')`+unreferencedJob,
			pq.Array(ids),
			input.ExcludeJobID.String(),
		)
		if err != nil {
			return nil, fmt.Errorf("delete retained jobs: %w", err)
		}

		result.Deleted, err = deleted.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("read deleted job count: %w", err)
		}

		last := rows[len(rows)-1]
		lastID, err := parsePersistedID("job", "id", last.ID, parseJobID)
		if err != nil {
			return nil, err
		}

		result.LastCompletedAt = last.CompletedAt.UTC()
		result.LastJobID = lastID
		return finish(result, false)
	})
	if err != nil {
		return nil, err
	}

	return outcome.result, nil
}

func checkpointJobHistoryCleanup(ctx context.Context, tx *sqlxTxWrapper, parent *model.Job, result *store.JobHistoryCleanupResult,
	limit int, databaseNow time.Time) error {
	cp := model.JobHistoryCleanupCheckpoint{Deleted: result.Deleted, AfterCompletedAt: result.LastCompletedAt,
		AfterJobID: result.LastJobID, Done: result.Done}
	document, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	var progress *model.JobProgress
	if cp.Deleted > 0 {
		progress = &model.JobProgress{Current: cp.Deleted, Total: cp.Deleted, Stage: "completed"}
	}
	updated, err := parent.UpdateProgress(progress, document, latestTime(parent.UpdatedAt, databaseNow))
	if err != nil {
		return err
	}
	updated.WorkReserved += limit
	return updateJob(ctx, tx, updated)
}

func getFencedAttempt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	id model.JobAttemptID,
	token model.JobClaimToken,
) (*model.JobAttempt, *model.Job, time.Time, error) {
	var row jobAttemptRow
	if err := tx.Get(ctx, &row, `SELECT `+jobAttemptColumns+` FROM job_attempts WHERE id = ? FOR UPDATE`, id.String()); err != nil {
		return nil, nil, time.Time{}, translateError("job_attempt", id.String(), err)
	}
	attempt, err := row.model()
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	job, err := getJob(ctx, tx, attempt.JobID, true)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	if attempt.ClaimToken != token || attempt.Status != model.JobAttemptStatusRunning || !model.TimeUTC(at).Before(attempt.LeaseExpiresAt) {
		return nil, nil, time.Time{}, store.NewErrConflict("job_attempt", "claim_lost", nil)
	}
	return attempt, job, at, nil
}

func getJob(ctx context.Context, executor sqlxExecutor, id model.JobID, lock bool) (*model.Job, error) {
	if !id.IsValid() {
		return nil, store.NewErrInvalidInput("job", "id", nil)
	}
	query := `SELECT ` + jobColumns + ` FROM jobs WHERE id = ?`
	if lock {
		query += ` FOR UPDATE`
	}
	row, err := getOne[jobRow](ctx, executor, "job", id.String(), query, id.String())
	if err != nil {
		return nil, err
	}
	return row.model()
}

func updateJob(ctx context.Context, tx *sqlxTxWrapper, job *model.Job) error {
	var startedAt any
	if job.StartedAt.Valid {
		startedAt = job.StartedAt.Time
	}

	var completedAt any
	if job.CompletedAt.Valid {
		completedAt = job.CompletedAt.Time
	}

	var progressCurrent, progressTotal, progressStage any
	if job.Progress != nil {
		progressCurrent, progressTotal, progressStage = job.Progress.Current, job.Progress.Total, job.Progress.Stage
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE jobs
		SET status = ?, updated_at = ?, available_at = ?, started_at = ?, completed_at = ?,
			checkpoint = ?, result = ?, public_error_code = ?, attempt_count = ?,
			maximum_attempts = ?, work_reserved = ?, progress_current = ?, progress_total = ?,
			progress_stage = ?, revision = ?
		WHERE id = ?
			AND revision = ?`,
		string(job.Status),
		job.UpdatedAt,
		job.AvailableAt,
		startedAt,
		completedAt,
		nullableJSON(job.Checkpoint),
		nullableJSON(job.Result),
		job.PublicErrorCode,
		job.AttemptCount,
		job.MaximumAttempts,
		job.WorkReserved,
		progressCurrent,
		progressTotal,
		progressStage,
		job.Revision,
		job.ID.String(),
		job.Revision-1,
	)
	if err != nil {
		return fmt.Errorf("update job: %w", translateError("job", job.ID.String(), err))
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read job affected rows: %w", err)
	}
	if affected == 0 {
		return store.NewErrConflict("job", "job_changed", nil)
	}

	if job.Status == model.JobStatusQueued {
		return notifyJobsQueued(ctx, tx, job.Type)
	}
	return nil
}

func (r jobRow) model() (*model.Job, error) {
	id, err := parsePersistedID("job", "id", r.ID, parseJobID)
	if err != nil {
		return nil, err
	}

	job := &model.Job{
		ID:              id,
		Type:            model.JobType(r.Type),
		Status:          model.JobStatus(r.Status),
		CreatedAt:       r.CreatedAt.UTC(),
		UpdatedAt:       r.UpdatedAt.UTC(),
		AvailableAt:     r.AvailableAt.UTC(),
		StartedAt:       OptionalTimeFromNullTime(r.StartedAt),
		CompletedAt:     OptionalTimeFromNullTime(r.CompletedAt),
		Command:         append(json.RawMessage(nil), r.Command...),
		Checkpoint:      append(json.RawMessage(nil), r.Checkpoint...),
		PublicErrorCode: r.PublicErrorCode,
		DedupeKey:       r.DedupeKey,
		DedupePolicy:    model.JobDedupePolicy(r.DedupePolicy),
		AttemptCount:    r.AttemptCount,
		MaximumAttempts: r.MaximumAttempts,
		WorkReserved:    r.WorkReserved,
		Revision:        r.Revision,
	}
	if len(r.Result) > 0 {
		job.Result = append(json.RawMessage(nil), r.Result...)
	}
	if r.ProgressCurrent.Valid && r.ProgressTotal.Valid && r.ProgressStage.Valid {
		job.Progress = &model.JobProgress{Current: r.ProgressCurrent.Int64, Total: r.ProgressTotal.Int64, Stage: r.ProgressStage.String}
	}
	if job.CreatedByUserID, err = parseNullablePersistedID("job", "created_by_user_id", r.CreatedByUserID, model.ParseUserID); err != nil {
		return nil, err
	}
	if err := validatePersistedModel("job", job); err != nil {
		return nil, err
	}

	return job, nil
}

func (r jobAttemptRow) model() (*model.JobAttempt, error) {
	id, err := parsePersistedID("job_attempt", "id", r.ID, parseJobAttemptID)
	if err != nil {
		return nil, err
	}
	jobID, err := parsePersistedID("job_attempt", "job_id", r.JobID, parseJobID)
	if err != nil {
		return nil, err
	}
	attempt := &model.JobAttempt{
		ID:              id,
		JobID:           jobID,
		Number:          r.Number,
		Status:          model.JobAttemptStatus(r.Status),
		NodeID:          r.NodeID,
		ClaimToken:      model.JobClaimToken(r.ClaimToken),
		StartedAt:       r.StartedAt.UTC(),
		HeartbeatAt:     r.HeartbeatAt.UTC(),
		LeaseExpiresAt:  r.LeaseExpiresAt.UTC(),
		CompletedAt:     OptionalTimeFromNullTime(r.CompletedAt),
		PublicErrorCode: r.PublicErrorCode,
	}
	if err := validatePersistedModel("job_attempt", attempt); err != nil {
		return nil, err
	}
	return attempt, nil
}

func parseJobID(value string) (model.JobID, error) {
	id := model.JobID(value)
	if !id.IsValid() {
		return "", fmt.Errorf("invalid job id")
	}
	return id, nil
}

func parseJobAttemptID(value string) (model.JobAttemptID, error) {
	id := model.JobAttemptID(value)
	if !id.IsValid() {
		return "", fmt.Errorf("invalid job attempt id")
	}
	return id, nil
}

var _ store.JobStore = (*SQLJobStore)(nil)
