// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package delivery

import (
	"context"
	"errors"
	"slices"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type NativeDeliveryQuery struct {
	Access   attemptaccess.CandidateAccess
	StreamID string
}
type NativeDeliveryGapsCommand struct {
	Query          NativeDeliveryQuery
	Declaration    model.DeclareDeliveryGaps
	IdempotencyKey string
}
type NativeDeliveryFinalCommand struct {
	Query          NativeDeliveryQuery
	Declaration    model.FinalDeliveryDeclaration
	IdempotencyKey string
}
type NativeDeliverySummaryCommand struct {
	IdempotencyKey string
	Query          NativeDeliveryQuery
	Summary        model.UnretainedDeliverySummary
}

func nativeDeliverySelector(inv invocation.Invocation, query NativeDeliveryQuery) (store.NativeDeliveryAccess, error) {
	p := inv.Principal()
	if p.Validate() != nil || p.CredentialType != model.CredentialSessionAccess {
		return store.NativeDeliveryAccess{}, apperror.New("authentication.token_invalid")
	}
	if !p.HasRegisteredDesktopKey() {
		return store.NativeDeliveryAccess{}, apperror.New("exam.attempt.registered_desktop_required")
	}

	a := query.Access
	if !a.AttemptID.IsValid() ||
		!model.IsValidAgreementID(query.StreamID) ||
		a.ConnectionID != "" && !a.ConnectionID.IsValid() ||
		a.ContinuityCredential != "" && !model.IsValidCredentialToken(a.ContinuityCredential) ||
		(a.ConnectionID == "") != (a.ContinuityCredential == "") {
		return store.NativeDeliveryAccess{}, apperror.Invalid("exam.attempt.invalid", "native_delivery_access")
	}

	credentialHash := ""
	if a.ContinuityCredential != "" {
		credentialHash = model.HashToken(a.ContinuityCredential)
	}

	return store.NativeDeliveryAccess{
		Access: store.CandidateAttemptProof{
			AttemptID:                a.AttemptID,
			ConnectionID:             a.ConnectionID,
			ContinuityCredentialHash: credentialHash,
			CandidateUserID:          p.UserID,
			SessionID:                p.SessionID,
			DesktopRegistrationID:    p.DesktopRegistrationID,
			DPoPKeyThumbprint:        p.DPoPKeyThumbprint,
		},
		StreamID: query.StreamID,
	}, nil
}

// NativeDeliveryStatus returns one native stream's delivery status, as seen
// from a registered desktop.
func (s *Service) NativeDeliveryStatus(
	ctx context.Context,
	inv invocation.Invocation,
	query NativeDeliveryQuery,
) (_ *model.NativeSecurityStreamStatus, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	a, err := nativeDeliverySelector(inv, query)
	if err != nil {
		return nil, err
	}

	value, err := s.nativeDelivery.NativeDeliveryStatus(ctx, a)
	if err != nil {
		return nil, s.nativeDeliveryFailure(ctx, a, err)
	}
	if value == nil || value.Validate() != nil || value.StreamID != query.StreamID {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}

	return value, nil
}

// NativeDeliveryReceipt returns the receipt for the batch with the given
// sequence in one stream.
func (s *Service) NativeDeliveryReceipt(
	ctx context.Context,
	inv invocation.Invocation,
	query NativeDeliveryQuery,
	sequence int64,
) (_ *model.NativeBatchReceipt, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	a, err := nativeDeliverySelector(inv, query)
	if err != nil {
		return nil, err
	}
	if sequence < 1 || sequence > model.NativeParticipationPositionLimit {
		return nil, apperror.Invalid("exam.attempt.invalid", "batch_sequence")
	}

	value, err := s.nativeDelivery.NativeDeliveryReceipt(ctx, a, sequence)
	if err != nil {
		return nil, s.nativeDeliveryFailure(ctx, a, err)
	}
	if value == nil || value.Validate() != nil || value.StreamID != query.StreamID || value.BatchSequence != sequence {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}

	return value, nil
}
func (s *Service) beginNativeDeliveryAudit(
	ctx context.Context,
	inv invocation.Invocation,
	deliveryAccess store.NativeDeliveryAccess,
	operation string,
) (model.AuditEventID, error) {
	target, err := s.nativeDelivery.ResolveNativeDeliveryTarget(ctx, deliveryAccess)
	if err != nil {
		return "", deliveryStoreError(err)
	}
	if target == nil || !target.SittingID.IsValid() || !target.ClassID.IsValid() {
		return "", apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}

	return s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     model.ActionExamSittingParticipate,
		Resource:   model.Resource{Type: model.ResourceExamSitting, ID: target.SittingID.String()},
		ScopeType:  model.RoleScopeClass,
		ScopeID:    target.ClassID.String(),
		Operation:  operation,
		Value:      map[string]any{"stream_id": deliveryAccess.StreamID},
	})
}

// DeclareNativeDeliveryGaps idempotently records batches the client can no
// longer deliver.
func (s *Service) DeclareNativeDeliveryGaps(
	ctx context.Context,
	inv invocation.Invocation,
	command NativeDeliveryGapsCommand,
) (_ *model.DeliveryGapReceipt, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	deliveryAccess, err := nativeDeliverySelector(inv, command.Query)
	if err != nil {
		return nil, err
	}
	if command.Declaration.Validate() != nil {
		return nil, apperror.Invalid("exam.attempt.invalid", "delivery_gaps")
	}

	commandIdempotency, err := idempotency.Require(inv, store.NativeDeliveryGapsOperation, command.IdempotencyKey, struct {
		AttemptID   model.ExamAttemptID
		StreamID    string
		Declaration model.DeclareDeliveryGaps
	}{deliveryAccess.Access.AttemptID, deliveryAccess.StreamID, command.Declaration})
	if err != nil {
		return nil, err
	}

	audit, err := s.beginNativeDeliveryAudit(ctx, inv, deliveryAccess, store.NativeDeliveryGapsOperation)
	if err != nil {
		return nil, err
	}

	value, err := s.nativeDelivery.DeclareNativeDeliveryGaps(
		ctx,
		&store.NativeDeliveryGapDeclaration{Access: deliveryAccess, Declaration: command.Declaration, AuditEventID: audit, AuditAt: s.now()},
		commandIdempotency,
	)
	if err != nil {
		var capacity *model.DeliveryMetadataCapacity
		if errors.As(err, &capacity) {
			return nil, s.nativeDeliveryFailure(ctx, deliveryAccess, err)
		}

		var refusal *store.NativeDeliveryRefusal
		if errors.As(err, &refusal) {
			return nil, s.nativeDeliveryFailure(ctx, deliveryAccess, err)
		}

		return nil, attemptfault.FailAudit(ctx, s.auditor, audit, s.nativeDeliveryFailure(ctx, deliveryAccess, err))
	}

	if value == nil ||
		value.DeclarationID != command.Declaration.DeclarationID ||
		value.DeclarationRevision < 1 ||
		!model.IsValidSHA256Fingerprint(value.RequestDigest) {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}

	return value, nil
}

// SealNativeDelivery idempotently records a stream's final delivered
// sequence, fenced by the declaration's expected revision.
func (s *Service) SealNativeDelivery(
	ctx context.Context,
	inv invocation.Invocation,
	command NativeDeliveryFinalCommand,
) (_ *model.NativeSecurityStreamStatus, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	deliveryAccess, err := nativeDeliverySelector(inv, command.Query)
	if err != nil {
		return nil, err
	}
	if command.Declaration.Validate() != nil {
		return nil, apperror.Invalid("exam.attempt.invalid", "delivery_final")
	}

	commandIdempotency, err := idempotency.Require(inv, store.NativeDeliveryFinalOperation, command.IdempotencyKey, struct {
		AttemptID   model.ExamAttemptID
		StreamID    string
		Declaration model.FinalDeliveryDeclaration
	}{deliveryAccess.Access.AttemptID, deliveryAccess.StreamID, command.Declaration})
	if err != nil {
		return nil, err
	}

	audit, err := s.beginNativeDeliveryAudit(ctx, inv, deliveryAccess, store.NativeDeliveryFinalOperation)
	if err != nil {
		return nil, err
	}

	value, err := s.nativeDelivery.SealNativeDelivery(
		ctx,
		&store.NativeDeliveryFinalDeclaration{Access: deliveryAccess, Declaration: command.Declaration, AuditEventID: audit, AuditAt: s.now()},
		commandIdempotency,
	)
	if err != nil {
		var capacity *model.DeliveryMetadataCapacity
		if errors.As(err, &capacity) {
			return nil, s.nativeDeliveryFailure(ctx, deliveryAccess, err)
		}

		var refusal *store.NativeDeliveryRefusal
		if errors.As(err, &refusal) {
			return nil, s.nativeDeliveryFailure(ctx, deliveryAccess, err)
		}

		return nil, attemptfault.FailAudit(ctx, s.auditor, audit, s.nativeDeliveryFailure(ctx, deliveryAccess, err))
	}

	if value == nil || value.Validate() != nil || value.StreamID != deliveryAccess.StreamID {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}

	return value, nil
}

// UpdateNativeDeliverySummary idempotently records the client's summary of
// records it did not retain.
func (s *Service) UpdateNativeDeliverySummary(
	ctx context.Context,
	inv invocation.Invocation,
	command NativeDeliverySummaryCommand,
) (_ *model.NativeSecurityStreamStatus, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	deliveryAccess, err := nativeDeliverySelector(inv, command.Query)
	if err != nil {
		return nil, err
	}
	if command.Summary.Validate() != nil {
		return nil, apperror.Invalid("exam.attempt.invalid", "delivery_summary")
	}

	commandIdempotency, err := idempotency.Require(inv, store.NativeDeliverySummaryOperation, command.IdempotencyKey, struct {
		AttemptID model.ExamAttemptID
		StreamID  string
		Summary   model.UnretainedDeliverySummary
	}{deliveryAccess.Access.AttemptID, deliveryAccess.StreamID, command.Summary})
	if err != nil {
		return nil, err
	}

	audit, err := s.beginNativeDeliveryAudit(ctx, inv, deliveryAccess, store.NativeDeliverySummaryOperation)
	if err != nil {
		return nil, err
	}

	value, err := s.nativeDelivery.UpdateNativeDeliverySummary(
		ctx,
		&store.NativeDeliverySummaryUpdate{Access: deliveryAccess, Summary: command.Summary, AuditEventID: audit, AuditAt: s.now()},
		commandIdempotency,
	)
	if err != nil {
		return nil, attemptfault.FailAudit(ctx, s.auditor, audit, s.nativeDeliveryFailure(ctx, deliveryAccess, err))
	}
	if value == nil || value.Validate() != nil || value.StreamID != deliveryAccess.StreamID {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}

	return value, nil
}

var nativeDeliveryStoreErrors = attemptfault.StoreErrors.With(slices.Concat(
	[]apperror.StoreRule{
		{Kind: apperror.StoreSentinel, Sentinel: model.ErrDeliveryExpired, Code: "exam.delivery.upload_expired"},
		{Kind: apperror.StoreSentinel, Sentinel: model.ErrDeliveryConflict, Code: "exam.delivery.declaration_conflict"},
	},
	apperror.Conflicts("native_delivery", attemptfault.DeliveryConflictCodes),
)...)

func deliveryStoreError(err error) error {
	if !errors.Is(err, store.ErrInvalidState) && (errors.Is(err, model.ErrDeliveryInvalid) || errors.Is(err, model.ErrNativeDeliveryInvalid)) {
		return apperror.Invalid("exam.attempt.invalid", "native_delivery").Wrap(err)
	}
	return attemptfault.Store(nativeDeliveryStoreErrors, err)
}

type NativeDeliveryAppendCommand struct {
	Query          NativeDeliveryQuery
	Batch          model.NativeSecurityBatch
	IdempotencyKey string
}

// AppendNativeDelivery idempotently appends one batch after checking it
// against the frozen policy's desktop build. The batch carries its own
// participation generation.
func (s *Service) AppendNativeDelivery(
	ctx context.Context,
	inv invocation.Invocation,
	command NativeDeliveryAppendCommand,
) (_ *model.NativeSecurityAcknowledgement, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	deliveryAccess, err := nativeDeliverySelector(inv, command.Query)
	if err != nil {
		return nil, err
	}
	if command.Batch.Validate() != nil || command.Batch.StreamID != deliveryAccess.StreamID {
		return nil, apperror.Invalid("exam.attempt.invalid", "native_batch")
	}

	deliveryAccess.ParticipationID, deliveryAccess.Generation = command.Batch.ParticipationID, command.Batch.Generation
	target, err := s.nativeDelivery.ResolveNativeDeliveryTarget(ctx, deliveryAccess)
	if err != nil {
		return nil, s.nativeDeliveryFailure(ctx, deliveryAccess, err)
	}
	if target == nil || target.Security.Validate() != nil {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}

	policy := target.Security.Policy
	build, err := s.desktopBuilds.ResolveNativeDeliveryBuild(ctx, NativeDeliveryBuildIdentity{
		ReleaseID:    policy.ApplicationReleaseID,
		MatrixID:     policy.MatrixID,
		MatrixDigest: target.MatrixDigest,
		TargetTuple:  policy.TargetTuple,
	})
	if err != nil {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(err)
	}

	commandIdempotency, err := idempotency.Require(inv, store.NativeDeliveryAppendOperation, command.IdempotencyKey, struct {
		AttemptID model.ExamAttemptID
		Batch     model.NativeSecurityBatch
	}{deliveryAccess.Access.AttemptID, command.Batch})
	if err != nil {
		return nil, err
	}

	audit, err := s.beginNativeDeliveryAudit(ctx, inv, deliveryAccess, store.NativeDeliveryAppendOperation)
	if err != nil {
		return nil, err
	}

	value, err := s.nativeDelivery.AppendNativeDelivery(
		ctx,
		&store.NativeDeliveryAppend{Access: deliveryAccess, Batch: command.Batch, DesktopBuild: build, AuditEventID: audit, AuditAt: s.now()},
		commandIdempotency,
	)
	if err != nil {
		var capacity *model.DeliveryMetadataCapacity
		if errors.As(err, &capacity) {
			return nil, s.nativeDeliveryFailure(ctx, deliveryAccess, err)
		}

		var refusal *store.NativeDeliveryRefusal
		if errors.As(err, &refusal) {
			return nil, s.nativeDeliveryFailure(ctx, deliveryAccess, err)
		}

		return nil, attemptfault.FailAudit(ctx, s.auditor, audit, s.nativeDeliveryFailure(ctx, deliveryAccess, err))
	}

	if value == nil ||
		value.Acknowledgement.Receipt.Validate() != nil ||
		value.Acknowledgement.Receipt.StreamID != deliveryAccess.StreamID ||
		value.Acknowledgement.Receipt.BatchSequence != command.Batch.BatchSequence {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrNativeDeliveryInvalid)
	}
	s.recordStatusDiscrepancies(value.StatusDiscrepancies)

	for _, flagged := range value.Flagged {
		effects := attempteffects.Outcome{
			ExamID:          target.ExamID,
			SittingID:       target.SittingID,
			AttemptID:       deliveryAccess.Access.AttemptID,
			CandidateUserID: deliveryAccess.Access.CandidateUserID,
			At:              value.Acknowledgement.Receipt.ReceivedAt,
			Flagged: &attempteffects.FlagNotice{
				FlagID:           flagged.FlagID,
				Kind:             flagged.Kind,
				Outcome:          model.IntegrityOutcomeFlag,
				RetainedEvidence: flagged.RetainedEvidence,
			},
			Invalidate: func() error {
				return examnotify.PublishSittingBoardChanged(ctx, s.publisher, target.ExamID, target.SittingID)
			},
		}
		if suspended := flagged.Suspended; suspended != nil {
			effects.Flagged.Outcome = model.IntegrityOutcomeFlagAndSuspend
			effects.ClosedConnection = &suspended.ClosedConnection
			effects.Suspension = &attempteffects.SuspensionNotice{
				ConnectionID:    suspended.ClosedConnection.ID,
				FlagID:          flagged.FlagID,
				Suspension:      suspended.Suspension,
				AttemptRevision: suspended.AttemptRevision,
			}
			effects.Invalidate = func() error {
				return errors.Join(
					examnotify.PublishSittingBoardChanged(ctx, s.publisher, target.ExamID, target.SittingID),
					attempteffects.PublishCandidateActivityChanged(ctx, s.publisher, deliveryAccess.Access.CandidateUserID),
				)
			}
		}
		if effectErr := s.effects.Publish(ctx, effects); effectErr != nil {
			s.publisher.Report(ctx, "exam_attempt_native_flagged", effectErr)
		}
	}
	// A newly retained batch may add native conditions when a missing
	// position is repaired. Retained receipts on replay announce nothing.
	if value.Accepted {
		s.effects.EvidenceChanged(ctx, target.ExamID, target.SittingID, deliveryAccess.Access.AttemptID,
			value.Acknowledgement.Receipt.ReceivedAt)
	}
	if slices.ContainsFunc(value.Flagged, func(f store.NativeIntegrityFlagged) bool { return f.ScreenClipRequested }) {
		attempteffects.PublishScreenClipsRequested(ctx, s.publisher, target.ExamID, target.SittingID, deliveryAccess.Access.AttemptID,
			deliveryAccess.Access.CandidateUserID, value.Acknowledgement.Receipt.ReceivedAt)
	}

	return value.Acknowledgement, nil
}
