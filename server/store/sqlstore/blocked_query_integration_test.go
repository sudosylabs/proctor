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
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func waitForBlockedQuery(t *testing.T, ctx context.Context, persistence *SQLStore, blockerPID int, queryFragment string) int {
	t.Helper()
	// The fragment names a statement, not its layout, so the statement's
	// line breaks and indentation are read as single spaces.
	query := `SELECT pid FROM pg_stat_activity
		WHERE pid <> pg_backend_pid() AND $1 = ANY(pg_blocking_pids(pid))
			AND regexp_replace(query, '\s+', ' ', 'g') LIKE '%' || $2 || '%'
		ORDER BY pid LIMIT 1`
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pid int
		err := persistence.GetMaster().DB().QueryRowContext(ctx, query, blockerPID, queryFragment).Scan(&pid)
		if err == nil {
			return pid
		}
		require.ErrorIs(t, err, sql.ErrNoRows)
		select {
		case <-ctx.Done():
			require.FailNow(t, "wait for a blocked query", "%q blocked by pid %d: %v", queryFragment, blockerPID, ctx.Err())
		case <-ticker.C:
		}
	}
}
