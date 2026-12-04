// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package participation

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// RequestHelpCommand is a candidate asking the exam's managers for help
// through their live participation.
type RequestHelpCommand struct {
	Access         WorkspaceMutationAccess
	IdempotencyKey string
}

// HelpRequestResult is the candidate's request, with how many of the
// attempt's requests are used and the exam's limit.
type HelpRequestResult struct {
	Request  model.HelpRequest
	Used     int
	Limit    int
	Replayed bool
}

// RequestExamAttemptHelp records a help request and tells the sitting's
// managers. The exam must allow help, no other request may be waiting, and
// the exam's limit must not be used up; the store checks all three under the
// attempt's lock. A request never pauses the clock or changes the attempt.
func (s *Service) RequestExamAttemptHelp(
	ctx context.Context,
	inv invocation.Invocation,
	command RequestHelpCommand,
) (_ HelpRequestResult, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	selector, err := attemptaccess.Candidate(inv, command.Access.CandidateAccess)
	if err != nil || !command.Access.ParticipationID.IsValid() || command.Access.Generation < 1 {
		return HelpRequestResult{}, apperror.Invalid("exam.attempt.invalid", "help_request")
	}
	// The connection proof resolves the attempt; the store then fences the
	// request to the exact participation generation.
	connection := selector
	selector.ParticipationID = command.Access.ParticipationID
	selector.Generation = command.Access.Generation

	commandIdempotency, err := idempotency.Require(inv, store.ExamAttemptHelpRequestOperation, command.IdempotencyKey, struct {
		AttemptID       string `json:"exam_attempt_id"`
		ParticipationID string `json:"participation_id"`
		Generation      int64  `json:"generation"`
	}{selector.AttemptID.String(), selector.ParticipationID.String(), selector.Generation})
	if err != nil {
		return HelpRequestResult{}, err
	}

	target, err := s.attempts.ResolveCandidateAccess(ctx, connection)
	if err != nil {
		return HelpRequestResult{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	if !target.ConsistentWith(connection) {
		return HelpRequestResult{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent help request target"))
	}

	resource := model.Resource{Type: model.ResourceExamSitting, ID: target.SittingID.String()}
	if err = s.auditor.RecordAuthorizationDecision(
		ctx, inv, model.ActionExamSittingParticipate, resource, model.RoleScopeClass, target.ClassID.String(), true,
	); err != nil {
		return HelpRequestResult{}, err
	}
	auditEvent, err := s.auditor.PrepareAtScope(
		ctx, inv, model.ActionExamSittingParticipate, resource, model.RoleScopeClass, target.ClassID.String(),
		store.ExamAttemptHelpRequestOperation,
		map[string]any{"exam_attempt_id": target.AttemptID.String()},
	)
	if err != nil {
		return HelpRequestResult{}, err
	}

	stored, err := s.attempts.RequestHelp(ctx, &store.ExamAttemptHelpRequestCreation{
		Access: selector, RequestID: model.NewHelpRequestID(), AuditEvent: auditEvent,
	}, commandIdempotency)
	if err != nil {
		return HelpRequestResult{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	if !stored.ConsistentWith(selector.AttemptID) || stored.SittingID != target.SittingID {
		return HelpRequestResult{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent help request outcome"))
	}

	if !stored.Replayed {
		if effectErr := s.publishHelpRequested(ctx, stored); effectErr != nil {
			s.publisher.Report(ctx, "exam_attempt_help_requested", effectErr)
		}
	}
	return HelpRequestResult{Request: stored.Request, Used: stored.Request.Sequence, Limit: stored.Limit, Replayed: stored.Replayed}, nil
}

func (s *Service) publishHelpRequested(ctx context.Context, stored *store.ExamAttemptHelpRequestResult) error {
	event, err := realtime.NewExamAttemptHelpRequestedEvent(stored.ExamID, stored.SittingID, stored.CandidateUserID, stored.Request)
	if err != nil {
		return err
	}
	activity, err := realtime.NewCandidateExamActivityChangedEvent(stored.CandidateUserID)
	if err != nil {
		return err
	}
	return errors.Join(
		s.publisher.Publish(ctx, event),
		examnotify.PublishSittingBoardChanged(ctx, s.publisher, stored.ExamID, stored.SittingID),
		s.publisher.Publish(ctx, activity),
	)
}

// AnswerHelpCommand is a manager acknowledging or disregarding a request.
type AnswerHelpCommand struct {
	ExamID         model.ExamID
	SittingID      model.ExamSittingID
	AttemptID      model.ExamAttemptID
	RequestID      model.HelpRequestID
	State          model.HelpRequestState
	IdempotencyKey string
}

// AnswerExamAttemptHelp answers a waiting request. Anyone who may manage the
// sitting may answer; the first answer wins. The candidate learns the answer
// but never who gave it.
func (s *Service) AnswerExamAttemptHelp(
	ctx context.Context,
	inv invocation.Invocation,
	command AnswerHelpCommand,
) (_ model.HelpRequest, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	principal := inv.Principal()
	if principal.Validate() != nil {
		return model.HelpRequest{}, apperror.New("authentication.token_invalid")
	}
	if !command.ExamID.IsValid() || !command.SittingID.IsValid() || !command.AttemptID.IsValid() ||
		!command.RequestID.IsValid() || !command.State.IsAnswer() {
		return model.HelpRequest{}, apperror.Invalid("exam.attempt.invalid", "help_answer")
	}
	commandIdempotency, err := idempotency.Require(inv, store.ExamAttemptHelpAnswerOperation, command.IdempotencyKey, struct {
		ExamID    string `json:"exam_id"`
		SittingID string `json:"exam_sitting_id"`
		AttemptID string `json:"exam_attempt_id"`
		RequestID string `json:"help_request_id"`
		State     string `json:"state"`
	}{command.ExamID.String(), command.SittingID.String(), command.AttemptID.String(), command.RequestID.String(), string(command.State)})
	if err != nil {
		return model.HelpRequest{}, err
	}

	management, err := s.sittingAccess.AuthorizeSittingManage(ctx, inv, command.SittingID)
	if err != nil {
		return model.HelpRequest{}, err
	}
	sitting, err := s.sittings.Resolve(ctx, command.SittingID)
	if err != nil {
		return model.HelpRequest{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	action := model.ActionExamSittingManage
	if management.Override {
		action = model.ActionExamSittingManageOverride
	}
	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     action,
		Resource:   model.Resource{Type: model.ResourceExamSitting, ID: command.SittingID.String()},
		ScopeType:  model.RoleScopeClass,
		ScopeID:    sitting.Sitting.ClassID.String(),
		Operation:  store.ExamAttemptHelpAnswerOperation,
		Value: map[string]any{
			"exam_id":         command.ExamID.String(),
			"exam_sitting_id": command.SittingID.String(),
			"exam_attempt_id": command.AttemptID.String(),
			"help_request_id": command.RequestID.String(),
			"state":           string(command.State),
		},
	})
	if err != nil {
		return model.HelpRequest{}, err
	}
	if sitting.Sitting.ExamID != command.ExamID {
		return model.HelpRequest{}, attemptfault.FailAudit(ctx, s.auditor, auditID, apperror.New("exam.attempt.not_found"))
	}

	input := &store.ExamAttemptHelpAnswer{
		ExamID: command.ExamID, SittingID: command.SittingID, AttemptID: command.AttemptID,
		RequestID: command.RequestID, State: command.State, ActorUserID: principal.UserID,
		ManagerOverride: management.Override, AuditEventID: auditID, AuditAt: s.now(),
	}
	stored, err := s.supervision.AnswerHelpRequest(ctx, input, commandIdempotency)
	if err != nil {
		return model.HelpRequest{}, attemptfault.FailAudit(ctx, s.auditor, auditID, err)
	}
	if !stored.ConsistentWith(input) {
		return model.HelpRequest{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent help answer outcome"))
	}
	if !stored.Replayed {
		if effectErr := s.publishHelpAnswered(ctx, stored); effectErr != nil {
			s.publisher.Report(ctx, "exam_attempt_help_answered", effectErr)
		}
	}
	return stored.Request, nil
}

func (s *Service) publishHelpAnswered(ctx context.Context, stored *store.ExamAttemptHelpAnswerResult) error {
	managerEvent, err := realtime.NewExamAttemptHelpAnsweredEvent(stored.ExamID, stored.SittingID, stored.CandidateUserID, stored.Request)
	if err != nil {
		return err
	}
	candidateEvent, err := realtime.NewCandidateExamAttemptHelpAnsweredEvent(stored.ExamID, stored.SittingID, stored.CandidateUserID, stored.Request)
	if err != nil {
		return err
	}
	return errors.Join(
		s.publisher.Publish(ctx, managerEvent),
		s.publisher.Publish(ctx, candidateEvent),
		examnotify.PublishSittingBoardChanged(ctx, s.publisher, stored.ExamID, stored.SittingID),
	)
}
