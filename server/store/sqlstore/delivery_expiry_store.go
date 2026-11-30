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
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ListExpiredDeliveries returns up to limit (1..200) native and browser
// activity delivery sources whose upload deadline has passed by the database
// clock and that are not yet marked expired, oldest deadline first.
func (s *SQLDeliveryBudgetStore) ListExpiredDeliveries(ctx context.Context, limit int) ([]store.DeliveryExpiryDue, error) {
	if limit < 1 || limit > 200 {
		return nil, store.NewErrInvalidInput("delivery_expiry", "limit", nil)
	}

	type expiryRow struct {
		Family  string `db:"family"`
		Source  string `db:"source"`
		Attempt string `db:"attempt"`
		Part    string `db:"part"`
		Sitting string `db:"sitting"`
		Class   string `db:"class"`
	}
	clockOffset := s.GetMaster().clock().offsetMicroseconds()
	rows, err := list[expiryRow](
		ctx,
		s.GetMaster(), "delivery_expiry", "",
		`SELECT d.family, d.source, d.attempt, d.part, a.exam_sitting_id AS sitting,
			sit.class_id AS class
		FROM (
			(
				SELECT 'native' AS family, delivery_stream_id AS source, exam_attempt_id AS attempt,
					participation_id AS part, upload_expires_at
				FROM exam_attempt_security_owners
				WHERE upload_expires_at <= `+sqlClockNow+`
					AND NOT upload_expired
				ORDER BY upload_expires_at, delivery_stream_id
				LIMIT ?
			) UNION ALL (
				SELECT 'browser' AS family, id::text AS source, exam_attempt_id AS attempt,
					participation_id AS part, upload_expires_at
				FROM browser_activity_sources
				WHERE upload_expires_at <= `+sqlClockNow+`
					AND NOT upload_expired
				ORDER BY upload_expires_at, id
				LIMIT ?
			)
		) d
		JOIN exam_attempts a ON a.id = d.attempt
		JOIN exam_sittings sit ON sit.id = a.exam_sitting_id
		ORDER BY d.upload_expires_at, d.family, d.source
		LIMIT ?`,
		clockOffset, limit,
		clockOffset, limit,
		limit,
	)
	if err != nil {
		return nil, err
	}

	result := make([]store.DeliveryExpiryDue, 0, len(rows))
	for _, r := range rows {
		v := store.DeliveryExpiryDue{
			Family:          r.Family,
			SourceID:        r.Source,
			AttemptID:       model.ExamAttemptID(r.Attempt),
			ParticipationID: model.AttemptParticipationID(r.Part),
			SittingID:       model.ExamSittingID(r.Sitting),
			ClassID:         model.ClassID(r.Class),
		}
		if !v.Valid() {
			return nil, invalidPersistedState("delivery_expiry", "due", model.ErrDeliveryInvalid)
		}

		result = append(result, v)
	}

	return result, nil
}

// ExpireDelivery marks the due delivery source expired using the database clock
// and completes its audit event. It reports whether this call changed the
// source.
func (s *SQLDeliveryBudgetStore) ExpireDelivery(ctx context.Context, input *store.DeliveryExpiry) (bool, error) {
	if input == nil || !input.Due.Valid() || !input.AuditEventID.IsValid() || input.AuditAt.IsZero() {
		return false, store.NewErrInvalidInput("delivery_expiry", "input", nil)
	}

	d := input.Due
	return runSQLTransaction(ctx, s.GetMaster().Begin, "expire closed delivery", func(ctx context.Context, tx *sqlxTxWrapper) (bool, error) {
		var id string
		if err := tx.Get(
			ctx,
			&id,
			`SELECT s.id
			FROM exam_sittings s
			JOIN exam_attempts a ON a.exam_sitting_id = s.id
			WHERE s.id = ?
				AND s.class_id = ?
				AND a.id = ?
			FOR UPDATE OF s`,
			d.SittingID.String(),
			d.ClassID.String(),
			d.AttemptID.String(),
		); err != nil {
			return false, err
		}

		if err := tx.Get(ctx, &id, `SELECT id
			FROM exam_attempts
			WHERE id = ?
			FOR UPDATE`, d.AttemptID.String()); err != nil {
			return false, err
		}

		now, err := databaseWallTime(ctx, tx)
		if err != nil {
			return false, err
		}

		now = now.UTC().Truncate(time.Millisecond)
		changed, err := expireDeliveryOwner(ctx, tx, d, now)
		if err != nil {
			return false, err
		}

		data, err := model.EncodeAuditData(map[string]any{
			"family":          d.Family,
			"source_id":       d.SourceID,
			"exam_attempt_id": d.AttemptID.String(),
			"expired":         changed,
		})
		if err != nil {
			return false, err
		}
		if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", data, input.AuditAt); err != nil {
			return false, err
		}

		return changed, nil
	})
}

// The caller holds sitting then attempt and owns an audit in this transaction.
func expireDeliveryOwner(ctx context.Context, tx *sqlxTxWrapper, d store.DeliveryExpiryDue, now time.Time) (bool, error) {
	var row struct {
		Raw       []byte       `db:"closure_canonical"`
		Allocated int64        `db:"allocated_through_sequence"`
		Expired   bool         `db:"upload_expired"`
		Expires   sql.NullTime `db:"upload_expires_at"`
	}
	query := `SELECT closure_canonical, allocated_through_sequence, upload_expired,
			upload_expires_at
		FROM exam_attempt_security_owners
		WHERE delivery_stream_id = ?
			AND exam_attempt_id = ?
			AND participation_id = ?
		FOR UPDATE`
	if d.Family == "browser" {
		query = `SELECT closure_canonical, allocated_through_sequence, upload_expired,
				upload_expires_at
			FROM browser_activity_sources
			WHERE id = ?::uuid
				AND exam_attempt_id = ?
				AND participation_id = ?
			FOR UPDATE`
	}

	err := tx.Get(ctx, &row, query, d.SourceID, d.AttemptID.String(), d.ParticipationID.String())
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	changed := err == nil && !row.Expired && row.Expires.Valid && !now.Before(row.Expires.Time)
	if changed {
		if d.Family == "browser" {
			var before, after int64
			if getErr := tx.Get(
				ctx,
				&before,
				`SELECT browser_inventory_revision
				FROM exam_attempt_delivery_budgets
				WHERE exam_attempt_id = ?`,
				d.AttemptID.String(),
			); getErr != nil {
				return false, getErr
			}

			if _, settleErr := settleBrowserSource(ctx, tx, model.BrowserSourceSessionID(d.SourceID)); settleErr != nil {
				return false, settleErr
			}
			if _, execErr := tx.Exec(ctx, `UPDATE browser_activity_sources
				SET upload_expired = true
				WHERE id = ?::uuid`, d.SourceID); execErr != nil {
				return false, execErr
			}

			if getErr := tx.Get(
				ctx,
				&after,
				`SELECT browser_inventory_revision
				FROM exam_attempt_delivery_budgets
				WHERE exam_attempt_id = ?`,
				d.AttemptID.String(),
			); getErr != nil {
				return false, getErr
			}

			if after != before {
				if invalidateErr := invalidateDeliveryReviewInventory(ctx, tx, d.AttemptID); invalidateErr != nil {
					return false, invalidateErr
				}
			}
		} else {
			var closure model.DeliveryClosure
			if unmarshalErr := json.Unmarshal(row.Raw, &closure); unmarshalErr != nil {
				return false, invalidPersistedState("delivery_expiry", "closure", unmarshalErr)
			}

			if closure.Validate(true) != nil ||
				closure.ClosedAt == nil ||
				closure.UploadExpiresAt == nil ||
				!closure.UploadExpiresAt.Equal(row.Expires.Time) {
				return false, invalidPersistedState("delivery_expiry", "closure", model.ErrDeliveryInvalid)
			}

			closure, err = closure.Expire(true, now)
			if err != nil {
				return false, invalidPersistedState("delivery_expiry", "closure", err)
			}

			raw, err := canonicalPreflightValue(closure)
			if err != nil {
				return false, err
			}

			if _, err := tx.Exec(
				ctx,
				`UPDATE exam_attempt_security_owners
				SET closure_canonical = ?,
					terminal_missing_through_sequence = allocated_through_sequence,
					upload_expired = true
				WHERE participation_id = ?`,
				raw,
				d.ParticipationID.String(),
			); err != nil {
				return false, err
			}

			var binding []byte
			if err := tx.Get(
				ctx,
				&binding,
				`SELECT binding_canonical FROM exam_attempt_security_owners WHERE participation_id = ?`,
				d.ParticipationID.String(),
			); err != nil {
				return false, err
			}

			if err := failExpiredScreenClipUploads(ctx, tx, d.ParticipationID, now); err != nil {
				return false, err
			}

			if _, err := advanceNativeInterpretation(ctx, tx, nativeDeliveryOwner{
				Binding:         binding,
				ParticipationID: d.ParticipationID.String(),
				Allocated:       row.Allocated,
				TerminalThrough: row.Allocated,
				Closure:         closure,
				Now:             now,
			}); err != nil {
				return false, err
			}
		}
	}

	return changed, nil
}

// Reconciliation cannot retire content based on a completion that an overdue
// source would invalidate. Its own audit covers this finite expiry pass.
func settleRetiringDeliveries(ctx context.Context, tx *sqlxTxWrapper, submission model.SubmissionID, now time.Time) (int, error) {
	attempt, err := lockRetiringDeliveryAttempt(ctx, tx, submission)
	if err != nil {
		return 0, err
	}

	var rows []struct {
		Family string `db:"family"`
		Source string `db:"source"`
		Part   string `db:"part"`
	}
	if err := tx.Select(
		ctx,
		&rows,
		`SELECT 'browser' AS family, id::text AS source, participation_id AS part
		FROM browser_activity_sources
		WHERE exam_attempt_id = ?
			AND upload_expires_at <= ?
			AND NOT upload_expired
		UNION ALL
		SELECT 'native' AS family, delivery_stream_id AS source, participation_id AS part
		FROM exam_attempt_security_owners
		WHERE exam_attempt_id = ?
			AND upload_expires_at <= ?
			AND NOT upload_expired
		LIMIT 201`,
		attempt.String(),
		now,
		attempt.String(),
		now,
	); err != nil {
		return 0, err
	}

	if len(rows) > 200 {
		return 0, model.ErrDeliveryInvalid
	}

	var before, after int
	if err := tx.Get(
		ctx,
		&before,
		`SELECT count(*) FROM retention_retirements WHERE submission_id = ? AND state = 'grace'`,
		submission.String(),
	); err != nil {
		return 0, err
	}

	for _, row := range rows {
		if _, err := expireDeliveryOwner(
			ctx,
			tx,
			store.DeliveryExpiryDue{
				Family:          row.Family,
				SourceID:        row.Source,
				AttemptID:       attempt,
				ParticipationID: model.AttemptParticipationID(row.Part),
			},
			now.UTC().Truncate(time.Millisecond),
		); err != nil {
			return 0, err
		}
	}

	if err := tx.Get(
		ctx,
		&after,
		`SELECT count(*) FROM retention_retirements WHERE submission_id = ? AND state = 'grace'`,
		submission.String(),
	); err != nil {
		return 0, err
	}

	return before - after, nil
}
