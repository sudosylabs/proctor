// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/model"
)

const wakeEvent cluster.Event = "assistant.wake"

type wakeMessage struct {
	AttemptID model.ExamAttemptID `json:"attempt_id,omitempty"`
	SittingID model.ExamSittingID `json:"sitting_id,omitempty"`
}

// Subscriptions handles committed facts that can affect a live assistant turn.
func (s *Service) Subscriptions() []events.Subscription {
	if s == nil {
		return nil
	}
	topics := []model.DomainEventTopic{
		model.DomainEventTopicExamAttemptSubmitted,
		model.DomainEventTopicExamAttemptParticipationEnded,
		model.DomainEventTopicExamSittingPaused,
		model.DomainEventTopicExamSittingResumed,
		model.DomainEventTopicExamSittingClosing,
		model.DomainEventTopicExamSittingContentCorrected,
	}
	subscriptions := make([]events.Subscription, 0, len(topics))
	for _, topic := range topics {
		subscriptions = append(subscriptions, events.Subscription{
			Key: "assistant:" + string(topic), Topic: topic, Handle: s.handleFact,
		})
	}
	return subscriptions
}

// handleFact turns a durable fact into a best-effort wake. Renewal rechecks
// the candidate proof and run fence and remains the authority check.
func (s *Service) handleFact(ctx context.Context, event model.DomainEvent) error {
	target, err := event.ExamLifecycleTarget()
	if err != nil {
		return err
	}
	if target.AttemptID.IsValid() {
		s.wake(ctx, wakeMessage{AttemptID: target.AttemptID})
	} else {
		s.wake(ctx, wakeMessage{SittingID: target.SittingID})
	}
	return nil
}

func (s *Service) notifyCommitted(ctx context.Context, id model.ExamAttemptID) {
	s.wake(ctx, wakeMessage{AttemptID: id})
}

func (s *Service) wake(ctx context.Context, input wakeMessage) {
	s.wakeLocal(input)
	if s.cluster == nil {
		return
	}
	data, err := json.Marshal(input)
	if err == nil {
		err = s.cluster.Broadcast(ctx, &cluster.Message{Event: wakeEvent, Data: data})
	}
	if err != nil {
		s.publisher.Report(ctx, "assistant_wake", err)
	}
}

func (s *Service) receiveWake(_ context.Context, message *cluster.Message) error {
	var input wakeMessage
	if message == nil || message.Validate() != nil || len(message.Data) > 256 || json.Unmarshal(message.Data, &input) != nil ||
		!(input.AttemptID.IsValid() && input.SittingID.IsZero() || input.SittingID.IsValid() && input.AttemptID.IsZero()) {
		return errors.New("invalid assistant wake")
	}
	s.wakeLocal(input)
	return nil
}

func (s *Service) wakeLocal(input wakeMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, run := range s.runs {
		if input.AttemptID == id || (input.AttemptID.IsZero() && input.SittingID == run.candidate.SittingID) {
			select {
			case run.wake <- struct{}{}:
			default:
			}
		}
	}
}
