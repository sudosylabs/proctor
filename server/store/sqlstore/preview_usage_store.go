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

// AddPreviewUsage adds one connection's span under the same lock as the seal
// and review finalization, reading the time after it. After the seal the
// node may still be writing what moved before it, so a span that began at or
// before the seal is kept until the late window closes.
func (s SQLAttemptEnvironmentStore) AddPreviewUsage(ctx context.Context, usage *store.PreviewUsage) error {
	if !usage.Valid() {
		return store.NewErrInvalidInput("preview_usage", "connection", nil)
	}
	from, to := model.TimeUTC(usage.From), model.TimeUTC(usage.To)
	connections := 0
	if usage.Opened {
		connections = 1
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "record preview usage", func(ctx context.Context, tx *sqlxTxWrapper) (bool, error) {
		var id string
		// Lock against the seal. Read the Submission separately to see a seal
		// that committed while we waited.
		if err := tx.Get(ctx, &id, `SELECT id FROM exam_attempts WHERE id = ? FOR UPDATE`, usage.AttemptID.String()); err != nil {
			return false, translateError("exam_attempt", usage.AttemptID.String(), err)
		}
		var sealed struct {
			ID          string       `db:"id"`
			SubmittedAt time.Time    `db:"submitted_at"`
			LateUntil   sql.NullTime `db:"late_until"`
		}
		var submissionID sql.NullString
		err := tx.Get(ctx, &sealed, `SELECT sub.id, sub.submitted_at, inventory.late_until
			FROM exam_submissions sub
			JOIN exam_attempt_evidence_inventories inventory ON inventory.submission_id = sub.id
			WHERE sub.exam_attempt_id = ?`, id)
		switch {
		case err == nil:
			databaseNow, timeErr := databaseWallTime(ctx, tx)
			if timeErr != nil {
				return false, fmt.Errorf("read preview usage time: %w", timeErr)
			}
			if !sealed.LateUntil.Valid || !databaseNow.Before(sealed.LateUntil.Time) || from.After(sealed.SubmittedAt) {
				return false, store.NewErrConflict("preview_usage", "submission_sealed", nil)
			}
			submissionID = sql.NullString{String: sealed.ID, Valid: true}
		case !errors.Is(err, sql.ErrNoRows):
			return false, fmt.Errorf("check preview usage seal: %w", err)
		}
		result, err := tx.Exec(ctx, `INSERT INTO exam_attempt_preview_usage
			(exam_attempt_id, port, connections, bytes_in, bytes_out, first_used_at, last_used_at, submission_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (exam_attempt_id, port) DO UPDATE SET
				connections = exam_attempt_preview_usage.connections + EXCLUDED.connections,
				bytes_in = exam_attempt_preview_usage.bytes_in + EXCLUDED.bytes_in,
				bytes_out = exam_attempt_preview_usage.bytes_out + EXCLUDED.bytes_out,
				first_used_at = LEAST(exam_attempt_preview_usage.first_used_at, EXCLUDED.first_used_at),
				last_used_at = GREATEST(exam_attempt_preview_usage.last_used_at, EXCLUDED.last_used_at)
			WHERE exam_attempt_preview_usage.submission_id IS NOT DISTINCT FROM EXCLUDED.submission_id`,
			id, usage.Port, connections, usage.BytesIn, usage.BytesOut, from, to, submissionID)
		if err != nil {
			return false, translateError("preview_usage", id, err)
		}
		if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
			return false, store.NewErrConflict("preview_usage", "submission_sealed", rowsErr)
		}
		return true, nil
	})
	return err
}

type previewUsageRow struct {
	Port        int       `db:"port"`
	Connections int64     `db:"connections"`
	BytesIn     int64     `db:"bytes_in"`
	BytesOut    int64     `db:"bytes_out"`
	FirstUsedAt time.Time `db:"first_used_at"`
	LastUsedAt  time.Time `db:"last_used_at"`
}

// ListPreviewUsage returns the sealed counts in port order.
func (s SQLAttemptEnvironmentStore) ListPreviewUsage(ctx context.Context, submissionID model.SubmissionID) ([]model.PreviewUsage, error) {
	if !submissionID.IsValid() {
		return nil, store.NewErrInvalidInput("preview_usage", "submission_id", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "read preview usage", func(ctx context.Context, tx *sqlxTxWrapper) ([]model.PreviewUsage, error) {
		// Retirement locks the Submission before deleting its usage rows.
		id, err := getOne[string](ctx, tx, "submission", submissionID.String(), `SELECT id FROM exam_submissions
			WHERE id = ? AND sealed AND work_retired_at IS NULL AND integrity_retired_at IS NULL
			FOR SHARE`, submissionID.String())
		if err != nil {
			return nil, err
		}
		rows, err := list[previewUsageRow](
			ctx, tx, "preview_usage", submissionID.String(),
			`SELECT port, connections, bytes_in, bytes_out, first_used_at, last_used_at
			FROM exam_attempt_preview_usage WHERE submission_id = ? ORDER BY port`, id)
		if err != nil {
			return nil, fmt.Errorf("list preview usage: %w", err)
		}
		result := make([]model.PreviewUsage, len(rows))
		for i, row := range rows {
			result[i] = model.PreviewUsage{Port: row.Port, Connections: row.Connections, BytesIn: row.BytesIn, BytesOut: row.BytesOut,
				FirstUsedAt: model.TimeUTC(row.FirstUsedAt), LastUsedAt: model.TimeUTC(row.LastUsedAt)}
		}
		return result, nil
	})
}
