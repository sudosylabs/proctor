// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (s *Service) publishOperationalInvalidations(ctx context.Context, examID model.ExamID, sittingID model.ExamSittingID, candidateID model.UserID) error {
	return attempteffects.PublishOperationalInvalidations(ctx, s.publisher, examID, sittingID, candidateID)
}

const evidenceHintWindow = attempteffects.EvidenceHintWindow

// CloseEvidenceHints stops trailing live evidence hints during node shutdown.
func (s *Service) CloseEvidenceHints(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.evidenceHints.Close(ctx)
}

func (s *Service) integrityPublisher() attempteffects.Integrity {
	return attempteffects.Integrity{Publisher: s.publisher, Bindings: s.bindings, Hints: s.evidenceHints}
}

// publishAttemptSubmitted unbinds the submitting connection last, after the
// submission facts and invalidations.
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
