// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package review

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type SaveDecisionCommand struct {
	SubmissionID             model.SubmissionID
	ReviewID                 model.SubmissionReviewID
	FlagID                   model.IntegrityFlagID
	ExpectedReviewRevision   int64
	ExpectedDecisionRevision int64
	Outcome                  model.IntegrityReviewOutcome
	PrivateRationale         string
	IdempotencyKey           string
}

type UpdateDraftCommand struct {
	SubmissionID           model.SubmissionID
	ReviewID               model.SubmissionReviewID
	ExpectedReviewRevision int64
	ManagerNotes           string
	StudentRemarksMarkdown string
	IdempotencyKey         string
}

// SaveExamIntegrityDecision idempotently records a decision on one integrity
// flag, creating the review when ExpectedReviewRevision is zero. It is fenced
// by the expected review and decision revisions.
func (s *Service) SaveExamIntegrityDecision(
	ctx context.Context,
	inv invocation.Invocation,
	command SaveDecisionCommand,
) (_ Result, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !command.SubmissionID.IsValid() ||
		!command.FlagID.IsValid() ||
		command.ExpectedReviewRevision < 0 ||
		command.ExpectedDecisionRevision < 0 ||
		(command.ExpectedReviewRevision == 0 && !command.ReviewID.IsZero()) ||
		(command.ExpectedReviewRevision > 0 && !command.ReviewID.IsValid()) {
		return Result{}, apperror.Invalid("exam.integrity_review.invalid", "decision")
	}

	principal := inv.Principal()
	if principal.Validate() != nil {
		return Result{}, apperror.Invalid("exam.integrity_review.invalid", "principal")
	}

	commandIdempotency, err := prepareDecisionIdempotency(inv, command)
	if err != nil {
		return Result{}, err
	}

	reviewID := command.ReviewID
	if reviewID.IsZero() {
		reviewID = s.newReviewID()
	}

	decisionID := s.newDecisionID()
	// The content is checked before the caller is authorized, so the action is
	// not known yet.
	input := store.ExamIntegrityReviewDecisionMutation{
		Authority:    store.ExamAuthority{Principal: principal},
		SubmissionID: command.SubmissionID, ReviewID: reviewID, DecisionID: decisionID, FlagID: command.FlagID,
		Outcome: command.Outcome, PrivateRationale: command.PrivateRationale,
		ExpectedRevision: command.ExpectedDecisionRevision, ExpectedReviewRevision: command.ExpectedReviewRevision, ChangedAt: model.TimeUTC(s.now()),
	}
	if decisionErr := input.Validate(); decisionErr != nil {
		return Result{}, apperror.Invalid("exam.integrity_review.invalid", "decision").Wrap(decisionErr)
	}

	authority, authorization, err := s.authorizeReviewMutation(ctx, inv, command.SubmissionID)
	if err != nil {
		return Result{}, err
	}

	at := model.TimeUTC(s.now())
	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     authority.Action,
		Resource:   model.Resource{Type: model.ResourceSubmission, ID: command.SubmissionID.String()},
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    authorization.AcademicUnitID.String(),
		Operation:  store.ExamIntegrityReviewDecisionOperation,
		Value: map[string]any{
			"submission_id":              command.SubmissionID.String(),
			"integrity_flag_id":          command.FlagID.String(),
			"expected_review_revision":   command.ExpectedReviewRevision,
			"expected_decision_revision": command.ExpectedDecisionRevision,
			"outcome":                    string(command.Outcome),
		},
	})
	if err != nil {
		return Result{}, err
	}

	input.Authority, input.ChangedAt = authority, at
	input.AuditEventID, input.AuditAt = auditID, at
	stored, err := s.reviews.SaveDecision(ctx, &input, commandIdempotency)
	if err != nil {
		return Result{}, s.failAudit(ctx, auditID, err)
	}

	result, err := projectMutation(stored)
	if err != nil {
		return Result{}, err
	}
	if !result.Replayed && (result.Review.ID != reviewID || result.Decision == nil || result.Decision.ID != decisionID) {
		return Result{}, apperror.New("exam.integrity_review.unavailable").Wrap(errors.New("unexpected fresh Review decision identities"))
	}

	s.publishUnlessReplayed(ctx, "exam_integrity_review_changed", result, result.Replayed, s.publishReviewChanged)
	return result, nil
}

// UpdateExamIntegrityReview idempotently saves the draft notes and remarks,
// creating the review when ExpectedReviewRevision is zero.
func (s *Service) UpdateExamIntegrityReview(
	ctx context.Context,
	inv invocation.Invocation,
	command UpdateDraftCommand,
) (_ Result, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !command.SubmissionID.IsValid() ||
		command.ExpectedReviewRevision < 0 ||
		(command.ExpectedReviewRevision == 0 && !command.ReviewID.IsZero()) ||
		(command.ExpectedReviewRevision > 0 && !command.ReviewID.IsValid()) {
		return Result{}, apperror.Invalid("exam.integrity_review.invalid", "draft")
	}

	principal := inv.Principal()
	if principal.Validate() != nil {
		return Result{}, apperror.Invalid("exam.integrity_review.invalid", "principal")
	}

	commandIdempotency, err := prepareDraftIdempotency(inv, command)
	if err != nil {
		return Result{}, err
	}

	reviewID := command.ReviewID
	if reviewID.IsZero() {
		reviewID = s.newReviewID()
	}

	input := store.ExamIntegrityReviewDraftMutation{
		Authority:    store.ExamAuthority{Principal: principal},
		SubmissionID: command.SubmissionID, ReviewID: reviewID,
		ExpectedRevision: command.ExpectedReviewRevision, ManagerNotes: command.ManagerNotes,
		StudentRemarksMarkdown: command.StudentRemarksMarkdown, ChangedAt: model.TimeUTC(s.now()),
	}
	if err = input.Validate(); err != nil {
		return Result{}, apperror.Invalid("exam.integrity_review.invalid", "draft").Wrap(err)
	}

	authority, authorization, err := s.authorizeReviewMutation(ctx, inv, command.SubmissionID)
	if err != nil {
		return Result{}, err
	}

	at := model.TimeUTC(s.now())
	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     authority.Action,
		Resource:   model.Resource{Type: model.ResourceSubmission, ID: command.SubmissionID.String()},
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    authorization.AcademicUnitID.String(),
		Operation:  store.ExamIntegrityReviewDraftOperation,
		Value:      map[string]any{"submission_id": command.SubmissionID.String(), "expected_review_revision": command.ExpectedReviewRevision},
	})
	if err != nil {
		return Result{}, err
	}

	input.Authority, input.ChangedAt = authority, at
	input.AuditEventID, input.AuditAt = auditID, at
	stored, err := s.reviews.UpdateDraft(ctx, &input, commandIdempotency)
	if err != nil {
		return Result{}, s.failAudit(ctx, auditID, err)
	}

	result, err := projectMutation(stored)
	if err != nil {
		return Result{}, err
	}
	if !result.Replayed && result.Review.ID != reviewID {
		return Result{}, apperror.New("exam.integrity_review.unavailable").Wrap(errors.New("unexpected fresh Review identity"))
	}

	s.publishUnlessReplayed(ctx, "exam_integrity_review_changed", result, result.Replayed, s.publishReviewChanged)
	return result, nil
}
