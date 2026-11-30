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
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// An export is a finite file one Job builds and stores under the identity of
// the Job attempt that wrote it. Each kind of export keeps its own table and
// an artifacts table of (export_id, attempt_id, created_at, writer_finished,
// observed_absent_at, reconcile_after). This file holds what every kind shares:
// the build claim, the writer registration, and the purge of artifacts no
// published export points at.

// exportArtifactKind names one kind of export. Its names are fixed SQL
// identifiers chosen in code, never input.
type exportArtifactKind struct {
	entity         string
	exportsTable   string
	artifactsTable string
	buildJobType   model.JobType
	// buildDeadline names the export column that bounds a live build.
	buildDeadline string
}

// purgePredicate allows deletion of an unpublished or expired artifact
// while protecting the writer of a live build. Bind the same instant three times.
func (k exportArtifactKind) purgePredicate() string {
	return `(
		e.state <> 'ready'
		OR e.archive_attempt_id <> a.attempt_id
		OR e.expires_at <= ?
	)
	AND NOT (
		e.state = 'queued'
		AND e.` + k.buildDeadline + ` > ?
		AND EXISTS(
			SELECT 1 FROM job_attempts ja
			WHERE ja.id = a.attempt_id
				AND ja.status = 'running'
				AND ja.lease_expires_at > ?
		)
	)`
}

// exportArtifactRef is one artifact: an export and the attempt that wrote it.
type exportArtifactRef struct {
	ExportID  string `db:"export_id"`
	AttemptID string `db:"attempt_id"`
}

// exportBuildRow is what the build claim checks of the locked export.
type exportBuildRow struct {
	JobID     string
	ExpiresAt time.Time
	// SourceExpiresAt, when set, also bounds the build.
	SourceExpiresAt time.Time
}

// lockExportBuild fences a build on its live Job claim. lockRow locks and
// reads the export between the Job and the second clock read, so every kind
// takes its locks in the same order: attempt, Job, export.
func lockExportBuild(
	ctx context.Context,
	tx *sqlxTxWrapper,
	kind exportArtifactKind,
	jobID model.JobID,
	attemptID model.JobAttemptID,
	token model.JobClaimToken,
	lockRow func() (exportBuildRow, error),
) (time.Time, error) {
	attempt, job, at, err := getFencedAttempt(ctx, tx, attemptID, token)
	if err != nil {
		return at, err
	}

	if attempt.JobID != jobID {
		return at, store.NewErrConflict(kind.entity, "claim_lost", nil)
	}

	row, err := lockRow()
	if err != nil {
		return at, err
	}
	at, err = databaseWallTime(ctx, tx)
	if err != nil {
		return at, err
	}

	if job.Type != kind.buildJobType ||
		job.Status != model.JobStatusRunning ||
		row.JobID != jobID.String() ||
		!at.Before(attempt.LeaseExpiresAt) {
		return at, store.NewErrConflict(kind.entity, "claim_lost", nil)
	}

	if !at.Before(row.ExpiresAt) || (!row.SourceExpiresAt.IsZero() && !at.Before(row.SourceExpiresAt)) {
		return at, store.NewErrConflict(kind.entity, "expired", nil)
	}

	return model.TimeUTC(at), nil
}

// registerExportArtifact reserves the attempt's storage identity before any
// byte is written, so cleanup always knows the key. A second registration by
// the same attempt is a conflict: a build begins once per attempt.
func registerExportArtifact(ctx context.Context, tx *sqlxTxWrapper, kind exportArtifactKind, ref exportArtifactRef, at time.Time) error {
	inserted, err := tx.Exec(ctx, `INSERT INTO `+kind.artifactsTable+`(
			export_id, attempt_id, created_at, reconcile_after
		)
		VALUES (?, ?, ?, ?)
		ON CONFLICT DO NOTHING`, ref.ExportID, ref.AttemptID, at, at)
	if err != nil {
		return err
	}

	affected, err := inserted.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return store.NewErrConflict(kind.entity, "build_already_started", nil)
	}
	return nil
}

// publishExportArtifact requires the attempt's registration and marks its
// writer finished, in the transaction that publishes the export.
func publishExportArtifact(ctx context.Context, tx *sqlxTxWrapper, kind exportArtifactKind, ref exportArtifactRef) error {
	var registered bool
	if err := tx.Get(ctx, &registered, `SELECT EXISTS(
			SELECT 1
			FROM `+kind.artifactsTable+`
			WHERE export_id = ?
				AND attempt_id = ?
		)`, ref.ExportID, ref.AttemptID); err != nil {
		return err
	}

	if !registered {
		return store.NewErrConflict(kind.entity, "artifact_missing", nil)
	}
	return nil
}

// markExportWriterPublished records the publishing writer as finished.
func markExportWriterPublished(ctx context.Context, tx *sqlxTxWrapper, kind exportArtifactKind, ref exportArtifactRef) error {
	_, err := tx.Exec(ctx, `UPDATE `+kind.artifactsTable+`
		SET writer_finished = true
		WHERE export_id = ?
			AND attempt_id = ?`, ref.ExportID, ref.AttemptID)
	return err
}

// finishExportWriter records that the exact attempt's synchronous writer has
// returned; it never publishes. It is independent of the attempt's possibly
// expired claim.
func finishExportWriter(ctx context.Context, s *SQLStore, kind exportArtifactKind, ref exportArtifactRef) error {
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "finish "+kind.entity+" writer", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (struct{}, error) {
		var locked bool
		if err := tx.Get(ctx, &locked, `SELECT true FROM `+kind.artifactsTable+`
			WHERE export_id = ? AND attempt_id = ? FOR UPDATE`, ref.ExportID, ref.AttemptID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return struct{}{}, nil
			}
			return struct{}{}, err
		}
		// The exact artifact is locked before its reconciliation time is recorded.
		_, err := tx.Exec(ctx, `UPDATE `+kind.artifactsTable+`
			SET writer_finished = true, reconcile_after = LEAST(reconcile_after, `+sqlClockNow+`)
			WHERE export_id = ? AND attempt_id = ?`, tx.clock().offsetMicroseconds(), ref.ExportID, ref.AttemptID)
		return struct{}{}, err
	})
	return err
}

// beginExportPurgeBatch selects the oldest due artifacts and defers each for
// one hour before any I/O, so concurrent callers skip them. A row valid
// refuses rolls the whole batch back.
func beginExportPurgeBatch(
	ctx context.Context,
	s *SQLStore,
	kind exportArtifactKind,
	limit int,
	valid func(exportArtifactRef) bool,
) ([]exportArtifactRef, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "begin "+kind.entity+" purge batch", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) ([]exportArtifactRef, error) {
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var rows []exportArtifactRef
		if err := tx.Select(ctx, &rows, `WITH candidates AS MATERIALIZED (
				SELECT a.export_id, a.attempt_id, a.reconcile_after
				FROM `+kind.artifactsTable+` a
				JOIN `+kind.exportsTable+` e ON e.id = a.export_id
				WHERE a.reconcile_after <= ?
					AND `+kind.purgePredicate()+`
			ORDER BY a.reconcile_after, a.export_id, a.attempt_id
			LIMIT ?
			FOR UPDATE OF a SKIP LOCKED),
				deferred AS (
					UPDATE `+kind.artifactsTable+` a
					SET reconcile_after = ?
					FROM candidates c
					WHERE a.export_id = c.export_id
						AND a.attempt_id = c.attempt_id
					RETURNING a.export_id, a.attempt_id
				)
			SELECT d.export_id, d.attempt_id
			FROM deferred d
			JOIN candidates c USING(export_id, attempt_id)
			ORDER BY c.reconcile_after, d.export_id, d.attempt_id`,
			at, at, at, at, limit, at.Add(time.Hour)); err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !valid(row) {
				return nil, store.NewErrConflict(kind.entity, "artifact", nil)
			}
		}
		return rows, nil
	})
}

// completeExportPurge records an artifact's observed absence. A finished
// writer's artifact is forgotten; an uncertain writer's exact key is kept and
// checked again, because a remote write may still complete late.
func completeExportPurge(ctx context.Context, s *SQLStore, kind exportArtifactKind, ref exportArtifactRef) error {
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "record "+kind.entity+" absence", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (bool, error) {
		var locked bool
		if err := tx.Get(ctx, &locked, `SELECT true FROM `+kind.artifactsTable+`
			WHERE export_id = ? AND attempt_id = ? FOR UPDATE`, ref.ExportID, ref.AttemptID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM `+kind.artifactsTable+` a USING `+kind.exportsTable+` e
			WHERE e.id = a.export_id
				AND a.export_id = ?
				AND a.attempt_id = ?
				AND a.writer_finished
				AND `+kind.purgePredicate(), ref.ExportID, ref.AttemptID, at, at, at); err != nil {
			return false, err
		}

		_, err = tx.Exec(ctx, `UPDATE `+kind.artifactsTable+` a
			SET observed_absent_at = ?,
				reconcile_after = ?
			FROM `+kind.exportsTable+` e
			WHERE e.id = a.export_id
				AND a.export_id = ?
				AND a.attempt_id = ?
				AND NOT a.writer_finished
				AND `+kind.purgePredicate(),
			at, at.Add(time.Hour), ref.ExportID, ref.AttemptID, at, at, at)
		return true, err
	})
	return err
}
