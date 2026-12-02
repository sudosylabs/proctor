// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
)

func TestServeReceivesContextAndConfigPath(t *testing.T) {
	t.Setenv("PROCTOR_DATABASE", "postgres://db.example/proctor")

	type contextKey string
	ctx := context.WithValue(context.Background(), contextKey("request"), "present")
	var gotPath string
	execute := testExecutors()
	execute.serve = func(gotContext context.Context, environment config.Environment) error {
		require.Equal(t, "present", gotContext.Value(contextKey("request")), "serve context did not originate at the CLI root")
		gotPath = environment.Database
		return nil
	}
	code, stdout, stderr := executeForTest(ctx, []string{"serve"}, nil, execute)
	require.Equal(t, 0, code, "code")
	require.Empty(t, stdout, "code")
	require.Empty(t, stderr, "code")
	require.Equal(t, "postgres://db.example/proctor", gotPath, "code")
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

func (*liveUnreadyNode) Ready() bool { return false }
func (*liveUnreadyNode) Live() bool  { return true }
func (*liveUnreadyNode) ForceStop()  {}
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
