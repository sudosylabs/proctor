// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/invocation"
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
	row := &model.AttemptEnvironment{GrantID: "original-grant", Incarnation: 1}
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

type ownerRowProbe struct {
	store.AttemptEnvironmentStore
	row model.AttemptEnvironment
}

func (s *ownerRowProbe) Get(context.Context, model.ExamAttemptID) (*model.AttemptEnvironment, error) {
	return &s.row, nil
}

func (s *ownerRowProbe) SaveOwner(_ context.Context, in *store.AttemptEnvironmentOwnerSave) (*model.AttemptEnvironment, error) {
	s.row = in.Environment
	return &s.row, nil
}

func TestOwnerKeepsEndedGrantUntilHostConfirmsRevocation(t *testing.T) {
	t.Parallel()
	now := time.Now()
	hostErr := errors.New("temporary host failure")
	hosts := &ownerGrantProbe{revokeErr: hostErr}
	persistence := &ownerRowProbe{row: model.AttemptEnvironment{
		GrantID: "existing-grant", Host: "host", Epoch: "epoch", Desired: model.AttemptEnvironmentDesiredEnded,
	}}
	row := persistence.row
	owner := &owner{row: &row, deps: OwnerDependencies{Environments: persistence, Hosts: hosts, Now: func() time.Time { return now },
		Timing: OwnerTiming{HostLossLimit: time.Second}}, unreachableSince: now.Add(-time.Hour)}

	require.ErrorIs(t, owner.teardown(t.Context()), hostErr)
	require.Equal(t, "existing-grant", persistence.row.GrantID)
	require.Equal(t, "existing-grant", owner.row.GrantID)

	hosts.revokeErr = nil
	require.ErrorIs(t, owner.teardown(t.Context()), errDone)
	require.Equal(t, GrantRef{Host: "host", GrantID: "existing-grant"}, hosts.revoked)
	require.Empty(t, persistence.row.GrantID)
	require.Equal(t, model.AttemptEnvironmentEnded, persistence.row.State)
}

func (m *restartRevokeProbe) Epoch() string { return "newer-epoch" }

func TestStaleTerminalAttachCannotRevokeANewerMachine(t *testing.T) {
	t.Parallel()
	machine := &restartRevokeProbe{}
	row := model.AttemptEnvironment{Desired: model.AttemptEnvironmentDesiredRunning, State: model.AttemptEnvironmentRunning,
		GrantID: "same-grant", Epoch: "older-epoch"}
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
	attached := model.AttemptEnvironment{Desired: model.AttemptEnvironmentDesiredRunning, State: model.AttemptEnvironmentRunning,
		GrantID: "same-grant", Epoch: "same-epoch", ControlFence: 1}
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

func TestOwnerPlacementKeepsHostRevisionAcrossConcurrentFact(t *testing.T) {
	t.Parallel()
	fresh := model.AttemptEnvironment{Revision: 2, Desired: model.AttemptEnvironmentDesiredFrozen}
	persistence := &placementConflictStore{ownerRowProbe{row: fresh}}
	placement := model.AttemptEnvironment{Revision: 1, Host: "lab", HostRevision: 17, GrantID: "original", Epoch: "epoch"}
	o := &owner{deps: OwnerDependencies{Environments: persistence}, row: &placement}
	require.NoError(t, o.save(t.Context()))
	require.Equal(t, grantOf(&placement), grantOf(&persistence.row))
	require.Equal(t, fresh.Desired, persistence.row.Desired)
}

type revokedGrantProbe struct {
	store.AttemptEnvironmentStore
	confirmed store.RetiredExecutionGrant
}

func (p *revokedGrantProbe) ConfirmGrantRevoked(_ context.Context, grant store.RetiredExecutionGrant) error {
	p.confirmed = grant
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
