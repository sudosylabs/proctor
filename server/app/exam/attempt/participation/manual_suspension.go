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

	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ManualSuspensionCommand is a manager's kick, which blocks an active attempt
// until an authorized re-allow.
type ManualSuspensionCommand struct {
	ExamID                  model.ExamID
	SittingID               model.ExamSittingID
	AttemptID               model.ExamAttemptID
	ExpectedAttemptRevision int64
	PrivateReason           string
	IdempotencyKey          string
}

// ManualSuspensionResult never carries the private reason. Connection is the
// kicked generation's latest connection, if any; ConnectionClosed is true when
// the kick closed it.
type ManualSuspensionResult struct {
	ExamID           model.ExamID
	SittingID        model.ExamSittingID
	ClassID          model.ClassID
	CandidateUserID  model.UserID
	Attempt          model.ExamAttempt
	Participation    store.ExamAttemptParticipationView
	Connection       *store.ExamAttemptManagerConnection
	ConnectionClosed bool
	Suspension       store.ExamAttemptSuspensionView
	Replayed         bool
}

// SuspendExamAttempt ends the live generation and opens a manual suspension
// atomically. A kick past the sitting's scheduled end is refused; a kick of a
// generation whose lease already lapsed records that connection loss and is
// refused as connection_lost.
func (s *Service) SuspendExamAttempt(
	ctx context.Context,
	inv invocation.Invocation,
	command ManualSuspensionCommand,
) (_ ManualSuspensionResult, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	principal := inv.Principal()
	if principal.Validate() != nil {
		return ManualSuspensionResult{}, apperror.New("authentication.token_invalid")
	}

	if !command.ExamID.IsValid() ||
		!command.SittingID.IsValid() ||
		!command.AttemptID.IsValid() ||
		command.ExpectedAttemptRevision < 1 ||
		!model.IsValidAttemptSuspensionPrivateReason(command.PrivateReason) {
		return ManualSuspensionResult{}, apperror.Invalid("exam.attempt.invalid", "manual_suspension")
	}

	commandIdempotency, err := prepareManualSuspensionIdempotency(inv, command)
	if err != nil {
		return ManualSuspensionResult{}, err
	}

	management, err := s.sittingAccess.AuthorizeSittingManage(ctx, inv, command.SittingID)
	override := management.Override
	if err != nil {
		return ManualSuspensionResult{}, err
	}

	sitting, err := s.sittings.Resolve(ctx, command.SittingID)
	if err != nil {
		return ManualSuspensionResult{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}

	action := model.ActionExamSittingManage
	if override {
		action = model.ActionExamSittingManageOverride
	}

	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     action,
		Resource:   model.Resource{Type: model.ResourceExamSitting, ID: command.SittingID.String()},
		ScopeType:  model.RoleScopeClass,
		ScopeID:    sitting.Sitting.ClassID.String(),
		Operation:  store.ExamAttemptSuspendOperation,
		Value: map[string]any{
			"exam_id":                   command.ExamID.String(),
			"exam_sitting_id":           command.SittingID.String(),
			"exam_attempt_id":           command.AttemptID.String(),
			"expected_attempt_revision": command.ExpectedAttemptRevision,
		},
	})
	if err != nil {
		return ManualSuspensionResult{}, err
	}
	if sitting.Sitting.ExamID != command.ExamID {
		return ManualSuspensionResult{}, attemptfault.FailAudit(ctx, s.auditor, auditID, apperror.New("exam.attempt.not_found"))
	}

	managerSnapshot, err := s.attemptViews.Get(ctx, command.ExamID, command.AttemptID)
	if err != nil {
		return ManualSuspensionResult{}, attemptfault.FailAudit(ctx, s.auditor, auditID, err)
	}

	if !managerSnapshot.SuspensionActiveOrAbsent() {
		return ManualSuspensionResult{}, attemptfault.FailAudit(
			ctx, s.auditor,
			auditID,
			apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent manual suspension Attempt projection")),
		)
	}

	if managerSnapshot.Attempt.SittingID != command.SittingID || managerSnapshot.Attempt.CandidateUserID == principal.UserID {
		return ManualSuspensionResult{}, attemptfault.FailAudit(ctx, s.auditor, auditID, apperror.New("exam.attempt.not_found"))
	}

	suspensionID := s.newSuspensionID()
	if !suspensionID.IsValid() {
		return ManualSuspensionResult{}, attemptfault.FailAudit(ctx, s.auditor, auditID, apperror.Invalid("exam.attempt.invalid", "suspension_id"))
	}

	stored, err := s.supervision.SuspendAttempt(ctx, &store.ExamAttemptManualSuspension{
		ExamID:           command.ExamID,
		SittingID:        command.SittingID,
		AttemptID:        command.AttemptID,
		SuspensionID:     suspensionID,
		ActorUserID:      principal.UserID,
		ManagerOverride:  override,
		ExpectedRevision: command.ExpectedAttemptRevision,
		PrivateReason:    command.PrivateReason,
		AuditEventID:     auditID,
		AuditAt:          s.now(),
	}, commandIdempotency)
	var conflict *store.ErrConflict
	if errors.As(err, &conflict) && conflict.Constraint == "attempt_participation_expired" {
		// The generation lapsed before the kick: that is connection loss, which
		// the kick must not erase. Record it as the scanner would and refuse
		// with an outcome the manager can act on.
		latest := managerSnapshot.LatestParticipation
		if latest == nil || !latest.ID.IsValid() || latest.Generation < 1 {
			return ManualSuspensionResult{}, attemptfault.FailAudit(ctx, s.auditor, auditID, apperror.New("exam.attempt.connection_lost").Wrap(err))
		}

		return ManualSuspensionResult{}, attemptfault.FailAudit(
			ctx, s.auditor,
			auditID,
			s.expireLapsedParticipation(ctx, command.AttemptID, latest.ID, latest.Generation, err),
		)
	}

	if err != nil {
		return ManualSuspensionResult{}, attemptfault.FailAudit(ctx, s.auditor, auditID, err)
	}

	result, err := projectManualSuspension(stored, command)
	if err != nil {
		return ManualSuspensionResult{}, err
	}

	if !result.Replayed {
		if effectErr := s.effects.AttemptSuspendedByManager(ctx, result); effectErr != nil {
			s.publisher.Report(ctx, "exam_attempt_suspended_by_manager", effectErr)
		}
	}

	return result, nil
}

func projectManualSuspension(stored *store.ExamAttemptManualSuspensionResult, command ManualSuspensionCommand) (ManualSuspensionResult, error) {
	if !stored.Suspended(command.ExpectedAttemptRevision) {
		return ManualSuspensionResult{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent Attempt manual suspension outcome"))
	}

	result := ManualSuspensionResult{
		ExamID:           stored.ExamID,
		SittingID:        stored.SittingID,
		ClassID:          stored.ClassID,
		CandidateUserID:  stored.CandidateUserID,
		Attempt:          *stored.Attempt,
		Participation:    *stored.Participation,
		ConnectionClosed: stored.ConnectionClosed,
		Suspension:       *stored.Suspension,
		Replayed:         stored.Replayed,
	}
	if stored.Connection != nil {
		connection := *stored.Connection
		result.Connection = &connection
	}

	return result, nil
}
