//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestExamCapacity(t *testing.T) {
	value := os.Getenv("PROCTOR_CAPACITY_CANDIDATES")
	if value == "" {
		t.Skip("opt in with PROCTOR_CAPACITY_CANDIDATES")
	}
	count, err := strconv.Atoi(value)
	require.NoError(t, err)
	require.Contains(t, []int{10, 250, 1000, 3000}, count)
	db := openTestStore(t)
	resetTestStore(t, db)
	peer := openTestStore(t)
	ctx := t.Context()
	stop := make(chan struct{})
	finished := make(chan struct{})
	var peak int
	var blocked time.Duration
	go func() {
		defer close(finished)
		timer := time.NewTicker(50 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-stop:
				return
			case <-timer.C:
				var n int
				if err := peer.GetMaster().Get(ctx, &n, `SELECT count(*) FROM pg_stat_activity
                    WHERE datname=current_database() AND wait_event_type='Lock'`); err != nil {
					t.Error(err)
					return
				}
				peak = max(peak, n)
				blocked += time.Duration(n) * 50 * time.Millisecond
			}
		}
	}()
	defer func() {
		close(stop)
		<-finished
		a, b := db.Stats(), peer.Stats()
		t.Logf("capacity acquisition_waits=%d total_pool_wait=%s peak_blocked=%d sampled_lock_time=%s",
			a.WaitCount+b.WaitCount, a.WaitDuration+b.WaitDuration, peak, blocked)
	}()
	storetest.RunExamCapacity(t, db, peer, count, func() { require.NoError(t, db.Close()) })
	now := storetest.DatabaseNow(t, peer)
	var age float64
	require.NoError(t, peer.GetMaster().Get(ctx, &age, `SELECT coalesce(max(extract(epoch FROM (?::timestamptz-available_at))),0)
        FROM jobs WHERE status='queued' AND available_at<=?`, now, now))
	t.Logf("capacity oldest_queued_seconds=%.3f (no worker)", age)
}
