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

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type AcknowledgeCorrectionCommand struct {
	Access                    WorkspaceMutationAccess
	CorrectionRevisionID      model.ExamRevisionID
	ExpectedCurrentRevisionID model.ExamRevisionID
	IdempotencyKey            string
}

// CorrectionAcknowledgementResult carries the runtime capabilities the
// candidate may use after the correction.
type CorrectionAcknowledgementResult struct {
	CorrectionRevisionID model.ExamRevisionID
	CurrentRevisionID    model.ExamRevisionID
	AcknowledgedAt       model.OptionalTime
	RuntimeCapabilities  store.CandidateRuntimeCapabilities
}

// CorrectionPresentation is the live scope and capabilities after acknowledgement.
type CorrectionPresentation struct {
	AttemptID           model.ExamAttemptID
	SittingID           model.ExamSittingID
	RuntimeCapabilities store.CandidateRuntimeCapabilities
}

// AcknowledgeExamAttemptCorrection idempotently records that the live
// participation received a sitting correction, fenced by the participation
// generation and by ExpectedCurrentRevisionID.
func (s *Service) AcknowledgeExamAttemptCorrection(
	ctx context.Context,
	inv invocation.Invocation,
	command AcknowledgeCorrectionCommand,
) (_ CorrectionAcknowledgementResult, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	if s.candidatePresentation == nil {
		return CorrectionAcknowledgementResult{}, apperror.New("exam.attempt.unavailable")
	}
	selector, err := attemptaccess.Candidate(inv, command.Access.CandidateAccess)
	if err != nil ||
		!command.Access.ParticipationID.IsValid() ||
		command.Access.Generation < 1 ||
		!command.CorrectionRevisionID.IsValid() ||
		!command.ExpectedCurrentRevisionID.IsValid() {
		return CorrectionAcknowledgementResult{}, apperror.Invalid("exam.attempt.invalid", "correction_acknowledgement")
	}

	commandIdempotency, err := idempotency.Require(inv, store.ExamAttemptCorrectionAcknowledgementOperation, command.IdempotencyKey, struct {
		AttemptID                 string `json:"exam_attempt_id"`
		ParticipationID           string `json:"participation_id"`
		Generation                int64  `json:"generation"`
		CorrectionRevisionID      string `json:"correction_revision_id"`
		ExpectedCurrentRevisionID string `json:"expected_current_revision_id"`
	}{
		selector.AttemptID.String(),
		command.Access.ParticipationID.String(),
		command.Access.Generation,
		command.CorrectionRevisionID.String(),
		command.ExpectedCurrentRevisionID.String(),
	})
	if err != nil {
		return CorrectionAcknowledgementResult{}, err
	}

	input := store.ExamAttemptCorrectionAcknowledgement{
		Access:                    selector,
		ParticipationID:           command.Access.ParticipationID,
		Generation:                command.Access.Generation,
		CorrectionRevisionID:      command.CorrectionRevisionID,
		ExpectedCurrentRevisionID: command.ExpectedCurrentRevisionID,
	}
	target, err := s.attempts.ResolveCorrectionAcknowledgementTarget(ctx, input)
	if err != nil {
		return CorrectionAcknowledgementResult{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}

	resource := model.Resource{Type: model.ResourceExamSitting, ID: target.SittingID.String()}
	if err = s.auditor.RecordAuthorizationDecision(
		ctx,
		inv,
		model.ActionExamSittingParticipate,
		resource,
		model.RoleScopeClass,
		target.ClassID.String(),
		true,
	); err != nil {
		return CorrectionAcknowledgementResult{}, err
	}

	auditEvent, err := s.auditor.PrepareAtScope(
		ctx,
		inv,
		model.ActionExamSittingParticipate,
		resource,
		model.RoleScopeClass,
		target.ClassID.String(),
		store.ExamAttemptCorrectionAcknowledgementOperation,
		map[string]any{
			"exam_attempt_id":              target.AttemptID.String(),
			"correction_revision_id":       target.CorrectionRevisionID.String(),
			"expected_current_revision_id": target.CurrentRevisionID.String(),
		},
	)
	if err != nil {
		return CorrectionAcknowledgementResult{}, err
	}

	input.AuditEvent = auditEvent
	stored, err := s.attempts.AcknowledgeCorrection(ctx, &input, commandIdempotency)
	if err != nil {
		return CorrectionAcknowledgementResult{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}

	// The board counts acknowledgements, so its managers refetch after a new
	// one commits.
	if !stored.Replayed && !stored.Duplicate {
		if effectErr := examnotify.PublishSittingBoardChanged(ctx, s.publisher, target.ExamID, target.SittingID); effectErr != nil {
			s.publisher.Report(ctx, "manager.sitting_board.changed", effectErr)
		}
	}

	// The receipt is immutable; the gates are freshly resolved after commit,
	// including an exact replay or another correction published in the meantime.
	presentation, err := s.candidatePresentation(ctx, inv, command.Access.CandidateAccess)
	if err != nil {
		return CorrectionAcknowledgementResult{}, err
	}

	if presentation.AttemptID != target.AttemptID || presentation.SittingID != target.SittingID {
		return CorrectionAcknowledgementResult{}, apperror.New("exam.attempt.unavailable").Wrap(
			errors.New("inconsistent current acknowledgement presentation"),
		)
	}

	return CorrectionAcknowledgementResult{
		CorrectionRevisionID: stored.CorrectionRevisionID,
		CurrentRevisionID:    presentation.RuntimeCapabilities.ExamRevision.CurrentRevisionID,
		AcknowledgedAt:       model.OptionalTimeFrom(stored.AcknowledgedAt),
		RuntimeCapabilities:  presentation.RuntimeCapabilities,
	}, nil
}
