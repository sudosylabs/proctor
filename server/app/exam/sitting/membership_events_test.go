// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sitting

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type membershipBoards struct {
	store.ExamSittingStore
	targets map[model.ClassID]store.ExamSittingInvalidationTarget
	classes []model.ClassID
}

func (m *membershipBoards) ListInvalidationTargets(
	_ context.Context, raw store.InvalidationScope,
) ([]store.ExamSittingInvalidationTarget, error) {
	scope := raw.(store.ClassBoardInvalidationScope)
	m.classes = append(m.classes, scope.ClassID)
	return []store.ExamSittingInvalidationTarget{m.targets[scope.ClassID]}, nil
}

func TestMembershipFactRefreshesBothTransferBoards(t *testing.T) {
	target, source := model.NewClassID(), model.NewClassID()
	board := func() store.ExamSittingInvalidationTarget {
		return store.ExamSittingInvalidationTarget{ExamID: model.NewExamID(), SittingID: model.NewExamSittingID()}
	}
	boards := &membershipBoards{targets: map[model.ClassID]store.ExamSittingInvalidationTarget{target: board(), source: board()}}
	publisher := &realtimetest.Publisher{}
	service := &Service{sittings: boards, publisher: publisher}
	subscription := service.ClassMembershipSubscription()
	dispatcher, err := events.NewDispatcher([]events.Subscription{subscription})
	require.NoError(t, err)
	payload, err := json.Marshal(model.ClassMembershipChanged{UserID: model.NewUserID(), ClassIDs: []model.ClassID{target, source}})
	require.NoError(t, err)
	delivered, err := dispatcher.Dispatch(t.Context(), &model.DomainEvent{
		ID: model.NewDomainEventID(), Topic: model.DomainEventTopicClassMembershipChanged, OccurredAt: model.NowUTC(), Data: payload,
	}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{subscription.Key}, delivered)
	require.Equal(t, []model.ClassID{target, source}, boards.classes)
	calls := publisher.Calls()
	require.Len(t, calls, 2)
	require.Equal(t, boards.targets[target].SittingID.String(), calls[0].Event.Resource.ID)
	require.Equal(t, boards.targets[source].SittingID.String(), calls[1].Event.Resource.ID)
}
