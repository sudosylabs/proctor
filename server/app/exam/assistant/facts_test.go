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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type recordingWakeCluster struct {
	cluster.Transport
	sent []*cluster.Message
}

func (c *recordingWakeCluster) Broadcast(_ context.Context, message *cluster.Message) error {
	c.sent = append(c.sent, message)
	return nil
}

func TestLifecycleFactWakesLocalAndPeerTurnsByScope(t *testing.T) {
	ctx := t.Context()
	sitting, otherSitting := model.NewExamSittingID(), model.NewExamSittingID()
	id, other := model.NewExamAttemptID(), model.NewExamAttemptID()
	run := &turnRun{candidate: participation.AssistantCandidate{SittingID: sitting}, wake: make(chan struct{}, 1)}
	otherRun := &turnRun{candidate: participation.AssistantCandidate{SittingID: otherSitting}, wake: make(chan struct{}, 1)}
	peerRun := &turnRun{candidate: participation.AssistantCandidate{SittingID: sitting}, wake: make(chan struct{}, 1)}
	transport := &recordingWakeCluster{}
	service := &Service{cluster: transport, runs: map[model.ExamAttemptID]*turnRun{id: run, other: otherRun}}
	facts := NewFacts(service, nil, nil, nil)
	peer := &Service{runs: map[model.ExamAttemptID]*turnRun{id: peerRun}}
	event, err := model.NewExamAttemptSubmittedEvent(model.ExamAttemptSubmittedEvent{ID: model.NewDomainEventID(), OccurredAt: model.NowUTC(),
		ExamID: model.NewExamID(), SittingID: sitting, AttemptID: id, SubmissionID: model.NewSubmissionID()})
	require.NoError(t, err)
	require.NoError(t, facts.handleFact(ctx, *event))
	require.Len(t, run.wake, 1)
	require.Empty(t, otherRun.wake)
	require.Len(t, transport.sent, 1)
	require.Equal(t, wakeEvent, transport.sent[0].Event)
	require.NoError(t, peer.receiveWake(ctx, transport.sent[0]))
	require.Len(t, peerRun.wake, 1)
	<-run.wake
	<-peerRun.wake

	event.Topic = model.DomainEventTopicExamSittingContentCorrected
	event.Data, err = json.Marshal(map[string]string{"sitting_id": sitting.String(), "exam_id": model.NewExamID().String()})
	require.NoError(t, err)
	require.NoError(t, facts.handleFact(ctx, *event))
	require.Len(t, run.wake, 1)
	require.Empty(t, otherRun.wake)
	require.Len(t, transport.sent, 2)
	require.NoError(t, peer.receiveWake(ctx, transport.sent[1]))
	require.Len(t, peerRun.wake, 1)
	require.Error(t, peer.receiveWake(ctx, &cluster.Message{Event: wakeEvent, Data: []byte("{}")}))
}

type sealedAssistantSessions struct {
	store.AssistantTranscriptStore
	submission model.SubmissionID
	rows       []model.AssistantSession
}

func (s sealedAssistantSessions) ListSessions(_ context.Context, query store.AssistantSessionQuery) ([]model.AssistantSession, error) {
	if query.ReviewSubmissionID != s.submission {
		return nil, errors.New("unexpected submission")
	}
	return s.rows, nil
}

func TestSealedSessionFactRetriesCleanupWithoutResealing(t *testing.T) {
	t.Parallel()
	now := time.Now()
	submission, attemptID := model.NewSubmissionID(), model.NewExamAttemptID()
	event, err := model.NewExamAttemptSubmittedEvent(model.ExamAttemptSubmittedEvent{
		ID: model.NewDomainEventID(), OccurredAt: now, SubmissionID: submission, AttemptID: attemptID,
		ExamID: model.NewExamID(), SittingID: model.NewExamSittingID(),
	})
	require.NoError(t, err)
	candidate := model.NewUserID()
	publisher := &realtimetest.Publisher{}
	unavailable := errors.New("guest could not be reached")
	tries := 0
	facts := NewFacts(nil, sealedAssistantSessions{submission: submission, rows: []model.AssistantSession{
		{Tag: "assistant:1", Outcome: "exited", EndedAt: now, CandidateUserID: candidate},
		{Tag: "assistant:2", Outcome: "sealed", EndedAt: now, CandidateUserID: candidate},
		{Tag: "assistant:3", Outcome: "sealed", EndedAt: now, CandidateUserID: candidate},
	}}, func(ctx context.Context, id model.ExamAttemptID, tags []string) error {
		tries++
		require.NoError(t, ctx.Err())
		require.Equal(t, attemptID, id)
		require.Equal(t, []string{"assistant:2", "assistant:3"}, tags)
		if tries == 1 {
			return unavailable
		}
		return nil
	}, publisher)
	subscriptions := facts.Module().Subscriptions
	require.Len(t, subscriptions, 1, "cleanup still subscribes with no local assistant")
	require.ErrorIs(t, subscriptions[0].Handle(t.Context(), *event), unavailable)
	require.NoError(t, subscriptions[0].Handle(t.Context(), *event))
	require.Equal(t, 2, tries)
	require.Len(t, publisher.Calls(), 4, "session-ended hints tolerate delivery retries")
	for _, call := range publisher.Calls() {
		require.Equal(t, "exam_attempt_assistant_session_ended", call.Event.Name)
	}
}
