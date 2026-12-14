// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestExamStarterWorkspaceMovesStore moves several entries in one command:
// in order, all or nothing, and once per idempotency key.
func TestExamStarterWorkspaceMovesStore(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "moves-unit")
	creator := saveUser(t, ctx, ss)
	at := model.NowUTC()
	examID := createCatalogExam(t, ctx, ss, unit.ID, creator.ID, at, "moves-exam").Value.Exam.ID
	workspaces := ss.ExamStarterWorkspace()

	directoryID, firstID, secondID := model.NewStarterWorkspaceEntryID(), model.NewStarterWorkspaceEntryID(), model.NewStarterWorkspaceEntryID()
	_, err := workspaces.CreateDirectory(ctx, starterWorkspaceMutation(t, ctx, ss, examID, creator.ID, unit.ID, 1, directoryID, "src", at),
		examCommand(creator.ID, "exam.starter_workspace.directory.create", "moves-directory", "moves-directory-command"))
	require.NoError(t, err)
	_, err = workspaces.CreateFile(ctx, reserveStarterWorkspaceObject(t, ctx, ss, examID, creator.ID, unit.ID, 2, firstID, "src/a.go", at, 1),
		examCommand(creator.ID, "exam.starter_workspace.file.create", "moves-first", "moves-first-command"))
	require.NoError(t, err)
	_, err = workspaces.CreateFile(ctx, reserveStarterWorkspaceObject(t, ctx, ss, examID, creator.ID, unit.ID, 3, secondID, "b.go", at, 1),
		examCommand(creator.ID, "exam.starter_workspace.file.create", "moves-second", "moves-second-command"))
	require.NoError(t, err)

	editor := saveUser(t, ctx, ss)
	move := func(expected int64, key string, moves ...store.StarterWorkspaceMove) (*store.ExamStarterWorkspaceMovesResult, error) {
		changedAt := at.Add(time.Duration(expected) * time.Second)
		return workspaces.MoveEntries(ctx, &store.ExamStarterWorkspaceMoves{ExamID: examID, ActorUserID: editor.ID, ManagerOverride: true,
			ExpectedDraftRevision: expected, Moves: moves, ChangedAt: changedAt,
			AuditEventID: saveExamResourceAudit(t, ctx, ss, examID, editor.ID, unit.ID).ID, AuditAt: changedAt},
			examCommand(editor.ID, "exam.starter_workspace.entries.move", key, key+"-command"))
	}
	paths := func() map[model.StarterWorkspaceEntryID]string {
		items, listErr := workspaces.List(ctx, examID)
		require.NoError(t, listErr)
		found := make(map[model.StarterWorkspaceEntryID]string, len(items))
		for _, item := range items {
			found[item.Entry.ID] = item.Entry.Path
		}
		return found
	}

	// Each move sees the tree the earlier ones left, so the two files swap
	// paths through a third, and the draft advances once.
	swap := []store.StarterWorkspaceMove{{EntryID: firstID, Path: "tmp.go"}, {EntryID: secondID, Path: "src/a.go"}, {EntryID: firstID, Path: "b.go"}}
	swapped, err := move(4, "moves-swap", swap...)
	require.NoError(t, err)
	require.Equal(t, int64(5), swapped.DraftRevision)
	require.Equal(t, map[model.StarterWorkspaceEntryID]string{directoryID: "src", firstID: "b.go", secondID: "src/a.go"}, paths())
	items, err := workspaces.List(ctx, examID)
	require.NoError(t, err)
	for _, item := range items {
		if item.Entry.ID != directoryID {
			require.Equal(t, editor.ID, item.Entry.UpdatedByUserID, "a moved entry names who moved it")
		}
	}

	replay, err := move(4, "moves-swap", swap...)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	require.Equal(t, int64(5), replay.DraftRevision)

	// A directory carries what it holds.
	moved, err := move(5, "moves-directory-rename", store.StarterWorkspaceMove{EntryID: directoryID, Path: "lib"})
	require.NoError(t, err)
	require.Equal(t, int64(6), moved.DraftRevision)
	require.Equal(t, "lib/a.go", paths()[secondID])

	// One refused move refuses the batch, names its index, and leaves nothing
	// half done.
	_, err = move(6, "moves-refused", store.StarterWorkspaceMove{EntryID: firstID, Path: "c.go"},
		store.StarterWorkspaceMove{EntryID: secondID, Path: "missing/a.go"})
	var refused *store.ErrExamStarterWorkspaceMove
	require.ErrorAs(t, err, &refused)
	require.Equal(t, 1, refused.Index)
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "workspace_parent_missing", conflict.Constraint)
	_, err = move(6, "moves-collision", store.StarterWorkspaceMove{EntryID: firstID, Path: "lib/a.go"})
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "workspace_path_collision", conflict.Constraint)
	_, err = move(6, "moves-unknown", store.StarterWorkspaceMove{EntryID: model.NewStarterWorkspaceEntryID(), Path: "d.go"})
	require.True(t, store.IsNotFound(err), "an unknown entry is not found: %v", err)
	require.Equal(t, map[model.StarterWorkspaceEntryID]string{directoryID: "lib", firstID: "b.go", secondID: "lib/a.go"}, paths())
	authoring, err := ss.ExamAuthoring().Get(ctx, examID, creator.ID)
	require.NoError(t, err)
	require.Equal(t, int64(6), authoring.Draft.Revision, "no refusal advanced the draft")
}
