// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package examnotify_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
)

func TestBoardChangesAreFollowedByOneThrottledExamCountsEvent(t *testing.T) {
	t.Parallel()
	sink := &realtimetest.Publisher{}
	service, err := examnotify.NewChanges(sink)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, service.Close(context.Background())) })
	examID := model.NewExamID()

	for range 3 {
		require.NoError(t, examnotify.PublishSittingBoardChanged(context.Background(), service, examID, model.NewExamSittingID()))
	}
	submissions, err := realtime.NewSittingSubmissionsChangedEvent(examID, model.NewExamSittingID())
	require.NoError(t, err)
	require.NoError(t, service.PublishExamChange(context.Background(), submissions, examID))

	var counts []realtime.Event
	for _, call := range sink.Calls() {
		event := call.Event
		if event.Name == "exam.counts.changed" {
			counts = append(counts, event)
		}
	}
	require.Len(t, counts, 1, "within one window an exam's counts event is sent once now; the rest fold into one trailing event")
	require.Equal(t, model.ActionExamView, counts[0].Action)
	require.Equal(t, model.Resource{Type: model.ResourceExam, ID: examID.String()}, counts[0].Resource)
	require.JSONEq(t, `{"schema_version":1,"exam_id":"`+examID.String()+`"}`, string(counts[0].Data))
}

func TestOtherEventsCarryNoExamCounts(t *testing.T) {
	t.Parallel()
	sink := &realtimetest.Publisher{}
	service, err := examnotify.NewChanges(sink)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, service.Close(context.Background())) })
	event, err := realtime.NewCandidateExamActivityChangedEvent(model.NewUserID())
	require.NoError(t, err)
	require.NoError(t, service.Publish(context.Background(), event))
	for _, call := range sink.Calls() {
		delivered := call.Event
		require.NotEqual(t, "exam.counts.changed", delivered.Name)
	}
}
