// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

//go:build integration

package sqlstore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestAdditionsSeeTheirScopeArchivedWhileTheyWaited(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	database := persistence.GetMaster().DB()
	storetest.TestAdditionsSeeTheirScopeArchivedWhileTheyWaited(t, persistence,
		func(t *testing.T, table, id string, change func() error) error {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			archive, err := database.BeginTxx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = archive.Rollback() }()
			var pid int
			require.NoError(t, archive.GetContext(ctx, &pid, `SELECT pg_backend_pid()`))
			archive.MustExecContext(ctx, `SELECT id FROM `+table+` WHERE id = $1 FOR UPDATE`, id)
			archive.MustExecContext(ctx, `UPDATE `+table+` SET archived_at = updated_at WHERE id = $1`, id)

			changed := make(chan error, 1)
			go func() { changed <- change() }()
			waitForBlockedQuery(t, ctx, persistence, pid, "FROM "+table)
			require.NoError(t, archive.Commit())
			return <-changed
		})
}
