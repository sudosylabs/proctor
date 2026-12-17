// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integrity

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/effects"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// RequestScreenClipCommand is a manager's request for a range of a
// candidate's recorded screen. End may lie a little in the future; Desktop
// then waits for it before cutting the clip.
type RequestScreenClipCommand struct {
	ExamID         model.ExamID
	SittingID      model.ExamSittingID
	AttemptID      model.ExamAttemptID
	Range          model.ScreenClipRange
	PrivateReason  string
	IdempotencyKey string
}

// RequestScreenClipResult never carries the private reason.
type RequestScreenClipResult struct {
	Clip     store.ExamAttemptScreenClipView
	Replayed bool
}

// RequestScreenClip is refused when the exam does not record the screen, once
// the attempt has ended, and beyond the per-attempt limit. A request made while
// the attempt is suspended waits until the candidate resumes.
func (s *Service) RequestScreenClip(
	ctx context.Context,
	inv invocation.Invocation,
	command RequestScreenClipCommand,
) (_ RequestScreenClipResult, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	principal := inv.Principal()
	if principal.Validate() != nil {
		return RequestScreenClipResult{}, apperror.New("authentication.token_invalid")
	}
	at := s.now()
	clip, err := model.NewManagerScreenClip(model.NewScreenClipID(), command.AttemptID, principal.UserID,
		command.PrivateReason, command.Range, at)
	if err != nil || !command.ExamID.IsValid() || !command.SittingID.IsValid() {
		return RequestScreenClipResult{}, apperror.Invalid("exam.attempt.invalid", "screen_clip")
	}

	commandIdempotency, err := idempotency.Require(inv, store.ExamAttemptScreenClipRequestOperation, command.IdempotencyKey, struct {
		ExamID           string     `json:"exam_id"`
		SittingID        string     `json:"exam_sitting_id"`
		AttemptID        string     `json:"exam_attempt_id"`
		FromSessionStart bool       `json:"from_session_start"`
		Start            *time.Time `json:"start"`
		End              time.Time  `json:"end"`
		PrivateReason    string     `json:"private_reason"`
	}{
		command.ExamID.String(), command.SittingID.String(), command.AttemptID.String(),
		clip.Range.FromSessionStart, optionalInstant(clip.Range.Start), clip.Range.End, command.PrivateReason,
	})
	if err != nil {
		return RequestScreenClipResult{}, err
	}

	authority, err := s.managers.AuthorizeSittingManage(ctx, inv, command.SittingID)
	if err != nil {
		return RequestScreenClipResult{}, err
	}
	if !authority.NeedsManager() {
		// Only the sitting's managers may ask for a candidate's screen; a
		// management override does not reach it.
		return RequestScreenClipResult{}, apperror.New("authorization.denied")
	}
	sitting, err := s.sittings.Resolve(ctx, command.SittingID)
	if err != nil {
		return RequestScreenClipResult{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}

	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     authority.Action,
		Resource:   model.Resource{Type: model.ResourceExamSitting, ID: command.SittingID.String()},
		ScopeType:  model.RoleScopeClass,
		ScopeID:    sitting.Sitting.ClassID.String(),
		Operation:  store.ExamAttemptScreenClipRequestOperation,
		Value: map[string]any{
			"exam_id":         command.ExamID.String(),
			"exam_sitting_id": command.SittingID.String(),
			"exam_attempt_id": command.AttemptID.String(),
		},
	})
	if err != nil {
		return RequestScreenClipResult{}, err
	}
	if sitting.Sitting.ExamID != command.ExamID {
		return RequestScreenClipResult{}, s.failAudit(ctx, auditID, apperror.New("exam.attempt.not_found"))
	}

	stored, err := s.screenClips.RequestScreenClip(ctx, &store.ExamAttemptScreenClipRequest{
		ExamID: command.ExamID, SittingID: command.SittingID, Authority: authority, Clip: clip,
		AuditEventID: auditID, AuditAt: at,
	}, commandIdempotency)
	if err != nil {
		return RequestScreenClipResult{}, s.failAudit(ctx, auditID, attemptfault.Store(attemptfault.StoreErrors, err))
	}
	if !stored.Replayed {
		effects.PublishScreenClipsRequested(ctx, s.publisher, command.ExamID, stored.SittingID,
			stored.Clip.AttemptID, stored.CandidateUserID, stored.Clip.RequestedAt)
		s.publishScreenClipChanged(ctx, stored.ExamID, stored.SittingID, stored.Clip.AttemptID, stored.Clip.ID, stored.CandidateUserID)
	}
	return RequestScreenClipResult{Clip: stored.Clip, Replayed: stored.Replayed}, nil
}

// publishScreenClipChanged tells the sitting's managers to refetch the
// attempt's clips. Like every hint, a lost one only delays the refresh.
func (s *Service) publishScreenClipChanged(
	ctx context.Context,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	attemptID model.ExamAttemptID,
	clipID model.ScreenClipID,
	candidateID model.UserID,
) {
	event, err := realtime.NewScreenClipChangedEvent(examID, sittingID, attemptID, clipID, candidateID)
	if err == nil {
		err = s.publisher.Publish(ctx, event)
	}
	if err != nil {
		s.publisher.Report(ctx, "exam_attempt.screen_clip.changed", err)
	}
}

// publishCandidateScreenClipChanged follows a candidate's clip transition,
// which names only the attempt, so it first reads the attempt's sitting. A
// repeated transition changes nothing and its hint is harmless.
func (s *Service) publishCandidateScreenClipChanged(ctx context.Context, clip store.ExamAttemptScreenClipView) {
	target, err := s.screenClips.ResolveAttemptSitting(ctx, clip.AttemptID)
	if err != nil {
		s.publisher.Report(ctx, "exam_attempt.screen_clip.changed", err)
		return
	}
	s.publishScreenClipChanged(ctx, target.ExamID, target.SittingID, clip.AttemptID, clip.ID, target.CandidateUserID)
}

// PendingScreenClips returns the requests Desktop has not taken yet.
func (s *Service) PendingScreenClips(
	ctx context.Context,
	inv invocation.Invocation,
	candidateAccess attemptaccess.CandidateAccess,
) (_ []store.ExamAttemptScreenClipView, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	selector, err := attemptaccess.Candidate(inv, candidateAccess)
	if err != nil {
		return nil, err
	}
	clips, err := s.screenClips.ListPendingScreenClips(ctx, selector)
	if err != nil {
		return nil, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	return clips, nil
}

// TakeScreenClip records that Desktop took a request; taking it again changes
// nothing.
func (s *Service) TakeScreenClip(
	ctx context.Context,
	inv invocation.Invocation,
	candidateAccess attemptaccess.CandidateAccess,
	clipID model.ScreenClipID,
) (_ store.ExamAttemptScreenClipView, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	selector, err := attemptaccess.Candidate(inv, candidateAccess)
	if err != nil {
		return store.ExamAttemptScreenClipView{}, err
	}
	input := store.ExamAttemptScreenClipDelivery{Access: selector, ClipID: clipID}
	if input.Validate() != nil {
		return store.ExamAttemptScreenClipView{}, apperror.Invalid("exam.attempt.invalid", "screen_clip_id")
	}
	clip, err := s.screenClips.DeliverScreenClip(ctx, &input)
	if err != nil {
		return store.ExamAttemptScreenClipView{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	s.publishCandidateScreenClipChanged(ctx, *clip)
	return *clip, nil
}

func optionalInstant(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}
