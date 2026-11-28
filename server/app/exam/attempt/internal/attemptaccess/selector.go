// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package attemptaccess constructs the selectors shared by attempt use cases.
package attemptaccess

import (
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// CandidateAccess names the attempt and connection a candidate request acts
// through, with the continuity credential that proves it. Only the
// credential's hash reaches the store.
type CandidateAccess struct {
	AttemptID            model.ExamAttemptID
	ConnectionID         model.AttemptConnectionID
	ContinuityCredential string
}

// Candidate selects the Desktop connection behind a candidate request.
func Candidate(inv invocation.Invocation, candidateAccess CandidateAccess) (store.CandidateAttemptAccess, error) {
	principal := inv.Principal()
	if principal.Validate() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return store.CandidateAttemptAccess{}, apperror.New("authentication.token_invalid")
	}
	if !principal.HasRegisteredDesktopKey() {
		return store.CandidateAttemptAccess{}, apperror.New("exam.attempt.registered_desktop_required")
	}
	if !candidateAccess.AttemptID.IsValid() || !candidateAccess.ConnectionID.IsValid() || !model.IsValidCredentialToken(candidateAccess.ContinuityCredential) {
		return store.CandidateAttemptAccess{}, apperror.Invalid("exam.attempt.invalid", "candidate_access")
	}

	return Connection(principal, candidateAccess.AttemptID, candidateAccess.ConnectionID,
		model.HashToken(candidateAccess.ContinuityCredential)), nil
}

// Connection constructs a selector from an admitted connection and credential digest.
func Connection(
	principal model.Principal,
	attemptID model.ExamAttemptID,
	connectionID model.AttemptConnectionID,
	digest string,
) store.CandidateAttemptAccess {
	return store.CandidateAttemptAccess{
		AttemptID:                attemptID,
		CandidateUserID:          principal.UserID,
		SessionID:                principal.SessionID,
		DesktopRegistrationID:    principal.DesktopRegistrationID,
		DPoPKeyThumbprint:        principal.DPoPKeyThumbprint,
		ConnectionID:             connectionID,
		ContinuityCredentialHash: digest,
	}
}

// WorkspaceMutationAccess is CandidateAccess fenced to one participation
// generation, so a superseded participation cannot change the workspace.
type WorkspaceMutationAccess struct {
	CandidateAccess
	ParticipationID model.AttemptParticipationID
	Generation      int64
}

// Editor binds a candidate selector to a specific participation generation.
func Editor(
	inv invocation.Invocation,
	mutationAccess WorkspaceMutationAccess,
) (store.ExamAttemptWorkspaceEditorAccess, error) {
	read, err := Candidate(inv, mutationAccess.CandidateAccess)
	if err != nil {
		return store.ExamAttemptWorkspaceEditorAccess{}, err
	}
	if !mutationAccess.ParticipationID.IsValid() || mutationAccess.Generation < 1 {
		return store.ExamAttemptWorkspaceEditorAccess{}, apperror.Invalid("exam.attempt.invalid", "workspace_access")
	}

	return store.ExamAttemptWorkspaceEditorAccess{
		AttemptID:                read.AttemptID,
		ParticipationID:          mutationAccess.ParticipationID,
		Generation:               mutationAccess.Generation,
		CandidateUserID:          read.CandidateUserID,
		SessionID:                read.SessionID,
		DesktopRegistrationID:    read.DesktopRegistrationID,
		DPoPKeyThumbprint:        read.DPoPKeyThumbprint,
		ConnectionID:             read.ConnectionID,
		ContinuityCredentialHash: read.ContinuityCredentialHash,
	}, nil
}
