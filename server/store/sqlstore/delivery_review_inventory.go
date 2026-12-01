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

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// requireSettledReviewDelivery checks the durable window state. Passing the
// upload deadline alone leaves expiry and browser settlement work pending.
// Late terminal input and preview usage may arrive until the evidence
// inventory's late_until. Terminal review mutations hold the same Sitting and
// Attempt locks as delivery and the late writes, and read the time after them.
func requireSettledReviewDelivery(ctx context.Context, tx *sqlxTxWrapper, submissionID model.SubmissionID) error {
	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return fmt.Errorf("read review delivery time: %w", err)
	}
	var unsettled bool
	err = tx.Get(ctx, &unsettled, `SELECT EXISTS (
		SELECT 1 FROM exam_submissions sub
		WHERE sub.id = ? AND (
			EXISTS (SELECT 1 FROM exam_attempt_security_owners n
				WHERE n.exam_attempt_id = sub.exam_attempt_id AND NOT n.upload_expired)
			OR EXISTS (SELECT 1 FROM browser_activity_sources b
				WHERE b.exam_attempt_id = sub.exam_attempt_id AND (NOT b.upload_expired OR b.settlement_pending))
			OR EXISTS (SELECT 1 FROM exam_attempt_evidence_inventories i
				WHERE i.submission_id = sub.id AND i.late_until > ?)
		)
	)`, submissionID.String(), model.TimeUTC(databaseNow))
	if err != nil {
		return err
	}
	if unsettled {
		return store.NewErrConflict("submission_review", "integrity_review_uploads_open", nil)
	}
	return nil
}

// Accepted delivery mutations hold sitting then attempt. A change reopens a
// withheld review while preserving the historical finalization. A released
// review is immutable; its appearance here is a failed invariant.
func invalidateDeliveryReviewInventory(ctx context.Context, tx *sqlxTxWrapper, attempt model.ExamAttemptID) error {
	var sub struct {
		ID      string `db:"id"`
		Sitting string `db:"exam_sitting_id"`
	}
	err := tx.Get(ctx, &sub, `SELECT sub.id, a.exam_sitting_id
		FROM exam_submissions sub
		JOIN exam_attempts a ON a.id = sub.exam_attempt_id
		WHERE a.id = ?
			AND sub.sealed = true
			AND sub.integrity_retired_at IS NULL`, attempt.String())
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

	var review struct {
		ID           string                             `db:"id"`
		ReleaseState model.SubmissionReviewReleaseState `db:"release_state"`
	}
	err = tx.Get(ctx, &review, `SELECT id, release_state FROM submission_reviews
		WHERE submission_id = ? FOR UPDATE`, sub.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if review.ReleaseState == model.SubmissionReviewReleased {
		return invalidPersistedState("submission_review", "delivery_inventory",
			errors.New("delivery changed after the review was released"))
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	if review.ID != "" {
		result, err := tx.Exec(ctx, `UPDATE submission_reviews r
			SET state = 'draft', release_state = 'withheld', revision = revision+1,
				delivery_inventory_revision = ?,
				updated_at = GREATEST(updated_at, ?), flag_count = 0, evidence_count = 0,
				discrepancy_count = 0, evidence_inventory_digest = NULL, finalized_at = NULL,
				finalized_by_user_id = NULL, released_at = NULL, released_by_user_id = NULL
			WHERE r.id = ? AND r.release_state = 'withheld' AND r.delivery_inventory_revision < ?
				AND (r.state = 'draft' OR EXISTS (
					SELECT 1 FROM submission_review_finalizations f
					WHERE f.submission_review_id = r.id AND f.finalization_revision <= r.revision
				))`, inventoryRevision, now, review.ID, inventoryRevision)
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

	return invalidateSittingRecordsForIntegrity(ctx, tx, model.ExamSittingID(sub.Sitting), now)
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
