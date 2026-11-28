// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integrity

import (
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// screenClipUploadSelector is candidateSelector for a clip upload, which may
// continue without the attempt credential and connection once the
// participation that took the clip has closed. The store decides whether it
// may; omitting both never grants that by itself.
func screenClipUploadSelector(inv invocation.Invocation, candidateAccess attemptaccess.CandidateAccess) (store.CandidateAttemptProof, error) {
	if candidateAccess.ConnectionID != "" || candidateAccess.ContinuityCredential != "" {
		return attemptaccess.Candidate(inv, candidateAccess)
	}
	principal := inv.Principal()
	if principal.Validate() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return store.CandidateAttemptProof{}, apperror.New("authentication.token_invalid")
	}
	if !principal.HasRegisteredDesktopKey() {
		return store.CandidateAttemptProof{}, apperror.New("exam.attempt.registered_desktop_required")
	}
	if !candidateAccess.AttemptID.IsValid() {
		return store.CandidateAttemptProof{}, apperror.Invalid("exam.attempt.invalid", "candidate_access")
	}
	return store.CandidateAttemptProof{
		AttemptID: candidateAccess.AttemptID, CandidateUserID: principal.UserID, SessionID: principal.SessionID,
		DesktopRegistrationID: principal.DesktopRegistrationID, DPoPKeyThumbprint: principal.DPoPKeyThumbprint,
	}, nil
}
