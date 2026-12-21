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
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/execenv"
	"github.com/sudosylabs/execenv/memory"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/platform/executionhost"
	"github.com/sudosylabs/proctor/server/store"
)

const (
	eventually = 5 * time.Second
	tick       = 5 * time.Millisecond
)

// rig is one owner over a real in-memory execution host, the node's real
// settle signals, and fakes of the environment row, the Workspace and
// evidence.
type rig struct {
	t             *testing.T
	attemptID     model.ExamAttemptID
	host          *memory.Host
	hosts         *executionhost.Hosts
	environments  *environmentsFake
	workspace     *workspaceFake
	evidence      *evidenceFake
	peers         *transportFake
	settled       <-chan struct{}
	wake          chan struct{}
	done          chan error
	cancel        context.CancelFunc
	newOwner      environment.OwnerFactory
	runtime       *environment.Runtime
	runtimeLeases *heldOwnerLeaseFixture
	sessions      store.AssistantTranscriptStore
	now           func() time.Time
	// starter, when set, seeds the attempt's machines.
	starter *starterFake

	mu      sync.Mutex
	reports []error
}

func newRig(t *testing.T, timing environment.OwnerTiming, wrap ...func(environment.Hosts) environment.Hosts) *rig {
	t.Helper()
	return newPreparedRig(t, timing, nil, wrap...)
}

// newPreparedRig lets tests set the initial fixture state before the owner starts.
func newPreparedRig(t *testing.T, timing environment.OwnerTiming, prepare func(*rig),
	wrap ...func(environment.Hosts) environment.Hosts) *rig {
	t.Helper()
	host, err := memory.New(memory.Config{Images: []execenv.Image{"python"}, WorkDir: t.TempDir()})
	require.NoError(t, err)
	hosts, err := executionhost.New(executionhost.Config{
		Hosts: []config.ExecutionHost{{Name: "exec-a"}},
		Dial: func(context.Context, config.ExecutionHost) (execenv.Host, error) {
			return host, nil
		},
		AllowUnisolated: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = hosts.Close() })
	now := time.Now().UTC()
	r := &rig{t: t, attemptID: model.NewExamAttemptID(), host: host, hosts: hosts, workspace: newWorkspaceFake(), evidence: &evidenceFake{},
		wake: make(chan struct{}, 1), done: make(chan error, 1)}
	r.environments = &environmentsFake{row: model.AttemptEnvironment{
		AttemptID: r.attemptID, SittingID: model.NewExamSittingID(), ProfileID: model.NewEnvironmentProfileID(),
		Image: "python", Resources: model.EnvironmentResources{CPUMillis: 1000, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		Network: model.EnvironmentNetworkNone, IdleWindow: 10 * time.Minute, Terminals: 2,
		Desired: model.AttemptEnvironmentDesiredRunning, Generation: 1,
		AttemptEnvironmentProgress: model.AttemptEnvironmentProgress{State: model.AttemptEnvironmentPending},
		Revision:                   1, CreatedAt: now, UpdatedAt: now,
	}}
	if timing == (environment.OwnerTiming{}) {
		timing = environment.OwnerTiming{ObserveWait: time.Second, HarvestQuiet: 10 * time.Millisecond, HarvestMax: 40 * time.Millisecond,
			Idle: 50 * time.Millisecond, Retry: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond}
	}
	var ported environment.Hosts = hosts
	for _, wrapped := range wrap {
		ported = wrapped(ported)
	}
	// The settle signals are the ones a node builds; they broadcast to the
	// peers this transport records.
	logger, err := logging.New()
	require.NoError(t, err)
	r.peers = &transportFake{}
	node, err := environment.NewNode(environment.NodeDependencies{Cluster: r.peers, Logger: logger})
	require.NoError(t, err)
	settles := node.Settles()
	require.NoError(t, settles.Start(context.Background()))
	t.Cleanup(func() { _ = settles.Close(context.Background()) })
	settled, unsubscribe := settles.SubscribeSettled(r.attemptID)
	t.Cleanup(unsubscribe)
	r.settled = settled
	r.workspace.mkdir("src")
	r.workspace.edit("src/main.py", "print(1)\n")
	if prepare != nil {
		prepare(r)
	}
	var content environment.StarterContent
	if r.starter != nil {
		content = r.starter
	}
	factory, err := environment.NewOwners(environment.OwnerDependencies{
		Environments: r.environments, Evidence: r.evidence, Workspace: r.workspace, Hosts: ported, Timing: timing, Settled: settles,
		AssistantSessions: r.sessions, Now: r.now, Content: content,
		Report: func(_ model.ExamAttemptID, err error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.reports = append(r.reports, err)
		},
	})
	require.NoError(t, err)
	r.newOwner = factory
	if r.runtimeLeases != nil {
		r.runtime, err = environment.NewRuntime(environment.RuntimeDependencies{Leases: r.runtimeLeases,
			// The lease outlives a scheduler stall under the race detector: a
			// lapsed lease stops the owner in the middle of the test.
			NodeID: "node-a", Owners: 1, NewOwner: factory, LeaseLifetime: 3 * time.Second})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, r.runtime.Close(context.Background())) })
		require.NoError(t, r.runtime.Start(t.Context()))
		return r
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	// The owner may still be creating the grant's directory when the test
	// ends, so cleanup waits for it to stop before the work directory is
	// removed.
	stopped := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Error("the owner did not stop after cancellation")
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, report := range r.reports {
			t.Logf("reported: %v", report)
		}
	})
	go func() {
		defer close(stopped)
		r.done <- factory(r.attemptID).Run(ctx, store.AttemptRuntimeLease{AttemptID: r.attemptID, NodeID: "node-a", Fence: 7,
			ExpiresAt: time.Now().Add(time.Minute)}, r.wake)
	}()
	return r
}

func (r *rig) grant() execenv.ID {
	return execenv.ID(fmt.Sprintf("%s.%d", r.attemptID, r.environments.snapshot().Incarnation))
}

func (r *rig) poke() {
	if r.runtime != nil {
		r.runtime.Wake(r.attemptID)
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// running waits for the machine to hold the whole Workspace.
func (r *rig) running() {
	r.t.Helper()
	require.Eventually(r.t, func() bool {
		row := r.environments.snapshot()
		return row.State == model.AttemptEnvironmentRunning && row.ProjectionCursor == r.workspace.cursor()
	}, eventually, tick, "the machine is running and holds the Workspace")
}

func (r *rig) guest(name string) string {
	body, err := r.host.ReadGuest(context.Background(), r.grant(), name)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(body)
}

func (r *rig) workspaceHolds(name, body string) func() bool {
	return func() bool {
		held, ok := r.workspace.file(name)
		return ok && held == body
	}
}

func TestOwnerSyncsTheWorkspaceBothWays(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	ctx := t.Context()
	r.running()
	require.Equal(t, "print(1)\n", r.guest("src/main.py"), "the Workspace is projected into the machine")
	grant := r.grant()

	// Guest changes reach the Workspace, written by the environment.
	require.NoError(t, r.host.WriteGuest(ctx, grant, "src/out.txt", []byte("hello")))
	require.Eventually(t, r.workspaceHolds("src/out.txt", "hello"), eventually, tick)
	require.Equal(t, model.NewEnvironmentWorkspaceAuthor(0, ""), r.workspace.authors("src/out.txt")[0])
	require.NoError(t, r.host.WriteGuest(ctx, grant, "src/main.py", []byte("print(2)\n")))
	require.Eventually(t, r.workspaceHolds("src/main.py", "print(2)\n"), eventually, tick)
	r.running()

	// Ignored paths stay on the machine.
	require.NoError(t, r.host.MkdirGuest(ctx, grant, "node_modules"))
	require.NoError(t, r.host.WriteGuest(ctx, grant, "node_modules/x.js", []byte("x")))
	require.NoError(t, r.host.MoveGuest(ctx, grant, "src/out.txt", "src/renamed.txt"))
	require.Eventually(t, r.workspaceHolds("src/renamed.txt", "hello"), eventually, tick)
	_, held := r.workspace.file("node_modules/x.js")
	require.False(t, held, "an ignored path is never harvested")
	require.NoError(t, r.host.RemoveGuest(ctx, grant, "src/renamed.txt"))
	require.Eventually(t, func() bool {
		_, held := r.workspace.file("src/renamed.txt")
		return !held
	}, eventually, tick)

	// The editor's changes reach the machine, after the echoes of the
	// guest's own.
	r.workspace.edit("src/main.py", "print(3)\n")
	r.poke()
	require.Eventually(t, func() bool { return r.guest("src/main.py") == "print(3)\n" }, eventually, tick)
	r.running()

	// The command log is stored as evidence.
	env, err := r.host.Ensure(ctx, execenv.Spec{ID: grant, Image: "python", Network: execenv.NetworkNone,
		Resources:   execenv.Resources{CPUMillis: 1000, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		IdleTimeout: 10 * time.Minute, IdleAction: execenv.IdleSuspend})
	require.NoError(t, err, "the owner ensured exactly the spec its row derives")
	row := r.environments.snapshot()
	fence := execenv.ProjectionFence{ExecutionGrantID: grant, EnvironmentEpoch: row.Epoch,
		FenceRevision: uint64(row.ControlFence)} //nolint:gosec // G115: fences are never negative.
	_, err = env.Start(ctx, fence, execenv.ProcessSpec{Tag: "command:1", Argv: []string{"echo", "hi"}})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(r.evidence.details(model.AttemptEvidenceProcess)) > 0 }, eventually, tick)
	require.Eventually(t, func() bool { return r.environments.snapshot().ProcessCursor > 0 }, eventually, tick)

	// A frozen environment is drained and frozen; an ended one is revoked.
	r.environments.desire(model.AttemptEnvironmentDesiredFrozen)
	r.poke()
	require.Eventually(t, func() bool { return r.environments.snapshot().State == model.AttemptEnvironmentFrozen }, eventually, tick)
	grants, err := r.host.ListGrants(ctx)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, execenv.GrantFrozen, grants[0].State)

	r.environments.desire(model.AttemptEnvironmentDesiredEnded)
	r.poke()
	select {
	case runErr := <-r.done:
		require.NoError(t, runErr)
	case <-time.After(eventually):
		t.Fatal("the owner of an ended environment did not finish")
	}
	require.Equal(t, model.AttemptEnvironmentEnded, r.environments.snapshot().State)
	grants, err = r.host.ListGrants(ctx)
	require.NoError(t, err)
	require.Empty(t, grants, "the machine is revoked")
	require.Empty(t, r.evidence.details(model.AttemptEvidenceGap))
}

func TestOwnerReplacesALostMachine(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	r.running()
	lost := r.grant()
	require.True(t, r.host.Lose(lost))
	require.Eventually(t, func() bool {
		row := r.environments.snapshot()
		return row.Incarnation == 1 && row.State == model.AttemptEnvironmentRunning && row.ProjectionCursor == r.workspace.cursor()
	}, eventually, tick, "a new incarnation is built from the Workspace")
	require.Equal(t, "print(1)\n", r.guest("src/main.py"))
	require.Equal(t, 1, r.evidence.gaps("environment_restarted"))
}

func TestOwnerWaitsForCapacityAndRecordsTheWait(t *testing.T) {
	t.Parallel()
	saved := make(chan struct{}, 1)
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		r.environments.saved = saved
		r.host.SetDraining(true)
	})
	ctx, cancel := context.WithTimeout(t.Context(), eventually)
	defer cancel()
	waitState := func(state model.AttemptEnvironmentState) model.AttemptEnvironment {
		t.Helper()
		for {
			row := r.environments.snapshot()
			if row.State == state && (state != model.AttemptEnvironmentRunning || row.ProjectionCursor == r.workspace.cursor()) {
				return row
			}
			select {
			case <-saved:
			case err := <-r.done:
				t.Fatalf("owner stopped before reaching %s: %v", state, err)
			case <-ctx.Done():
				t.Fatalf("owner did not reach %s: %v", state, ctx.Err())
			}
		}
	}
	require.False(t, waitState(model.AttemptEnvironmentWaitingCapacity).WaitingSince.IsZero())
	r.host.SetDraining(false)
	r.poke()

	require.True(t, waitState(model.AttemptEnvironmentRunning).WaitingSince.IsZero())
	require.Equal(t, 1, r.evidence.gaps("environment_waiting_capacity"))
}

func TestOwnerRetriesHarvestEvidenceBeforeAcknowledging(t *testing.T) {
	t.Parallel()
	timing := environment.OwnerTiming{ObserveWait: time.Second, HarvestQuiet: 300 * time.Millisecond, HarvestMax: time.Second,
		Idle: 50 * time.Millisecond, Retry: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond}
	r := newPreparedRig(t, timing, func(r *rig) {
		r.evidence.failOnce = model.AttemptEvidenceOverwritten
	})
	r.running()
	initialCursor := r.environments.snapshot().ObservationCursor
	require.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/main.py", []byte("guest\n")))
	r.workspace.edit("src/main.py", "editor\n")
	r.poke()

	require.Eventually(t, func() bool {
		return r.environments.snapshot().ObservationCursor > initialCursor
	}, eventually, tick)
	overwritten := r.evidence.details(model.AttemptEvidenceOverwritten)
	require.Len(t, overwritten, 1, "the owner retries failed evidence before advancing the cursor")
	require.EqualValues(t, 1, overwritten[0]["overwritten"])
	held, _ := r.workspace.file("src/main.py")
	require.Equal(t, "editor\n", held)
}

// A harvest that fails after some of its batches committed keeps them: the
// next harvest plans only what is left. Planned again against the workspace
// it produced, a stored create whose file a stored write then changed reads
// as a create that lost to newer content, and is reported as overwritten.
func TestOwnerKeepsTheBatchesOfAHarvestThatFailedPartWay(t *testing.T) {
	t.Parallel()
	timing := environment.OwnerTiming{ObserveWait: time.Second, HarvestQuiet: 600 * time.Millisecond, HarvestMax: 3 * time.Second,
		Idle: 50 * time.Millisecond, Retry: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond}
	last := fmt.Sprintf("src/f%03d.txt", environment.MaxProjectionMutations-1)
	r := newPreparedRig(t, timing, func(r *rig) {
		r.workspace.failOnce = func(batch environment.WorkspaceBatch) error {
			for _, mutation := range batch.Mutations {
				if mutation.DestinationPath == last {
					return errors.New("the workspace is briefly unavailable")
				}
			}
			return nil
		}
	})
	r.running()
	ctx, grant := t.Context(), r.grant()
	// The write reaches the owner in a later observation round than the
	// create, so it waits for the create's batch; the files after it fill
	// the second batch and spill one into a third.
	require.NoError(t, r.host.WriteGuest(ctx, grant, "src/x.txt", []byte("first\n")))
	r.poke()
	time.Sleep(150 * time.Millisecond)
	require.NoError(t, r.host.WriteGuest(ctx, grant, "src/x.txt", []byte("second\n")))
	for index := range environment.MaxProjectionMutations {
		require.NoError(t, r.host.WriteGuest(ctx, grant, fmt.Sprintf("src/f%03d.txt", index), []byte("f\n")))
	}
	r.poke()

	require.Eventually(t, r.workspaceHolds(last, "f\n"), 2*eventually, tick)
	r.running()
	require.Eventually(t, r.workspaceHolds("src/x.txt", "second\n"), eventually, tick)
	require.Empty(t, r.evidence.details(model.AttemptEvidenceOverwritten), "a stored change was reported as lost")
	require.Empty(t, r.environments.snapshot().SyncPaths)
}

// A harvest that recorded a lost change and then lost its host while
// confirming a stored batch keeps what it decided across the reconnect, so
// the lost change is recorded once, not again when the machine serves the
// unacknowledged observations a second time.
func TestOwnerKeepsAHarvestAcrossAHostDrop(t *testing.T) {
	t.Parallel()
	var drop atomic.Bool
	r := newRig(t, environment.OwnerTiming{ObserveWait: time.Second, HarvestQuiet: 300 * time.Millisecond, HarvestMax: time.Second,
		Idle: 50 * time.Millisecond, Retry: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond, HostLossLimit: time.Minute},
		func(hosts environment.Hosts) environment.Hosts { return droppingHosts{Hosts: hosts, drop: &drop} })
	r.running()
	ctx, grant := t.Context(), r.grant()
	drop.Store(true)
	// The guest's edit loses to the editor's; the new directory is stored,
	// but confirming it finds the host gone. The stored change is a
	// directory because a guest file can be observed half written, as a
	// create and then a write, and the harvest stores such a file from the
	// write without confirming it, so the drop would never come.
	require.NoError(t, r.host.WriteGuest(ctx, grant, "src/main.py", []byte("guest\n")))
	require.NoError(t, r.host.MkdirGuest(ctx, grant, "src/other"))
	r.workspace.edit("src/main.py", "editor\n")
	r.poke()
	require.Eventually(t, func() bool { return r.workspace.directory("src/other") }, eventually, tick)
	require.Eventually(t, func() bool { return !drop.Load() }, eventually, tick, "the confirmation never failed")
	require.NoError(t, r.host.WriteGuest(ctx, grant, "src/later.txt", []byte("later\n")))
	r.poke()
	require.Eventually(t, r.workspaceHolds("src/later.txt", "later\n"), eventually, tick)
	r.running()
	require.Len(t, r.evidence.details(model.AttemptEvidenceOverwritten), 1, "the lost change is recorded once")
}

// droppingHosts' machines fail one observation confirmation as if the host
// dropped, once drop is set.
type droppingHosts struct {
	environment.Hosts
	drop *atomic.Bool
}

func (h droppingHosts) Ensure(ctx context.Context, grant environment.GrantRef, spec environment.MachineSpec) (environment.Machine, error) {
	machine, err := h.Hosts.Ensure(ctx, grant, spec)
	if err != nil {
		return nil, err
	}
	return droppingMachine{Machine: machine, drop: h.drop}, nil
}

type droppingMachine struct {
	environment.Machine
	drop *atomic.Bool
}

func (m droppingMachine) ConfirmObservation(ctx context.Context, fence environment.Fence, hostSequence uint64,
	mutation environment.ProjectionMutation,
) error {
	if m.drop.CompareAndSwap(true, false) {
		return environment.ErrHostUnavailable
	}
	return m.Machine.ConfirmObservation(ctx, fence, hostSequence, mutation)
}

func TestOwnerLetsTheJournalWinAConflict(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{ObserveWait: time.Second, HarvestQuiet: 300 * time.Millisecond, HarvestMax: time.Second,
		Idle: 50 * time.Millisecond, Retry: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond})
	r.running()
	// The guest and the editor change the same file; the editor's change
	// reaches the journal first.
	require.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/main.py", []byte("guest\n")))
	r.workspace.edit("src/main.py", "editor\n")
	r.poke()
	require.Eventually(t, func() bool { return len(r.evidence.details(model.AttemptEvidenceOverwritten)) == 1 }, eventually, tick)
	overwritten := r.evidence.details(model.AttemptEvidenceOverwritten)[0]
	require.EqualValues(t, 1, overwritten["overwritten"])
	held, _ := r.workspace.file("src/main.py")
	require.Equal(t, "editor\n", held, "journal order wins")
	// The journal's version replaces the guest's in place: the machine is
	// kept.
	require.Eventually(t, func() bool { return r.guest("src/main.py") == "editor\n" }, eventually, tick)
	r.running()
	require.Zero(t, r.environments.snapshot().Incarnation)
	require.Zero(t, r.evidence.gaps("environment_restarted"))
	require.Len(t, r.evidence.details(model.AttemptEvidenceOverwritten), 1, "the lost change is recorded once")
	require.Equal(t, []model.AttemptEnvironmentSyncPath{{Path: "src/main.py", Status: model.AttemptEnvironmentPathRefused,
		Reason: "exam.attempt.workspace.content_conflict"}}, r.environments.snapshot().SyncPaths, "the lost path is refused")

	// The machine goes on syncing both ways.
	require.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/main.py", []byte("guest again\n")))
	require.Eventually(t, r.workspaceHolds("src/main.py", "guest again\n"), eventually, tick)
	require.Eventually(t, func() bool { return len(r.environments.snapshot().SyncPaths) == 0 }, eventually, tick,
		"a later stored change syncs the path again")
}

func TestOwnerGivesANewWorkspaceTheDefaultIgnoreFile(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	r.running()
	held, ok := r.workspace.file(environment.IgnoreFile)
	require.True(t, ok, "the Workspace has the default ignore file")
	require.Equal(t, string(environment.DefaultIgnoreFile()), held)
	require.Equal(t, []model.AttemptWorkspaceAuthor{model.NewEnvironmentWorkspaceAuthor(0, "")}, r.workspace.authors(environment.IgnoreFile))
	require.Equal(t, held, r.guest(environment.IgnoreFile), "the machine holds it")

	// A new incarnation never writes it again, even once the candidate
	// deleted it.
	r.workspace.mu.Lock()
	item := r.workspace.byPath(environment.IgnoreFile)
	r.workspace.commit(model.AttemptWorkspaceJournalEntry{EntryID: item.id, EntryKind: item.kind,
		Operation: model.AttemptWorkspaceMutationDeleteEntry, OldPath: item.path,
		Author: model.NewCandidateWorkspaceAuthor(model.NewAttemptConnectionID())}, nil)
	r.workspace.mu.Unlock()
	r.poke()
	r.running()
	require.True(t, r.host.Lose(r.grant()))
	require.Eventually(t, func() bool {
		row := r.environments.snapshot()
		return row.Incarnation == 1 && row.State == model.AttemptEnvironmentRunning && row.ProjectionCursor == r.workspace.cursor()
	}, eventually, tick)
	_, ok = r.workspace.file(environment.IgnoreFile)
	require.False(t, ok, "the candidate's deletion stands")
}

func TestOwnerKeepsTheStartersIgnoreFile(t *testing.T) {
	t.Parallel()
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		r.workspace.edit(environment.IgnoreFile, "secret/\n")
	})
	r.running()
	held, _ := r.workspace.file(environment.IgnoreFile)
	require.Equal(t, "secret/\n", held, "a Workspace's own ignore file is never replaced")
	require.Len(t, r.workspace.authors(environment.IgnoreFile), 1)
}

func TestOwnerSignalsACompletedSettle(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	r.running()
	require.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/last.txt", []byte("last")))
	r.environments.mu.Lock()
	r.environments.row.SettleRequested++
	r.environments.row.SettleRequestedAt = time.Now()
	r.environments.row.Revision++
	r.environments.mu.Unlock()
	r.poke()
	select {
	case <-r.settled:
	case <-time.After(eventually):
		t.Fatal("the owner never signaled the settle's waiter on this node")
	}
	require.Eventually(t, func() bool { return len(r.peers.sent(settledEvent)) == 1 }, eventually, tick)
	require.Equal(t, []string{r.attemptID.String()}, r.peers.sent(settledEvent),
		"the peers are told once, naming the Attempt")
	row := r.environments.snapshot()
	require.Equal(t, row.SettleRequested, row.SettleCompleted, "the signal follows the recorded completion")
	held, _ := r.workspace.file("src/last.txt")
	require.Equal(t, "last", held, "the settle harvested the guest's last change")
}

func TestOwnerTakeoverDrainsBeforeClosingSettle(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	r.running()
	r.cancel()
	require.NoError(t, <-r.done)
	require.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/unobserved", []byte("last")))
	r.environments.mu.Lock()
	r.environments.row.Desired = model.AttemptEnvironmentDesiredFrozen
	r.environments.row.SettleRequested++
	r.environments.row.SettleRequestedAt = time.Now()
	r.environments.row.Revision++
	r.environments.mu.Unlock()

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		r.done <- r.newOwner(r.attemptID).Run(ctx, store.AttemptRuntimeLease{
			AttemptID: r.attemptID, NodeID: "node-b", Fence: 8, ExpiresAt: time.Now().Add(time.Minute),
		}, r.wake)
	}()
	defer func() { cancel(); require.NoError(t, <-r.done) }()
	select {
	case <-r.settled:
	case <-time.After(eventually):
		t.Fatal("the successor did not settle the inherited machine")
	}
	require.True(t, r.workspaceHolds("src/unobserved", "last")(), "the workspace must contain the last guest edit before signaling")
}

// hookedHosts runs a test's hook at a point of the owner's work that others
// can otherwise only race with. Each hook runs once, when it is armed.
type hookedHosts struct {
	environment.Hosts
	// refuse is the next placement's failure.
	refuse atomic.Pointer[error]
	// placed runs once a new machine exists and before it is recorded.
	placed atomic.Pointer[func()]
	// drained runs after a round has read what the guest changed and before
	// it records how far it got.
	drained atomic.Pointer[func()]
}

func (h *hookedHosts) Ensure(ctx context.Context, grant environment.GrantRef, spec environment.MachineSpec) (environment.Machine, error) {
	if refusal := h.refuse.Swap(nil); refusal != nil {
		return nil, *refusal
	}
	machine, err := h.Hosts.Ensure(ctx, grant, spec)
	if err != nil {
		return nil, err
	}
	if placed := h.placed.Swap(nil); placed != nil {
		(*placed)()
	}
	return &hookedMachine{Machine: machine, hosts: h}, nil
}

type hookedMachine struct {
	environment.Machine
	hosts *hookedHosts
}

func (m *hookedMachine) ObserveProcesses(ctx context.Context, fence environment.Fence, after uint64, limit int) (environment.ProcessPage, error) {
	if drained := m.hosts.drained.Swap(nil); drained != nil {
		(*drained)()
	}
	return m.Machine.ObserveProcesses(ctx, fence, after, limit)
}

// requestSettle asks for one more settle as the store does, so the owner's row
// is out of date.
func (f *environmentsFake) requestSettle() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.row.SettleRequested++
	f.row.SettleRequestedAt = time.Now()
	f.row.Revision++
}

// A settle asked for while another one drains the machine was asked for after
// the drain had read it, so it needs a drain of its own.
func TestOwnerDrainsAgainForASettleAskedDuringADrain(t *testing.T) {
	t.Parallel()
	hosts := &hookedHosts{}
	r := newRig(t, environment.OwnerTiming{}, func(inner environment.Hosts) environment.Hosts {
		hosts.Hosts = inner
		return hosts
	})
	r.running()
	r.cancel()
	require.NoError(t, <-r.done)

	require.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/first", []byte("first")))
	r.environments.requestSettle()
	hosts.drained.Store(new(func() {
		assert.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/second", []byte("second")))
		r.environments.requestSettle()
	}))
	held := make(chan bool, 1)
	r.environments.mu.Lock()
	r.environments.onSave = func(row model.AttemptEnvironment) {
		if row.SettleCompleted == 2 {
			select {
			case held <- r.workspaceHolds("src/second", "second")():
			default:
			}
		}
	}
	r.environments.mu.Unlock()

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		r.done <- r.newOwner(r.attemptID).Run(ctx, store.AttemptRuntimeLease{
			AttemptID: r.attemptID, NodeID: "node-b", Fence: 8, ExpiresAt: time.Now().Add(time.Minute),
		}, r.wake)
	}()
	defer func() { cancel(); require.NoError(t, <-r.done) }()
	select {
	case complete := <-held:
		require.True(t, complete, "the second settle was recorded complete without what the guest wrote before it")
	case <-time.After(eventually):
		t.Fatal("the second settle never completed")
	}
}

// A host that fails for another reason than being full is reported, and the
// candidate gets a machine once it works again.
func TestOwnerReportsAHostThatCannotPlaceTheMachine(t *testing.T) {
	t.Parallel()
	hosts := &hookedHosts{}
	fault := errors.New("no space left for the machine's image")
	hosts.refuse.Store(&fault)
	r := newRig(t, environment.OwnerTiming{}, func(inner environment.Hosts) environment.Hosts {
		hosts.Hosts = inner
		return hosts
	})
	r.running()
	r.mu.Lock()
	defer r.mu.Unlock()
	require.ErrorIs(t, errors.Join(r.reports...), fault)
}

func TestOwnerJournalsAChangeByTheProcessThatWroteIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	ctx := t.Context()
	r.running()
	grant := r.grant()
	env, err := r.host.Ensure(ctx, execenv.Spec{ID: grant, Image: "python", Network: execenv.NetworkNone,
		Resources:   execenv.Resources{CPUMillis: 1000, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		IdleTimeout: 10 * time.Minute, IdleAction: execenv.IdleSuspend})
	require.NoError(t, err)
	row := r.environments.snapshot()
	fence := execenv.ProjectionFence{ExecutionGrantID: grant, EnvironmentEpoch: row.Epoch,
		FenceRevision: uint64(row.ControlFence)} //nolint:gosec // G115: fences are never negative.
	_, err = env.Start(ctx, fence, execenv.ProcessSpec{Tag: "terminal:1", PTY: &execenv.Window{Cols: 80, Rows: 24}})
	require.NoError(t, err)
	_, err = env.WriteInput(ctx, fence, "terminal:1", 0, []byte("echo hi > src/tagged.txt\n"))
	require.NoError(t, err)
	// A change by no started process is the incarnation's alone, and never
	// shares a batch with the terminal's.
	require.NoError(t, r.host.WriteGuest(ctx, grant, "src/plain.txt", []byte("plain")))
	require.Eventually(t, r.workspaceHolds("src/tagged.txt", "hi\n"), eventually, tick)
	require.Eventually(t, r.workspaceHolds("src/plain.txt", "plain"), eventually, tick)
	// A write the guest reports as a create and a write may be harvested
	// as two changes, each by the same writer.
	requireAuthoredBy(t, r.workspace.authors("src/tagged.txt"), model.NewEnvironmentWorkspaceAuthor(0, "terminal:1"))
	requireAuthoredBy(t, r.workspace.authors("src/plain.txt"), model.NewEnvironmentWorkspaceAuthor(0, ""))
}

func requireAuthoredBy(t *testing.T, authors []model.AttemptWorkspaceAuthor, author model.AttemptWorkspaceAuthor) {
	t.Helper()
	require.NotEmpty(t, authors)
	for _, got := range authors {
		require.Equal(t, author, got)
	}
}

func TestNewOwnersRefusesMissingDependencies(t *testing.T) {
	t.Parallel()
	_, err := environment.NewOwners(environment.OwnerDependencies{})
	require.Error(t, err)
}

func TestOwnerReplacesTheMachineAManagerNamed(t *testing.T) {
	t.Parallel()
	r := newRig(t, environment.OwnerTiming{})
	r.running()
	old := r.grant()
	r.environments.mu.Lock()
	r.environments.row.ReplaceBefore = r.environments.row.Incarnation + 1
	r.environments.row.Revision++
	r.environments.mu.Unlock()
	r.poke()
	require.Eventually(t, func() bool {
		row := r.environments.snapshot()
		return row.Incarnation == 1 && !row.ReplacePending() && row.State == model.AttemptEnvironmentRunning &&
			row.ProjectionCursor == r.workspace.cursor()
	}, eventually, tick, "the owner builds a new machine from the Workspace")
	require.NotEqual(t, old, r.grant())
	require.Equal(t, "print(1)\n", r.guest("src/main.py"))
	require.Equal(t, 1, r.evidence.gaps("environment_restarted"), "the replacement is recorded as a restart")
}

func TestOwnerWakesOnGuestChangesWithoutPolling(t *testing.T) {
	t.Parallel()
	// No backstop fires within the test: only the long-polled observation
	// can bring the guest's change in.
	r := newRig(t, environment.OwnerTiming{HarvestQuiet: 10 * time.Millisecond, HarvestMax: 40 * time.Millisecond,
		Idle: time.Hour, Retry: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond})
	r.running()
	require.NoError(t, r.host.WriteGuest(t.Context(), r.grant(), "src/woke.txt", []byte("woke")))
	require.Eventually(t, r.workspaceHolds("src/woke.txt", "woke"), eventually, tick)
	r.workspace.edit("src/main.py", "print(4)\n")
	r.poke()
	require.Eventually(t, func() bool { return r.guest("src/main.py") == "print(4)\n" }, eventually, tick)
}

// toldHosts reports the machine states a test tells it in place of the
// host's own watch: the in-memory host suspends only after an idle window
// longer than a test.
type toldHosts struct {
	environment.Hosts
	states chan environment.GrantState
}

func (h toldHosts) WatchGrant(context.Context, environment.GrantRef) (environment.GrantWatch, error) {
	return toldWatch(h.states), nil
}

type toldWatch chan environment.GrantState

func (w toldWatch) Next(ctx context.Context) (environment.GrantState, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case state := <-w:
		return state, nil
	}
}

func (toldWatch) Close() error { return nil }

type heldOwnerLeaseFixture struct {
	store.AttemptRuntimeLeaseStore
	id       model.ExamAttemptID
	claimed  sync.Once
	renewed  chan struct{}
	released chan store.AttemptRuntimeLease
}

func (f *heldOwnerLeaseFixture) ClaimAvailable(_ context.Context, input *store.AttemptRuntimeLeaseAvailableClaim) ([]store.AttemptRuntimeLease, error) {
	var leases []store.AttemptRuntimeLease
	f.claimed.Do(func() {
		leases = []store.AttemptRuntimeLease{{AttemptID: f.id, NodeID: input.NodeID, Fence: 7,
			ExpiresAt: time.Now().Add(input.Lifetime)}}
	})
	return leases, nil
}

// Claim finds the lease held elsewhere: the runtime claims again only
// after the owner stopped, which the test reports by itself.
func (*heldOwnerLeaseFixture) Claim(context.Context, *store.AttemptRuntimeLeaseClaim) (*store.AttemptRuntimeLease, error) {
	return nil, nil
}

func (f *heldOwnerLeaseFixture) Renew(_ context.Context, input *store.AttemptRuntimeLeaseRenewal) (*store.AttemptRuntimeLease, error) {
	lease := input.Lease
	lease.ExpiresAt = time.Now().Add(input.Lifetime)
	select {
	case f.renewed <- struct{}{}:
	default:
	}
	return &lease, nil
}

func (f *heldOwnerLeaseFixture) Release(_ context.Context, input *store.AttemptRuntimeLeaseRelease) error {
	f.released <- input.Lease
	return nil
}

func TestOwnerRecordsASuspendedMachineAndThawsIt(t *testing.T) {
	t.Parallel()
	states := make(chan environment.GrantState)
	const interval = 50 * time.Millisecond
	const bound = 2 * time.Second
	r := newPreparedRig(t, environment.OwnerTiming{ReconcileInterval: interval}, func(r *rig) {
		r.runtimeLeases = &heldOwnerLeaseFixture{
			id: r.attemptID, renewed: make(chan struct{}, 1), released: make(chan store.AttemptRuntimeLease, 1),
		}
	}, func(hosts environment.Hosts) environment.Hosts {
		return toldHosts{Hosts: hosts, states: states}
	})
	ctx := t.Context()
	r.running()
	r.environments.desire(model.AttemptEnvironmentDesiredFrozen)
	r.poke()
	require.Eventually(t, func() bool { return r.environments.snapshot().State == model.AttemptEnvironmentFrozen }, eventually, tick)

	// The host saves the frozen machine once it has been idle.
	select {
	case states <- environment.GrantSuspended:
	case <-time.After(eventually):
		t.Fatal("the owner stopped watching its machine")
	}
	require.Eventually(t, func() bool { return r.environments.snapshot().State == model.AttemptEnvironmentSuspended }, eventually, tick)

	// Lose the resume wake and fail the first read even as the unchanged
	// grant keeps notifying the owner.
	readErr := errors.New("temporary environment read error")
	r.environments.mu.Lock()
	r.environments.row.Desired = model.AttemptEnvironmentDesiredRunning
	r.environments.row.Revision++
	r.environments.readErr = readErr
	r.environments.mu.Unlock()
	noiseCtx, stopNoise := context.WithCancel(ctx)
	noiseDone := make(chan struct{})
	go func() {
		defer close(noiseDone)
		for {
			select {
			case <-noiseCtx.Done():
				return
			case states <- environment.GrantSuspended:
			}
		}
	}()
	defer func() { stopNoise(); <-noiseDone }()
	require.Eventually(t, func() bool {
		return r.environments.snapshot().State == model.AttemptEnvironmentRunning
	}, bound, tick, "the owner thaws without a wake")
	require.True(t, r.runtime.Holds(r.attemptID))
	r.mu.Lock()
	reports := slices.Clone(r.reports)
	r.mu.Unlock()
	require.Contains(t, reports, readErr)
	select {
	case <-r.runtimeLeases.renewed:
	case <-time.After(bound):
		t.Fatal("the held lease was not renewed")
	}
	grants, err := r.host.ListGrants(ctx)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, execenv.GrantRunning, grants[0].State)
	require.Zero(t, r.environments.snapshot().Incarnation)
	require.NoError(t, r.host.WriteGuest(ctx, r.grant(), "src/after.txt", []byte("after")))
	require.Eventually(t, r.workspaceHolds("src/after.txt", "after"), eventually, tick)

	r.environments.desire(model.AttemptEnvironmentDesiredEnded)
	select {
	case lease := <-r.runtimeLeases.released:
		require.EqualValues(t, 7, lease.Fence)
	case <-time.After(bound):
		t.Fatal("the owner did not release its lease after a missed termination wake")
	}
	final := r.environments.snapshot()
	require.True(t, final.Done())
	require.False(t, r.runtime.Holds(r.attemptID))
	grants, err = r.host.ListGrants(ctx)
	require.NoError(t, err)
	for _, grant := range grants {
		require.Equal(t, execenv.GrantRevoked, grant.State)
	}
}

func TestOwnerReportsThePathsItDidNotStore(t *testing.T) {
	t.Parallel()
	r := newPreparedRig(t, environment.OwnerTiming{ObserveWait: time.Second, HarvestQuiet: 300 * time.Millisecond, HarvestMax: time.Second,
		Idle: 50 * time.Millisecond, Retry: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond}, func(r *rig) {
		r.workspace.edit(environment.IgnoreFile, "")
	})
	ctx := t.Context()
	r.running()
	// The guest writes a file; before it is harvested, the candidate's
	// ignore file comes to name it.
	require.NoError(t, r.host.WriteGuest(ctx, r.grant(), "a.o", []byte("object")))
	r.workspace.edit(environment.IgnoreFile, "*.o\n")
	r.poke()
	ignored := []model.AttemptEnvironmentSyncPath{{Path: "a.o", Status: model.AttemptEnvironmentPathIgnored,
		Reason: model.AttemptEnvironmentIgnoredByFile}}
	require.Eventually(t, func() bool { return slices.Equal(ignored, r.environments.snapshot().SyncPaths) }, eventually, tick,
		"the path is ignored by the Workspace's ignore file")
	_, held := r.workspace.file("a.o")
	require.False(t, held)

	// A path the guest removes has no status left.
	require.NoError(t, r.host.RemoveGuest(ctx, r.grant(), "a.o"))
	require.Eventually(t, func() bool { return len(r.environments.snapshot().SyncPaths) == 0 }, eventually, tick)
}

type unavailablePlacement struct{ environment.Hosts }

func (unavailablePlacement) Reports(context.Context) []environment.HostReport {
	return nil
}

func TestOwnerCompletesSettleWithoutPlacement(t *testing.T) {
	t.Parallel()
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		r.environments.row.SettleRequested++
		r.environments.row.SettleRequestedAt = time.Now()
	}, func(hosts environment.Hosts) environment.Hosts { return unavailablePlacement{hosts} })

	select {
	case <-r.settled:
	case <-time.After(eventually):
		t.Fatal("the owner waited to place a machine before completing the settle")
	}
	row := r.environments.snapshot()
	require.Empty(t, row.GrantID)
	require.EqualValues(t, 1, row.SettleCompleted)
}
