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

// TestExamDraftRestoreStore restores a resource and a starter file from a
// published revision after the draft replaced them.
func TestExamDraftRestoreStore(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "restore-unit")
	creator := saveUser(t, ctx, ss)
	at := model.NowUTC()
	examID := createCatalogExam(t, ctx, ss, unit.ID, creator.ID, at, "restore-exam").Value.Exam.ID
	var conflict *store.ErrConflict

	resource := reserveExamResource(t, ctx, ss, examID, creator.ID, model.NewExamResourceID(), "Reference", 0, 1, at.Add(time.Second), model.ExamResourceMediaText, nil)
	added, err := ss.ExamResource().FinalizeUpload(ctx, resource.finalization, examCommand(creator.ID, "exam.resource.add", "restore-resource", "restore-resource-command"))
	require.NoError(t, err)
	resourceID, original := added.ResourceID, examResourceAfter(t, ctx, ss, examID, added).Resource.SelectedFileRevisionID
	directoryID := model.NewStarterWorkspaceEntryID()
	_, err = ss.ExamStarterWorkspace().CreateDirectory(ctx, starterWorkspaceMutation(t, ctx, ss, examID, creator.ID, unit.ID, 2, directoryID, "cmd"),
		examCommand(creator.ID, "exam.starter_workspace.directory.create", "restore-directory", "restore-directory-command"))
	require.NoError(t, err)
	fileID := model.NewStarterWorkspaceEntryID()
	created, err := ss.ExamStarterWorkspace().CreateFile(ctx, reserveStarterWorkspaceObject(t, ctx, ss, examID, creator.ID, unit.ID, 3, fileID, "cmd/main.go", at.Add(3*time.Second), 12),
		examCommand(creator.ID, "exam.starter_workspace.file.create", "restore-file", "restore-file-command"))
	require.NoError(t, err)
	frozenObject := created.Object

	published, err := ss.ExamRevision().Publish(ctx, examRevisionPublication(t, ctx, ss, examID, creator.ID, unit.ID, 4),
		examCommand(creator.ID, "exam.revision.publish", "restore-publish", "restore-publish-command"))
	require.NoError(t, err)
	revisionID := published.Revision.ID
	require.Equal(t, int64(5), published.DraftRevision)

	// The draft moves on: both files get new content, and a new file appears
	// that the revision never had.
	got, err := ss.ExamResource().Get(ctx, examID, resourceID)
	require.NoError(t, err)
	replacement := reserveExamResource(t, ctx, ss, examID, creator.ID, resourceID, "Reference", 0, 5, at.Add(5*time.Second), model.ExamResourceMediaText, got)
	_, err = ss.ExamResource().FinalizeUpload(ctx, replacement.finalization, examCommand(creator.ID, "exam.resource.replace", "restore-resource-replace", "restore-resource-replace-command"))
	require.NoError(t, err)
	replace := reserveStarterWorkspaceObject(t, ctx, ss, examID, creator.ID, unit.ID, 6, fileID, "", at.Add(6*time.Second), 20)
	replace.ExpectedContentVersion = frozenObject.ContentVersion
	replaced, err := ss.ExamStarterWorkspace().ReplaceFile(ctx, replace, examCommand(creator.ID, "exam.starter_workspace.file.replace", "restore-file-replace", "restore-file-replace-command"))
	require.NoError(t, err)
	newFileID := model.NewStarterWorkspaceEntryID()
	_, err = ss.ExamStarterWorkspace().CreateFile(ctx, reserveStarterWorkspaceObject(t, ctx, ss, examID, creator.ID, unit.ID, 7, newFileID, "cmd/new.go", at.Add(7*time.Second), 3),
		examCommand(creator.ID, "exam.starter_workspace.file.create", "restore-new-file", "restore-new-file-command"))
	require.NoError(t, err)

	// Another manager restores the resource: the draft selects the frozen
	// file revision again and names them.
	editor := saveUser(t, ctx, ss)
	restoreResource := func(expected int64, key string) (*store.ExamResourceReceipt, error) {
		return ss.ExamResource().RestoreContent(ctx, &store.ExamResourceContentRestore{
			ExamDraftContentChange: examDraftContentChange(t, ctx, ss, examID, editor.ID, expected, model.ActionExamManageOverride),
			ResourceID:             resourceID, FromRevisionID: revisionID},
			examCommand(editor.ID, "exam.resource.restore", key, key+"-command"))
	}
	restoredResource, err := restoreResource(8, "restore-resource-content")
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: resourceID, DraftRevision: 9, Changed: true}, *restoredResource)
	restoredRecord := examResourceAfter(t, ctx, ss, examID, restoredResource)
	require.Equal(t, original, restoredRecord.Resource.SelectedFileRevisionID)
	require.Equal(t, editor.ID, restoredRecord.Resource.UpdatedByUserID)
	unchangedResource, err := restoreResource(9, "restore-resource-again")
	require.NoError(t, err)
	require.False(t, unchangedResource.Changed, "restoring what the draft already holds changes nothing")
	require.Equal(t, int64(9), unchangedResource.DraftRevision)

	// The starter file comes back as the frozen object, current again, and the
	// replaced object waits for cleanup.
	restoreFile := func(expected int64, entryID model.StarterWorkspaceEntryID, key string) (*store.ExamStarterWorkspaceMutationResult, error) {
		mutation := starterWorkspaceMutation(t, ctx, ss, examID, editor.ID, unit.ID, expected, entryID, "")
		mutation.Authority.Action = model.ActionExamManageOverride
		mutation.FromRevisionID = revisionID
		return ss.ExamStarterWorkspace().RestoreFile(ctx, mutation, examCommand(editor.ID, "exam.starter_workspace.file.restore", key, key+"-command"))
	}
	restoredFile, err := restoreFile(9, fileID, "restore-file-content")
	require.NoError(t, err)
	require.Equal(t, int64(10), restoredFile.DraftRevision)
	require.Equal(t, frozenObject.ID, restoredFile.Object.ID)
	require.Equal(t, model.StarterWorkspaceObjectCurrent, restoredFile.Object.State)
	require.Equal(t, frozenObject.ContentVersion, restoredFile.Object.ContentVersion)
	require.Equal(t, editor.ID, restoredFile.Entry.UpdatedByUserID)
	stored, err := ss.ExamStarterWorkspace().GetFile(ctx, examID, fileID)
	require.NoError(t, err)
	require.Equal(t, frozenObject.ID, stored.Object.ID)
	require.Equal(t, "cmd/main.go", stored.Entry.Path, "a restore keeps the entry's current path")
	replay, err := restoreFile(9, fileID, "restore-file-content")
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	require.True(t, replay.Changed, "a replay reports what the first submission did")
	require.Equal(t, int64(10), replay.DraftRevision)

	// Refusals change nothing.
	unchangedFile, err := restoreFile(10, fileID, "restore-file-again")
	require.NoError(t, err)
	require.False(t, unchangedFile.Changed)
	require.Equal(t, int64(10), unchangedFile.DraftRevision)
	_, err = restoreFile(10, newFileID, "restore-new-file")
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "workspace_not_in_revision", conflict.Constraint, "the revision never had this file")
	_, err = restoreFile(10, directoryID, "restore-directory")
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "workspace_entry_kind", conflict.Constraint)
	_, err = ss.ExamStarterWorkspace().RemoveEntry(ctx, starterWorkspaceMutation(t, ctx, ss, examID, creator.ID, unit.ID, 10, newFileID, ""),
		examCommand(creator.ID, "exam.starter_workspace.entry.remove", "restore-remove", "restore-remove-command"))
	require.NoError(t, err)
	_, err = restoreFile(11, newFileID, "restore-removed")
	require.True(t, store.IsNotFound(err), "a removed entry can't be restored: %v", err)
	authoring, err := ss.ExamAuthoring().Get(ctx, examID, creator.ID)
	require.NoError(t, err)
	require.Equal(t, int64(11), authoring.Draft.Revision, "no refusal advanced the draft")
	requireStarterWorkspaceObjectsReclaimed(t, ctx, ss, "restore-reclaim", replaced.Object.ID)
}
