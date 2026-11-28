// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import "github.com/sudosylabs/proctor/server/model"

// CandidateAttemptProof binds a candidate's registered Desktop Session to
// the connection and participation it claims. Callers hash the raw
// continuity credential before giving the proof to a Store.
type CandidateAttemptProof struct {
	AttemptID                model.ExamAttemptID
	ParticipationID          model.AttemptParticipationID
	Generation               int64
	CandidateUserID          model.UserID
	SessionID                model.SessionID
	DesktopRegistrationID    model.DesktopRegistrationID
	DPoPKeyThumbprint        string
	ConnectionID             model.AttemptConnectionID
	ContinuityCredentialHash string
}

// Valid reports whether this proof names an exact participation generation.
func (p CandidateAttemptProof) Valid() bool {
	return p.ValidConnection() && p.ParticipationID.IsValid() && p.Generation > 0
}

// ValidConnection checks the connection proof without a generation. Read
// calls can resolve the active participation through their connection.
func (p CandidateAttemptProof) ValidConnection() bool {
	return p.AttemptID.IsValid() && p.CandidateUserID.IsValid() && p.SessionID.IsValid() &&
		p.DesktopRegistrationID.IsValid() && model.IsValidDPoPKeyThumbprint(p.DPoPKeyThumbprint) &&
		p.ConnectionID.IsValid() && model.IsValidTokenHash(p.ContinuityCredentialHash)
}
