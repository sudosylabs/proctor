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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Two transactions take the same two locks in opposite order. PostgreSQL
// rolls one back as a deadlock; with retries the victim runs again and both
// commit, and without them the deadlock reaches the caller.
func TestTransactionRetryRunsADeadlockVictimAgain(t *testing.T) {
	t.Parallel()

	database := testDatabaseFor(t)
	for _, test := range []struct {
		name  string
		retry TransactionRetry
	}{
		{name: "retried", retry: TransactionRetry{Attempts: 3, InitialBackoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond}},
		{name: "once"},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings := databaseSettings(database.dataSource)
			settings.TransactionRetry = test.retry
			sqlStore, err := New(context.Background(), settings)
			require.NoError(t, err)
			t.Cleanup(func() { _ = sqlStore.Close() })

			// Advisory locks span the database, so each run takes its own.
			first := time.Now().UnixNano()
			second := first + 1
			var holding sync.WaitGroup
			holding.Add(2)
			var runs atomic.Int64
			lockBoth := func(a, b int64) error {
				attempt := 0
				_, err := runSQLTransaction(t.Context(), sqlStore.GetMaster().Begin, "deadlock", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
					attempt++
					runs.Add(1)
					if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(?)`, a); err != nil {
						return struct{}{}, err
					}
					if attempt == 1 {
						// Both hold their first lock before either asks for its
						// second, so the first attempts must deadlock.
						holding.Done()
						holding.Wait()
					}
					_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(?)`, b)
					return struct{}{}, err
				})
				return err
			}
			errs := make(chan error, 2)
			go func() { errs <- lockBoth(first, second) }()
			go func() { errs <- lockBoth(second, first) }()
			results := []error{<-errs, <-errs}

			counts := sqlStore.TransactionRetries()
			if test.retry.Attempts == 0 {
				failed := 0
				for _, err := range results {
					if err != nil {
						require.True(t, IsTransientError(err), "the victim's error: %v", err)
						failed++
					}
				}
				require.Equal(t, 1, failed, "one transaction is the deadlock victim")
				require.Equal(t, int64(2), runs.Load())
				require.Zero(t, counts.Retried)
				return
			}
			require.NoError(t, results[0])
			require.NoError(t, results[1])
			require.Equal(t, int64(3), runs.Load(), "the victim ran once more")
			require.Equal(t, TransactionRetryCounts{Retried: 1}, counts)
		})
	}
}
