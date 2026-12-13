// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"

	"github.com/sudosylabs/proctor/server/store"
)

// ReconcileFailedOnboardingImports handles exhausted retries and expired final
// leases, neither of which can rely on another invocation of the import worker.
// The linked job and import are locked together. The terminal state and its
// owner notification commit together and leave all applied rows intact.
func (s SQLInvitationStore) ReconcileFailedOnboardingImports(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 500 {
		return 0, store.NewErrInvalidInput("onboarding_import", "maintenance_limit", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "reconcile failed onboarding jobs", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (int, error) {
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return 0, err
		}
		var failed []onboardingImportRow
		if err = tx.Select(ctx, &failed, `WITH terminal AS (
				SELECT i.id, GREATEST(i.updated_at, j.updated_at, ?) AS at
				FROM onboarding_imports i JOIN jobs j
					ON j.id = CASE WHEN i.state='executing' THEN i.execution_job_id ELSE i.parse_job_id END
				WHERE i.state IN ('uploading','parsing','executing') AND j.status IN ('failed','canceled')
				ORDER BY i.updated_at, i.id LIMIT ? FOR UPDATE OF i, j SKIP LOCKED
			)
			UPDATE onboarding_imports SET state='failed', failure_code='onboarding_import.unavailable',
				finished_at=terminal.at, updated_at=terminal.at, revision=revision+1
			FROM (SELECT id AS import_id, at FROM terminal) terminal
			WHERE id=terminal.import_id RETURNING `+onboardingImportColumns, at, limit); err != nil {
			return 0, fmt.Errorf("fail unfinished onboarding imports: %w", err)
		}
		for _, row := range failed {
			value, err := row.value()
			if err != nil {
				return 0, err
			}
			if err = insertOnboardingImportFinishedEvent(ctx, tx, value, value.UpdatedAt); err != nil {
				return 0, err
			}
		}
		return len(failed), nil
	})
}
