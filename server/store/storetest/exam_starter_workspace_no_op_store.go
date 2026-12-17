// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestExamStarterWorkspaceNoOps submits starter workspace commands that ask for
// what the workspace already holds, one entry at a time and in a batch. Such a
// command succeeds without moving the draft or naming its editor anywhere, and
// its audit says nothing changed. It is still fenced, replayed and atomic like
// a command that changes something.
func TestExamStarterWorkspaceNoOps(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "no-op-unit")
	creator := saveUser(t, ctx, ss)
	at := model.NowUTC()
	examID := createCatalogExam(t, ctx, ss, unit.ID, creator.ID, at, "no-op-exam").Value.Exam.ID
	workspaces := ss.ExamStarterWorkspace()

	directoryID, fileID := model.NewStarterWorkspaceEntryID(), model.NewStarterWorkspaceEntryID()
	_, err := workspaces.CreateDirectory(ctx, starterWorkspaceMutation(t, ctx, ss, examID, creator.ID, unit.ID, 1, directoryID, "src"),
		examCommand(creator.ID, "exam.starter_workspace.directory.create", "no-op-directory", "no-op-directory-command"))
	require.NoError(t, err)
	_, err = workspaces.CreateFile(ctx, reserveStarterWorkspaceObject(t, ctx, ss, examID, creator.ID, unit.ID, 2, fileID, "src/a.go", at, 1),
		examCommand(creator.ID, "exam.starter_workspace.file.create", "no-op-file", "no-op-file-command"))
	require.NoError(t, err)

	// Another manager submits the commands, so metadata written for a change
	// that did not happen would name them.
	editor := saveUser(t, ctx, ss)
	change := func(expected int64) store.ExamDraftContentChange {
		return examDraftContentChange(t, ctx, ss, examID, editor.ID, expected, model.ActionExamManageOverride)
	}
	moveEntry := func(input store.ExamDraftContentChange, key string) (*store.ExamStarterWorkspaceMutationResult, error) {
		return workspaces.MoveEntry(ctx, &store.ExamStarterWorkspaceMutation{ExamDraftContentChange: input, EntryID: fileID, Path: "src/a.go"},
			examCommand(editor.ID, "exam.starter_workspace.entry.move", key, key+"-command"))
	}
	// The batch moves the file away and back and leaves the directory where
	// it is: every entry ends where it started.
	moveEntries := func(input store.ExamDraftContentChange, key string) (*store.ExamStarterWorkspaceMovesResult, error) {
		return workspaces.MoveEntries(ctx, &store.ExamStarterWorkspaceMoves{ExamDraftContentChange: input, Moves: []store.StarterWorkspaceMove{
			{EntryID: fileID, Path: "src/b.go"}, {EntryID: fileID, Path: "src/a.go"}, {EntryID: directoryID, Path: "src"},
		}}, examCommand(editor.ID, "exam.starter_workspace.entries.move", key, key+"-command"))
	}

	before := starterWorkspaceSnapshot(t, ctx, ss, examID, creator.ID)
	require.Equal(t, int64(3), before.draft.Revision)

	t.Run("one entry", func(t *testing.T) {
		input := change(3)
		moved, err := moveEntry(input, "no-op-move")
		require.NoError(t, err)
		require.False(t, moved.Changed)
		require.False(t, moved.Replayed)
		require.Equal(t, int64(3), moved.DraftRevision)
		require.Equal(t, before.entries[fileID], *moved.Entry, "the receipt shows the entry as it was")
		require.Zero(t, moved.ReclaimableObject)
		require.Equal(t, before, starterWorkspaceSnapshot(t, ctx, ss, examID, creator.ID), "the draft or an entry changed")
		requireNoOpAudit(t, ctx, ss, input.AuditEventID, map[string]any{
			"exam_id": examID.String(), "entry_id": fileID.String(), "operation": "entry_moved", "draft_revision": float64(3), "no_op": true})

		retry := change(3)
		replayed, err := moveEntry(retry, "no-op-move")
		require.NoError(t, err)
		require.True(t, replayed.Replayed)
		require.False(t, replayed.Changed)
		require.Equal(t, int64(3), replayed.DraftRevision)
		require.Equal(t, moved.Entry, replayed.Entry)
		requireReplayAudit(t, ctx, ss, retry.AuditEventID, input.AuditEventID)

		var conflict *store.ErrConflict
		_, err = moveEntry(change(2), "no-op-move-stale")
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, "exam_draft_revision", conflict.Constraint, "an unchanged submission is still fenced")

		// An audit that cannot be completed rolls the command back: nothing
		// is kept for a retry to replay.
		spent := change(3)
		spent.AuditEventID = input.AuditEventID
		_, err = moveEntry(spent, "no-op-move-unaudited")
		require.Error(t, err)
		fresh, err := moveEntry(change(3), "no-op-move-unaudited")
		require.NoError(t, err)
		require.False(t, fresh.Replayed, "a command whose audit failed left an outcome")
		require.Equal(t, before, starterWorkspaceSnapshot(t, ctx, ss, examID, creator.ID))
	})

	t.Run("a batch", func(t *testing.T) {
		input := change(3)
		moved, err := moveEntries(input, "no-op-moves")
		require.NoError(t, err)
		require.Equal(t, store.ExamStarterWorkspaceMovesResult{DraftRevision: 3}, *moved)
		require.Equal(t, before, starterWorkspaceSnapshot(t, ctx, ss, examID, creator.ID), "the draft or an entry changed")
		requireNoOpAudit(t, ctx, ss, input.AuditEventID, map[string]any{
			"exam_id": examID.String(), "operation": "entries_moved", "moves": float64(3), "draft_revision": float64(3), "no_op": true})

		retry := change(3)
		replayed, err := moveEntries(retry, "no-op-moves")
		require.NoError(t, err)
		require.Equal(t, store.ExamStarterWorkspaceMovesResult{DraftRevision: 3, Replayed: true}, *replayed)
		requireReplayAudit(t, ctx, ss, retry.AuditEventID, input.AuditEventID)

		var conflict *store.ErrConflict
		_, err = moveEntries(change(2), "no-op-moves-stale")
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, "exam_draft_revision", conflict.Constraint, "an unchanged batch is still fenced")

		spent := change(3)
		spent.AuditEventID = input.AuditEventID
		_, err = moveEntries(spent, "no-op-moves-unaudited")
		require.Error(t, err)
		fresh, err := moveEntries(change(3), "no-op-moves-unaudited")
		require.NoError(t, err)
		require.False(t, fresh.Replayed, "a batch whose audit failed left an outcome")
		require.Equal(t, before, starterWorkspaceSnapshot(t, ctx, ss, examID, creator.ID))
	})
}

// starterWorkspaceState is what a starter workspace command could change: the
// draft's revision and who last changed it, and every entry as stored.
type starterWorkspaceState struct {
	draft   *model.ExamDraft
	entries map[model.StarterWorkspaceEntryID]model.StarterWorkspaceEntry
}

func starterWorkspaceSnapshot(t *testing.T, ctx context.Context, ss store.Store, examID model.ExamID, viewer model.UserID) starterWorkspaceState {
	t.Helper()
	authoring, err := ss.ExamAuthoring().Get(ctx, examID, viewer)
	require.NoError(t, err)
	items, err := ss.ExamStarterWorkspace().List(ctx, examID)
	require.NoError(t, err)
	state := starterWorkspaceState{draft: authoring.Draft, entries: map[model.StarterWorkspaceEntryID]model.StarterWorkspaceEntry{}}
	for _, item := range items {
		state.entries[item.Entry.ID] = item.Entry
	}
	return state
}

func auditResult(t *testing.T, ctx context.Context, ss store.Store, id model.AuditEventID) (*model.AuditEvent, map[string]any) {
	t.Helper()
	event, err := ss.Audit().Get(ctx, id)
	require.NoError(t, err)
	result := map[string]any{}
	require.NoError(t, json.Unmarshal(event.Result, &result))
	return event, result
}

func requireNoOpAudit(t *testing.T, ctx context.Context, ss store.Store, id model.AuditEventID, want map[string]any) {
	t.Helper()
	event, result := auditResult(t, ctx, ss, id)
	require.Equal(t, model.AuditStatusSuccess, event.Status)
	require.Equal(t, want, result)
}

func requireReplayAudit(t *testing.T, ctx context.Context, ss store.Store, id, original model.AuditEventID) {
	t.Helper()
	event, result := auditResult(t, ctx, ss, id)
	require.Equal(t, model.AuditStatusSuccess, event.Status)
	require.Equal(t, true, result["idempotency_replayed"])
	require.Equal(t, original.String(), result["original_audit_event_id"])
	require.Equal(t, float64(3), result["draft_revision"])
}
