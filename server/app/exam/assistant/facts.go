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
	"time"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const wakeEvent cluster.Event = "assistant.wake"

type wakeMessage struct {
	AttemptID model.ExamAttemptID `json:"attempt_id,omitempty"`
	SittingID model.ExamSittingID `json:"sitting_id,omitempty"`
}

// Facts handles lifecycle facts even if this node has no assistant provider.
type Facts struct {
	runs        *Service
	transcripts store.AssistantTranscriptStore
	killSealed  func(context.Context, model.ExamAttemptID, []string) error
	publisher   realtime.Publisher
}

// NewFacts builds the subscriber for the assistant's committed lifecycle effects.
func NewFacts(
	runs *Service, transcripts store.AssistantTranscriptStore,
	killSealed func(context.Context, model.ExamAttemptID, []string) error, publisher realtime.Publisher,
) *Facts {
	return &Facts{runs: runs, transcripts: transcripts, killSealed: killSealed, publisher: publisher}
}

// Module registers the committed facts the assistant acts on.
func (f *Facts) Module() job.Module {
	var subscriptions []events.Subscription
	if f.transcripts != nil || f.runs != nil {
		subscriptions = append(subscriptions, events.Subscription{
			Key:   "assistant:" + string(model.DomainEventTopicExamAttemptSubmitted),
			Topic: model.DomainEventTopicExamAttemptSubmitted, Handle: f.handleSubmitted,
		})
	}
	if f.runs == nil {
		return job.Module{Subscriptions: subscriptions}
	}
	for _, topic := range []model.DomainEventTopic{
		model.DomainEventTopicExamAttemptParticipationEnded,
		model.DomainEventTopicExamSittingPaused,
		model.DomainEventTopicExamSittingResumed,
		model.DomainEventTopicExamSittingClosing,
		model.DomainEventTopicExamSittingContentCorrected,
	} {
		subscriptions = append(subscriptions, events.Subscription{Key: "assistant:" + string(topic), Topic: topic, Handle: f.handleFact})
	}
	return job.Module{Subscriptions: subscriptions}
}

// handleFact turns a durable fact into a best-effort wake. Renewal rechecks
// the candidate proof and run fence and remains the authority check.
func (f *Facts) handleFact(ctx context.Context, event model.DomainEvent) error {
	target, err := event.ExamLifecycleTarget()
	if err != nil {
		return err
	}
	f.wakeRun(ctx, target)
	return nil
}

func (f *Facts) wakeRun(ctx context.Context, target model.ExamLifecycleTarget) {
	if f.runs == nil {
		return
	}
	if target.AttemptID.IsValid() {
		f.runs.wake(ctx, wakeMessage{AttemptID: target.AttemptID})
	} else {
		f.runs.wake(ctx, wakeMessage{SittingID: target.SittingID})
	}
}

// handleSubmitted wakes the run and cleans up the PTYs the committed seal
// ended. A failed kill can be retried without replaying the seal.
func (f *Facts) handleSubmitted(ctx context.Context, event model.DomainEvent) error {
	target, err := event.ExamLifecycleTarget()
	if err != nil {
		return err
	}
	f.wakeRun(ctx, target)
	if f.transcripts == nil {
		return nil
	}

	// A slow host must leave time for the other subscribers on this dispatch.
	cleanupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := f.transcripts.ListSessions(cleanupCtx, store.AssistantSessionQuery{ReviewSubmissionID: target.SubmissionID})
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var tags []string
	for _, row := range rows {
		if row.Outcome == "sealed" {
			tags = append(tags, row.Tag)
		}
	}
	if len(tags) > 0 && f.killSealed != nil {
		err = f.killSealed(cleanupCtx, target.AttemptID, tags)
	}
	for _, row := range rows {
		if row.Outcome != "sealed" {
			continue
		}
		event, effectErr := realtime.NewAssistantSessionEndedEvent(
			target.ExamID, target.SittingID, target.AttemptID, row.CandidateUserID, row.Tag, row.Outcome, row.EndedAt,
		)
		if effectErr == nil {
			effectErr = f.publisher.Publish(ctx, event)
		}
		if effectErr != nil {
			f.publisher.Report(ctx, "assistant_sealed_session_ended", effectErr)
		}
	}
	return err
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
