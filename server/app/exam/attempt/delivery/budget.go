// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
package delivery

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type DeliveryBudgetQuery struct {
	Access          attemptaccess.CandidateAccess
	ParticipationID model.AttemptParticipationID
}
type StopDeliveryDetailsCommand struct {
	Access         attemptaccess.CandidateAccess
	Request        model.StopDeliveryDetails
	IdempotencyKey string
}

// DeliveryBudget returns the native and browser delivery quota usage for one
// participation.
func (s *Service) DeliveryBudget(
	ctx context.Context,
	inv invocation.Invocation,
	query DeliveryBudgetQuery,
) (_ *model.DeliveryBudgetSnapshot, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	if !query.ParticipationID.IsValid() {
		return nil, apperror.Invalid("exam.attempt.invalid", "participation_id")
	}

	deliveryAccess, err := nativeDeliverySelector(inv, NativeDeliveryQuery{Access: query.Access, StreamID: query.ParticipationID.String()})
	if err != nil {
		return nil, err
	}

	value, err := s.deliveryBudget.DeliveryBudget(
		ctx,
		store.DeliveryBudgetAccess{Access: deliveryAccess.Access, ParticipationID: query.ParticipationID},
	)
	if err != nil {
		return nil, deliveryStoreError(err)
	}
	if value == nil || value.Validate() != nil || value.ParticipationID != query.ParticipationID {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
	}

	return value, nil
}

// StopDeliveryDetails idempotently stops detailed delivery for one family
// (native or browser) after a local loss inventory.
func (s *Service) StopDeliveryDetails(
	ctx context.Context,
	inv invocation.Invocation,
	command StopDeliveryDetailsCommand,
) (_ *model.StopDeliveryDetailsResult, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	candidateAccess, err := attemptaccess.Candidate(inv, command.Access)
	if err != nil {
		return nil, err
	}
	if command.Request.Validate() != nil {
		return nil, apperror.Invalid("exam.attempt.invalid", "stop_delivery_details")
	}

	commandIdempotency, err := idempotency.Require(inv, store.DeliveryStopDetailsOperation, command.IdempotencyKey, struct {
		Attempt model.ExamAttemptID
		Request model.StopDeliveryDetails
	}{candidateAccess.AttemptID, command.Request})
	if err != nil {
		return nil, err
	}

	target, err := s.deliveryBudget.ResolveLiveDeliveryTarget(ctx, candidateAccess)
	if err != nil {
		return nil, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	if target == nil || !target.SittingID.IsValid() || !target.ClassID.IsValid() {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
	}

	audit, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     model.ActionExamSittingParticipate,
		Resource:   model.Resource{Type: model.ResourceExamSitting, ID: target.SittingID.String()},
		ScopeType:  model.RoleScopeClass,
		ScopeID:    target.ClassID.String(),
		Operation:  store.DeliveryStopDetailsOperation,
		Value:      map[string]any{"family": command.Request.Family},
	})
	if err != nil {
		return nil, err
	}

	value, err := s.deliveryBudget.StopDeliveryDetails(
		ctx,
		&store.DeliveryDetailsStop{Access: candidateAccess, Request: command.Request, AuditEventID: audit, AuditAt: s.now()},
		commandIdempotency,
	)
	if err != nil {
		return nil, attemptfault.FailAudit(ctx, s.auditor, audit, deliveryStoreError(err))
	}
	if value == nil || value.Validate(command.Request.Family) != nil {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
	}

	return value, nil
}
