// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package executionhost

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/execenv"
	"github.com/sudosylabs/execenv/memory"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
)

func memoryHosts(t *testing.T, allowUnisolated bool) (*Hosts, *memory.Host, *int) {
	t.Helper()
	host, err := memory.New(memory.Config{Images: []execenv.Image{"python"}, WorkDir: t.TempDir()})
	require.NoError(t, err)
	dials := 0
	hosts, err := New(Config{
		Hosts: []config.ExecutionHost{{Name: "exec-a"}},
		Dial: func(context.Context, config.ExecutionHost) (execenv.Host, error) {
			dials++
			return host, nil
		},
		AllowUnisolated: allowUnisolated,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = hosts.Close() })
	return hosts, host, &dials
}

// testGrantA and testGrantB name the test machine on each host.
var (
	testGrantA = environment.GrantRef{Host: "exec-a", GrantID: "attempt.0"}
	testGrantB = environment.GrantRef{Host: "exec-b", GrantID: "attempt.0"}
)

var testSpec = environment.MachineSpec{
	Image: "python", Network: model.EnvironmentNetworkNone,
	Resources: model.EnvironmentResources{CPUMillis: 1000, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
}

func TestGrantInventoryRequiresCurrentConfiguredEndpoint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hosts, _, _ := memoryHosts(t, true)
	_, err := hosts.Ensure(ctx, testGrantA, testSpec)
	require.NoError(t, err)
	report := hosts.Reports(ctx)[0]
	ids, err := hosts.ListGrants(ctx, report)
	require.NoError(t, err)
	require.Equal(t, []string{testGrantA.GrantID}, ids)
	unknown := report
	unknown.Name = "other"
	_, err = hosts.ListGrants(ctx, unknown)
	require.ErrorIs(t, err, environment.ErrHostUnavailable)
	report.Revision++
	_, err = hosts.ListGrants(ctx, report)
	require.ErrorIs(t, err, environment.ErrHostUnavailable)
}

func TestHostsReportPlaceAndTranslate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hosts, host, dials := memoryHosts(t, true)
	require.Zero(t, *dials, "nothing is dialed before a host is used")

	reports := hosts.Reports(ctx)
	require.Len(t, reports, 1)
	require.Equal(t, "exec-a", reports[0].Name)
	require.True(t, reports[0].Offers("python", model.EnvironmentNetworkNone, testSpec.Resources))
	require.False(t, reports[0].Offers("node", model.EnvironmentNetworkNone, testSpec.Resources), "an image the host lacks")
	hosts.Reports(ctx)
	require.Equal(t, 1, *dials, "one client per host")

	machine, err := hosts.Ensure(ctx, testGrantA, testSpec)
	require.NoError(t, err)
	require.Equal(t, "attempt.0", machine.GrantID())
	again, err := hosts.Ensure(ctx, testGrantA, testSpec)
	require.NoError(t, err)
	require.Equal(t, machine.Epoch(), again.Epoch(), "ensure is idempotent")
	other := testSpec
	other.Image = "node"
	_, err = hosts.Ensure(ctx, testGrantA, other)
	require.ErrorIs(t, err, environment.ErrMachineConflict, "another spec under the same grant")
	_, err = hosts.Ensure(ctx, testGrantB, testSpec)
	require.ErrorIs(t, err, environment.ErrHostUnavailable, "an unknown host")

	fence := environment.Fence{GrantID: machine.GrantID(), Epoch: machine.Epoch(), Revision: 1}
	receipt, err := machine.Control(ctx, fence, environment.ControlRunning)
	require.NoError(t, err)
	require.True(t, receipt.Confirmed)
	require.Equal(t, fence, receipt.Fence)
	_, err = machine.Observe(ctx, environment.ObserveRequest{
		Fence: environment.Fence{GrantID: machine.GrantID(), Epoch: machine.Epoch(), Revision: 0}, Limit: 1})
	require.Error(t, err, "a call outside the fence is refused")

	content, err := machine.UploadContent(ctx, fence, strings.NewReader("print(1)\n"))
	require.NoError(t, err)
	mainID := model.NewAttemptWorkspaceEntryID()
	_, err = machine.InitializeProjection(ctx, environment.ProjectionInit{
		Fence: fence, MutationID: "init", Cursor: 1, IgnoreFile: ".proctorignore", IgnoreFallback: []string{"build/"},
		Entries: []environment.ProjectionEntry{{EntryID: mainID, Kind: model.StarterWorkspaceEntryFile, Path: "main.py",
			Version: "v1", Content: &content}},
	})
	require.NoError(t, err)
	body, err := host.ReadGuest(ctx, "attempt.0", "main.py")
	require.NoError(t, err)
	require.Equal(t, "print(1)\n", string(body))

	require.NoError(t, host.WriteGuest(ctx, "attempt.0", "out.txt", []byte("hello")))
	page, err := machine.Observe(ctx, environment.ObserveRequest{Fence: fence, Limit: 16, Wait: time.Second})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	observed := page.Observations[0]
	require.Equal(t, environment.ObserveCreateFile, observed.Operation)
	require.Equal(t, "out.txt", observed.Path)
	reader, err := machine.OpenObservedContent(ctx, fence, *observed.Content)
	require.NoError(t, err)
	read, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	require.Equal(t, "hello", string(read))
	require.NoError(t, machine.AcknowledgeObservations(ctx, fence, observed.HostSequence))
	page, err = machine.Observe(ctx, environment.ObserveRequest{Fence: fence, After: observed.HostSequence, Limit: 16,
		Wait: 20 * time.Millisecond})
	require.NoError(t, err, "a wait that passes is not an error")
	require.Empty(t, page.Observations)

	// The journal overwrites a guest change nobody confirmed, in place.
	require.NoError(t, host.WriteGuest(ctx, "attempt.0", "main.py", []byte("guest\n")))
	page, err = machine.Observe(ctx, environment.ObserveRequest{Fence: fence, After: observed.HostSequence, Limit: 16})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	lost := page.Observations[0]
	require.Empty(t, lost.ProcessTag, "a test hook writes under no process")
	journal, err := machine.UploadContent(ctx, fence, strings.NewReader("journal\n"))
	require.NoError(t, err)
	mutation := environment.ProjectionMutation{Cursor: 2, EntryID: mainID, Operation: environment.ProjectionWrite,
		Kind: model.StarterWorkspaceEntryFile, Path: "main.py", ExpectedVersion: "v1", ResultingVersion: "v2", Content: &journal}
	_, err = machine.ApplyProjection(ctx, environment.ProjectionApply{Fence: fence, MutationID: "j1", From: 1, Through: 2,
		ExpectedHostCursor: page.HostCursor, Mutations: []environment.ProjectionMutation{mutation}})
	require.ErrorIs(t, err, environment.ErrMachineConflict, "a plain projection is refused over the guest's change")
	mutation.Overwrite = true
	applied, err := machine.ApplyProjection(ctx, environment.ProjectionApply{Fence: fence, MutationID: "j2", From: 1, Through: 2,
		ExpectedHostCursor: page.HostCursor, Mutations: []environment.ProjectionMutation{mutation}})
	require.NoError(t, err)
	require.Equal(t, []uint64{lost.HostSequence}, applied.Discarded)
	body, err = host.ReadGuest(ctx, "attempt.0", "main.py")
	require.NoError(t, err)
	require.Equal(t, "journal\n", string(body))
	page, err = machine.Observe(ctx, environment.ObserveRequest{Fence: fence, After: observed.HostSequence, Limit: 16})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	require.EqualValues(t, 2, page.Observations[0].DiscardedBy)
	require.NoError(t, machine.AcknowledgeObservations(ctx, fence, lost.HostSequence))

	processes, err := machine.ObserveProcesses(ctx, fence, 0, environment.MaxProcessPage)
	require.NoError(t, err)
	require.Empty(t, processes.Events)

	watch, err := hosts.WatchGrant(ctx, environment.GrantRef{Host: "exec-a", GrantID: machine.GrantID()})
	require.NoError(t, err)
	state, err := watch.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, environment.GrantRunning, state)

	require.True(t, host.Lose("attempt.0"))
	_, err = machine.Observe(ctx, environment.ObserveRequest{Fence: fence, After: lost.HostSequence, Limit: 16})
	require.ErrorIs(t, err, environment.ErrMachineLost)
	for {
		state, err = watch.Next(ctx)
		require.NoError(t, err)
		if state == environment.GrantLost {
			break
		}
	}
	require.NoError(t, watch.Close())
	_, err = hosts.Ensure(ctx, testGrantA, testSpec)
	require.ErrorIs(t, err, environment.ErrMachineLost, "a lost grant stays lost until revoked")
	require.NoError(t, hosts.Revoke(ctx, testGrantA))
	fresh, err := hosts.Ensure(ctx, testGrantA, testSpec)
	require.NoError(t, err)
	require.NotEqual(t, machine.Epoch(), fresh.Epoch())
}

func TestHostsRefuseAnUnisolatedHostInProduction(t *testing.T) {
	t.Parallel()
	hosts, _, _ := memoryHosts(t, false)
	require.Empty(t, hosts.Reports(t.Context()), "a host that shares the kernel is never offered")
	_, err := hosts.Ensure(t.Context(), testGrantA, testSpec)
	require.ErrorIs(t, err, environment.ErrHostUnavailable)
}

func TestHostsKeepExecenvDetailOutOfErrors(t *testing.T) {
	t.Parallel()
	err := translate("ensure", execenv.Error("ensure", &execenv.CapacityError{Resource: execenv.ResourceMemory, Requested: 1, Free: 0}))
	require.ErrorIs(t, err, environment.ErrHostCapacity)
	require.NotContains(t, err.Error(), "memory")
	require.NotErrorIs(t, err, execenv.ErrCapacity, "no execenv error leaves the adapter")
}

func TestIgnoreRulesFollowTheWorkspaceCopy(t *testing.T) {
	t.Parallel()
	hosts, _, _ := memoryHosts(t, true)
	rules, err := hosts.IgnoreRules(".proctorignore", []string{"build/"})
	require.NoError(t, err)
	fallback := rules.Policy(nil, false)
	require.False(t, fallback.Observed("build", true))
	require.True(t, fallback.Observed("main.py", false))
	own := rules.Policy([]byte("*.log\n"), true)
	require.True(t, own.Observed("build", true), "the Workspace's own copy replaces the defaults")
	require.False(t, own.Observed("run.log", false))
	require.True(t, own.Observed(".proctorignore", false), "the ignore file always syncs")
	_, err = New(Config{Hosts: []config.ExecutionHost{{Name: "a"}, {Name: "a"}}})
	require.Error(t, err, "a host name is configured once")
}

func TestRemovedExecutionHostDrainsExistingMachine(t *testing.T) {
	hosts, _, _ := memoryHosts(t, true)
	ctx := t.Context()
	spec := testSpec
	spec.NewPlacement = true
	running, err := hosts.Ensure(ctx, testGrantA, spec)
	require.NoError(t, err)
	require.NoError(t, hosts.Apply(1, []config.ExecutionHost{{Name: "exec-b"}}))
	reports := hosts.Reports(ctx)
	require.Len(t, reports, 1)
	require.Equal(t, "exec-b", reports[0].Name)
	_, err = hosts.Ensure(ctx, environment.GrantRef{Host: "exec-a", GrantID: "attempt.1"}, spec)
	require.ErrorIs(t, err, environment.ErrHostUnavailable)
	existing, err := hosts.Ensure(ctx, testGrantA, testSpec)
	require.NoError(t, err)
	require.Equal(t, running.Epoch(), existing.Epoch())
	fresh := environment.GrantRef{Host: "exec-b", GrantID: "attempt.1", Revision: reports[0].Revision}
	_, err = hosts.Ensure(ctx, fresh, spec)
	require.NoError(t, err)
	require.NoError(t, hosts.Apply(2, nil))
	require.Empty(t, hosts.Reports(ctx))
	_, err = hosts.Ensure(ctx, fresh, testSpec)
	require.NoError(t, err)
}

func TestAdoptingNodeUsesGrantHostRevisionAfterReconfiguration(t *testing.T) {
	old, err := memory.New(memory.Config{Images: []execenv.Image{"python"}, WorkDir: t.TempDir()})
	require.NoError(t, err)
	replacement, err := memory.New(memory.Config{Images: []execenv.Image{"python"}, WorkDir: t.TempDir()})
	require.NoError(t, err)
	earlier := []config.ExecutionHost{{Name: "campus", Address: "old"}}
	current := []config.ExecutionHost{{Name: "campus", Address: "new"}}
	calls := map[string]int{}
	dial := func(_ context.Context, c config.ExecutionHost) (execenv.Host, error) {
		calls[c.Address]++
		if c.Address == "old" {
			return old, nil
		}
		return replacement, nil
	}
	cfg := Config{Hosts: earlier, Revision: 3, Dial: dial, AllowUnisolated: true}
	first, err := New(cfg)
	require.NoError(t, err)
	defer first.Close()
	grant := environment.GrantRef{Revision: 3, Host: "campus", GrantID: "attempt.0"}
	original, err := first.Ensure(t.Context(), grant, testSpec)
	require.NoError(t, err)
	cfg.Hosts = current
	cfg.Revision = 4
	cfg.History = func(_ context.Context, rev int64) ([]config.ExecutionHost, error) {
		require.Equal(t, int64(3), rev)
		return earlier, nil
	}
	peer, err := New(cfg)
	require.NoError(t, err)
	defer peer.Close()
	adopted, err := peer.Ensure(t.Context(), grant, testSpec)
	require.NoError(t, err)
	require.Equal(t, original.Epoch(), adopted.Epoch())
	require.Zero(t, calls["new"])
	grant.Revision = 4
	grant.GrantID = "attempt.1"
	_, err = peer.Ensure(t.Context(), grant, testSpec)
	require.NoError(t, err)
	require.Equal(t, 1, calls["new"])
}

type countedClient struct {
	execenv.Host
	closed chan struct{}
}

func (c *countedClient) Close() error { close(c.closed); return nil }

func TestHostClientsSharedUntilLastOwnerFinishes(t *testing.T) {
	backend, err := memory.New(memory.Config{Images: []execenv.Image{"python"}, WorkDir: t.TempDir()})
	require.NoError(t, err)
	cfg := []config.ExecutionHost{{Name: "exec-a", Token: "one"}}
	var clients []*countedClient
	hosts, err := New(Config{Hosts: cfg, AllowUnisolated: true, Dial: func(context.Context, config.ExecutionHost) (execenv.Host, error) {
		c := &countedClient{Host: backend, closed: make(chan struct{})}
		clients = append(clients, c)
		return c, nil
	}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = hosts.Close() })
	owner, stop := context.WithCancel(t.Context())
	defer stop()
	_, err = hosts.Ensure(owner, testGrantA, testSpec)
	require.NoError(t, err)
	for revision := int64(1); revision <= 5; revision++ {
		require.NoError(t, hosts.Apply(revision, cfg))
		require.Len(t, hosts.Reports(t.Context()), 1)
	}
	require.Len(t, clients, 1, "owner-only revisions retain the host connection")
	require.NoError(t, hosts.Apply(6, nil))
	select {
	case <-clients[0].closed:
		t.Fatal("closed an owned machine's connection")
	default:
	}
	stop()
	select {
	case <-clients[0].closed:
	case <-time.After(time.Second):
		t.Fatal("retired connection still open after ownership ended")
	}
}

type rotatingClient struct {
	execenv.Host
	token  string
	active *string
}

func (c rotatingClient) Ensure(ctx context.Context, spec execenv.Spec) (execenv.Env, error) {
	if c.token != *c.active {
		return nil, execenv.Error("ensure", execenv.ErrConnection)
	}
	return c.Host.Ensure(ctx, spec)
}

func TestRotatedCredentialsReachExistingGrant(t *testing.T) {
	backend, err := memory.New(memory.Config{Images: []execenv.Image{"python"}, WorkDir: t.TempDir()})
	require.NoError(t, err)
	host := config.ExecutionHost{Name: "exec-a", Address: "same", ServerName: "campus", Token: "old", CAPEM: "old-ca"}
	active := host.Token
	var used []config.ExecutionHost
	hosts, err := New(Config{Hosts: []config.ExecutionHost{host}, AllowUnisolated: true, Dial: func(_ context.Context, c config.ExecutionHost) (execenv.Host, error) {
		used = append(used, c)
		return rotatingClient{Host: backend, token: c.Token, active: &active}, nil
	}})
	require.NoError(t, err)
	defer hosts.Close()
	before, err := hosts.Ensure(t.Context(), testGrantA, testSpec)
	require.NoError(t, err)
	host.Token, host.CAPEM = "new", "new-ca"
	active = host.Token
	require.NoError(t, hosts.Apply(1, []config.ExecutionHost{host}))
	after, err := hosts.Ensure(t.Context(), testGrantA, testSpec)
	require.NoError(t, err)
	require.Equal(t, before.Epoch(), after.Epoch())
	require.Equal(t, host, used[len(used)-1])
}

type inventoryClient struct {
	execenv.Host
	ready func(context.Context) (execenv.Report, error)
}

func (c inventoryClient) Capabilities() execenv.Capabilities {
	return execenv.Capabilities{Isolated: true}
}

func (c inventoryClient) Ready(ctx context.Context) (execenv.Report, error) {
	return c.ready(ctx)
}

func TestInventoryListsEveryHostAndReusesReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		readyCalls := 0
		hosts, err := New(Config{
			Revision: 7,
			Hosts:    []config.ExecutionHost{{Name: "exec-ready"}, {Name: "exec-down"}, {Name: "exec-draining"}},
			Dial: func(_ context.Context, host config.ExecutionHost) (execenv.Host, error) {
				if host.Name == "exec-down" {
					return nil, errors.New("dial failed")
				}
				return inventoryClient{ready: func(context.Context) (execenv.Report, error) {
					usable := host.Name == "exec-ready"
					if usable {
						readyCalls++
					}
					return execenv.Report{Usable: usable, Isolation: execenv.IsolationVM}, nil
				}}, nil
			},
		})
		require.NoError(t, err)
		defer hosts.Close()

		want := []environment.HostStatus{
			{HostReport: environment.HostReport{Name: "exec-ready", Revision: 7, Usable: true}, Reachable: true},
			{HostReport: environment.HostReport{Name: "exec-down", Revision: 7}},
			{HostReport: environment.HostReport{Name: "exec-draining", Revision: 7}, Reachable: true},
		}
		require.Equal(t, want, hosts.Inventory(t.Context()))
		time.Sleep(time.Second)
		require.Equal(t, want, hosts.Inventory(t.Context()))
		require.Equal(t, 1, readyCalls)

		require.NoError(t, hosts.Apply(8, nil))
		require.Equal(t, []environment.HostStatus{}, hosts.Inventory(t.Context()))
	})
}

func TestInventoryReturnsWhileLateProbeFillsCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		hosts, err := New(Config{
			Hosts: []config.ExecutionHost{{Name: "exec-slow"}, {Name: "exec-fast"}},
			Dial: func(_ context.Context, host config.ExecutionHost) (execenv.Host, error) {
				return inventoryClient{ready: func(context.Context) (execenv.Report, error) {
					if host.Name == "exec-slow" {
						<-unblock
					}
					return execenv.Report{Usable: true, Isolation: execenv.IsolationVM}, nil
				}}, nil
			},
		})
		require.NoError(t, err)
		defer hosts.Close()

		start := time.Now()
		first := hosts.Inventory(t.Context())
		elapsed := time.Since(start)
		close(unblock)
		synctest.Wait()
		require.LessOrEqual(t, elapsed, inventoryWait)
		require.False(t, first[0].Reachable)
		require.True(t, first[1].Reachable)

		second := hosts.Inventory(t.Context())
		require.True(t, second[0].Reachable)
		require.True(t, second[0].Usable)
		require.False(t, first[0].Reachable, "a late probe cannot change the returned snapshot")
	})
}

func TestInventoryMarksAnUnisolatedReportUnusableInProduction(t *testing.T) {
	hosts, err := New(Config{
		Hosts: []config.ExecutionHost{{Name: "exec-unisolated"}},
		Dial: func(context.Context, config.ExecutionHost) (execenv.Host, error) {
			return inventoryClient{ready: func(context.Context) (execenv.Report, error) {
				return execenv.Report{Usable: true, Isolation: execenv.IsolationNone}, nil
			}}, nil
		},
	})
	require.NoError(t, err)
	defer hosts.Close()

	require.Equal(t, []environment.HostStatus{
		{HostReport: environment.HostReport{Name: "exec-unisolated"}, Reachable: true},
	}, hosts.Inventory(t.Context()))
}
