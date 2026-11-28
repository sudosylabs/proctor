// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sitting

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type desktopBoardStore struct {
	store.ExamSittingStore
	user    model.UserID
	targets []store.ExamSittingInvalidationTarget
}

func (s *desktopBoardStore) ListCandidateBoardTargets(
	_ context.Context, user model.UserID, _ model.ExamSittingID, _ int,
) ([]store.ExamSittingInvalidationTarget, error) {
	s.user = user
	return s.targets, nil
}

func TestDesktopSetupHintRefreshesCandidateBoards(t *testing.T) {
	user := model.NewUserID()
	first, second := model.NewExamSittingID(), model.NewExamSittingID()
	exam := model.NewExamID()
	boards := &desktopBoardStore{targets: []store.ExamSittingInvalidationTarget{
		{ExamID: exam, SittingID: first}, {ExamID: exam, SittingID: second},
	}}
	publisher := &realtimetest.Publisher{}
	NewDesktopSetupObserver(boards, publisher).DesktopSetupChanged(t.Context(), model.DesktopSetupChanged{UserID: user})
	require.Equal(t, user, boards.user)
	calls := publisher.Calls()
	require.Len(t, calls, 2)
	require.Equal(t, "manager.sitting_board.changed", calls[0].Event.Name)
	require.Equal(t, first.String(), calls[0].Event.Resource.ID)
	require.Equal(t, second.String(), calls[1].Event.Resource.ID)
}
