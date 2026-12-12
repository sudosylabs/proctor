// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package job

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEngineClaimsAndCompletesThroughItsPublicLifecycle(t *testing.T) {
	t.Parallel()
	claim := jobRunnerClaim(t)
	descriptor := testDescriptor(handlerFunc(func(context.Context, Execution) Outcome { return succeededOutcome() }))
	persistence := &jobRunnerStoreFake{claim: claim}
	recorder := &jobMetricsFake{}
	engine, err := New(Dependencies{
		Store: persistence, Descriptors: []Descriptor{descriptor}, NodeID: "node-a",
		Diagnostics: newDiscardLogger(t), Recorder: recorder, Policy: Policy{BackstopInterval: time.Millisecond},
	})
	require.NoError(t, err)
	described, describeErr := engine.Descriptor(descriptor.Type)
	require.NoError(t, describeErr, "Descriptor() exposed executable handler")
	require.Nil(t, described.Handler, "Descriptor() exposed executable handler")
	err = engine.Start(context.Background())
	require.NoError(t, err)
	engine.Wake()
	deadline := time.Now().Add(time.Second)
	for {
		persistence.mu.Lock()
		completion := persistence.completion
		persistence.mu.Unlock()
		if completion != nil {
			break
		}
		require.False(t, time.Now().After(deadline), "Engine did not claim and complete queued work")
		time.Sleep(time.Millisecond)
	}
	err = engine.Close(context.Background())
	require.NoError(t, err)
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	require.Equal(t, 1, recorder.started, "execution metrics = started")
	require.Equal(t, 1, recorder.finished, "execution metrics = started")
	seen := map[string]bool{}
	for _, activity := range recorder.activities {
		seen[activity.Operation+"/"+activity.Outcome] = true
	}
	require.True(t, seen["claim/success"])
	require.True(t, seen["complete/success"])
}

func TestEngineShutdownJoinsWorkersAfterDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		budget, timeout time.Duration
	}{
		{"caller budget", time.Second, time.Minute},
		{"job timeout", time.Minute, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				descriptor := testDescriptor(handlerFunc(func(context.Context, Execution) Outcome { return succeededOutcome() }))
				descriptor.Timeout = tc.timeout
				registry, err := NewRegistry([]Descriptor{descriptor})
				require.NoError(t, err)
				runner, err := newTestEngine(&jobRunnerStoreFake{}, registry, "node-a", newDiscardLogger(t), time.Second)
				require.NoError(t, err)
				release := make(chan struct{})
				runner.wg.Go(func() { <-release })
				ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- runner.Close(ctx) }()
				synctest.Wait()
				time.Sleep(2 * time.Second)
				synctest.Wait()
				early := len(result) != 0
				close(release)
				require.ErrorIs(t, <-result, context.DeadlineExceeded)
				require.False(t, early, "Close returned while a worker still held its dependencies")
			})
		})
	}
}
