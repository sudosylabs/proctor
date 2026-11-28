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

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (s *Service) publishCandidateActivityChanged(ctx context.Context,
	candidateID model.UserID,
) error {
	event, err := realtime.NewCandidateExamActivityChangedEvent(candidateID)
	if err != nil {
		return err
	}
	return s.publisher.Publish(ctx, event)
}

// publishOperationalInvalidations publishes in order: the candidate's exam
// activity, the sitting board, then the current-user context. A failure never
// stops the ones after it.
func (s *Service) publishOperationalInvalidations(
	ctx context.Context,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	candidateID model.UserID,
) error {
	return errors.Join(
		s.publishCandidateActivityChanged(ctx, candidateID),
		realtime.PublishSittingBoardChanged(ctx, s.publisher, examID, sittingID),
		s.publisher.InvalidateCurrentUserContext(ctx, candidateID),
	)
}

// publishConnectionOpened closes the sessions and drops the cached access
// tokens that admission revoked before it announces the opened connection.
func (s *Service) publishConnectionOpened(ctx context.Context, result ConnectionResult) error {
	if len(result.RevokedSessionIDs) > 0 || len(result.RevokedAccessTokenDigests) > 0 {
		s.publisher.SessionsRevoked(ctx, result.Attempt.CandidateUserID, result.RevokedSessionIDs, result.RevokedAccessTokenDigests)
	}

	event, err := realtime.NewExamAttemptConnectionOpenedEvent(
		result.Attempt.ExamID,
		result.Attempt.SittingID,
		result.Attempt.ID,
		result.Attempt.CandidateUserID,
		result.Connection.ID,
		result.Connection.OpenedAt,
	)
	if err != nil {
		return err
	}

	return errors.Join(s.publisher.Publish(ctx, event), s.publishOperationalInvalidations(
		ctx,
		result.Attempt.ExamID,
		result.Attempt.SittingID,
		result.Attempt.CandidateUserID,
	))
}

func (s *Service) publishConnectionClosed(ctx context.Context, result ConnectionClosedResult) error {
	if s.environments != nil {
		s.environments.Wake(result.AttemptID)
	}
	event, err := realtime.NewExamAttemptConnectionClosedEvent(
		result.ExamID,
		result.SittingID,
		result.AttemptID,
		result.CandidateUserID,
		result.Connection.ID,
		result.Connection.CloseReason,
		result.Connection.ClosedAt.Time,
	)
	if err != nil {
		return err
	}

	return errors.Join(s.publisher.Publish(ctx, event),
		realtime.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID))
}

// publishParticipationExpired announces a lapsed lease and the suspension it
// caused. When the expiry closed the connection, managers hear of the close
// before the suspension, and the connection is unbound last so the Desktop
// client still receives its suspension. Nothing is published unless every
// event can be built.
func (s *Service) publishParticipationExpired(ctx context.Context, result ParticipationExpiry) error {
	effects := integrityEffects{
		ExamID:          result.ExamID,
		SittingID:       result.SittingID,
		AttemptID:       result.Attempt.ID,
		CandidateUserID: result.CandidateUserID,
		At:              result.DatabaseTime,
		EvidenceChanged: true,
		Suspension: &integritySuspensionNotice{
			ConnectionID:    result.Connection.ID,
			FlagID:          result.Flag.ID,
			Suspension:      result.Suspension,
			AttemptRevision: result.Attempt.Revision,
		},
		Invalidate: func() error {
			return s.publishOperationalInvalidations(ctx, result.ExamID, result.SittingID, result.CandidateUserID)
		},
	}
	if result.ConnectionClosed {
		effects.ClosedConnection = &result.Connection
	}

	return s.publishIntegrityOutcome(ctx, effects)
}

func (s *Service) publishAttemptReallowed(ctx context.Context, result ReallowResult) error {
	managerEvent, err := realtime.NewExamAttemptReallowedEvent(
		result.ExamID,
		result.SittingID,
		result.Attempt.ID,
		result.CandidateUserID,
		result.Suspension.ID,
		result.Attempt.Revision,
		result.Attempt.UpdatedAt,
	)
	if err != nil {
		return err
	}

	candidateEvent, err := realtime.NewCandidateExamAttemptReallowedEvent(
		result.ExamID,
		result.SittingID,
		result.Attempt.ID,
		result.CandidateUserID,
		result.Attempt.UpdatedAt,
	)
	if err != nil {
		return err
	}

	return errors.Join(
		s.publisher.Publish(ctx, managerEvent),
		s.publisher.Publish(ctx, candidateEvent),
		s.publishOperationalInvalidations(ctx, result.ExamID, result.SittingID, result.CandidateUserID),
	)
}

// publishAttemptSuspendedByManager unbinds the kicked live connection only
// after the suspension facts and invalidations are published.
func (s *Service) publishAttemptSuspendedByManager(ctx context.Context, result ManualSuspensionResult) error {
	var connectionID model.AttemptConnectionID
	if result.Connection != nil {
		connectionID = result.Connection.ID
	}

	managerEvent, err := realtime.NewExamAttemptKickedEvent(
		result.ExamID,
		result.SittingID,
		result.Attempt.ID,
		result.CandidateUserID,
		connectionID,
		result.Suspension.ID,
		result.Attempt.Revision,
		result.Suspension.StartedAt,
	)
	if err != nil {
		return err
	}

	candidateEvent, err := realtime.NewCandidateExamAttemptSuspendedEvent(
		result.ExamID,
		result.SittingID,
		result.Attempt.ID,
		result.CandidateUserID,
		result.Suspension.Source,
		result.Suspension.CandidateReason,
		result.Suspension.StartedAt,
	)
	if err != nil {
		return err
	}

	if !result.ConnectionClosed || result.Connection == nil {
		return errors.Join(
			s.publisher.Publish(ctx, managerEvent),
			s.publisher.Publish(ctx, candidateEvent),
			s.publishOperationalInvalidations(ctx, result.ExamID, result.SittingID, result.CandidateUserID),
		)
	}

	connectionEvent, err := realtime.NewExamAttemptConnectionClosedEvent(
		result.ExamID,
		result.SittingID,
		result.Attempt.ID,
		result.CandidateUserID,
		result.Connection.ID,
		result.Connection.CloseReason,
		result.Connection.ClosedAt.Time,
	)
	if err != nil {
		return err
	}

	return errors.Join(
		s.publisher.Publish(ctx, connectionEvent),
		s.publisher.Publish(ctx, managerEvent),
		s.publisher.Publish(ctx, candidateEvent),
		s.publishOperationalInvalidations(
			ctx,
			result.ExamID,
			result.SittingID,
			result.CandidateUserID,
		),
		s.publisher.Unbind(ctx, ConnectionBindingKey, result.Connection.ID.String()),
	)
}

// publishWorkspaceChanged publishes once per batch. The event carries journal
// cursors only, never a path or content.
func (s *Service) publishWorkspaceChanged(ctx context.Context, result WorkspaceBatchResult) error {
	first, last := result.Changes[0], result.Changes[len(result.Changes)-1]
	event, err := realtime.NewCandidateExamAttemptWorkspaceChangedEvent(
		result.ExamID,
		result.SittingID,
		result.AttemptID,
		result.CandidateUserID,
		first.Cursor,
		last.Cursor,
		last.ChangedAt,
	)
	if err != nil {
		return err
	}

	return errors.Join(s.publisher.Publish(ctx, event))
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
			realtime.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID))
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
				joined = realtime.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID)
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

// integrityEffects are the realtime effects of one integrity policy decision;
// every policy publishes them the same way.
type integrityEffects struct {
	ExamID           model.ExamID
	SittingID        model.ExamSittingID
	AttemptID        model.ExamAttemptID
	CandidateUserID  model.UserID
	At               time.Time
	ClosedConnection *store.ExamAttemptManagerConnection
	// Flagged is nil when managers are not told of the flag.
	Flagged    *integrityFlagNotice
	Suspension *integritySuspensionNotice
	Warning    bool
	// EvidenceChanged hints the managers' live evidence reads, after every
	// other event.
	EvidenceChanged bool
	// Invalidate runs after the events and before the closed connection is
	// unbound.
	Invalidate func() error
}

// evidenceHintWindow is how often an attempt's managers may be told its
// live evidence changed.
const evidenceHintWindow = 5 * time.Second

// CloseEvidenceHints stops trailing live evidence hints during node shutdown.
func (s *Service) CloseEvidenceHints(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.evidenceHints.Close(ctx)
}

// publishEvidenceChanged tells the sitting's managers that the attempt's
// live evidence changed, throttled per attempt. A lost hint only delays the
// refresh, so a failure is reported and nothing more.
func (s *Service) publishEvidenceChanged(
	ctx context.Context,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	attemptID model.ExamAttemptID,
	at time.Time,
) {
	event, err := realtime.NewAttemptEvidenceChangedEvent(examID, sittingID, attemptID, at)
	if err == nil {
		err = s.evidenceHints.Publish(ctx, attemptID.String(), "exam_attempt.evidence.changed", event)
	}
	if err != nil {
		s.publisher.Report(ctx, "exam_attempt.evidence.changed", err)
	}
}

type integrityFlagNotice struct {
	FlagID           model.IntegrityFlagID
	Kind             model.IntegrityPolicyKind
	Outcome          model.IntegrityOutcome
	RetainedEvidence int
	EvidenceOverflow int64
}

type integritySuspensionNotice struct {
	ConnectionID    model.AttemptConnectionID
	FlagID          model.IntegrityFlagID
	Suspension      store.ExamAttemptSuspensionView
	AttemptRevision int64
}

// publishIntegrityOutcome publishes, in this order and only when they apply:
// the closed connection, the flag, the suspension to managers then to the
// candidate, the warning, and the policy's invalidations. The closed
// connection is unbound last so the Desktop client still receives its
// suspension. Nothing is published unless every event can be built.
func (s *Service) publishIntegrityOutcome(ctx context.Context, effects integrityEffects) error {
	events := make([]realtime.Event, 0, 5)
	if connection := effects.ClosedConnection; connection != nil {
		event, err := realtime.NewExamAttemptConnectionClosedEvent(
			effects.ExamID,
			effects.SittingID,
			effects.AttemptID,
			effects.CandidateUserID,
			connection.ID,
			connection.CloseReason,
			connection.ClosedAt.Time,
		)
		if err != nil {
			return err
		}

		events = append(events, event)
	}

	if flagged := effects.Flagged; flagged != nil {
		event, err := realtime.NewExamAttemptIntegrityFlaggedEvent(
			effects.ExamID,
			effects.SittingID,
			effects.AttemptID,
			effects.CandidateUserID,
			flagged.FlagID,
			flagged.Kind,
			flagged.Outcome,
			flagged.RetainedEvidence,
			flagged.EvidenceOverflow,
			effects.At,
		)
		if err != nil {
			return err
		}

		events = append(events, event)
	}

	if suspended := effects.Suspension; suspended != nil {
		managerEvent, err := realtime.NewExamAttemptPolicySuspendedEvent(
			effects.ExamID,
			effects.SittingID,
			effects.AttemptID,
			effects.CandidateUserID,
			suspended.ConnectionID,
			suspended.FlagID,
			suspended.Suspension.ID,
			suspended.AttemptRevision,
			effects.At,
		)
		if err != nil {
			return err
		}

		candidateEvent, err := realtime.NewCandidateExamAttemptSuspendedEvent(
			effects.ExamID,
			effects.SittingID,
			effects.AttemptID,
			effects.CandidateUserID,
			suspended.Suspension.Source,
			suspended.Suspension.CandidateReason,
			effects.At,
		)
		if err != nil {
			return err
		}

		events = append(events, managerEvent, candidateEvent)
	}

	if effects.Warning {
		event, err := realtime.NewCandidateExamAttemptFocusLossWarningEvent(
			effects.ExamID,
			effects.SittingID,
			effects.AttemptID,
			effects.CandidateUserID,
			effects.At,
		)
		if err != nil {
			return err
		}

		events = append(events, event)
	}

	var joined error
	for _, event := range events {
		joined = errors.Join(joined, s.publisher.Publish(ctx, event))
	}
	if effects.Invalidate != nil {
		joined = errors.Join(joined, effects.Invalidate())
	}
	if effects.ClosedConnection != nil {
		joined = errors.Join(joined, s.publisher.Unbind(ctx, ConnectionBindingKey, effects.ClosedConnection.ID.String()))
	}
	if effects.EvidenceChanged && effects.ExamID.IsValid() {
		s.publishEvidenceChanged(ctx, effects.ExamID, effects.SittingID, effects.AttemptID, effects.At)
	}

	return joined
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
	), s.publisher.Unbind(ctx, ConnectionBindingKey, result.ConnectionID.String()))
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

	sessionErr := s.publishSealedAssistantSessions(ctx, result)
	return errors.Join(sessionErr, s.publisher.Publish(ctx, managerEvent), s.publisher.Publish(ctx, candidateEvent),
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
	), s.publisher.Unbind(ctx, ConnectionBindingKey, result.ConnectionID.String()))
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

func (s *Service) publishSealedAssistantSessions(ctx context.Context, result SubmissionResult) error {
	if s.assistantSessions == nil {
		return nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	rows, err := s.assistantSessions.ListSessions(cleanupCtx, store.AssistantSessionQuery{ReviewSubmissionID: result.Receipt.SubmissionID})
	if err != nil {
		return err
	}
	tags := make([]string, 0, model.MaxAssistantSessions)
	for _, row := range rows {
		if row.Outcome == "sealed" {
			tags = append(tags, row.Tag)
		}
	}
	var joined error
	if len(tags) != 0 && s.killSealedAssistantSessions != nil {
		joined = s.killSealedAssistantSessions(cleanupCtx, result.Receipt.AttemptID, tags)
	}
	for _, row := range rows {
		if row.Outcome == "sealed" {
			joined = errors.Join(joined, s.publishAssistantSessionEnded(ctx, result.ExamID, result.SittingID, result.Receipt.AttemptID,
				result.CandidateUserID, row.Tag, row.Outcome, row.EndedAt))
		}
	}
	return joined
}
