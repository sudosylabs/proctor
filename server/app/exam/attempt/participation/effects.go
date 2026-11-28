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

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

// Effects applies publications and invalidations after participation commits.
type Effects struct {
	publisher    examnotify.Publisher
	security     access.SessionInvalidator
	bindings     realtime.BindingInvalidator
	environments EnvironmentWaker
	integrity    attempteffects.Integrity
}

// NewEffects supplies the same evidence throttle that integrity uses.
func NewEffects(publisher examnotify.Publisher, security access.SessionInvalidator,
	bindings realtime.BindingInvalidator, environments EnvironmentWaker, hints *realtime.ThrottledPublisher,
) Effects {
	return Effects{publisher: publisher, security: security, bindings: bindings, environments: environments,
		integrity: attempteffects.Integrity{Publisher: publisher, Bindings: bindings, Hints: hints}}
}

func (s Effects) operationalInvalidations(ctx context.Context, examID model.ExamID, sittingID model.ExamSittingID, candidateID model.UserID) error {
	return attempteffects.PublishOperationalInvalidations(ctx, s.publisher, examID, sittingID, candidateID)
}

// ConnectionOpened closes the sessions and drops the cached access
// tokens that admission revoked before it announces the opened connection.
func (s Effects) ConnectionOpened(ctx context.Context, result ConnectionResult) error {
	if len(result.RevokedSessionIDs) > 0 || len(result.RevokedAccessTokenDigests) > 0 {
		s.security.SessionsRevoked(ctx, result.Attempt.CandidateUserID, result.RevokedSessionIDs, result.RevokedAccessTokenDigests)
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

	return errors.Join(s.publisher.Publish(ctx, event), s.operationalInvalidations(
		ctx,
		result.Attempt.ExamID,
		result.Attempt.SittingID,
		result.Attempt.CandidateUserID,
	))
}

// ConnectionClosed wakes the environment owner before publishing the close.
func (s Effects) ConnectionClosed(ctx context.Context, result ConnectionClosedResult) error {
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
		examnotify.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID))
}

// ParticipationExpired announces a lapsed lease and the suspension it
// caused. When the expiry closed the connection, managers hear of the close
// before the suspension, and the connection is unbound last so the Desktop
// client still receives its suspension. Nothing is published unless every
// event can be built.
func (s Effects) ParticipationExpired(ctx context.Context, result ParticipationExpiry) error {
	effects := attempteffects.Outcome{
		ExamID:          result.ExamID,
		SittingID:       result.SittingID,
		AttemptID:       result.Attempt.ID,
		CandidateUserID: result.CandidateUserID,
		At:              result.DatabaseTime,
		EvidenceChanged: true,
		Suspension: &attempteffects.SuspensionNotice{
			ConnectionID:    result.Connection.ID,
			FlagID:          result.Flag.ID,
			Suspension:      result.Suspension,
			AttemptRevision: result.Attempt.Revision,
		},
		Invalidate: func() error {
			return s.operationalInvalidations(ctx, result.ExamID, result.SittingID, result.CandidateUserID)
		},
	}
	if result.ConnectionClosed {
		effects.ClosedConnection = &result.Connection
	}

	return s.integrity.Publish(ctx, effects)
}

// AttemptReallowed notifies the manager and candidate before invalidating their views.
func (s Effects) AttemptReallowed(ctx context.Context, result ReallowResult) error {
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
		s.operationalInvalidations(ctx, result.ExamID, result.SittingID, result.CandidateUserID),
	)
}

// AttemptSuspendedByManager unbinds the kicked live connection only
// after the suspension facts and invalidations are published.
func (s Effects) AttemptSuspendedByManager(ctx context.Context, result ManualSuspensionResult) error {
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
			s.operationalInvalidations(ctx, result.ExamID, result.SittingID, result.CandidateUserID),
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
		s.operationalInvalidations(
			ctx,
			result.ExamID,
			result.SittingID,
			result.CandidateUserID,
		),
		s.bindings.Unbind(ctx, ConnectionBindingKey, result.Connection.ID.String()),
	)
}
