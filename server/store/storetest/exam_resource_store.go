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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestExamResourceStore(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "resource-unit")
	creator := saveUser(t, ctx, ss)
	at := DatabaseNow(t, ss)
	created := createCatalogExam(t, ctx, ss, unit.ID, creator.ID, at, "resource-exam")
	examID := created.Value.Exam.ID
	first := reserveExamResource(t, ctx, ss, examID, creator.ID, model.NewExamResourceID(), "Reference", 0, 1, at.Add(time.Second), model.ExamResourceMediaPDF, nil)
	command := examCommand(creator.ID, "exam.resource.add", "resource-add", "resource-add-command")
	finalized, err := ss.ExamResource().FinalizeUpload(ctx, first.finalization, command)
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: first.finalization.Resource.ID, DraftRevision: 2, Changed: true}, *finalized)
	added, err := ss.ExamResource().Get(ctx, examID, first.finalization.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, 0, added.Resource.Position)
	require.Equal(t, "original", added.Rendition.Name)
	require.Equal(t, creator.ID, added.Resource.UpdatedByUserID, "a new resource names its creator")
	replay := *first.finalization
	replay.AuditEventID = saveExamResourceAudit(t, ctx, ss, examID, creator.ID, unit.ID).ID
	replayed, err := ss.ExamResource().FinalizeUpload(ctx, &replay, command)
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: first.finalization.Resource.ID, DraftRevision: 2, Changed: true, Replayed: true}, *replayed)
	retryReservation := reserveExamResource(t, ctx, ss, examID, creator.ID, model.NewExamResourceID(), "Reference", 0, 1, at.Add(2*time.Second), model.ExamResourceMediaPDF, nil)
	retried, err := ss.ExamResource().FinalizeUpload(ctx, retryReservation.finalization, command)
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: first.finalization.Resource.ID, DraftRevision: 2, Changed: true, Replayed: true}, *retried,
		"a retry with a new upload returns the first upload's receipt")

	listed, err := ss.ExamResource().List(ctx, examID)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, first.finalization.Resource.ID, listed[0].Resource.ID)
	got, err := ss.ExamResource().Get(ctx, examID, first.finalization.Resource.ID)
	require.NoError(t, err)
	require.True(t, got.Consistent(), "Get returned a result inconsistent with its request")
	require.Equal(t, first.finalization.Rendition.SHA256, got.Rendition.SHA256)

	replacement := reserveExamResource(t, ctx, ss, examID, creator.ID, first.finalization.Resource.ID, "Reference", 0, 2, at.Add(3*time.Second), model.ExamResourceMediaText, got)
	replacementCommand := examCommand(creator.ID, "exam.resource.replace", "resource-replace", "resource-replace-command")
	replaced, err := ss.ExamResource().FinalizeUpload(ctx, replacement.finalization, replacementCommand)
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: got.Resource.ID, DraftRevision: 3, Changed: true}, *replaced)
	afterReplacement, err := ss.ExamResource().Get(ctx, examID, got.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, got.Resource.FileEntryID, afterReplacement.Resource.FileEntryID)
	require.Equal(t, replacement.finalization.Rendition.RevisionID, afterReplacement.Resource.SelectedFileRevisionID)
	replacementRetry := reserveExamResource(t, ctx, ss, examID, creator.ID, first.finalization.Resource.ID, "Reference", 0, 2, at.Add(4*time.Second), model.ExamResourceMediaText, got)
	retriedReplacement, err := ss.ExamResource().FinalizeUpload(ctx, replacementRetry.finalization, replacementCommand)
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: got.Resource.ID, DraftRevision: 3, Changed: true, Replayed: true}, *retriedReplacement)
	afterRetry, err := ss.ExamResource().Get(ctx, examID, got.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, replacement.finalization.Rendition.RevisionID, afterRetry.Resource.SelectedFileRevisionID, "a retried replacement selects nothing new")
	// Another manager edits the metadata: the resource names them now.
	editor := saveUser(t, ctx, ss)
	metadata := &store.ExamResourceMetadataUpdate{ExamDraftContentChange: examDraftContentChange(t, ctx, ss, examID, editor.ID, 3, model.ActionExamManageOverride),
		ResourceID: got.Resource.ID, DisplayName: new("Updated"), DescriptionMarkdown: new("New **description**")}
	metadataCommand := examCommand(editor.ID, "exam.resource.metadata", "resource-metadata", "resource-metadata-command")
	updated, err := ss.ExamResource().UpdateMetadata(ctx, metadata, metadataCommand)
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: got.Resource.ID, DraftRevision: 4, Changed: true}, *updated)
	stored, err := ss.ExamResource().Get(ctx, examID, got.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, "Updated", stored.Resource.DisplayName)
	require.Equal(t, editor.ID, stored.Resource.UpdatedByUserID, "the stored resource names its last editor")
	require.Equal(t, int64(4), stored.DraftRevision)

	second := reserveExamResource(t, ctx, ss, examID, creator.ID, model.NewExamResourceID(), "Second", 1, 4, at.Add(4*time.Second), model.ExamResourceMediaText, nil)
	secondResult, err := ss.ExamResource().FinalizeUpload(ctx, second.finalization, examCommand(creator.ID, "exam.resource.add", "resource-second", "resource-second-command"))
	require.NoError(t, err)
	reorder := &store.ExamResourceReorder{ExamDraftContentChange: examDraftContentChange(t, ctx, ss, examID, creator.ID, 5, model.ActionExamManage),
		ResourceIDs: []model.ExamResourceID{secondResult.ResourceID, updated.ResourceID}}
	ordered, err := ss.ExamResource().Reorder(ctx, reorder, examCommand(creator.ID, "exam.resource.reorder", "resource-order", "resource-order-command"))
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{DraftRevision: 6, Changed: true}, *ordered, "an order is about every resource, so it names none")
	orderedItems, err := ss.ExamResource().List(ctx, examID)
	require.NoError(t, err)
	require.Len(t, orderedItems, 2)
	require.Equal(t, secondResult.ResourceID, orderedItems[0].Resource.ID)
	require.Equal(t, 1, orderedItems[1].Resource.Position)

	// A metadata edit repeated after the draft moved on returns what the edit
	// did, not the resource as the later changes left it.
	metadataRetry := *metadata
	metadataRetry.AuditEventID = saveExamResourceAudit(t, ctx, ss, examID, editor.ID, unit.ID).ID
	repeatedEdit, err := ss.ExamResource().UpdateMetadata(ctx, &metadataRetry, metadataCommand)
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: got.Resource.ID, DraftRevision: 4, Changed: true, Replayed: true}, *repeatedEdit)
	requireSuccessfulAudit(t, ctx, ss, metadataRetry.AuditEventID)
	policy := model.DefaultExamCapacityPolicy()
	policy.ResourceMaximumCount = 1
	institution.ExamCapacity = policy
	institution, err = UpdateInstitution(ctx, ss, institution)
	require.NoError(t, err)
	overCountReplacement := reserveExamResource(t, ctx, ss, examID, creator.ID, updated.ResourceID,
		"Updated", 1, 6, at.Add(5500*time.Millisecond), model.ExamResourceMediaText, &orderedItems[1])
	_, err = ss.ExamResource().FinalizeUpload(ctx, overCountReplacement.finalization,
		examCommand(creator.ID, "exam.resource.replace", "resource-over-count-replacement", "resource-over-count-replacement-command"))
	var capacityConflict *store.ErrConflict
	require.ErrorAs(t, err, &capacityConflict)
	require.Equal(t, "exam_resource_limit", capacityConflict.Constraint)
	institution.ExamCapacity = model.DefaultExamCapacityPolicy()
	institution, err = UpdateInstitution(ctx, ss, institution)
	require.NoError(t, err)
	removal := &store.ExamResourceRemoval{ExamDraftContentChange: examDraftContentChange(t, ctx, ss, examID, creator.ID, 6, model.ActionExamManage),
		ResourceID: secondResult.ResourceID}
	removed, err := ss.ExamResource().Remove(ctx, removal, examCommand(creator.ID, "exam.resource.remove", "resource-remove", "resource-remove-command"))
	require.NoError(t, err)
	require.Equal(t, store.ExamResourceReceipt{ResourceID: secondResult.ResourceID, DraftRevision: 7, Changed: true}, *removed)
	_, err = ss.ExamResource().Get(ctx, examID, secondResult.ResourceID)
	var gone *store.ErrNotFound
	require.ErrorAs(t, err, &gone, "a removed resource is no longer in the draft")
	remaining, err := ss.ExamResource().List(ctx, examID)
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	require.Equal(t, 0, remaining[0].Resource.Position)
	require.Equal(t, updated.ResourceID, remaining[0].Resource.ID)

	policy = model.DefaultExamCapacityPolicy()
	policy.ResourceMaximumBytes = 7
	institution.ExamCapacity = policy
	institution, err = UpdateInstitution(ctx, ss, institution)
	require.NoError(t, err)
	oversized := reserveExamResource(t, ctx, ss, examID, creator.ID, model.NewExamResourceID(), "Oversized", 1, 7, at.Add(7*time.Second), model.ExamResourceMediaText, nil)
	_, err = ss.ExamResource().FinalizeUpload(ctx, oversized.finalization,
		examCommand(creator.ID, "exam.resource.add", "resource-oversized", "resource-oversized-command"))
	require.ErrorAs(t, err, &capacityConflict)
	require.Equal(t, "exam_resource_limit", capacityConflict.Constraint)

	policy = model.DefaultExamCapacityPolicy()
	policy.ResourceMaximumCount = 1
	institution.ExamCapacity = policy
	institution, err = UpdateInstitution(ctx, ss, institution)
	require.NoError(t, err)
	overCount := reserveExamResource(t, ctx, ss, examID, creator.ID, model.NewExamResourceID(), "Over count", 1, 7, at.Add(8*time.Second), model.ExamResourceMediaText, nil)
	_, err = ss.ExamResource().FinalizeUpload(ctx, overCount.finalization,
		examCommand(creator.ID, "exam.resource.add", "resource-over-count", "resource-over-count-command"))
	require.ErrorAs(t, err, &capacityConflict)
	require.Equal(t, "exam_resource_limit", capacityConflict.Constraint)
	institution.ExamCapacity = model.DefaultExamCapacityPolicy()
	_, err = UpdateInstitution(ctx, ss, institution)
	require.NoError(t, err)

	// A validation failure or an unknown VFS/write acknowledgement after the
	// durable reservation deliberately leaves a pending revision. It must stay
	// invisible during the safety window and then enter the shared claimed
	// revision-prefix cleanup flow without an exam resource-specific object key.
	abandonedAt := DatabaseNow(t, ss).Add(-27 * time.Hour)
	abandoned := reserveExamResource(t, ctx, ss, examID, creator.ID, model.NewExamResourceID(), "Abandoned", 1, 7, abandonedAt, model.ExamResourceMediaText, nil)
	visible, err := ss.ExamResource().List(ctx, examID)
	require.NoError(t, err)
	require.Len(t, visible, 1)
	candidates, err := ss.File().ListPurgeCandidates(ctx, &store.FilePurgeCandidateRequest{Limit: 100})
	require.NoError(t, err)
	found := false
	for _, candidate := range candidates.Candidates {
		if candidate.Kind == store.FilePurgeCandidateExpiredLease && candidate.LeaseID == abandoned.finalization.LeaseID && candidate.RevisionID == abandoned.finalization.Resource.SelectedFileRevisionID {
			found = true
			break
		}
	}
	require.True(t, found, "abandoned Exam Resource upload is not cleanup-eligible: %#v", candidates.Candidates)
	testExamResourceOrderOfLongDescriptions(t, ctx, ss, unit.ID, creator.ID)
}

// testExamResourceOrderOfLongDescriptions orders more text than a retained
// command outcome holds, repeats the command after a later change, and submits
// the order the draft already has. The receipt never holds the resources, so
// their size has no bearing on it.
func testExamResourceOrderOfLongDescriptions(t *testing.T, ctx context.Context, ss store.Store, unitID model.AcademicUnitID, manager model.UserID) {
	t.Helper()
	examID := createCatalogExam(t, ctx, ss, unitID, manager, DatabaseNow(t, ss), "resource-long-descriptions").Value.Exam.ID
	description := strings.Repeat("a", model.ExamResourceDescriptionMaxBytes)
	ids := make([]model.ExamResourceID, 5)
	for index := range ids {
		ids[index] = model.NewExamResourceID()
		upload := reserveExamResource(t, ctx, ss, examID, manager, ids[index], "Reference", index, int64(index+1), DatabaseNow(t, ss), model.ExamResourceMediaText, nil)
		upload.finalization.Resource.DescriptionMarkdown = description
		key := "long-description-" + ids[index].String()
		_, err := ss.ExamResource().FinalizeUpload(ctx, upload.finalization, examCommand(manager, "exam.resource.add", key, key))
		require.NoError(t, err)
	}
	slices.Reverse(ids)
	order := func(expected int64, key string) (*store.ExamResourceReceipt, model.AuditEventID) {
		input := &store.ExamResourceReorder{ResourceIDs: ids,
			ExamDraftContentChange: examDraftContentChange(t, ctx, ss, examID, manager, expected, model.ActionExamManage)}
		result, err := ss.ExamResource().Reorder(ctx, input, examCommand(manager, "exam.resource.reorder", key, key))
		require.NoError(t, err)
		items, err := ss.ExamResource().List(ctx, examID)
		require.NoError(t, err)
		require.Len(t, items, len(ids))
		for index, item := range items {
			require.Equal(t, ids[index], item.Resource.ID)
			require.Equal(t, index, item.Resource.Position)
			require.Equal(t, description, item.Resource.DescriptionMarkdown)
		}
		requireSuccessfulAudit(t, ctx, ss, input.AuditEventID)
		return result, input.AuditEventID
	}
	ordered, _ := order(6, "long-order")
	require.True(t, ordered.Changed)
	require.Equal(t, int64(7), ordered.DraftRevision)

	unchanged, audited := order(7, "long-order-again")
	require.False(t, unchanged.Changed)
	require.Equal(t, int64(7), unchanged.DraftRevision)
	event, err := ss.Audit().Get(ctx, audited)
	require.NoError(t, err)
	var recorded map[string]any
	require.NoError(t, json.Unmarshal(event.Result, &recorded))
	require.Equal(t, true, recorded["no_op"])

	title := "Later"
	_, err = editExamDraft(t, ctx, ss, examID, manager, 7, model.ExamDraftText{Title: &title}, "long-order-later")
	require.NoError(t, err)
	replayed, _ := order(6, "long-order")
	require.True(t, replayed.Replayed)
	require.Equal(t, int64(7), replayed.DraftRevision, "a replay names the revision its own change made")
}

// examResourceAfter reads the resource a receipt names, as it is now.
func examResourceAfter(t *testing.T, ctx context.Context, ss store.Store, examID model.ExamID, receipt *store.ExamResourceReceipt) *store.ExamResourceRecord {
	t.Helper()
	record, err := ss.ExamResource().Get(ctx, examID, receipt.ResourceID)
	require.NoError(t, err)
	return record
}

type reservedExamResource struct {
	finalization *store.ExamResourceUploadFinalization
}

func reserveExamResource(t *testing.T, ctx context.Context, ss store.Store, examID model.ExamID, actorID model.UserID, resourceID model.ExamResourceID, name string, position int, expected int64, at time.Time, media model.ExamResourceMediaType, current *store.ExamResourceRecord) reservedExamResource {
	t.Helper()
	entryID := model.NewFileEntryID()
	replacement := current != nil
	var entry *model.FileEntry
	if replacement {
		entryID = current.Resource.FileEntryID
	} else {
		var err error
		entry, err = model.NewFileEntryForPurpose(entryID, model.FilePurposeExamResource, model.FileIndexingNone, at)
		require.NoError(t, err)
	}
	revision, err := model.NewFileRevision(model.NewFileRevisionID(), entryID, model.FileAvailabilityPending, model.FileIndexingNotRequired, at)
	require.NoError(t, err)
	lease, err := model.NewUploadLease(model.NewUploadLeaseID(), revision.ID, actorID, at, at.Add(time.Hour))
	require.NoError(t, err)
	_, err = ss.ExamResource().ReserveUpload(ctx, &store.ExamResourceUploadReservation{ActorUserID: actorID, Entry: entry, EntryID: func() model.FileEntryID {
		if replacement {
			return entryID
		}
		return ""
	}(), Revision: revision, Lease: lease, Replacement: replacement})
	require.NoError(t, err)
	resource, err := model.NewExamResource(resourceID, examID, entryID, revision.ID, name, "", position, at)
	require.NoError(t, err)
	if replacement {
		copy := *current.Resource
		resource = &copy
		_, err = resource.ReplaceContent(revision.ID, at)
		require.NoError(t, err)
	}
	rendition, err := model.NewFileRendition(model.NewFileRenditionID(), revision.ID, "original", string(media), 8, 0, 0, strings.Repeat("a", 64), at)
	require.NoError(t, err)
	return reservedExamResource{finalization: &store.ExamResourceUploadFinalization{
		ExamDraftContentChange: examDraftContentChange(t, ctx, ss, examID, actorID, expected, model.ActionExamManage),
		Resource:               resource, LeaseID: lease.ID, Rendition: rendition}}
}

// examDraftContentChange is what a change to the draft's resources or starter
// workspace carries, with its audit attempt begun.
func examDraftContentChange(t *testing.T, ctx context.Context, ss store.Store, examID model.ExamID, actorID model.UserID,
	expected int64, action model.Action) store.ExamDraftContentChange {
	t.Helper()
	exam, err := ss.ExamAuthoring().Resolve(ctx, examID)
	require.NoError(t, err)
	return store.ExamDraftContentChange{ExamID: examID, Authority: examAuthority(t, ctx, ss, examID, actorID, action),
		ExpectedDraftRevision: expected, AuditEventID: saveExamResourceAudit(t, ctx, ss, examID, actorID, exam.AcademicUnitID).ID}
}
func saveExamResourceAudit(t *testing.T, ctx context.Context, ss store.Store, examID model.ExamID, actorID model.UserID, unitID model.AcademicUnitID) *model.AuditEvent {
	t.Helper()
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: actorID, Action: string(model.ActionExamManage), Resource: model.Resource{Type: model.ResourceExam, ID: examID.String()}, ScopeType: model.RoleScopeAcademicUnit, ScopeID: unitID.String(), Status: model.AuditStatusAttempt, NodeID: "test-node"})
	require.NoError(t, err)
	return audit
}
