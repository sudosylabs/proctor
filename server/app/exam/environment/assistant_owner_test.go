// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type ownerSessions struct {
	store.AssistantTranscriptStore
	mu      sync.Mutex
	rows    []model.AssistantSession
	ends    []store.AssistantSessionEnd
	listErr error
	failEnd string
}

func (s *ownerSessions) ListSessions(_ context.Context, query store.AssistantSessionQuery) ([]model.AssistantSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if query.EnvironmentOwner == nil {
		return nil, errors.New("missing owner authority")
	}
	return slices.Clone(s.rows), s.listErr
}

func (s *ownerSessions) EndSession(_ context.Context, end *store.AssistantSessionEnd) (*store.AssistantSessionEndResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ends = append(s.ends, *end)
	if end.Tag == s.failEnd {
		return nil, errors.New("first session could not be recorded")
	}
	for i := range s.rows {
		if s.rows[i].Tag == end.Tag {
			s.rows[i].State = "ended"
		}
	}
	return &store.AssistantSessionEndResult{Changed: true, Record: &model.AssistantRecord{}}, nil
}

func (s *ownerSessions) finished() []store.AssistantSessionEnd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ends)
}

func (r *rig) assistantMachine() (environment.Machine, environment.Fence) {
	r.t.Helper()
	row := r.environments.snapshot()
	machine, err := r.hosts.Ensure(r.t.Context(), environment.GrantRef{Host: row.Host, GrantID: row.GrantID}, environment.MachineSpec{
		Image: row.Image, Resources: row.Resources, Network: row.Network, IdleSuspend: row.IdleWindow,
	})
	require.NoError(r.t, err)
	return machine, environment.Fence{GrantID: row.GrantID, Epoch: row.Epoch, Revision: row.ControlFence}
}

func (r *rig) startAssistantProcesses(s *ownerSessions, tags ...string) environment.Machine {
	r.t.Helper()
	machine, fence := r.assistantMachine()
	window := environment.AssistantSessionWindow
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tag := range tags {
		process, err := machine.StartProcess(r.t.Context(), fence, environment.ProcessSpec{Tag: model.AttemptEnvironmentProcessTag(tag),
			Argv: []string{"/bin/sh", "-c", "cat"}, Streams: environment.ProcessStreamsPTY, PTY: &window, Timeout: time.Minute})
		require.NoError(r.t, err)
		require.True(r.t, process.Running)
		s.rows = append(s.rows, model.AssistantSession{Tag: tag, State: "running", StartedAt: time.Now(), ReservedMilliseconds: 60000})
	}
	return machine
}

func waitAssistantProcessesKilled(t *testing.T, machine environment.Machine, tags ...string) {
	t.Helper()
	require.Eventually(t, func() bool {
		processes, err := machine.ListProcesses(t.Context())
		if err != nil {
			return false
		}
		for _, tag := range tags {
			index := slices.IndexFunc(processes, func(process environment.ProcessInfo) bool { return string(process.Tag) == tag })
			if index < 0 || processes[index].Running || processes[index].Exit == nil || processes[index].Exit.Signal != "KILL" {
				return false
			}
		}
		return true
	}, eventually, tick)
}

func TestOwnerEndsBothAssistantSessionsWhenTheConnectionClosesBetweenTurns(t *testing.T) {
	t.Parallel()
	sessions := &ownerSessions{}
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) { r.sessions = sessions })
	r.running()
	machine := r.startAssistantProcesses(sessions, "assistant:1", "assistant:2")
	sessions.mu.Lock()
	for i := range sessions.rows {
		sessions.rows[i].AccessEnded = true
	}
	sessions.mu.Unlock()
	r.poke()
	waitAssistantProcessesKilled(t, machine, "assistant:1", "assistant:2")
	require.Eventually(t, func() bool { return len(sessions.finished()) == 2 }, eventually, tick)
	for _, end := range sessions.finished() {
		require.Equal(t, "ended", end.Outcome)
		require.Equal(t, "KILL", end.Signal)
		require.Nil(t, end.ExitCode)
		require.EqualValues(t, 7, end.EnvironmentOwner.Fence)
	}
	require.Equal(t, model.AttemptEnvironmentRunning, r.environments.snapshot().State)
}

func TestOwnerFreezesInheritedAssistantSessionsAndContinuesAfterAnEndFailure(t *testing.T) {
	t.Parallel()
	sessions := &ownerSessions{failEnd: "assistant:1"}
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) { r.sessions = sessions })
	r.running()
	machine := r.startAssistantProcesses(sessions, "assistant:1", "assistant:2")
	r.cancel()
	require.NoError(t, <-r.done)
	r.environments.desire(model.AttemptEnvironmentDesiredFrozen)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- r.newOwner(r.attemptID).Run(ctx, store.AttemptRuntimeLease{AttemptID: r.attemptID, NodeID: "node-b", Fence: 8,
			ExpiresAt: time.Now().Add(time.Minute)}, r.wake)
	}()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	require.Eventually(t, func() bool { return r.environments.snapshot().State == model.AttemptEnvironmentFrozen }, eventually, tick)
	ends := sessions.finished()
	require.Len(t, ends, 2)
	require.Equal(t, "assistant:2", ends[1].Tag)
	require.EqualValues(t, 8, ends[1].EnvironmentOwner.Fence)
	r.environments.desire(model.AttemptEnvironmentDesiredRunning)
	r.poke()
	r.running()
	waitAssistantProcessesKilled(t, machine, "assistant:1", "assistant:2")
}

func TestOwnerConfirmsThawWhenAssistantSessionReconciliationFails(t *testing.T) {
	t.Parallel()
	sessions := &ownerSessions{}
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) { r.sessions = sessions })
	r.running()
	r.environments.desire(model.AttemptEnvironmentDesiredFrozen)
	r.poke()
	require.Eventually(t, func() bool { return r.environments.snapshot().State == model.AttemptEnvironmentFrozen }, eventually, tick)
	before := r.environments.snapshot().ControlFence
	unavailable := errors.New("assistant sessions unavailable")
	sessions.mu.Lock()
	sessions.listErr = unavailable
	sessions.mu.Unlock()
	r.environments.desire(model.AttemptEnvironmentDesiredRunning)
	r.poke()
	r.running()
	require.Equal(t, before+1, r.environments.snapshot().ControlFence)
	r.mu.Lock()
	defer r.mu.Unlock()
	require.Contains(t, r.reports, unavailable)
}

func TestSealedAssistantSessionKillLeavesCandidateTerminalRunning(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	r.running()
	machine := r.startAssistantProcesses(&ownerSessions{}, "assistant:1", "terminal:1", "assistant:2")
	logger, err := logging.New()
	require.NoError(t, err)
	node, err := environment.NewNode(environment.NodeDependencies{
		Cluster: &transportFake{}, Logger: logger, Environments: r.environments, Hosts: r.hosts,
	})
	require.NoError(t, err)
	require.NoError(t, node.KillSealedAssistantSessions(t.Context(), r.attemptID, []string{"assistant:1", "terminal:1", "assistant:2"}))
	waitAssistantProcessesKilled(t, machine, "assistant:1", "assistant:2")
	processes, err := machine.ListProcesses(t.Context())
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(processes, func(process environment.ProcessInfo) bool {
		return process.Tag == "terminal:1" && process.Running
	}))
}

func TestOwnerThawKillsAnExpiredSessionThatSurvivedFreeze(t *testing.T) {
	t.Parallel()
	sessions := &ownerSessions{}
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) { r.sessions = sessions })
	r.running()
	machine := r.startAssistantProcesses(sessions, "assistant:1")
	sessions.mu.Lock()
	sessions.listErr = errors.New("unavailable at freeze")
	sessions.mu.Unlock()
	r.environments.desire(model.AttemptEnvironmentDesiredFrozen)
	r.poke()
	require.Eventually(t, func() bool { return r.environments.snapshot().State == model.AttemptEnvironmentFrozen }, eventually, tick)
	require.Empty(t, sessions.finished())

	sessions.mu.Lock()
	sessions.rows[0].StartedAt = time.Now().Add(-2 * time.Minute)
	sessions.listErr = nil
	sessions.mu.Unlock()
	r.environments.desire(model.AttemptEnvironmentDesiredRunning)
	r.poke()
	r.running()
	waitAssistantProcessesKilled(t, machine, "assistant:1")
	ends := sessions.finished()
	require.Len(t, ends, 1)
	require.Equal(t, "timed_out", ends[0].Outcome)
	require.Equal(t, "KILL", ends[0].Signal)
	require.Nil(t, ends[0].ExitCode)
}

func TestOwnerRecordsTheHostExitTimeWhenPollingLater(t *testing.T) {
	t.Parallel()
	sessions := &ownerSessions{}
	var advanced atomic.Bool
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		r.sessions = sessions
		r.now = func() time.Time {
			now := time.Now()
			if advanced.Load() {
				return now.Add(30 * time.Second)
			}
			return now
		}
	})
	r.running()
	machine, fence := r.assistantMachine()
	window := environment.AssistantSessionWindow
	const tag = "assistant:1"
	started := model.NowUTC()
	_, err := machine.StartProcess(t.Context(), fence, environment.ProcessSpec{Tag: tag,
		Argv: []string{"/bin/sh", "-c", "exit 0"}, Streams: environment.ProcessStreamsPTY, PTY: &window, Timeout: time.Minute})
	require.NoError(t, err)
	var exited time.Time
	require.Eventually(t, func() bool {
		processes, listErr := machine.ListProcesses(t.Context())
		if listErr != nil {
			return false
		}
		for _, process := range processes {
			if process.Tag == tag && !process.Running && !process.Ended.IsZero() {
				exited = model.TimeUTC(process.Ended)
				return true
			}
		}
		return false
	}, eventually, tick)

	advanced.Store(true)
	sessions.mu.Lock()
	sessions.rows = append(sessions.rows, model.AssistantSession{Tag: tag, State: "running",
		StartedAt: started, ReservedMilliseconds: 60000})
	sessions.mu.Unlock()
	r.poke()
	require.Eventually(t, func() bool { return len(sessions.finished()) == 1 }, eventually, tick)
	end := sessions.finished()[0]
	require.Equal(t, "exited", end.Outcome)
	require.Equal(t, exited, end.EndedAt)
	require.Equal(t, exited.Sub(started).Milliseconds(), end.DurationMilliseconds)
}

// Finished assistant processes hold machine slots until released. The owner
// releases those it saw finished on an earlier check, but never a session the
// ledger still shows running.
func TestOwnerReleasesFinishedAssistantProcesses(t *testing.T) {
	t.Parallel()
	sessions := &ownerSessions{}
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) { r.sessions = sessions })
	r.running()
	machine := r.startAssistantProcesses(sessions, "assistant:1", "assistant:2")
	_, fence := r.assistantMachine()
	_, err := machine.StartProcess(t.Context(), fence, environment.ProcessSpec{Tag: "assistant:3", Argv: []string{"true"},
		Streams: environment.ProcessStreamsPipes})
	require.NoError(t, err)
	require.NoError(t, machine.SignalProcess(t.Context(), fence, "assistant:2", environment.SignalKill))
	sessions.mu.Lock()
	sessions.rows[0].AccessEnded = true
	sessions.failEnd = "assistant:2"
	sessions.mu.Unlock()

	tags := func() []string {
		processes, listErr := machine.ListProcesses(t.Context())
		require.NoError(t, listErr)
		var tags []string
		for _, process := range processes {
			tags = append(tags, string(process.Tag))
		}
		return tags
	}
	require.Eventually(t, func() bool {
		r.poke()
		return slices.Equal(tags(), []string{"assistant:2"})
	}, eventually, tick, "the ended session and the command are released")
	for range 3 {
		r.poke()
	}
	require.Equal(t, []string{"assistant:2"}, tags(), "a session whose end is unrecorded keeps its process")
}

type partitionedAssistantHost struct {
	environment.Hosts
	offline *atomic.Bool
	failed  chan struct{}
}

func (h partitionedAssistantHost) Ensure(ctx context.Context, ref environment.GrantRef, spec environment.MachineSpec) (environment.Machine, error) {
	machine, err := h.Hosts.Ensure(ctx, ref, spec)
	if err != nil {
		return nil, err
	}
	return partitionedAssistantMachine{Machine: machine, host: h}, nil
}

type partitionedAssistantMachine struct {
	environment.Machine
	host partitionedAssistantHost
}

func (m partitionedAssistantMachine) SignalProcess(ctx context.Context, fence environment.Fence, tag model.AttemptEnvironmentProcessTag, signal environment.ProcessSignal) error {
	if m.host.offline.Load() {
		select {
		case m.host.failed <- struct{}{}:
		default:
		}
		return environment.ErrHostUnavailable
	}
	return m.Machine.SignalProcess(ctx, fence, tag, signal)
}

func TestOwnerReconcilesPendingStopsAndLostConnectionWakeAfterPartition(t *testing.T) {
	t.Parallel()
	sessions := &ownerSessions{}
	var offline atomic.Bool
	failed := make(chan struct{}, 1)
	r := newPreparedRig(t, environment.OwnerTiming{ReconcileInterval: 25 * time.Millisecond},
		func(r *rig) { r.sessions = sessions },
		func(hosts environment.Hosts) environment.Hosts {
			return partitionedAssistantHost{Hosts: hosts, offline: &offline, failed: failed}
		})
	r.running()
	machine := r.startAssistantProcesses(sessions, "assistant:1", "assistant:2")
	offline.Store(true)
	sessions.mu.Lock()
	sessions.rows[0].StopRequested = true
	sessions.rows[1].AccessEnded = true
	sessions.mu.Unlock()
	// No wake hint for either change.
	select {
	case <-failed:
	case <-time.After(eventually):
		t.Fatal("the owner never rechecked its sessions")
	}
	require.Empty(t, sessions.finished())
	offline.Store(false)
	waitAssistantProcessesKilled(t, machine, "assistant:1", "assistant:2")
	require.Eventually(t, func() bool { return len(sessions.finished()) == 2 }, eventually, tick)
	outcomes := map[string]string{}
	for _, end := range sessions.finished() {
		outcomes[end.Tag] = end.Outcome
	}
	require.Equal(t, map[string]string{"assistant:1": "stopped", "assistant:2": "ended"}, outcomes)
}
