// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package workspace

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestMoveEntriesSendsTheBatchInOrderAndPublishesOneDraftEvent(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	first, second := model.NewStarterWorkspaceEntryID(), model.NewStarterWorkspaceEntryID()
	result, err := f.service.MoveExamStarterWorkspaceEntries(context.Background(), f.inv, MoveEntriesCommand{ExamID: f.examID,
		ExpectedDraftRevision: 3, IdempotencyKey: "moves-key",
		Moves: []EntryMove{{EntryID: first, Path: "tmp.go"}, {EntryID: second, Path: "a.go"}}})
	require.NoError(t, err)
	require.Equal(t, int64(4), result.DraftRevision)
	require.Equal(t, []store.StarterWorkspaceMove{{EntryID: first, Path: "tmp.go"}, {EntryID: second, Path: "a.go"}}, f.persistence.moves.Moves)
	require.True(t, f.persistence.moves.AuditEventID.IsValid(), "the batch is audited")
	require.Equal(t, idempotencyOperationMoveEntries, f.persistence.idempotency.Operation)

	calls := f.publisher.Calls()
	require.Len(t, calls, 1, "one event stands for the whole batch")
	require.Equal(t, realtimetest.Publish, calls[0].Method)
	require.Equal(t, "exam_draft_updated", calls[0].Event.Name)
}

func TestMoveEntriesNamesTheMoveThatFailed(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	entry := model.NewStarterWorkspaceEntryID()
	_, err := f.service.MoveExamStarterWorkspaceEntries(context.Background(), f.inv, MoveEntriesCommand{ExamID: f.examID,
		ExpectedDraftRevision: 3, IdempotencyKey: "moves-bad-path",
		Moves: []EntryMove{{EntryID: entry, Path: "a.go"}, {EntryID: entry, Path: "/absolute"}}})
	var fault *apperror.Error
	require.ErrorAs(t, err, &fault)
	require.Equal(t, "exam.starter_workspace.invalid", fault.Code())
	require.Equal(t, "1", fault.Fields()["item"])
	require.Nil(t, f.persistence.moves, "an invalid path never reaches the Store")

	f.persistence.movesErr = &store.ErrExamStarterWorkspaceMove{Index: 2,
		Err: store.NewErrConflict("exam_starter_workspace_entry", "workspace_path_collision", nil)}
	_, err = f.service.MoveExamStarterWorkspaceEntries(context.Background(), f.inv, MoveEntriesCommand{ExamID: f.examID,
		ExpectedDraftRevision: 3, IdempotencyKey: "moves-collision",
		Moves: []EntryMove{{EntryID: entry, Path: "a.go"}, {EntryID: entry, Path: "b.go"}, {EntryID: entry, Path: "c.go"}}})
	require.ErrorAs(t, err, &fault)
	require.Equal(t, "exam.starter_workspace.path_conflict", fault.Code())
	require.Equal(t, "2", fault.Fields()["item"])
	require.Empty(t, f.publisher.Calls(), "a refused batch publishes nothing")
}

// The Store decides whether a command changed anything; a command that
// changed nothing leaves other editors nothing to refresh.
func TestUnchangedMovesPublishNothing(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	f.persistence.unchanged = true
	entry := model.NewStarterWorkspaceEntryID()
	moved, err := f.service.MoveExamStarterWorkspaceEntry(context.Background(), f.inv, MoveEntryCommand{ExamID: f.examID,
		EntryID: entry, ExpectedDraftRevision: 3, Path: "a.go", IdempotencyKey: "move-unchanged"})
	require.NoError(t, err)
	require.Equal(t, int64(3), moved.DraftRevision)
	batch, err := f.service.MoveExamStarterWorkspaceEntries(context.Background(), f.inv, MoveEntriesCommand{ExamID: f.examID,
		ExpectedDraftRevision: 3, IdempotencyKey: "moves-unchanged", Moves: []EntryMove{{EntryID: entry, Path: "a.go"}}})
	require.NoError(t, err)
	require.Equal(t, int64(3), batch.DraftRevision)
	require.Empty(t, f.publisher.Calls())
}
