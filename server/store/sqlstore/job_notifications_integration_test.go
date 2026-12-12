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
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestJobNotificationsWakeEveryListener pins the wake path between nodes: a
// committed enqueue wakes its type, a deduplicated one sends nothing, and a
// listener whose connection dies wakes every type once it is back.
func TestJobNotificationsWakeEveryListener(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	persistence := openTestStore(t)
	resetPristineTestStore(t, persistence)

	wakes := make(chan []model.JobType, 16)
	listening := make(chan error, 1)
	go func() {
		listening <- persistence.ListenJobs(ctx, func(types ...model.JobType) { wakes <- types })
	}()
	nextWake := func(reason string) []model.JobType {
		t.Helper()
		select {
		case types := <-wakes:
			return types
		case <-time.After(5 * time.Second):
			t.Fatalf("no wake: %s", reason)
			return nil
		}
	}
	require.Empty(t, nextWake("connected"), "connecting wakes every type")

	at := model.NowUTC()
	job, err := model.NewJob(model.NewJobID(), model.JobTypeSettingsApply,
		json.RawMessage(`{"user_id":"`+model.NewUserID().String()+`"}`), "notify:once", at, at, 3)
	require.NoError(t, err)
	_, inserted, err := persistence.Job().Enqueue(ctx, &store.JobEnqueue{Job: job})
	require.NoError(t, err)
	require.True(t, inserted)
	require.Equal(t, []model.JobType{model.JobTypeSettingsApply}, nextWake("enqueue"))

	duplicate, err := model.NewJob(model.NewJobID(), model.JobTypeSettingsApply,
		json.RawMessage(`{"user_id":"`+model.NewUserID().String()+`"}`), "notify:once", at, at, 3)
	require.NoError(t, err)
	_, inserted, err = persistence.Job().Enqueue(ctx, &store.JobEnqueue{Job: duplicate})
	require.NoError(t, err)
	require.False(t, inserted)
	select {
	case types := <-wakes:
		t.Fatalf("a deduplicated enqueue woke %v", types)
	case <-time.After(300 * time.Millisecond):
	}

	claimToken, err := model.NewJobClaimToken()
	require.NoError(t, err)
	claim, err := persistence.Job().ClaimNext(ctx, &store.JobClaimRequest{
		Types: []model.JobType{job.Type}, NodeID: "notification-test", ClaimToken: claimToken, LeaseDuration: time.Minute,
	})
	require.NoError(t, err)
	_, err = persistence.Job().Complete(ctx, &store.JobCompletion{
		AttemptID: claim.Attempt.ID, ClaimToken: claimToken, Kind: store.JobCompletionRetryableFailure,
		RetryDelay: time.Minute, PublicErrorCode: "dependency.unavailable",
	})
	require.NoError(t, err)
	require.Equal(t, []model.JobType{job.Type}, nextWake("retry"))

	duplicate.DedupeKey = "notify:rollback"
	rolledBack := errors.New("roll back Job notification probe")
	_, err = runSQLTransaction(ctx, persistence.GetMaster().Begin, "rolled-back Job wake", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if _, insertErr := insertQueuedJob(ctx, tx, duplicate, true); insertErr != nil {
			return struct{}{}, insertErr
		}
		return struct{}{}, rolledBack
	})
	require.ErrorIs(t, err, rolledBack)
	// A different type committed after the rollback gives the listener a
	// deterministic point to check that no prior wake escaped the transaction.
	_, err = runSQLTransaction(ctx, persistence.GetMaster().Begin, "notification barrier", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		return struct{}{}, notifyJobsQueued(ctx, tx, model.JobTypeMailDeliver)
	})
	require.NoError(t, err)
	require.Equal(t, []model.JobType{model.JobTypeMailDeliver}, nextWake("rollback barrier"))

	_, err = persistence.GetMaster().Exec(ctx,
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND application_name = ?`, PoolListener)
	require.NoError(t, err)
	require.Empty(t, nextWake("reconnected"), "a reconnected listener wakes every type")

	cancel()
	select {
	case err := <-listening:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ListenJobs did not return after its context ended")
	}
}

func TestListenerCancellationBeforeFirstSubscription(t *testing.T) {
	for _, channel := range []string{jobNotificationChannel, settingsNotificationChannel} {
		for _, mode := range []string{"refused", "stalled-handshake"} {
			t.Run(channel+"/"+mode, func(t *testing.T) {
				t.Parallel()
				listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				require.NoError(t, err)
				defer listener.Close()
				require.NoError(t, listener.SetDeadline(time.Now().Add(5*time.Second)))
				url := "postgres://test@" + listener.Addr().String() + "/test?sslmode=disable"
				ss := &SQLStore{settings: databaseSettings(url)}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if mode == "refused" {
					require.NoError(t, listener.Close())
				}
				done := make(chan error, 1)
				woke := make(chan struct{}, 1)
				go func() {
					if channel == jobNotificationChannel {
						done <- ss.ListenJobs(ctx, func(...model.JobType) { woke <- struct{}{} })
					} else {
						done <- ss.ListenSettings(ctx, func() { woke <- struct{}{} })
					}
				}()
				if mode == "refused" {
					// Cancellation during lib/pq's retry delay must wake Listen.
					select {
					case <-time.After(listenerMinimumReconnect / 2):
					case err := <-done:
						t.Fatalf("unexpected return before cancellation: %v", err)
					}
				} else {
					conn, err := listener.Accept()
					require.NoError(t, err)
					defer conn.Close()
					require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
					_, err = conn.Read(make([]byte, 1))
					require.NoError(t, err)
				}
				cancel()
				select {
				case err := <-done:
					require.NoError(t, err)
					require.Empty(t, woke)
				case <-time.After(time.Second):
					t.Fatal("cancellation did not interrupt initial LISTEN")
				}
			})
		}
	}
}
