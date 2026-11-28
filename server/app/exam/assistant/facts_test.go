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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/model"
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
	run := &turnRun{candidate: attempt.AssistantCandidate{SittingID: sitting}, wake: make(chan struct{}, 1)}
	otherRun := &turnRun{candidate: attempt.AssistantCandidate{SittingID: otherSitting}, wake: make(chan struct{}, 1)}
	peerRun := &turnRun{candidate: attempt.AssistantCandidate{SittingID: sitting}, wake: make(chan struct{}, 1)}
	transport := &recordingWakeCluster{}
	service := &Service{cluster: transport, runs: map[model.ExamAttemptID]*turnRun{id: run, other: otherRun}}
	peer := &Service{runs: map[model.ExamAttemptID]*turnRun{id: peerRun}}
	event, err := model.NewExamAttemptSubmittedEvent(model.ExamAttemptSubmittedEvent{ID: model.NewDomainEventID(), OccurredAt: model.NowUTC(),
		ExamID: model.NewExamID(), SittingID: sitting, AttemptID: id, SubmissionID: model.NewSubmissionID()})
	require.NoError(t, err)
	require.NoError(t, service.handleFact(ctx, *event))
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
	require.NoError(t, service.handleFact(ctx, *event))
	require.Len(t, run.wake, 1)
	require.Empty(t, otherRun.wake)
	require.Len(t, transport.sent, 2)
	require.NoError(t, peer.receiveWake(ctx, transport.sent[1]))
	require.Len(t, peerRun.wake, 1)
	require.Error(t, peer.receiveWake(ctx, &cluster.Message{Event: wakeEvent, Data: []byte("{}")}))
}
