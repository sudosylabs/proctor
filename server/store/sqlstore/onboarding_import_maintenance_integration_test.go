//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestImportJobRecovery(t *testing.T) {
	t.Parallel()
	// Subtests share the parent database name. Reset and release it between cases.
	for name, execution := range map[string]bool{"parse retries": false, "expired execution lease": true} {
		t.Run(name, func(t *testing.T) {
			db := openTestStore(t)
			resetTestStore(t, db)
			id := storetest.TestImportJobRecovery(t, db, execution)
			var events int
			require.NoError(t, db.GetMaster().Get(t.Context(), &events,
				`SELECT count(*) FROM domain_events WHERE topic=? AND data->>'import_id'=?`, model.DomainEventTopicOnboardingImportFinished, id.String()))
			require.Equal(t, 1, events)
		})
	}
}

// TestImportProgressReads measures work in the transaction itself. The
// penultimate update touches no outcome rows. Only the terminal update
// examines the upload, once, and repairs any drift before publishing.
func TestImportProgressReads(t *testing.T) {
	for _, size := range []int{1000, 10000, 50000} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			ctx := t.Context()
			db := openTestStore(t)
			resetTestStore(t, db)
			id, at := storetest.PrepareImportCounterFixture(t, db)
			tx, err := db.GetMaster().Begin(ctx)
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback()) }()

			// A batch of valid no-op outcomes with one stale failure counter.
			_, err = tx.Exec(ctx, `INSERT INTO onboarding_import_rows (
					import_id, row_number, reference, operation, scope_type, scope_id,
					target_revision, target_email, preview_status, status, updated_at
				)
				SELECT import_id, n, 'row-'||n, operation, scope_type, scope_id,
					target_revision, 'candidate-'||n||'@example.edu', preview_status, 'no_op', updated_at
				FROM onboarding_import_rows CROSS JOIN generate_series(4, ?::int) n
				WHERE import_id=? AND row_number=1`, size, id.String())
			require.NoError(t, err)
			_, err = tx.Exec(ctx, `UPDATE onboarding_import_rows SET status='no_op' WHERE import_id=? AND row_number<=2`, id.String())
			require.NoError(t, err)
			_, err = tx.Exec(ctx, `UPDATE onboarding_imports
				SET total_rows=?, valid_rows=?, to_process_rows=?, processed_rows=?, no_op_rows=?, failed_rows=1
				WHERE id=?`, size, size, size, size-2, size-3, id.String())
			require.NoError(t, err)
			reads := func() int {
				t.Helper()
				var total int
				require.NoError(t, tx.Get(ctx, &total, `SELECT seq_tup_read+idx_tup_fetch
					FROM pg_stat_xact_user_tables WHERE relid='onboarding_import_rows'::regclass`))
				return total
			}
			before := reads()
			progress, err := recordOnboardingImportProgress(ctx, tx, id, model.OnboardingImportRowNoOp, at)
			require.NoError(t, err)
			require.Equal(t, size-1, progress.ProcessedRows)
			require.Equal(t, before, reads(), "no upload recount per row")

			_, err = tx.Exec(ctx, `UPDATE onboarding_import_rows SET status='no_op' WHERE import_id=? AND row_number=3`, id.String())
			require.NoError(t, err)
			before = reads()
			completed, err := recordOnboardingImportProgress(ctx, tx, id, model.OnboardingImportRowNoOp, at)
			require.NoError(t, err)
			require.Equal(t, size, reads()-before, "one scan at completion")
			require.Equal(t, model.OnboardingImportCompleted, completed.State)
			require.Equal(t, size, completed.NoOpRows)
			require.Equal(t, size, completed.ProcessedRows)
			require.Zero(t, completed.FailedRows)
		})
	}
}
