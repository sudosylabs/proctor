// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type blockedOwnerRestartStore struct{ store.AttemptEnvironmentStore }

func (blockedOwnerRestartStore) SaveOwner(context.Context, *store.AttemptEnvironmentOwnerSave) (*model.AttemptEnvironment, error) {
	return nil, store.ErrAttemptRuntimeLeaseLost
}

type restartRevokeProbe struct {
	Machine
	revoked bool
}

func (m *restartRevokeProbe) Revoke(context.Context) error {
	m.revoked = true
	return nil
}

func TestOwnerDoesNotRevokeMachineWhenRestartLosesLease(t *testing.T) {
	t.Parallel()
	machine := &restartRevokeProbe{}
	row := &model.AttemptEnvironment{AttemptEnvironmentProgress: model.AttemptEnvironmentProgress{GrantID: "original-grant", Incarnation: 1}}
	owner := &owner{deps: OwnerDependencies{Environments: blockedOwnerRestartStore{}}, machine: machine, row: row}

	err := owner.restart(t.Context(), restartError{reason: "lost"})

	require.ErrorIs(t, err, errLeaseLost)
	require.False(t, machine.revoked)
	require.Equal(t, "original-grant", owner.row.GrantID)
	require.Equal(t, int64(1), owner.row.Incarnation)
}

type stalledLeaseRenewalStore struct{ store.AttemptRuntimeLeaseStore }

func (stalledLeaseRenewalStore) Renew(ctx context.Context, _ *store.AttemptRuntimeLeaseRenewal) (*store.AttemptRuntimeLease, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRuntimeStopsOwnerWhenRenewalStalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const lifetime = 9 * time.Second
		runtime := &Runtime{deps: RuntimeDependencies{Leases: stalledLeaseRenewalStore{}, LeaseLifetime: lifetime}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go runtime.keep(ctx, cancel, store.AttemptRuntimeLease{ExpiresAt: time.Now().Add(lifetime)})

		time.Sleep(lifetime)
		synctest.Wait()

		require.ErrorIs(t, ctx.Err(), context.Canceled)
	})
}

type ownerGrantProbe struct {
	Hosts
	machine   Machine
	revokeErr error
	revoked   GrantRef
}

func (h *ownerGrantProbe) Ensure(context.Context, GrantRef, MachineSpec) (Machine, error) {
	return h.machine, nil
}

func (h *ownerGrantProbe) Revoke(_ context.Context, grant GrantRef) error {
	h.revoked = grant
	return h.revokeErr
}

func (*ownerGrantProbe) Close() error { return nil }

func (*ownerGrantProbe) ListGrants(context.Context, HostReport) ([]string, error) { return nil, nil }

func (*ownerGrantProbe) Seeds(context.Context, HostReport) ([]string, error) { return nil, nil }

func (*ownerGrantProbe) DeleteSeed(context.Context, HostReport, string) error { return nil }

type ownerRowProbe struct {
	store.AttemptEnvironmentStore
	row      model.AttemptEnvironment
	retiring *store.RetiredExecutionGrant
}

func (s *ownerRowProbe) Get(context.Context, model.ExamAttemptID) (*model.AttemptEnvironment, error) {
	return &s.row, nil
}

func (s *ownerRowProbe) SaveOwner(_ context.Context, in *store.AttemptEnvironmentOwnerSave) (*model.AttemptEnvironment, error) {
	s.row.AttemptEnvironmentProgress = in.Progress
	s.retiring = in.Retiring
	return &s.row, nil
}

// A host that does not confirm the revoke, perhaps gone for good, does not
// hold the owner of an ended environment: the environment ends and the grant
// stays durably queued for revocation in its place.
func TestOwnerEndsAnEnvironmentWhoseHostDoesNotConfirmTheRevoke(t *testing.T) {
	t.Parallel()
	attemptID := model.NewExamAttemptID()
	ended := func() (*owner, *ownerRowProbe, *ownerGrantProbe) {
		hosts := &ownerGrantProbe{}
		persistence := &ownerRowProbe{row: model.AttemptEnvironment{
			AttemptID: attemptID, Desired: model.AttemptEnvironmentDesiredEnded,
			AttemptEnvironmentProgress: model.AttemptEnvironmentProgress{Incarnation: 3, GrantID: "existing-grant", Host: "host", HostRevision: 7, Epoch: "epoch"},
		}}
		row := persistence.row
		return &owner{attemptID: attemptID, row: &row, deps: OwnerDependencies{Environments: persistence, Hosts: hosts,
			Now: time.Now, Report: func(model.ExamAttemptID, error) {}}}, persistence, hosts
	}

	owner, persistence, hosts := ended()
	hosts.revokeErr = ErrHostUnavailable
	require.ErrorIs(t, owner.teardown(t.Context()), errDone)
	require.Equal(t, GrantRef{Host: "host", Revision: 7, GrantID: "existing-grant"}, hosts.revoked)
	require.Equal(t, model.AttemptEnvironmentEnded, persistence.row.State)
	require.Empty(t, persistence.row.GrantID)
	require.Equal(t, &store.RetiredExecutionGrant{AttemptID: attemptID, Incarnation: 3, Host: "host", HostRevision: 7,
		GrantID: "existing-grant"}, persistence.retiring, "the grant stays queued until the host confirms")

	for _, confirmed := range []error{nil, ErrMachineRevoked} {
		owner, persistence, hosts = ended()
		hosts.revokeErr = confirmed
		require.ErrorIs(t, owner.teardown(t.Context()), errDone)
		require.Equal(t, model.AttemptEnvironmentEnded, persistence.row.State)
		require.Nil(t, persistence.retiring, "a confirmed revoke leaves nothing queued")
	}
}

func (m *restartRevokeProbe) Epoch() string { return "newer-epoch" }

func TestStaleTerminalAttachCannotRevokeANewerMachine(t *testing.T) {
	t.Parallel()
	machine := &restartRevokeProbe{}
	row := model.AttemptEnvironment{Desired: model.AttemptEnvironmentDesiredRunning, AttemptEnvironmentProgress: model.AttemptEnvironmentProgress{
		State: model.AttemptEnvironmentRunning, GrantID: "same-grant", Epoch: "older-epoch"}}
	access := &Access{environments: &ownerRowProbe{row: row}, hosts: &ownerGrantProbe{machine: machine}}

	_, err := access.reach(t.Context(), model.NewExamAttemptID())
	require.ErrorIs(t, err, ErrEnvironmentNotRunning)
	require.False(t, machine.revoked)
}

type resizeFenceProbe struct{ Machine }

func (resizeFenceProbe) Resize(_ context.Context, fence Fence, _ model.AttemptEnvironmentProcessTag, _ Window) error {
	if fence.Revision != 2 {
		return ErrMachineConflict
	}
	return nil
}

func TestTerminalResizeCanRefreshFenceDuringAccessCheck(t *testing.T) {
	t.Parallel()
	attached := model.AttemptEnvironment{Desired: model.AttemptEnvironmentDesiredRunning, AttemptEnvironmentProgress: model.AttemptEnvironmentProgress{
		State: model.AttemptEnvironmentRunning, GrantID: "same-grant", Epoch: "same-epoch", ControlFence: 1}}
	fresh := attached
	fresh.ControlFence = 2
	access := &Access{environments: &ownerRowProbe{row: fresh}, candidates: resizeCandidateProbe{}}
	session := &terminalSession{terminals: &Terminals{deps: TerminalsDependencies{Access: access, Now: time.Now}},
		at: reached{row: &attached, machine: resizeFenceProbe{}}, author: true}

	var group sync.WaitGroup
	checkErr := make(chan error, 1)
	group.Go(func() {
		for range 100 {
			if err := session.ended(t.Context()); err != nil {
				checkErr <- err
				return
			}
		}
		checkErr <- nil
	})
	resizeErr := session.Resize(t.Context(), Window{Cols: 100, Rows: 40})
	group.Wait()
	require.NoError(t, resizeErr)
	require.NoError(t, <-checkErr)
}

type resizeCandidateProbe struct{}

func (resizeCandidateProbe) VerifyCandidate(context.Context, invocation.Invocation, CandidateAccess) (CandidateAttempt, error) {
	return CandidateAttempt{}, nil
}

type placementConflictStore struct{ ownerRowProbe }

func (s *placementConflictStore) SaveOwner(ctx context.Context, in *store.AttemptEnvironmentOwnerSave) (*model.AttemptEnvironment, error) {
	if in.ExpectedRevision != s.row.Revision {
		return nil, store.NewErrConflict("attempt_environment", "attempt_environment_revision", nil)
	}
	return s.ownerRowProbe.SaveOwner(ctx, in)
}

func TestOwnerPlacementSurvivesAFactThatMovedTheRow(t *testing.T) {
	t.Parallel()
	fresh := model.AttemptEnvironment{Revision: 2, Desired: model.AttemptEnvironmentDesiredFrozen}
	persistence := &placementConflictStore{ownerRowProbe{row: fresh}}
	placement := model.AttemptEnvironment{Revision: 1, AttemptEnvironmentProgress: model.AttemptEnvironmentProgress{
		Host: "lab", HostRevision: 17, GrantID: "original", Epoch: "epoch", Seed: "seed"}}
	o := &owner{deps: OwnerDependencies{Environments: persistence}, row: &placement}
	require.NoError(t, o.save(t.Context()))
	require.True(t, placement.Equal(persistence.row.AttemptEnvironmentProgress), "saved %#v", persistence.row)
	require.Equal(t, fresh.Desired, persistence.row.Desired)
}

type revokedGrantProbe struct {
	store.AttemptEnvironmentStore
	pending    []store.RetiredExecutionGrant
	confirmErr error
	confirmed  store.RetiredExecutionGrant
}

func (p *revokedGrantProbe) ClaimRetiredGrants(context.Context) ([]store.RetiredExecutionGrant, error) {
	return p.pending, nil
}

func (p *revokedGrantProbe) ConfirmGrantRevoked(_ context.Context, grant store.RetiredExecutionGrant) error {
	if p.confirmErr != nil {
		return p.confirmErr
	}
	p.confirmed = grant
	p.pending = nil
	return nil
}

func TestRetiredGrantRemainsPendingUntilHostConfirms(t *testing.T) {
	t.Parallel()
	grant := store.RetiredExecutionGrant{AttemptID: model.NewExamAttemptID(), Host: "lab", HostRevision: 17, GrantID: "original"}
	hosts := &ownerGrantProbe{revokeErr: ErrHostUnavailable}
	persistence := &revokedGrantProbe{}
	require.ErrorIs(t, revokeRetiredGrant(t.Context(), hosts, persistence, grant), ErrHostUnavailable)
	require.Equal(t, GrantRef{Host: "lab", Revision: 17, GrantID: "original"}, hosts.revoked)
	require.Zero(t, persistence.confirmed)
	hosts.revokeErr = ErrMachineRevoked
	require.NoError(t, revokeRetiredGrant(t.Context(), hosts, persistence, grant))
	require.Equal(t, grant, persistence.confirmed)
}

func TestCleanupRestartsAfterHostReturnsAndConfirmationIsLost(t *testing.T) {
	t.Parallel()
	grant := store.RetiredExecutionGrant{AttemptID: model.NewExamAttemptID(), Incarnation: 4, Host: "lab", HostRevision: 17, GrantID: "original"}
	persistence := &revokedGrantProbe{pending: []store.RetiredExecutionGrant{grant}}
	logger, err := logging.New()
	require.NoError(t, err)
	// Each pass starts on a new node with only the saved obligation.
	run := func(hostErr, confirmErr error) GrantRef {
		t.Helper()
		persistence.confirmErr = confirmErr
		hosts := &ownerGrantProbe{revokeErr: hostErr}
		node := &Node{hosts: hosts, deps: NodeDependencies{Environments: persistence, Logger: logger}}
		require.NoError(t, node.cleanupGrants(t.Context()))
		return hosts.revoked
	}
	old := GrantRef{Host: grant.Host, Revision: grant.HostRevision, GrantID: grant.GrantID}
	require.Equal(t, old, run(ErrHostUnavailable, nil))
	require.Zero(t, persistence.confirmed)
	require.Equal(t, old, run(nil, context.DeadlineExceeded))
	require.Zero(t, persistence.confirmed)
	require.Equal(t, old, run(ErrMachineRevoked, nil))
	require.Equal(t, grant, persistence.confirmed)
	require.Empty(t, run(nil, nil))
}

type inventoryHosts struct{ ownerGrantProbe }

func (*inventoryHosts) Reports(context.Context) []HostReport {
	return []HostReport{{Name: "offline", Revision: 12}, {Name: "lab", Revision: 12}}
}

func (*inventoryHosts) ListGrants(_ context.Context, report HostReport) ([]string, error) {
	if report.Name == "offline" {
		return nil, ErrHostUnavailable
	}
	return make([]string, store.MaximumObservedGrants+1), nil
}

type inventoryProbe struct {
	store.AttemptEnvironmentStore
	observed []store.ObservedExecutionGrants
}

func (s *inventoryProbe) QueueSupersededGrants(_ context.Context, observed *store.ObservedExecutionGrants) error {
	s.observed = append(s.observed, *observed)
	return nil
}

func TestInventoryBatchesSurvivingHostsWithoutRevokingDirectly(t *testing.T) {
	t.Parallel()
	logger, err := logging.New()
	require.NoError(t, err)
	hosts, persistence := &inventoryHosts{}, &inventoryProbe{}
	node := &Node{hosts: hosts, deps: NodeDependencies{Environments: persistence, Logger: logger}}
	require.NoError(t, node.reconcileGrants(t.Context()))
	require.Empty(t, hosts.revoked)
	require.Len(t, persistence.observed, 2)
	for i, grants := range persistence.observed {
		require.Equal(t, "lab", grants.Host)
		require.Equal(t, int64(12), grants.HostRevision)
		require.Len(t, grants.GrantIDs, []int{store.MaximumObservedGrants, 1}[i])
	}
}
