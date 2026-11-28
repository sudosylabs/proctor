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

// These declarations let existing entry points use the extracted service while
// callers are being moved to the specific attempt owner.
type (
	AssistantCandidate        = participation.AssistantCandidate
	CandidateAccess           = participation.CandidateAccess
	WorkspaceMutationAccess   = participation.WorkspaceMutationAccess
	CandidateConnectionAccess = participation.CandidateConnectionAccess
	VerifiedCandidateAccess   = participation.VerifiedCandidateAccess
	ConnectCommand            = participation.ConnectCommand
	ConnectionResult          = participation.ConnectionResult
	CloseConnectionCommand    = participation.CloseConnectionCommand
	ConnectionClosedResult    = participation.ConnectionClosedResult
	RenewParticipationCommand = participation.RenewParticipationCommand
	ParticipationRenewal      = participation.ParticipationRenewal
	ExpiryScanResult          = participation.ExpiryScanResult
	ParticipationExpiry       = participation.ParticipationExpiry
	ManualSuspensionCommand   = participation.ManualSuspensionCommand
	ManualSuspensionResult    = participation.ManualSuspensionResult
	ReallowCommand            = participation.ReallowCommand
	ReallowResult             = participation.ReallowResult
	DesktopBuildResolution    = participation.DesktopBuildResolution
	EnvironmentWaker          = participation.EnvironmentWaker
)
