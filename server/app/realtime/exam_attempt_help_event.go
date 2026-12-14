// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import (
	"encoding/json"
	"errors"

	"github.com/sudosylabs/proctor/server/model"
)

type examAttemptHelpData struct {
	ExamID        string `json:"exam_id"`
	ExamSittingID string `json:"exam_sitting_id"`
	ExamAttemptID string `json:"exam_attempt_id"`
	CandidateID   string `json:"candidate_user_id,omitempty"`
	HelpRequestID string `json:"help_request_id"`
	Sequence      int    `json:"sequence,omitempty"`
	State         string `json:"state"`
	RequestedAt   string `json:"requested_at,omitempty"`
	AnsweredAt    string `json:"answered_at,omitempty"`
	// AnsweredBy is for managers only; the candidate's event never names
	// who answered.
	AnsweredBy string `json:"answered_by_user_id,omitempty"`
}

// NewExamAttemptHelpRequestedEvent tells the sitting's managers that a
// candidate is waiting for help.
func NewExamAttemptHelpRequestedEvent(
	examID model.ExamID,
	sittingID model.ExamSittingID,
	candidateID model.UserID,
	request model.HelpRequest,
) (Event, error) {
	if request.State != model.HelpRequestWaiting {
		return Event{}, errors.New("manager help request event requires a waiting request")
	}
	return newManagerHelpEvent(examAttemptHelpRequestedMessage.name, examID, sittingID, candidateID, request)
}

// NewExamAttemptHelpAnsweredEvent tells the sitting's managers that a request
// was answered, so every manager's notice of it clears.
func NewExamAttemptHelpAnsweredEvent(
	examID model.ExamID,
	sittingID model.ExamSittingID,
	candidateID model.UserID,
	request model.HelpRequest,
) (Event, error) {
	if !request.State.IsAnswer() {
		return Event{}, errors.New("manager help answer event requires an answered request")
	}
	return newManagerHelpEvent(examAttemptHelpAnsweredMessage.name, examID, sittingID, candidateID, request)
}

// newManagerHelpEvent carries the request to everyone who may view the
// sitting; answered_at and answered_by_user_id are present once the request
// is answered. Clients name the manager through the sitting board.
func newManagerHelpEvent(
	name string,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	candidateID model.UserID,
	request model.HelpRequest,
) (Event, error) {
	if !examID.IsValid() || !sittingID.IsValid() || !candidateID.IsValid() || request.Validate() != nil {
		return Event{}, errors.New("manager help event requires a valid request")
	}
	payload := examAttemptHelpData{
		ExamID: examID.String(), ExamSittingID: sittingID.String(), ExamAttemptID: request.AttemptID.String(),
		CandidateID: candidateID.String(), HelpRequestID: request.ID.String(), Sequence: request.Sequence,
		State: string(request.State), RequestedAt: model.FormatRFC3339(request.RequestedAt),
	}
	if request.AnsweredAt.Valid {
		payload.AnsweredAt = model.FormatRFC3339(request.AnsweredAt.Time)
		payload.AnsweredBy = request.AnsweredByUserID.String()
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return Event{}, err
	}
	return Event{
		Name:           name,
		Action:         model.ActionExamSittingView,
		ExcludedUserID: candidateID,
		Resource:       model.Resource{Type: model.ResourceExamSitting, ID: sittingID.String()},
		Data:           data,
	}, nil
}

// NewCandidateExamAttemptHelpAnsweredEvent tells the candidate how their
// request was answered. It never names the manager who answered.
func NewCandidateExamAttemptHelpAnsweredEvent(
	examID model.ExamID,
	sittingID model.ExamSittingID,
	candidateID model.UserID,
	request model.HelpRequest,
) (Event, error) {
	if !examID.IsValid() || !sittingID.IsValid() || !candidateID.IsValid() ||
		request.Validate() != nil || !request.State.IsAnswer() {
		return Event{}, errors.New("candidate help answer event requires a valid answered request")
	}
	data, err := json.Marshal(examAttemptHelpData{
		ExamID: examID.String(), ExamSittingID: sittingID.String(), ExamAttemptID: request.AttemptID.String(),
		HelpRequestID: request.ID.String(), State: string(request.State),
		AnsweredAt: model.FormatRFC3339(request.AnsweredAt.Time),
	})
	if err != nil {
		return Event{}, err
	}
	return Event{
		Name:     candidateExamAttemptHelpAnsweredMessage.name,
		UserID:   candidateID,
		Action:   model.ActionExamSittingParticipate,
		Resource: model.Resource{Type: model.ResourceExamSitting, ID: sittingID.String()},
		Data:     data,
	}, nil
}
