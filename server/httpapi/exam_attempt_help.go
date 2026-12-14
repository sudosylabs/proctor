// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"net/http"

	"github.com/sudosylabs/proctor/server/app/people"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

var helpAnswerErrors = []string{
	"authorization.request.invalid",
	"authorization.unavailable",
	"audit.unavailable",
	"request.invalid",
	"resource.not_found",
	"exam.attempt.invalid",
	"exam.attempt.state_conflict",
	"exam.attempt.sitting_not_open",
	"exam.attempt.unavailable",
	"idempotency.key_required",
	"idempotency.key_invalid",
	"idempotency.conflict",
	"idempotency.in_progress",
	"exam.delivery.metadata_capacity",
	"exam.sitting.invalid",
	"exam.sitting.unavailable",
}

type requestExamAttemptHelpRequest struct {
	ParticipationID string `json:"participation_id"`
	Generation      int64  `json:"generation"`
}

// examAttemptHelpRequestResponse names the manager who answered only in a
// manager's answer; a candidate's request is always still waiting.
type examAttemptHelpRequestResponse struct {
	ID               string             `json:"id"`
	AttemptID        string             `json:"exam_attempt_id"`
	Sequence         int                `json:"sequence"`
	State            string             `json:"state"`
	RequestedAt      string             `json:"requested_at"`
	AnsweredAt       string             `json:"answered_at,omitempty"`
	AnsweredByUserID string             `json:"answered_by_user_id,omitempty"`
	AnsweredBy       *personRefResponse `json:"answered_by,omitempty"`
}

type requestExamAttemptHelpResponse struct {
	HelpRequest examAttemptHelpRequestResponse `json:"help_request"`
	Used        int                            `json:"used"`
	Limit       int                            `json:"limit"`
}

// examAttemptHelpWaitingResponse is the waiting request a view shows.
type examAttemptHelpWaitingResponse struct {
	ID          string `json:"id"`
	RequestedAt string `json:"requested_at"`
}

// examAttemptHelpAnswerResponse is the latest answer a candidate sees.
type examAttemptHelpAnswerResponse struct {
	State      string `json:"state"`
	AnsweredAt string `json:"answered_at"`
}

// managerExamAttemptHelpAnswerResponse is the latest answer, with the manager
// who gave it, so other managers know someone is on the way.
type managerExamAttemptHelpAnswerResponse struct {
	State            string             `json:"state"`
	AnsweredAt       string             `json:"answered_at"`
	AnsweredByUserID string             `json:"answered_by_user_id"`
	AnsweredBy       *personRefResponse `json:"answered_by,omitempty"`
}

// managerExamAttemptHelpResponse is how an attempt has used its help
// requests, as managers see it.
type managerExamAttemptHelpResponse struct {
	Limit      int                                   `json:"limit"`
	Used       int                                   `json:"used"`
	Waiting    *examAttemptHelpWaitingResponse       `json:"waiting"`
	LastAnswer *managerExamAttemptHelpAnswerResponse `json:"last_answer"`
}

// candidateHelpCapabilityResponse is what the candidate's help button needs.
type candidateHelpCapabilityResponse struct {
	Enabled    bool                            `json:"enabled"`
	Limit      int                             `json:"limit"`
	Used       int                             `json:"used"`
	Waiting    *examAttemptHelpWaitingResponse `json:"waiting"`
	LastAnswer *examAttemptHelpAnswerResponse  `json:"last_answer"`
}

func helpRequestResponseFromModel(request model.HelpRequest) examAttemptHelpRequestResponse {
	response := examAttemptHelpRequestResponse{
		ID:          request.ID.String(),
		AttemptID:   request.AttemptID.String(),
		Sequence:    request.Sequence,
		State:       string(request.State),
		RequestedAt: model.FormatRFC3339(request.RequestedAt),
	}
	if request.AnsweredAt.Valid {
		response.AnsweredAt = model.FormatRFC3339(request.AnsweredAt.Time)
	}
	return response
}

func helpWaitingResponse(request *model.HelpRequest) *examAttemptHelpWaitingResponse {
	if request == nil {
		return nil
	}
	return &examAttemptHelpWaitingResponse{ID: request.ID.String(), RequestedAt: model.FormatRFC3339(request.RequestedAt)}
}

// helpAnswerer is the manager who gave an attempt's latest answer, or the
// zero ID when none was given.
func helpAnswerer(summary store.ExamAttemptHelpSummary) model.UserID {
	if summary.LastAnswer == nil {
		return ""
	}
	return summary.LastAnswer.AnsweredByUserID
}

func managerHelpResponse(summary store.ExamAttemptHelpSummary, refs people.Refs) managerExamAttemptHelpResponse {
	response := managerExamAttemptHelpResponse{Limit: summary.Limit, Used: summary.Used, Waiting: helpWaitingResponse(summary.Waiting)}
	if answer := summary.LastAnswer; answer != nil && answer.AnsweredAt.Valid {
		response.LastAnswer = &managerExamAttemptHelpAnswerResponse{
			State:            string(answer.State),
			AnsweredAt:       model.FormatRFC3339(answer.AnsweredAt.Time),
			AnsweredByUserID: answer.AnsweredByUserID.String(),
			AnsweredBy:       personRef(refs, answer.AnsweredByUserID),
		}
	}
	return response
}

func candidateHelpResponse(capability store.CandidateHelpCapability) candidateHelpCapabilityResponse {
	response := candidateHelpCapabilityResponse{
		Enabled: capability.Enabled,
		Limit:   capability.Limit,
		Used:    capability.Used,
		Waiting: helpWaitingResponse(capability.Waiting),
	}
	if answer := capability.LastAnswer; answer != nil && answer.AnsweredAt.Valid {
		response.LastAnswer = &examAttemptHelpAnswerResponse{
			State: string(answer.State), AnsweredAt: model.FormatRFC3339(answer.AnsweredAt.Time),
		}
	}
	return response
}

func (h examAttemptHandlers) requestHelp(request route.Request) (route.Result, error) {
	access, err := candidateAccess(request)
	if err != nil {
		return route.Result{}, err
	}
	var body requestExamAttemptHelpRequest
	if err = decodeCandidateWorkspaceJSON(request, &body); err != nil {
		return route.Result{}, err
	}
	mutationAccess, err := candidateWorkspaceMutationAccess(access, candidateWorkspaceMutationAccessRequest(body))
	if err != nil {
		return route.Result{}, err
	}
	result, err := h.participations.RequestExamAttemptHelp(request.Context, request.Invocation(), participation.RequestHelpCommand{
		Access:         mutationAccess,
		IdempotencyKey: request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusCreated, requestExamAttemptHelpResponse{
		HelpRequest: helpRequestResponseFromModel(result.Request),
		Used:        result.Used,
		Limit:       result.Limit,
	}).WithHeaders(noStoreHeaders()), nil
}

func (h examAttemptHandlers) acknowledgeHelp(request route.Request) (route.Result, error) {
	return h.answerHelp(request, model.HelpRequestAcknowledged)
}

func (h examAttemptHandlers) disregardHelp(request route.Request) (route.Result, error) {
	return h.answerHelp(request, model.HelpRequestDisregarded)
}

func (h examAttemptHandlers) answerHelp(request route.Request, state model.HelpRequestState) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}
	requestID, err := route.PathID[model.HelpRequestID](request, "help_request_id")
	if err != nil {
		return route.Result{}, err
	}
	answered, err := h.participations.AnswerExamAttemptHelp(request.Context, request.Invocation(), participation.AnswerHelpCommand{
		ExamID:         examID,
		SittingID:      sittingID,
		AttemptID:      attemptID,
		RequestID:      requestID,
		State:          state,
		IdempotencyKey: request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}
	refs, err := namePeople(request, h.people, answered.AnsweredByUserID)
	if err != nil {
		return route.Result{}, err
	}
	response := helpRequestResponseFromModel(answered)
	response.AnsweredByUserID = answered.AnsweredByUserID.String()
	response.AnsweredBy = personRef(refs, answered.AnsweredByUserID)
	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}
