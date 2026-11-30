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

// Accepted delivery mutations hold sitting then attempt. A late inventory
// change never edits a historical finalization or inherits its release. The
// current aggregate becomes a new draft revision; exact retries do not enter.
func invalidateDeliveryReviewInventory(ctx context.Context, tx *sqlxTxWrapper, attempt model.ExamAttemptID) error {
	var sub struct {
		ID      string    `db:"id"`
		Sitting string    `db:"exam_sitting_id"`
		Now     time.Time `db:"now"`
	}
	err := tx.Get(ctx, &sub, `SELECT sub.id, a.exam_sitting_id, `+sqlClockNow+` AS now
		FROM exam_submissions sub
		JOIN exam_attempts a ON a.id = sub.exam_attempt_id
		WHERE a.id = ?
			AND sub.sealed = true
			AND sub.integrity_retired_at IS NULL`, tx.clock().offsetMicroseconds(), attempt.String())
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	var inventoryRevision int64
	if err := tx.Get(ctx, &inventoryRevision, `UPDATE exam_attempt_delivery_budgets
		SET review_inventory_revision = review_inventory_revision+1
		WHERE exam_attempt_id = ?
		RETURNING review_inventory_revision`, attempt.String()); err != nil {
		return err
	}

	var reviewID string
	if err := tx.Get(ctx, &reviewID, `SELECT id FROM submission_reviews
		WHERE submission_id = ? FOR UPDATE`, sub.ID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if reviewID != "" {
		result, err := tx.Exec(ctx, `UPDATE submission_reviews r
			SET state = 'draft', release_state = 'withheld', revision = revision+1,
				delivery_inventory_revision = ?,
				updated_at = GREATEST(updated_at, ?), flag_count = 0, evidence_count = 0,
				discrepancy_count = 0, evidence_inventory_digest = NULL, finalized_at = NULL,
				finalized_by_user_id = NULL, released_at = NULL, released_by_user_id = NULL
			WHERE r.id = ? AND r.delivery_inventory_revision < ?
				AND (r.state = 'draft' OR EXISTS (
					SELECT 1 FROM submission_review_finalizations f
					WHERE f.submission_review_id = r.id AND f.finalization_revision <= r.revision
				))`, inventoryRevision, sub.Now, reviewID, inventoryRevision)
		if err != nil {
			return err
		}
		if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
			return store.NewErrConflict("submission_review", "integrity_review_revision", rowsErr)
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM submission_review_release_preparations
		WHERE submission_id = ?`, sub.ID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `UPDATE submission_review_waivers
		SET inventory_invalidated = true
		WHERE submission_id = ?`, sub.ID); err != nil {
		return err
	}

	return invalidateSittingRecordsForIntegrity(ctx, tx, model.ExamSittingID(sub.Sitting), sub.Now)
}

func staleBrowserGroupDecision(ctx context.Context, tx *sqlxTxWrapper, attempt model.ExamAttemptID, flag string) error {
	// A source can be interpreted by a gap declaration or expiry as well as
	// append. Invalidate before marking a previously finalized decision stale.
	if err := invalidateDeliveryReviewInventory(ctx, tx, attempt); err != nil {
		return err
	}

	_, err := tx.Exec(ctx, `UPDATE integrity_review_decisions d
		SET inventory_stale = true
		WHERE integrity_flag_id = ?
			AND NOT inventory_stale
			AND EXISTS (
				SELECT 1 FROM submission_reviews r WHERE r.id = d.submission_review_id AND r.state = 'draft'
			)`, flag)
	return err
}
