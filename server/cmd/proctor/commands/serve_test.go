// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"context"
	"errors"
	"github.com/sudosylabs/proctor/server/config"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReloadSignalsRunOneBoundedReloadEachUntilCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal)
	reloads := make(chan bool)
	done := make(chan struct{})
	go func() {
		defer close(done)
		forwardReloadSignals(ctx, signals, func(reloadCtx context.Context) error {
			_, bounded := reloadCtx.Deadline()
			reloads <- bounded
			return errors.New("invalid configuration")
		})
	}()
	for range 2 {
		signals <- syscall.SIGHUP
		require.True(t, (<-reloads), "reload context has no deadline")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		require.FailNow(t, "reload forwarding did not stop after cancellation")
	}
}

func TestServeReceivesContextAndConfigPath(t *testing.T) {
	t.Parallel()

	type contextKey string
	ctx := context.WithValue(context.Background(), contextKey("request"), "present")
	var gotPath string
	execute := testExecutors()
	execute.serve = func(gotContext context.Context, environment config.Environment) error {
		require.Equal(t, "present", gotContext.Value(contextKey("request")), "serve context did not originate at the CLI root")
		gotPath = environment.Database
		return nil
	}
	code, stdout, stderr := executeForTest(ctx, []string{"serve", "--database", "postgres://db.example/proctor"}, nil, execute)
	require.Equal(t, 0, code, "code")
	require.Empty(t, stdout, "code")
	require.Empty(t, stderr, "code")
	require.Equal(t, "postgres://db.example/proctor", gotPath, "code")
}

func TestServeHoldsSIGHUPReceivedDuringStartupUntilTheNodeExists(t *testing.T) {
	// SIGHUP is process-wide; this test must not share its delivery window.
	node := &reloadRecordingNode{reloaded: make(chan struct{}, 1)}
	err := serveNode(context.Background(), nil, func(context.Context) (servingNode, error) {
		// A reload request arriving while the node is still constructing, for
		// example during migration, must not terminate the process.
		require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGHUP))
		time.Sleep(100 * time.Millisecond)
		return node, nil
	})
	require.NoError(t, err)
}

type reloadRecordingNode struct{ reloaded chan struct{} }

func (*reloadRecordingNode) ForceStop() {}

func (*reloadRecordingNode) Live() bool { return true }

func (n *reloadRecordingNode) Reload(context.Context) error {
	n.reloaded <- struct{}{}
	return nil
}

func (n *reloadRecordingNode) Run(context.Context) error {
	select {
	case <-n.reloaded:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("startup SIGHUP was not forwarded to the constructed node")
	}
}

func TestStopSignalsEscalateFromGracefulToForcedToImmediateExit(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal)
	actions := make(chan string, 3)
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		escalateStopSignals(done, signals, stopEscalation{
			stop:  func() { actions <- "stop" },
			force: func() { actions <- "force" },
			exit:  func() { actions <- "exit" },
		})
	}()
	for _, want := range []string{"stop", "force", "exit"} {
		signals <- syscall.SIGTERM
		require.Equal(t, want, <-actions, "action for the next stop signal")
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		require.FailNow(t, "escalation did not end after exiting")
	}
}

func TestStopSignalEscalationEndsWhenServingEnds(t *testing.T) {
	t.Parallel()

	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		escalateStopSignals(done, make(chan os.Signal), stopEscalation{})
	}()
	close(done)
	select {
	case <-finished:
	case <-time.After(time.Second):
		require.FailNow(t, "escalation outlived serving")
	}
}

type liveUnreadyNode struct{ pet <-chan struct{} }

func (*liveUnreadyNode) Ready() bool                  { return false }
func (*liveUnreadyNode) Live() bool                   { return true }
func (*liveUnreadyNode) ForceStop()                   {}
func (*liveUnreadyNode) Reload(context.Context) error { return nil }
func (n *liveUnreadyNode) Run(ctx context.Context) error {
	select {
	case <-n.pet:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestServeWatchdogDoesNotDependOnReadiness(t *testing.T) {
	pet := make(chan struct{}, 1)
	supervisor := &systemdSupervisor{watchdogInterval: 40 * time.Millisecond, notify: func(_ context.Context, message string) error {
		if message == systemdWatchdogMessage {
			select {
			case pet <- struct{}{}:
			default:
			}
		}
		return nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	node := &liveUnreadyNode{pet}
	require.False(t, node.Ready())
	require.NoError(t, serveNode(ctx, supervisor, func(context.Context) (servingNode, error) { return node, nil }))
}
