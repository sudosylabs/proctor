// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "time"

// HelpRequestState is where a candidate's help request stands.
type HelpRequestState string

const (
	HelpRequestWaiting      HelpRequestState = "waiting"
	HelpRequestAcknowledged HelpRequestState = "acknowledged"
	HelpRequestDisregarded  HelpRequestState = "disregarded"
)

// IsValid reports whether s is a known state.
func (s HelpRequestState) IsValid() bool {
	switch s {
	case HelpRequestWaiting, HelpRequestAcknowledged, HelpRequestDisregarded:
		return true
	}
	return false
}

// IsAnswer reports whether s is a state a manager may answer with.
func (s HelpRequestState) IsAnswer() bool {
	return s == HelpRequestAcknowledged || s == HelpRequestDisregarded
}

// HelpRequest is a candidate's request for a manager's attention during an
// attempt. It never pauses the clock or changes the attempt. Sequence numbers
// the attempt's requests from 1.
type HelpRequest struct {
	ID               HelpRequestID
	AttemptID        ExamAttemptID
	ParticipationID  AttemptParticipationID
	Generation       int64
	Sequence         int
	State            HelpRequestState
	RequestedAt      time.Time
	AnsweredAt       OptionalTime
	AnsweredByUserID UserID
}

// Validate checks the request's identity and that its answer matches its state.
func (r *HelpRequest) Validate() error {
	if r == nil || !r.ID.IsValid() || !r.AttemptID.IsValid() || !r.ParticipationID.IsValid() || r.Generation < 1 {
		return invalidModelError("HelpRequest.Validate", "help_request", "id", "is invalid", "")
	}
	if r.Sequence < 1 || r.Sequence > HelpPolicyMaximumRequests {
		return invalidModelError("HelpRequest.Validate", "help_request", "sequence", "is out of range", "")
	}
	if !r.State.IsValid() || r.RequestedAt.IsZero() {
		return invalidModelError("HelpRequest.Validate", "help_request", "state", "is invalid", "")
	}
	waiting := r.State == HelpRequestWaiting
	if waiting != !r.AnsweredAt.Valid || waiting != (r.AnsweredByUserID == "") ||
		(!waiting && (!r.AnsweredByUserID.IsValid() || r.AnsweredAt.Time.Before(r.RequestedAt))) {
		return invalidModelError("HelpRequest.Validate", "help_request", "answer", "does not match the state", "")
	}
	return nil
}
