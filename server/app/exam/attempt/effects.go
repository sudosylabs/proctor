// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"

	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (s *Service) publishCandidateActivityChanged(ctx context.Context, candidateID model.UserID) error {
	return attempteffects.PublishCandidateActivityChanged(ctx, s.publisher, candidateID)
}

func (s *Service) publishOperationalInvalidations(ctx context.Context, examID model.ExamID, sittingID model.ExamSittingID, candidateID model.UserID) error {
	return attempteffects.PublishOperationalInvalidations(ctx, s.publisher, examID, sittingID, candidateID)
}

const evidenceHintWindow = attempteffects.EvidenceHintWindow

type integrityEffects = attempteffects.Outcome
type integrityFlagNotice = attempteffects.FlagNotice
type integritySuspensionNotice = attempteffects.SuspensionNotice

// CloseEvidenceHints stops trailing live evidence hints during node shutdown.
func (s *Service) CloseEvidenceHints(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.evidenceHints.Close(ctx)
}

func (s *Service) publishEvidenceChanged(ctx context.Context, examID model.ExamID, sittingID model.ExamSittingID, attemptID model.ExamAttemptID, at time.Time) {
	s.integrityPublisher().EvidenceChanged(ctx, examID, sittingID, attemptID, at)
}

func (s *Service) publishIntegrityOutcome(ctx context.Context, effects integrityEffects) error {
	return s.integrityPublisher().Publish(ctx, effects)
}

func (s *Service) integrityPublisher() attempteffects.Integrity {
	return attempteffects.Integrity{Publisher: s.publisher, Bindings: s.bindings, Hints: s.evidenceHints}
}

// publishFocusLossEvaluated publishes only the recorded discrepancy and a
// sitting board invalidation for a late report against a sealed submission.
func (s *Service) publishFocusLossEvaluated(ctx context.Context, result FocusLossEvaluation) error {
	if result.DiscrepancyRecorded {
		event, err := realtime.NewExamIntegrityDiscrepancyRecordedEvent(
			result.SubmissionID,
			result.SittingID,
			result.AttemptID,
			result.CandidateUserID,
			result.DiscrepancyID,
			result.ReceivedAt,
		)
		if err != nil {
			return err
		}

		return errors.Join(s.publisher.Publish(ctx, event),
			examnotify.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID))
	}

	effects := integrityEffects{
		ExamID:          result.ExamID,
		SittingID:       result.SittingID,
		AttemptID:       result.AttemptID,
		CandidateUserID: result.CandidateUserID,
		At:              result.ReceivedAt,
		Warning:         result.CandidateWarningCreated,
		EvidenceChanged: result.FlagCreated || result.ManagerNotificationRequired || result.GapDetected,
		Invalidate: func() error {
			var joined error
			if result.GapDetected || result.FlagCreated || result.SuspensionCreated {
				joined = examnotify.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID)
			}
			if result.SuspensionCreated {
				joined = errors.Join(joined, s.publishCandidateActivityChanged(ctx, result.CandidateUserID))
			}
			return joined
		},
	}
	if result.ConnectionClosed {
		effects.ClosedConnection = &result.Connection
	}
	if result.ManagerNotificationRequired {
		effects.Flagged = &integrityFlagNotice{
			FlagID:           result.Flag.ID,
			Kind:             model.IntegrityPolicyFocusLoss,
			Outcome:          result.PolicyOutcome,
			RetainedEvidence: result.RetainedEvidenceCount,
			EvidenceOverflow: result.EvidenceOverflowCount,
		}
	}
	if result.SuspensionCreated {
		effects.Suspension = &integritySuspensionNotice{
			ConnectionID:    result.Connection.ID,
			FlagID:          result.Flag.ID,
			Suspension:      result.Suspension,
			AttemptRevision: result.Attempt.Revision,
		}
	}

	return s.publishIntegrityOutcome(ctx, effects)
}

// publishAttemptSubmitted unbinds the submitting connection last, after the
// submission facts and invalidations.
func (s *Service) publishAttemptSubmitted(ctx context.Context, result SubmissionResult) error {
	publishErr, constructionErr := s.publishSubmittedFacts(ctx, result)
	if constructionErr != nil {
		return constructionErr
	}

	return errors.Join(publishErr, s.publishOperationalInvalidations(
		ctx,
		result.ExamID,
		result.SittingID,
		result.CandidateUserID,
	), s.bindings.Unbind(ctx, ConnectionBindingKey, result.ConnectionID.String()))
}

// publishSubmittedFacts publishes to managers first. constructionErr reports
// an event that could not be built, in which case nothing was published.
func (s *Service) publishSubmittedFacts(ctx context.Context,
	result SubmissionResult,
) (publishErr, constructionErr error) {
	managerEvent, err := realtime.NewExamAttemptSubmittedEvent(
		result.ExamID,
		result.SittingID,
		result.Receipt.AttemptID,
		result.CandidateUserID,
		result.Receipt.SubmissionID,
		result.Receipt.WorkspaceCursor,
		result.Receipt.ManifestDigest,
		result.Receipt.AssistantTranscriptDigest,
		result.Provenance,
		result.Receipt.SubmittedAt,
	)
	if err != nil {
		return nil, err
	}

	candidateEvent, err := realtime.NewCandidateExamAttemptSubmittedEvent(
		result.ExamID,
		result.SittingID,
		result.Receipt.AttemptID,
		result.CandidateUserID,
		result.Receipt.SubmissionID,
		result.Receipt.WorkspaceCursor,
		result.Receipt.ManifestDigest,
		result.Receipt.AssistantTranscriptDigest,
		result.Provenance,
		result.Receipt.SubmittedAt,
	)
	if err != nil {
		return nil, err
	}

	submissionsEvent, err := realtime.NewSittingSubmissionsChangedEvent(result.ExamID, result.SittingID)
	if err != nil {
		return nil, err
	}

	return errors.Join(s.publisher.Publish(ctx, managerEvent), s.publisher.Publish(ctx, candidateEvent),
		s.publisher.PublishExamChange(ctx, submissionsEvent, result.ExamID)), nil
}

// publishAttemptSealedForSittingClose unbinds the connection the seal closed
// last, after every fact and invalidation.
func (s *Service) publishAttemptSealedForSittingClose(ctx context.Context, result AutomaticSubmissionResult) error {
	publishErr, constructionErr := s.publishSubmittedFacts(ctx, result.SubmissionResult)
	if constructionErr != nil {
		return constructionErr
	}

	if result.ConnectionClosed {
		connectionEvent, eventErr := realtime.NewExamAttemptConnectionClosedEvent(
			result.ExamID,
			result.SittingID,
			result.Receipt.AttemptID,
			result.CandidateUserID,
			result.ConnectionID,
			model.AttemptConnectionCloseSittingClosed,
			result.Receipt.SubmittedAt,
		)
		if eventErr != nil {
			return eventErr
		}

		publishErr = errors.Join(publishErr, s.publisher.Publish(ctx, connectionEvent))
	}

	return errors.Join(publishErr, s.publishOperationalInvalidations(
		ctx,
		result.ExamID,
		result.SittingID,
		result.CandidateUserID,
	), s.bindings.Unbind(ctx, ConnectionBindingKey, result.ConnectionID.String()))
}

// PublishAssistantSessionEnded delivers a session closure the environment owner committed.
func (s *Service) PublishAssistantSessionEnded(ctx context.Context, sittingID model.ExamSittingID, attemptID model.ExamAttemptID,
	candidate model.UserID, result *store.AssistantSessionEndResult) error {
	snapshot, err := s.sittings.Resolve(ctx, sittingID)
	if err != nil {
		return err
	}
	call := result.Record.Call
	return s.publishAssistantSessionEnded(ctx, snapshot.Sitting.ExamID, sittingID, attemptID, candidate, call.ProcessTag, call.Outcome, result.EndedAt)
}

func (s *Service) publishAssistantSessionEnded(ctx context.Context, examID model.ExamID, sittingID model.ExamSittingID, attemptID model.ExamAttemptID,
	candidate model.UserID, tag, outcome string, at time.Time) error {
	event, err := realtime.NewAssistantSessionEndedEvent(examID, sittingID, attemptID, candidate, tag, outcome, at)
	if err != nil {
		return err
	}
	return s.publisher.Publish(ctx, event)
}
