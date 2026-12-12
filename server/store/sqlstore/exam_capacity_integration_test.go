//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"bytes"
	"context"
	"encoding/gob"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestExamCapacity(t *testing.T) { runCapacityProfile(t, false) }

func TestExamCapacitySealRace(t *testing.T) { runCapacityProfile(t, true) }

func runCapacityProfile(t *testing.T, race bool) {
	t.Helper()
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
	if race {
		storetest.RunExamCapacitySealRace(t, db, peer, count, func(input *store.ExamSubmissionAutomaticSeal) {
			interruptCapacitySeal(t, db, input)
		})
	} else {
		storetest.RunExamCapacity(t, db, peer, count, func() { require.NoError(t, db.Close()) })
	}
	now := storetest.DatabaseNow(t, peer)
	var age float64
	require.NoError(t, peer.GetMaster().Get(ctx, &age, `SELECT coalesce(max(extract(epoch FROM (?::timestamptz-available_at))),0)
        FROM jobs WHERE status='queued' AND available_at<=?`, now, now))
	t.Logf("capacity oldest_queued_seconds=%.3f (no worker)", age)
}

// An isolated Store worker receives only the cloned database URL, test
// clock and synthetic seal via stdin. It never inherits a server DSN or
// runs TestMain's database creation and cleanup.
type capacityWorkerInput struct {
	Database    string
	ClockOffset int64
	Seal        *store.ExamSubmissionAutomaticSeal
}

func TestExamCapacityWorker(t *testing.T) {
	if os.Getenv("PROCTOR_CAPACITY_WORKER") != "1" {
		t.Skip("only started by the seal race")
	}
	var input capacityWorkerInput
	require.NoError(t, gob.NewDecoder(os.Stdin).Decode(&input))
	parsed, err := url.Parse(input.Database)
	require.True(t, err == nil && strings.HasPrefix(parsed.Path, "/pc_sqlstore_"), "worker requires an isolated sqlstore test database")
	settings := databaseSettings(input.Database)
	settings.ClockOffset = &TestClockOffset{}
	settings.ClockOffset.nanoseconds.Store(input.ClockOffset)
	db, err := New(t.Context(), settings)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.ExamSubmission().SealForSittingClose(t.Context(), input.Seal)
	require.NoError(t, err)
	t.Fatal("worker committed past the audit gate")
}

func interruptCapacitySeal(t *testing.T, db *SQLStore, input *store.ExamSubmissionAutomaticSeal) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	gate, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = gate.Rollback() }()
	var blocker int
	require.NoError(t, gate.Get(ctx, &blocker, `SELECT pg_backend_pid() FROM audit_events WHERE id=? AND status='attempt' FOR UPDATE`, input.AuditEventID))
	var request bytes.Buffer
	require.NoError(t, gob.NewEncoder(&request).Encode(capacityWorkerInput{
		Database: db.settings.DataSource, ClockOffset: db.settings.ClockOffset.nanoseconds.Load(), Seal: input,
	}))
	binary, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestExamCapacityWorker$", "-test.timeout=30s") //nolint:gosec // G204: only this test binary with a fixed test name.
	cmd.Env = []string{"PROCTOR_CAPACITY_WORKER=1", "GOMAXPROCS=2"}
	cmd.Stdin = &request
	require.NoError(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	// Completing the audit follows the manifest insert and Attempt update,
	// both still uncommitted. Only the subprocess we started is interrupted.
	waitForBlockedQuery(t, ctx, db, blocker, "UPDATE audit_events")
	started := time.Now()
	require.NoError(t, cmd.Process.Kill())
	var exited *exec.ExitError
	require.ErrorAs(t, cmd.Wait(), &exited)
	require.NoError(t, gate.Rollback())
	// Wait for PostgreSQL to roll back the worker's row lock before reading
	// its effects. A committed result would make the race ineligible.
	var state string
	require.NoError(t, db.GetMaster().Get(ctx, &state, `SELECT state FROM exam_attempts WHERE id=? FOR UPDATE`, input.Target.AttemptID.String()))
	require.Equal(t, string(model.ExamAttemptActive), state)
	var count int
	require.NoError(t, db.GetMaster().Get(ctx, &count, `SELECT count(*) FROM exam_submissions WHERE exam_attempt_id=?`, input.Target.AttemptID.String()))
	require.Zero(t, count)
	t.Logf("capacity interrupted_store_processes=1 process_exit_and_rollback=%s", time.Since(started))
}
