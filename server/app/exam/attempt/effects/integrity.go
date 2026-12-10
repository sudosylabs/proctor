// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package effects shares post-commit publications across attempt owners.
package effects

import (
	"context"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Integrity publishes committed policy decisions and coalesces evidence hints
// across participation, browser and native delivery.
type Integrity struct {
	Publisher realtime.Publisher
	Bindings  realtime.BindingInvalidator
	Hints     *realtime.ThrottledPublisher
}

// ConnectionBindingKey identifies the realtime binding owned by a live connection.
const ConnectionBindingKey = "exam_attempt"

// PublishCandidateActivityChanged asks the candidate to refresh their exam activity.
func PublishCandidateActivityChanged(ctx context.Context, publisher realtime.Publisher,
	candidateID model.UserID,
) error {
	event, err := realtime.NewCandidateExamActivityChangedEvent(candidateID)
	if err != nil {
		return err
	}
	return publisher.Publish(ctx, event)
}

// PublishOperationalInvalidations publishes in order: the candidate's exam
// activity, the sitting board, then the current-user context. A failure never
// stops the ones after it.
func PublishOperationalInvalidations(
	ctx context.Context,
	publisher examnotify.Publisher,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	candidateID model.UserID,
) error {
	return errors.Join(
		PublishCandidateActivityChanged(ctx, publisher, candidateID),
		examnotify.PublishSittingBoardChanged(ctx, publisher, examID, sittingID),
		realtime.PublishCurrentUserContextChanged(ctx, publisher, candidateID),
	)
}

// Outcome are the realtime effects of one integrity policy decision;
// every policy publishes them the same way.
type Outcome struct {
	ExamID           model.ExamID
	SittingID        model.ExamSittingID
	AttemptID        model.ExamAttemptID
	CandidateUserID  model.UserID
	At               time.Time
	ClosedConnection *store.ExamAttemptManagerConnection
	// Flagged is nil when managers are not told of the flag.
	Flagged    *FlagNotice
	Suspension *SuspensionNotice
	Warning    bool
	// EvidenceChanged hints the managers' live evidence reads, after every
	// other event.
	EvidenceChanged bool
	// Invalidate runs after the events and before the closed connection is
	// unbound.
	Invalidate func() error
}

// EvidenceHintWindow is how often an attempt's managers may be told its
// live evidence changed.
const EvidenceHintWindow = 5 * time.Second

// EvidenceChanged tells the sitting's managers that the attempt's
// live evidence changed, throttled per attempt. A lost hint only delays the
// refresh, so a failure is reported and nothing more.
func (s Integrity) EvidenceChanged(
	ctx context.Context,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	attemptID model.ExamAttemptID,
	candidateID model.UserID,
	at time.Time,
) {
	event, err := realtime.NewAttemptEvidenceChangedEvent(examID, sittingID, attemptID, candidateID, at)
	if err == nil {
		err = s.Hints.Publish(ctx, attemptID.String(), "exam_attempt.evidence.changed", event)
	}
	if err != nil {
		s.Publisher.Report(ctx, "exam_attempt.evidence.changed", err)
	}
}

// FlagNotice describes a committed flag for managers.
type FlagNotice struct {
	FlagID           model.IntegrityFlagID
	Kind             model.IntegrityPolicyKind
	Outcome          model.IntegrityOutcome
	RetainedEvidence int
	EvidenceOverflow int64
}

// SuspensionNotice describes the connection and policy that caused a suspension.
type SuspensionNotice struct {
	ConnectionID    model.AttemptConnectionID
	FlagID          model.IntegrityFlagID
	Suspension      store.ExamAttemptSuspensionView
	AttemptRevision int64
}

// Publish publishes, in this order and only when they apply:
// the closed connection, the flag, the suspension to managers then to the
// candidate, the warning, and the policy's invalidations. The closed
// connection is unbound last so the Desktop client still receives its
// suspension. Nothing is published unless every event can be built.
func (s Integrity) Publish(ctx context.Context, effects Outcome) error {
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
		joined = errors.Join(joined, s.Publisher.Publish(ctx, event))
	}
	if effects.Invalidate != nil {
		joined = errors.Join(joined, effects.Invalidate())
	}
	if effects.ClosedConnection != nil {
		joined = errors.Join(joined, s.Bindings.Unbind(ctx, ConnectionBindingKey, effects.ClosedConnection.ID.String()))
	}
	if effects.EvidenceChanged && effects.ExamID.IsValid() {
		s.EvidenceChanged(ctx, effects.ExamID, effects.SittingID, effects.AttemptID, effects.CandidateUserID, effects.At)
	}

	return joined
}

// PublishScreenClipsRequested is only a hint: Desktop also polls, so a lost
// hint delays the request, and a hint with nothing pending is harmless.
func PublishScreenClipsRequested(
	ctx context.Context,
	publisher realtime.Publisher,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	attemptID model.ExamAttemptID,
	candidateID model.UserID,
	at time.Time,
) {
	event, err := realtime.NewCandidateScreenClipsRequestedEvent(examID, sittingID, attemptID, candidateID, at)
	if err == nil {
		err = publisher.Publish(ctx, event)
	}
	if err != nil {
		publisher.Report(ctx, "exam_attempt_screen_clips_requested", err)
	}
}
