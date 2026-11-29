// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package examnotify_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// candidatePagesFake is the Exam Sitting Store as candidate invalidation reads
// it: it serves the candidates of one Sitting in the pages a test gives it and
// records the cursor of every read.
type candidatePagesFake struct {
	store.ExamSittingStore
	pages  [][]model.UserID
	err    error
	afters []model.UserID
	limits []int
}

func (f *candidatePagesFake) ListInvalidationTargets(
	_ context.Context, raw store.InvalidationScope,
) ([]store.ExamSittingInvalidationTarget, error) {
	scope := raw.(store.SittingCandidateInvalidationScope)
	f.afters = append(f.afters, scope.AfterUserID)
	f.limits = append(f.limits, scope.Limit)
	if len(f.afters) > len(f.pages) {
		return nil, f.err
	}
	ids := f.pages[len(f.afters)-1]
	targets := make([]store.ExamSittingInvalidationTarget, 0, len(ids))
	for _, id := range ids {
		targets = append(targets, store.ExamSittingInvalidationTarget{CandidateUserID: id})
	}
	return targets, nil
}

func candidateIDs(count int) []model.UserID {
	ids := make([]model.UserID, count)
	for index := range ids {
		ids[index] = model.NewUserID()
	}
	return ids
}

func activityCalls(t *testing.T, candidates ...model.UserID) []realtimetest.Call {
	t.Helper()
	calls := make([]realtimetest.Call, 0, len(candidates))
	for _, candidateID := range candidates {
		event, err := realtime.NewCandidateExamActivityChangedEvent(candidateID)
		require.NoError(t, err)
		calls = append(calls, realtimetest.Call{Method: realtimetest.Publish, Event: event})
	}
	return calls
}

func TestCandidateActivityInvalidationReadsUntilAShortPage(t *testing.T) {
	t.Parallel()
	full, rest := candidateIDs(200), candidateIDs(1)
	candidates := &candidatePagesFake{pages: [][]model.UserID{full, rest}}
	publisher := &realtimetest.Publisher{}
	sittingID := model.NewExamSittingID()

	require.NoError(t, examnotify.PublishCandidateActivityChangedForSitting(context.Background(), publisher, candidates, sittingID))
	// Contract: a full page is followed by a read after its last candidate, and
	// the short page ends the loop.
	require.Equal(t, []model.UserID{"", full[199]}, candidates.afters)
	require.Equal(t, []int{200, 200}, candidates.limits)
	// Contract: every candidate is told once, in the order the Store returned.
	require.Equal(t, activityCalls(t, append(full, rest...)...), publisher.Calls())
}

func TestCandidateActivityInvalidationKeepsPublishingAfterAFailureAndJoinsAFailedRead(t *testing.T) {
	t.Parallel()
	full := candidateIDs(200)
	full[1] = "not-a-user"
	unreadable := errors.New("candidates unavailable")
	candidates := &candidatePagesFake{pages: [][]model.UserID{full}, err: unreadable}
	unavailable := errors.New("realtime unavailable")
	publisher := &realtimetest.Publisher{Fail: func(call realtimetest.Call) error {
		if call.Event.UserID == full[0] {
			return unavailable
		}
		return nil
	}}

	err := examnotify.PublishCandidateActivityChangedForSitting(context.Background(), publisher, candidates, model.NewExamSittingID())
	require.ErrorIs(t, err, unavailable)
	require.ErrorIs(t, err, unreadable)
	require.ErrorContains(t, err, "candidate Exam activity invalidation requires a valid User identity")
	// Contract: the failed publication and the invalid identity stop nothing;
	// every other candidate of the page is still told, in order.
	require.Equal(t, activityCalls(t, append([]model.UserID{full[0]}, full[2:]...)...), publisher.Calls())
}

func TestSittingInvalidationsRequireTheirCollaborators(t *testing.T) {
	t.Parallel()
	publisher := &realtimetest.Publisher{}
	examID, sittingID := model.NewExamID(), model.NewExamSittingID()

	require.Error(t, examnotify.PublishSittingBoardChanged(context.Background(), nil, examID, sittingID))
	require.Error(t, examnotify.PublishCandidateActivityChangedForSitting(context.Background(), publisher, nil, sittingID))
	require.Error(t, examnotify.PublishCandidateActivityChangedForSitting(context.Background(), nil, &candidatePagesFake{}, sittingID))
	require.Error(t, examnotify.PublishSittingBoardChanged(context.Background(), publisher, "", sittingID))
	require.Empty(t, publisher.Calls())

	require.NoError(t, examnotify.PublishSittingBoardChanged(context.Background(), publisher, examID, sittingID))
	board, err := realtime.NewManagerSittingBoardChangedEvent(examID, sittingID)
	require.NoError(t, err)
	require.Equal(t, []realtimetest.Call{{Method: realtimetest.Publish, Event: board}}, publisher.Calls())
}
