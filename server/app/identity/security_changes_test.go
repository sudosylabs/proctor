// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func newTestSecurityChanges(t *testing.T, sittings store.ExamSittingStore) (*identity.SecurityChanges, *realtimetest.Publisher) {
	t.Helper()
	publisher := &realtimetest.Publisher{}
	changes, err := examnotify.NewChanges(publisher)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, changes.Close(context.Background())) })
	return identity.NewSecurityChanges(publisher, publisher, attempt.NewAccessChangeObserver(sittings, changes)), publisher
}

func publishedEvents(publisher *realtimetest.Publisher) []realtime.Event {
	var events []realtime.Event
	for _, call := range publisher.Calls() {
		if call.Method == realtimetest.Publish {
			events = append(events, call.Event)
		}
	}
	return events
}

func TestSessionRevocationPublishesAttemptProjectionInvalidations(t *testing.T) {
	t.Parallel()
	candidateID := model.NewUserID()
	sessionID := model.NewSessionID()
	target := store.ExamSittingInvalidationTarget{
		CandidateUserID: candidateID,
		ExamID:          model.NewExamID(),
		SittingID:       model.NewExamSittingID(),
	}
	attempts := &sessionAttemptTargetsFake{targets: []store.ExamSittingInvalidationTarget{target}}
	service, publisher := newTestSecurityChanges(t, attempts)

	service.SessionsRevoked(
		context.Background(), candidateID, []model.SessionID{sessionID}, nil,
	)
	require.Equal(t, candidateID, attempts.candidateID, "attempt invalidation query = candidate")
	require.Len(t, attempts.sessionIDs, 1, "attempt invalidation query = candidate")
	require.Equal(t, sessionID, attempts.sessionIDs[0], "attempt invalidation query = candidate")
	require.Equal(t, realtimetest.SessionsRevoked, publisher.Calls()[0].Method)
	events := publishedEvents(publisher)
	// The board change is followed by its exam's counts event.
	require.Len(t, events, 5)
	require.Equal(t, "current_user.sessions.changed", events[0].Name)
	require.Equal(t, candidateID, events[0].UserID)
	require.Equal(t, "candidate.exam_activity.changed", events[1].Name)
	require.Equal(t, candidateID, events[1].UserID)
	require.Equal(t, "manager.sitting_board.changed", events[2].Name)
	require.Equal(t, target.SittingID.String(), events[2].Resource.ID)
	require.Equal(t, "exam.counts.changed", events[3].Name)
	require.Equal(t, target.ExamID.String(), events[3].Resource.ID)
	require.Equal(t, "current_user.context.changed", events[4].Name)
	require.Equal(t, candidateID, events[4].UserID)
}

func TestSessionRevocationTellsOnlyTheUserTheirSessionsChanged(t *testing.T) {
	t.Parallel()
	userID := model.NewUserID()
	service, publisher := newTestSecurityChanges(t, &sessionAttemptTargetsFake{})

	service.SessionsRevoked(context.Background(), userID, []model.SessionID{model.NewSessionID()}, nil)

	events := publishedEvents(publisher)
	require.Len(t, events, 1)
	require.Equal(t, "current_user.sessions.changed", events[0].Name)
	require.Equal(t, userID, events[0].UserID)
	require.Empty(t, events[0].Action)
	require.Equal(t, model.Resource{}, events[0].Resource)
	require.JSONEq(t, `{"schema_version":1}`, string(events[0].Data))
}

func TestSessionRevocationOfEveryConnectionPublishesNoSessionsEvent(t *testing.T) {
	t.Parallel()
	service, publisher := newTestSecurityChanges(t, &sessionAttemptTargetsFake{})

	// No Session IDs closes every connection of the User, so none is left
	// to tell.
	service.SessionsRevoked(context.Background(), model.NewUserID(), nil, nil)

	require.Empty(t, publishedEvents(publisher))
}

func TestAuthorizationChangeRefreshesActivityAfterInvalidation(t *testing.T) {
	t.Parallel()
	userID := model.NewUserID()
	service, publisher := newTestSecurityChanges(t, &sessionAttemptTargetsFake{})

	service.InvalidateAuthorization(t.Context(), userID)

	calls := publisher.Calls()
	require.Len(t, calls, 3)
	require.Equal(t, realtimetest.InvalidateAuthorization, calls[0].Method)
	require.Equal(t, userID, calls[0].UserID)
	require.Equal(t, "current_user.context.changed", calls[1].Event.Name)
	require.Equal(t, userID, calls[1].Event.UserID)
	require.Equal(t, "candidate.exam_activity.changed", calls[2].Event.Name)
	require.Equal(t, userID, calls[2].Event.UserID)
}

// sessionAttemptTargetsFake is the Exam Sitting Store as Session revocation
// reads it: it answers the revocation lookup and records what was asked.
type sessionAttemptTargetsFake struct {
	store.ExamSittingStore
	candidateID model.UserID
	sessionIDs  []model.SessionID
	targets     []store.ExamSittingInvalidationTarget
	err         error
}

func (f *sessionAttemptTargetsFake) ListInvalidationTargets(
	_ context.Context, raw store.InvalidationScope,
) ([]store.ExamSittingInvalidationTarget, error) {
	scope := raw.(store.SessionRevocationInvalidationScope)
	f.candidateID = scope.UserID
	f.sessionIDs = append([]model.SessionID(nil), scope.SessionIDs...)
	return append([]store.ExamSittingInvalidationTarget(nil), f.targets...), f.err
}
