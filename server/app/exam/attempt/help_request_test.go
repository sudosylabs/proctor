// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func helpAccessTarget(f *fixture, access participation.WorkspaceMutationAccess) *store.CandidateAttemptAccessTarget {
	return &store.CandidateAttemptAccessTarget{ExamID: f.sitting.ExamID, AttemptID: f.attemptID, SittingID: f.sitting.ID,
		ClassID: f.sitting.ClassID, CandidateUserID: f.userID, ParticipationID: access.ParticipationID, Generation: access.Generation}
}

func waitingHelpRequest(f *fixture, sequence int) model.HelpRequest {
	return model.HelpRequest{ID: model.NewHelpRequestID(), AttemptID: f.attemptID, ParticipationID: model.NewAttemptParticipationID(),
		Generation: 1, Sequence: sequence, State: model.HelpRequestWaiting, RequestedAt: f.at}
}

func helpRequestResult(f *fixture, request model.HelpRequest, limit int, replayed bool) *store.ExamAttemptHelpRequestResult {
	return &store.ExamAttemptHelpRequestResult{ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, ClassID: f.sitting.ClassID,
		CandidateUserID: f.userID, Request: request, Limit: limit, Replayed: replayed}
}

func TestRequestHelpPassesTheLiveParticipationAndTellsManagersAfterCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	access := validWorkspaceMutationAccess(f)
	f.persistence.accessTarget = helpAccessTarget(f, access)
	request := waitingHelpRequest(f, 2)
	f.persistence.helpRequestResult = helpRequestResult(f, request, 3, false)

	result, err := f.participation.RequestExamAttemptHelp(context.Background(), f.inv,
		participation.RequestHelpCommand{Access: access, IdempotencyKey: "help-key"})
	require.NoError(t, err)
	require.Equal(t, participation.HelpRequestResult{Request: request, Used: 2, Limit: 3}, result)

	input := f.persistence.helpRequest
	require.NotNil(t, input)
	require.Equal(t, f.attemptID, input.Access.AttemptID)
	require.Equal(t, f.inv.Principal().UserID, input.Access.CandidateUserID)
	require.Equal(t, access.ParticipationID, input.Access.ParticipationID)
	require.Equal(t, access.Generation, input.Access.Generation)
	require.Equal(t, model.HashToken(access.ContinuityCredential), input.Access.ContinuityCredentialHash)
	require.True(t, input.RequestID.IsValid())
	require.Equal(t, model.AuditStatusAttempt, input.AuditEvent.Status)
	prepared := decodeAuditRecord(t, input.AuditEvent)
	require.Equal(t, model.ActionExamSittingParticipate, prepared.action)
	require.Equal(t, store.ExamAttemptHelpRequestOperation, prepared.operation)
	require.NotContains(t, fmt.Sprintf("%#v", prepared.values), access.ContinuityCredential)
	require.Equal(t, store.ExamAttemptHelpRequestOperation, f.persistence.idempotency.Operation)

	// The decision is recorded before the request commits; managers and the
	// candidate's other screens hear of it only after.
	require.Equal(t, []string{"decision:exam.sitting.participate:success", "help.request", "effects"}, f.order)
	pub := published(t)
	require.Equal(t, []realtimetest.Call{
		pub(realtime.NewExamAttemptHelpRequestedEvent(f.sitting.ExamID, f.sitting.ID, f.userID, request)),
		sittingBoardChangedCall(t, f.sitting.ExamID, f.sitting.ID),
		pub(realtime.NewCandidateExamActivityChangedEvent(f.userID)),
	}, f.publisher.Calls())
}

func TestRequestHelpReplayTellsNoOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	access := validWorkspaceMutationAccess(f)
	f.persistence.accessTarget = helpAccessTarget(f, access)
	f.persistence.helpRequestResult = helpRequestResult(f, waitingHelpRequest(f, 1), 1, true)

	result, err := f.participation.RequestExamAttemptHelp(context.Background(), f.inv,
		participation.RequestHelpCommand{Access: access, IdempotencyKey: "help-key"})
	require.NoError(t, err)
	require.True(t, result.Replayed)
	require.Empty(t, f.publisher.Calls())
}

func TestRequestHelpMapsTheStoreRefusals(t *testing.T) {
	t.Parallel()
	for constraint, code := range map[string]string{
		"help_disabled":        "exam.attempt.help_disabled",
		"help_limit":           "exam.attempt.help_limit_reached",
		"help_request_waiting": "exam.attempt.help_request_waiting",
	} {
		t.Run(constraint, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			access := validWorkspaceMutationAccess(f)
			f.persistence.accessTarget = helpAccessTarget(f, access)
			f.persistence.helpRequestErr = store.NewErrConflict("exam_attempt_help_request", constraint, nil)

			_, err := f.participation.RequestExamAttemptHelp(context.Background(), f.inv,
				participation.RequestHelpCommand{Access: access, IdempotencyKey: "help-key"})
			require.True(t, apperror.Is(err, code), "error=%v", err)
			require.Empty(t, f.publisher.Calls())
		})
	}
}

func TestRequestHelpRejectsAMissingParticipationBeforeTheStore(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	access := validWorkspaceMutationAccess(f)
	access.Generation = 0
	_, err := f.participation.RequestExamAttemptHelp(context.Background(), f.inv,
		participation.RequestHelpCommand{Access: access, IdempotencyKey: "help-key"})
	require.True(t, apperror.Is(err, "exam.attempt.invalid"), "error=%v", err)
	require.Nil(t, f.persistence.helpRequest)
}

func answeredHelpResult(f *fixture, managerID model.UserID, state model.HelpRequestState, replayed bool) *store.ExamAttemptHelpAnswerResult {
	request := waitingHelpRequest(f, 1)
	request.State, request.AnsweredAt, request.AnsweredByUserID = state, model.OptionalTimeFrom(f.at.Add(time.Minute)), managerID
	return &store.ExamAttemptHelpAnswerResult{ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, ClassID: f.sitting.ClassID,
		CandidateUserID: f.userID, Request: request, Replayed: replayed}
}

func answerHelpCommand(f *fixture, requestID model.HelpRequestID, state model.HelpRequestState) participation.AnswerHelpCommand {
	return participation.AnswerHelpCommand{ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID,
		RequestID: requestID, State: state, IdempotencyKey: "answer-key"}
}

func TestAnswerHelpAuthorizesAuditsAndTellsTheCandidateWithoutTheManager(t *testing.T) {
	t.Parallel()
	for _, state := range []model.HelpRequestState{model.HelpRequestAcknowledged, model.HelpRequestDisregarded} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			managerID := useManagerCall(f)
			stored := answeredHelpResult(f, managerID, state, false)
			f.persistence.helpAnswerResult = stored

			answered, err := f.participation.AnswerExamAttemptHelp(context.Background(), f.inv, answerHelpCommand(f, stored.Request.ID, state))
			require.NoError(t, err)
			require.Equal(t, stored.Request, answered)

			input := f.persistence.helpAnswer
			require.NotNil(t, input)
			require.Equal(t, store.ExamAttemptHelpAnswer{ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID,
				RequestID: stored.Request.ID, State: state,
				Authority: store.ExamAuthority{Principal: f.inv.Principal(), Action: model.ActionExamSittingManage}, AuditEventID: input.AuditEventID, AuditAt: f.at}, *input)
			require.NotEmpty(t, input.AuditEventID)
			require.Equal(t, store.ExamAttemptHelpAnswerOperation, f.audit().operation)
			require.Equal(t, model.ActionExamSittingManage, f.audit().action)
			require.Equal(t, managerID, f.persistence.idempotency.UserID)

			accesstest.RequireContract(t, f.order, nil,
				"grants", "decision:exam.sitting.manage:success", "sitting", "audit-begin:exam.sitting.manage", "help.answer", "effects")
			pub := published(t)
			candidateEvent, err := realtime.NewCandidateExamAttemptHelpAnsweredEvent(f.sitting.ExamID, f.sitting.ID, f.userID, stored.Request)
			require.NoError(t, err)
			require.Equal(t, []realtimetest.Call{
				pub(realtime.NewExamAttemptHelpAnsweredEvent(f.sitting.ExamID, f.sitting.ID, f.userID, stored.Request)),
				pub(candidateEvent, nil),
				sittingBoardChangedCall(t, f.sitting.ExamID, f.sitting.ID),
			}, f.publisher.Calls())
			require.NotContains(t, fmt.Sprintf("%#v", candidateEvent), managerID.String())
		})
	}
}

func TestAnswerHelpReplayTellsNoOneAndKeepsTheOverride(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	managerID := useManagerCall(f)
	useManagerOverride(f)
	stored := answeredHelpResult(f, managerID, model.HelpRequestAcknowledged, true)
	f.persistence.helpAnswerResult = stored

	_, err := f.participation.AnswerExamAttemptHelp(context.Background(), f.inv, answerHelpCommand(f, stored.Request.ID, model.HelpRequestAcknowledged))
	require.NoError(t, err)
	require.False(t, f.persistence.helpAnswer.Authority.NeedsManager())
	require.Equal(t, model.ActionExamSittingManageOverride, f.audit().action)
	require.Empty(t, f.publisher.Calls())
}

func TestAnswerHelpFailsTheAuditWhenTheRequestIsNoLongerWaiting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	useManagerCall(f)
	f.persistence.helpAnswerErr = store.NewErrConflict("exam_attempt_help_request", "help_request_state", nil)

	_, err := f.participation.AnswerExamAttemptHelp(context.Background(), f.inv,
		answerHelpCommand(f, model.NewHelpRequestID(), model.HelpRequestDisregarded))
	require.True(t, apperror.Is(err, "exam.attempt.state_conflict"), "error=%v", err)
	require.Equal(t, "exam.attempt.state_conflict", f.audit().failedCode)
	require.Empty(t, f.publisher.Calls())
}

func TestAnswerHelpConcealsTheAttemptFromNonManagers(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func(*fixture) model.UserID{"reviewer": useReviewerCall, "outsider": useOutsiderCall} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			call(f)
			_, err := f.participation.AnswerExamAttemptHelp(context.Background(), f.inv,
				answerHelpCommand(f, model.NewHelpRequestID(), model.HelpRequestAcknowledged))
			require.True(t, apperror.Is(err, "resource.not_found"), "error=%v", err)
			require.Nil(t, f.persistence.helpAnswer)
			require.Empty(t, f.publisher.Calls())
		})
	}
}

func TestAnswerHelpRejectsWaitingAsAnAnswer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	useManagerCall(f)
	_, err := f.participation.AnswerExamAttemptHelp(context.Background(), f.inv,
		answerHelpCommand(f, model.NewHelpRequestID(), model.HelpRequestWaiting))
	require.True(t, apperror.Is(err, "exam.attempt.invalid"), "error=%v", err)
	require.Nil(t, f.persistence.helpAnswer)
}
