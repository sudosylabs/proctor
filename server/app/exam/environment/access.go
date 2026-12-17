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
	"fmt"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// CandidateAccess is what a candidate presents to use an environment: the
// attempt, its open connection and that connection's continuity credential.
type CandidateAccess struct {
	AttemptID            model.ExamAttemptID
	ConnectionID         model.AttemptConnectionID
	ContinuityCredential string
}

// CandidateAttempt identifies the candidate and participation that were verified.
type CandidateAttempt struct {
	AttemptID       model.ExamAttemptID
	CandidateUserID model.UserID
	Generation      int64
}

// CandidateVerifier proves a candidate's live access to an attempt and
// writes nothing. A refusal carries its public code; exam.attempt.unavailable
// is transient.
type CandidateVerifier interface {
	VerifyCandidate(ctx context.Context, inv invocation.Invocation, access CandidateAccess) (CandidateAttempt, error)
}

var (
	// ErrNoEnvironment means the attempt's revision does not enable execution.
	ErrNoEnvironment = errors.New("the Attempt has no execution environment")
	// ErrEnvironmentNotRunning means the environment has no running machine
	// this node can reach now.
	ErrEnvironmentNotRunning = errors.New("the execution environment is not running")
)

// Access lets terminal and preview services use the machine named by an
// attempt's environment. The owner leases and controls the machine. Access
// verifies the candidate separately and uses the current control fence.
type Access struct {
	environments store.AttemptEnvironmentStore
	hosts        Hosts
	candidates   CandidateVerifier
}

// NewAccess constructs the shared candidate and machine checks.
func NewAccess(environments store.AttemptEnvironmentStore, hosts Hosts, candidates CandidateVerifier) (*Access, error) {
	if environments == nil || hosts == nil || candidates == nil {
		return nil, errors.New("environment access requires the environment store, hosts and candidate verification")
	}
	return &Access{environments: environments, hosts: hosts, candidates: candidates}, nil
}

func (a *Access) verify(ctx context.Context, inv invocation.Invocation, access CandidateAccess) (CandidateAttempt, error) {
	return a.candidates.VerifyCandidate(ctx, inv, access)
}

// ErrAccessEnded reports that a connection to the machine may not go on: the
// attempt is sealed, the participation ended, or the machine is another's.
var ErrAccessEnded = errors.New("environment access ended")

// recheck verifies the access a connection was opened with. Only a refusal is
// ErrAccessEnded. Any other error means that access could not be judged, which
// says nothing about whether the candidate still has it.
func (a *Access) recheck(ctx context.Context, inv invocation.Invocation, access CandidateAccess) error {
	_, err := a.verify(ctx, inv, access)
	if err != nil && !apperror.Is(err, "exam.attempt.unavailable") {
		return ErrAccessEnded
	}
	return err
}

func (a *Access) environment(ctx context.Context, id model.ExamAttemptID) (*model.AttemptEnvironment, error) {
	return a.environments.Get(ctx, id)
}

// reached is the machine an environment row names, as this node reached it.
type reached struct {
	row     *model.AttemptEnvironment
	machine Machine
}

func (r reached) fence() Fence {
	return Fence{GrantID: r.row.GrantID, Epoch: r.row.Epoch, Revision: r.row.ControlFence}
}

// reach reads the environment row and reaches the running machine it
// names, ensuring exactly the spec the owner ensures. The lease owner
// retires a grant when the epoch no longer matches the row.
func (a *Access) reach(ctx context.Context, attemptID model.ExamAttemptID) (reached, error) {
	row, err := a.environment(ctx, attemptID)
	if store.IsNotFound(err) {
		return reached{}, ErrNoEnvironment
	}
	if err != nil {
		return reached{}, fmt.Errorf("read the attempt environment: %w", err)
	}
	if row.Desired != model.AttemptEnvironmentDesiredRunning || row.State != model.AttemptEnvironmentRunning ||
		row.GrantID == "" {
		return reached{}, ErrEnvironmentNotRunning
	}
	machine, err := a.hosts.Ensure(ctx, grantOf(row), machineSpec(row))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return reached{}, err
		}
		return reached{}, fmt.Errorf("%w: %w", ErrEnvironmentNotRunning, err)
	}
	if machine.Epoch() != row.Epoch {
		return reached{}, ErrEnvironmentNotRunning
	}
	return reached{row: row, machine: machine}, nil
}

// fenced runs a fenced call under the row's control fence. A conflict may
// mean the owner moved the fence since the row was read, so the row is read
// once more and the call repeated under its fence while it still names the
// same machine.
func (a *Access) fenced(ctx context.Context, at *reached, call func(Fence) error) error {
	err := call(at.fence())
	if !errors.Is(err, ErrMachineConflict) {
		return err
	}
	row, readErr := a.environment(ctx, at.row.AttemptID)
	if readErr != nil {
		return err
	}
	if row.GrantID != at.row.GrantID || row.Epoch != at.row.Epoch || row.State == model.AttemptEnvironmentEnded {
		return ErrTerminalEnded
	}
	if row.State != model.AttemptEnvironmentRunning || row.Desired != model.AttemptEnvironmentDesiredRunning {
		return ErrEnvironmentNotRunning
	}
	if row.ControlFence == at.row.ControlFence {
		return err
	}
	at.row = row
	return call(at.fence())
}
