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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestRetentionStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestRetentionStore(t, persistence, retentionSQLProbe(persistence))
	t.Run("TerminalMailLeavesNotice", func(t *testing.T) {
		ctx := t.Context()
		var notice struct {
			RetirementID string               `db:"retirement_id"`
			UserID       model.UserID         `db:"recipient_user_id"`
			DeliveryID   model.MailDeliveryID `db:"mail_delivery_id"`
			ErrorCode    string               `db:"delivery_error_code"`
		}
		require.NoError(t, persistence.GetMaster().Get(ctx, &notice, `SELECT retirement_id, recipient_user_id,
			mail_delivery_id, delivery_error_code FROM retention_notices
			WHERE mail_delivery_id IS NOT NULL AND delivery_state = ?
			ORDER BY retirement_id, recipient_user_id LIMIT 1`, model.RetentionNoticeDeliverySuppressed))
		terminalAt := storetest.DatabaseNow(t, persistence).Add(-100 * 24 * time.Hour)
		createdAt := terminalAt.Add(-24 * time.Hour)
		_, err := persistence.GetMaster().Exec(ctx, `UPDATE mail_deliveries
			SET created_at = ?, message_date = ?, deadline = ?, updated_at = ?
			WHERE id = ?`, createdAt, createdAt, terminalAt, terminalAt, notice.DeliveryID.String())
		require.NoError(t, err)
		cleaned, err := persistence.Mail().CleanupTerminal(ctx, 1)
		require.NoError(t, err)
		require.Equal(t, 1, cleaned.Affected)
		_, err = persistence.Mail().GetDelivery(ctx, notice.DeliveryID)
		require.True(t, store.IsNotFound(err), "terminal mail is still present")
		var detached bool
		require.NoError(t, persistence.GetMaster().Get(ctx, &detached, `SELECT mail_delivery_id IS NULL
			AND delivery_state = ? AND delivery_error_code = ? FROM retention_notices
			WHERE retirement_id = ? AND recipient_user_id = ?`,
			model.RetentionNoticeDeliverySuppressed, notice.ErrorCode, notice.RetirementID, notice.UserID.String()))
		require.True(t, detached, "notice lost terminal delivery state or retained the deleted delivery")
	})
}

func retentionSQLProbe(s *SQLStore) storetest.RetentionSQLProbe {
	return storetest.RetentionSQLProbe{
		ConcurrentPeer: newSQLRetentionStore(s),
		AgeCompletion: func(t *testing.T, ctx context.Context, id model.ExamSittingID) {
			t.Helper()
			_, err := s.GetMaster().Exec(ctx, `UPDATE exam_sitting_records_completions SET completed_at=? WHERE exam_sitting_id=? AND stale_at IS NULL`, storetest.DatabaseNow(t, s).Add(-100*24*time.Hour), id.String())
			require.NoError(t, err)
		},
		ExpireGrace: func(t *testing.T, ctx context.Context, id model.SubmissionID) {
			t.Helper()
			now := storetest.DatabaseNow(t, s)
			_, err := s.GetMaster().Exec(ctx, `UPDATE retention_retirements SET scheduled_at=?,retire_after=? WHERE submission_id=? AND state='grace'`, now.Add(-48*time.Hour), now.Add(-24*time.Hour), id.String())
			require.NoError(t, err)
		},
		AssertStaleReceiptConflict: func(t *testing.T, ctx context.Context, id model.SubmissionID) {
			t.Helper()
			var count int
			const countManifest = `SELECT count(*) FROM exam_submission_manifest_entries WHERE submission_id = ?`
			require.NoError(t, s.GetMaster().Get(ctx, &count, countManifest, id.String()))
			require.Positive(t, count)
			for _, change := range []string{
				`state = 'canceled', canceled_at = retire_after, cancellation_reason = 'test_canceled'`,
				`state = 'retired', retired_at = retire_after`,
			} {
				_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "stale retirement test", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
					var receipt struct {
						ID          string    `db:"id"`
						RetireAfter time.Time `db:"retire_after"`
					}
					require.NoError(t, tx.Get(ctx, &receipt, `UPDATE retention_retirements SET `+change+
						` WHERE submission_id = ? AND category = 'work' AND state = 'grace' RETURNING id, retire_after`, id.String()))
					stale := &model.RetentionRetirement{
						ID: model.RetentionRetirementID(receipt.ID), Category: model.RetentionCategoryWork,
						Scope: model.RetentionHoldScope{SubmissionID: id},
					}
					err := commitRetention(ctx, tx, stale, receipt.RetireAfter)
					require.True(t, store.IsConflict(err), "%v", err)
					var remaining int
					require.NoError(t, tx.Get(ctx, &remaining, countManifest, id.String()))
					require.Equal(t, count, remaining)
					var untouched bool
					require.NoError(t, tx.Get(ctx, &untouched, `SELECT work_retired_at IS NULL FROM exam_submissions WHERE id = ?`, id.String()))
					require.True(t, untouched)
					return struct{}{}, err
				})
				require.True(t, store.IsConflict(err), "%v", err)
			}
		},
		AssertPrivateContentRemoved: func(t *testing.T, ctx context.Context, id model.SubmissionID) {
			t.Helper()
			var count int
			for _, query := range []string{
				`SELECT count(*) FROM exam_submission_manifest_entries WHERE submission_id=?`,
				`SELECT count(*) FROM exam_attempt_workspace_entries WHERE workspace_id=(SELECT workspace_id FROM exam_submissions WHERE id=?)`,
				`SELECT count(*) FROM exam_attempt_workspace_journal WHERE workspace_id=(SELECT workspace_id FROM exam_submissions WHERE id=?)`,
				`SELECT count(*) FROM submission_review_waivers WHERE submission_id=?`,
				`SELECT count(*) FROM command_outcomes WHERE outcome::text LIKE '%private-answer.txt%' AND user_id=(SELECT a.candidate_user_id FROM exam_submissions sub JOIN exam_attempts a ON a.id=sub.exam_attempt_id WHERE sub.id=?)`,
			} {
				require.NoError(t, s.GetMaster().Get(ctx, &count, query, id.String()))
				require.Equal(t, 0, count, "retired private copy retained: %s (%d)", query, count)
			}
			require.NoError(t, s.GetMaster().Get(ctx, &count, `SELECT count(*) FROM exam_revision_starter_workspace_entries WHERE exam_revision_id=(SELECT exam_revision_id FROM exam_submissions WHERE id=?)`, id.String()))
			require.Equal(t, 2, count, "shared published starter changed")
		},
	}
}
