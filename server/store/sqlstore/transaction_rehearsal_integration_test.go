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

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countAttempts runs one transaction on the Store whose body fails with
// failure (or succeeds when it is nil) and reports how often the body ran.
func countAttempts(t *testing.T, ss *SQLStore, failure error) int {
	t.Helper()
	attempts := 0
	_, err := runSQLTransaction(context.Background(), ss.GetMaster().Begin, "attempt count",
		func(context.Context, *sqlxTxWrapper) (struct{}, error) {
			attempts++
			return struct{}{}, failure
		})
	if failure == nil {
		require.NoError(t, err)
	} else {
		require.ErrorIs(t, err, failure)
	}
	return attempts
}

// The Stores here are built as the suite builds them, so the checks cover
// how openStore and runOnce configure a Store, not just the retrier. The body
// reports a deadlock as PostgreSQL does, which is all the retry decision sees.
// TestTransactionRetryRunsADeadlockVictimAgain covers the production policy
// with a deadlock PostgreSQL really detects.
func TestRetryRehearsalAndItsOptOut(t *testing.T) {
	deadlock := &pq.Error{Code: postgresDeadlockDetected, Message: "deadlock detected"}

	t.Run("without rehearsal a test Store runs every transaction once", func(t *testing.T) {
		t.Setenv(rehearseRetriesVariable, "")
		ss := openTestStore(t)
		assert.Equal(t, 1, countAttempts(t, ss, nil))
		assert.Equal(t, 1, countAttempts(t, ss, deadlock))
	})

	t.Run("a rehearsing Store runs a body twice but a real deadlock once", func(t *testing.T) {
		t.Setenv(rehearseRetriesVariable, "1")
		ss := openTestStore(t)
		assert.Equal(t, 2, countAttempts(t, ss, nil), "the rehearsal runs the body again")
		assert.Equal(t, 1, countAttempts(t, ss, deadlock), "rehearsal hid a real deadlock")
	})

	t.Run("a rehearsing Store opted out with runOnce runs every transaction once", func(t *testing.T) {
		t.Setenv(rehearseRetriesVariable, "1")
		ss := openTestStore(t).runOnce()
		assert.Equal(t, 1, countAttempts(t, ss, nil))
		assert.Equal(t, 1, countAttempts(t, ss, deadlock), "the opted-out Store retried a real deadlock")
	})
}
