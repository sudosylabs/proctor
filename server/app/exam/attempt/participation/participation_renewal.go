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
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// RenewParticipationCommand renews one generation's lease. Sequence orders
// renewals within the generation.
type RenewParticipationCommand struct {
	Security             model.SecurityControl
	AttemptID            model.ExamAttemptID
	ParticipationID      model.AttemptParticipationID
	ConnectionID         model.AttemptConnectionID
	Generation           int64
	Sequence             int64
	ContinuityCredential string
}

// ParticipationRenewal carries authoritative database time and no raw or
// hashed credential material.
type ParticipationRenewal struct {
	Security         model.SecurityControlResult
	AttemptID        model.ExamAttemptID
	ExamID           model.ExamID
	SittingID        model.ExamSittingID
	CandidateUserID  model.UserID
	ParticipationID  model.AttemptParticipationID
	Generation       int64
	AcceptedSequence int64
	DatabaseTime     time.Time
	LeaseExpiresAt   time.Time
	Duplicate        bool
}

// RenewExamAttemptParticipation is independent of the WebSocket ping. The
// store owns the clock, the exclusive expiry boundary, duplicate outcomes and
// the generation fence.
func (s *Service) RenewExamAttemptParticipation(
	ctx context.Context,
	inv invocation.Invocation,
	command RenewParticipationCommand,
) (_ ParticipationRenewal, resultErr error) {
	defer func() { s.recordOperational("renew", resultErr) }()
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	// Refuse requests that can never renew before admission, so they take no
	// worker, queue place or allowance from the live lane.
	principal := inv.Principal()
	if principal.Validate() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return ParticipationRenewal{}, apperror.New("authentication.token_invalid")
	}
	if !principal.HasRegisteredDesktopKey() {
		return ParticipationRenewal{}, apperror.New("exam.attempt.registered_desktop_required")
	}

	if !command.AttemptID.IsValid() ||
		!command.ParticipationID.IsValid() ||
		!command.ConnectionID.IsValid() ||
		command.Generation < 1 ||
		command.Sequence < 1 ||
		command.Security.Validate() != nil ||
		!model.IsValidCredentialToken(command.ContinuityCredential) {
		return ParticipationRenewal{}, apperror.Invalid("exam.attempt.invalid", "renewal")
	}

	release, admissionErr := s.enterLiveControl(ctx, inv)
	if admissionErr != nil {
		return ParticipationRenewal{}, admissionErr
	}
	defer release()

	build, err := s.desktopBuilds.ResolveAttemptDesktopBuild(ctx, principal)
	if err != nil || build.Build.Validate() != nil || build.CompatibilityPolicyRevision < 1 {
		return ParticipationRenewal{}, apperror.New("exam.attempt.desktop_incompatible").Wrap(err)
	}

	stored, err := s.attempts.RenewParticipation(ctx, &store.ExamAttemptParticipationRenewal{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                command.AttemptID,
			ParticipationID:          command.ParticipationID,
			ConnectionID:             command.ConnectionID,
			CandidateUserID:          principal.UserID,
			SessionID:                principal.SessionID,
			Generation:               command.Generation,
			DesktopRegistrationID:    principal.DesktopRegistrationID,
			DPoPKeyThumbprint:        principal.DPoPKeyThumbprint,
			ContinuityCredentialHash: model.HashToken(command.ContinuityCredential),
		},
		Security:                           command.Security,
		DesktopBuild:                       build.Build,
		DesktopCompatibilityPolicyRevision: build.CompatibilityPolicyRevision,
		Sequence:                           command.Sequence,
	})
	if err != nil {
		var conflict *store.ErrConflict
		if errors.As(err, &conflict) && conflict.Constraint == "attempt_participation_expired" {
			return ParticipationRenewal{}, s.expireLapsedParticipation(ctx, command.AttemptID, command.ParticipationID, command.Generation, err)
		}

		return ParticipationRenewal{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}

	if !stored.Renewed(command.Sequence) {
		return ParticipationRenewal{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent Participation renewal outcome"))
	}

	result := ParticipationRenewal{
		Security:         stored.Security,
		AttemptID:        stored.AttemptID,
		ExamID:           stored.ExamID,
		SittingID:        stored.SittingID,
		CandidateUserID:  stored.CandidateUserID,
		ParticipationID:  stored.ParticipationID,
		Generation:       stored.Generation,
		AcceptedSequence: stored.AcceptedSequence,
		DatabaseTime:     model.TimeUTC(stored.DatabaseTime),
		LeaseExpiresAt:   model.TimeUTC(stored.LeaseExpiresAt),
		Duplicate:        stored.Duplicate,
	}
	if !result.Duplicate {
		if effectErr := examnotify.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID); effectErr != nil {
			s.publisher.Report(ctx, "exam_attempt_participation_renewed", effectErr)
		}
	}

	return result, nil
}
