// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import "github.com/sudosylabs/proctor/server/app/exam/attempt/participation"

// ParticipationService owns the attempt's participation entry points.
type ParticipationService = participation.Service

// ConnectionBindingKey identifies the realtime binding owned by a live connection.
const ConnectionBindingKey = participation.ConnectionBindingKey

type (
	// AssistantCandidate is the live scope and policy the assistant can use.
	AssistantCandidate = participation.AssistantCandidate
	// CandidateAccess names the connection that proves a candidate request.
	CandidateAccess = participation.CandidateAccess
	// WorkspaceMutationAccess fences a candidate write to one participation generation.
	WorkspaceMutationAccess = participation.WorkspaceMutationAccess
	// CandidateConnectionAccess holds the admitted connection's own proof.
	CandidateConnectionAccess = participation.CandidateConnectionAccess
	// VerifiedCandidateAccess is the current authority resolved from an open connection.
	VerifiedCandidateAccess = participation.VerifiedCandidateAccess
	// ConnectCommand admits or reconnects a candidate to a sitting.
	ConnectCommand = participation.ConnectCommand
	// ConnectionResult is the admission and connection state that committed.
	ConnectionResult = participation.ConnectionResult
	// CloseConnectionCommand finalizes one established connection.
	CloseConnectionCommand = participation.CloseConnectionCommand
	// ConnectionClosedResult identifies the finalized connection and its scope.
	ConnectionClosedResult = participation.ConnectionClosedResult
	// RenewParticipationCommand renews one generation and applies its security control.
	RenewParticipationCommand = participation.RenewParticipationCommand
	// ParticipationRenewal carries the accepted sequence and lease deadline.
	ParticipationRenewal = participation.ParticipationRenewal
	// ExpiryScanResult summarizes one pass of due participations.
	ExpiryScanResult = participation.ExpiryScanResult
	// ParticipationExpiry describes an expired participation's committed suspension.
	ParticipationExpiry = participation.ParticipationExpiry
	// ManualSuspensionCommand requests a manager's revision-fenced suspension.
	ManualSuspensionCommand = participation.ManualSuspensionCommand
	// ManualSuspensionResult identifies the suspension that committed.
	ManualSuspensionResult = participation.ManualSuspensionResult
	// ReallowCommand requests a manager's decision to restore eligibility.
	ReallowCommand = participation.ReallowCommand
	// ReallowResult identifies the closed suspension and current attempt state.
	ReallowResult = participation.ReallowResult
	// DesktopBuildResolution identifies the build and the policy used to resolve it.
	DesktopBuildResolution = participation.DesktopBuildResolution
	// EnvironmentWaker signals the owner of an attempt's execution environment.
	EnvironmentWaker = participation.EnvironmentWaker
)
