// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestExamAuthoringStore(t *testing.T, ss store.Store) {
	t.Run("CreateGetAndReplay", func(t *testing.T) { testExamAuthoringCreateGetAndReplay(t, ss) })
	t.Run("CreateTheLongest", func(t *testing.T) { testExamAuthoringCreateTheLongest(t, ss) })
	t.Run("EditDraft", func(t *testing.T) { testExamDraftEdit(t, ss) })
	t.Run("ListCatalogAndArchive", func(t *testing.T) { testExamCatalogListAndArchive(t, ss) })
	t.Run("ListCatalogBySitting", func(t *testing.T) { testExamCatalogSittingOrder(t, ss) })
	t.Run("ManageManagersAndOwnership", func(t *testing.T) { testExamManagersAndOwnership(t, ss) })
	t.Run("AuditAtomicity", func(t *testing.T) { testExamAuthoringAuditAtomicity(t, ss) })
}

func testExamAuthoringCreateGetAndReplay(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "exam-unit")
	creator := saveUser(t, ctx, ss)
	other := saveUser(t, ctx, ss)
	at := model.NowUTC()
	creation := newExamAuthoringCreation(t, ctx, ss, unit.ID, creator.ID, at)
	command := &store.CommandIdempotency{
		UserID: creator.ID, Operation: "exam.create",
		KeyDigest:   sha256.Sum256([]byte("key")),
		Fingerprint: sha256.Sum256([]byte("command")),
		Retention:   time.Hour, Wait: time.Second,
	}

	first, err := ss.ExamAuthoring().Create(ctx, creation, command)
	require.NoError(t, err)
	require.False(t, first.Replayed)
	require.Equal(t, 1, first.Value.ManagerCount)
	require.True(t, first.Value.ActorIsManager)
	require.Equal(t, creator.ID, first.Value.OwnerUserID)
	require.Equal(t, model.DefaultExamCapacityPolicy(), first.Value.Capacity)
	require.Equal(t, 0, first.Value.ResourceCount)
	require.False(t, first.Value.HasStarterWorkspace)
	completed, err := ss.Audit().Get(ctx, creation.AuditEventID)
	require.NoError(t, err)
	require.Equal(t, model.AuditStatusSuccess, completed.Status, "creation audit status")

	replayCreation := newExamAuthoringCreation(t, ctx, ss, unit.ID, creator.ID, at.Add(time.Second))
	replayCreation.Exam.ID = creation.Exam.ID
	replayCreation.Draft.ExamID = creation.Exam.ID
	replayCreation.Manager.ExamID = creation.Exam.ID
	replayed, err := ss.ExamAuthoring().Create(ctx, replayCreation, command)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, first.Value.Exam.ID, replayed.Value.Exam.ID)
	require.Equal(t, first.Value.Capacity, replayed.Value.Capacity)
	replayAudit, err := ss.Audit().Get(ctx, replayCreation.AuditEventID)
	require.NoError(t, err)
	require.Equal(t, model.AuditStatusSuccess, replayAudit.Status, "replay audit status")
	var replayResult map[string]any
	require.NoError(t, json.Unmarshal(replayAudit.Result, &replayResult))
	require.Equal(t, true, replayResult["idempotency_replayed"])
	require.Equal(t, creation.AuditEventID.String(), replayResult["original_audit_event_id"])

	managerView, err := ss.ExamAuthoring().Get(ctx, first.Value.Exam.ID, creator.ID)
	require.NoError(t, err)
	require.True(t, managerView.Consistent(), "Get returned a result inconsistent with its request")
	outsiderView, err := ss.ExamAuthoring().Get(ctx, first.Value.Exam.ID, other.ID)
	require.NoError(t, err)
	require.True(t, outsiderView.Consistent(), "Get returned a result inconsistent with its request")
	managerAccess, err := ss.ExamAuthoring().Access(ctx, first.Value.Exam.ID, creator.ID)
	require.NoError(t, err)
	require.True(t, managerAccess.Consistent(), "Access returned a result inconsistent with its request")
	require.True(t, managerAccess.ConsistentWith(first.Value.Exam.ID, unit.ID), "Access returned a result inconsistent with its request")
	require.True(t, managerAccess.ConsistentWithOwningUnit(first.Value.Exam.ID), "Access returned a result inconsistent with its request")
	require.True(t, managerAccess.ConsistentAndValidWith(first.Value.Exam.ID), "Access returned a result inconsistent with its request")
	outsiderAccess, err := ss.ExamAuthoring().Access(ctx, first.Value.Exam.ID, other.ID)
	require.NoError(t, err)
	require.True(t, outsiderAccess.Consistent(), "Access returned a result inconsistent with its request")
	require.True(t, outsiderAccess.ConsistentWith(first.Value.Exam.ID, unit.ID), "Access returned a result inconsistent with its request")
	require.True(t, outsiderAccess.ConsistentWithOwningUnit(first.Value.Exam.ID), "Access returned a result inconsistent with its request")
	require.True(t, outsiderAccess.ConsistentAndValidWith(first.Value.Exam.ID), "Access returned a result inconsistent with its request")
	require.True(t, managerView.ActorIsManager, "manager/outsider views = %#v / %#v", managerView, outsiderView)
	require.False(t, outsiderView.ActorIsManager, "manager/outsider views = %#v / %#v", managerView, outsiderView)
	require.Equal(t, 1, managerView.ManagerCount, "manager/outsider views = %#v / %#v", managerView, outsiderView)
	require.Equal(t, 1, outsiderView.ManagerCount, "manager/outsider views = %#v / %#v", managerView, outsiderView)
	require.True(t, managerAccess.ActorIsManager, "manager/outsider access = %#v / %#v", managerAccess, outsiderAccess)
	require.False(t, outsiderAccess.ActorIsManager, "manager/outsider access = %#v / %#v", managerAccess, outsiderAccess)
	require.Equal(t, first.Value.Exam.ID, managerAccess.Exam.ID, "manager/outsider access = %#v / %#v", managerAccess, outsiderAccess)
	require.Equal(t, first.Value.Exam.ID, outsiderAccess.Exam.ID, "manager/outsider access = %#v / %#v", managerAccess, outsiderAccess)
	require.True(t, managerView.Draft.Policy.Equal(model.DefaultExamPolicySet()))
	require.Equal(t, model.DefaultExamCapacityPolicy(), managerView.Capacity, "persisted capacity")
	require.Equal(t, managerView.Capacity, outsiderView.Capacity, "persisted capacity")
}

// Instructions may fill more than a retained command outcome holds. Repeating
// the creation answers with the exam as it is by then, not as it was made.
func testExamAuthoringCreateTheLongest(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "longest-exam-unit")
	creator := saveUser(t, ctx, ss)
	command := examCommand(creator.ID, "exam.create", "longest", "longest")
	creation := newExamAuthoringCreation(t, ctx, ss, unit.ID, creator.ID, DatabaseNow(t, ss))
	creation.Draft.InstructionsMarkdown = strings.Repeat(`"`, model.ExamInstructionsMarkdownMaxBytes)
	created, err := ss.ExamAuthoring().Create(ctx, creation, command)
	require.NoError(t, err)
	require.Equal(t, creation.Draft.InstructionsMarkdown, created.Value.Draft.InstructionsMarkdown)

	title := "Renamed since"
	_, err = editExamDraft(t, ctx, ss, creation.Exam.ID, creator.ID, 1, model.ExamDraftText{Title: &title}, "longest-rename")
	require.NoError(t, err)
	again := newExamAuthoringCreation(t, ctx, ss, unit.ID, creator.ID, DatabaseNow(t, ss))
	replayed, err := ss.ExamAuthoring().Create(ctx, again, command)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, creation.Exam.ID, replayed.Value.Exam.ID)
	require.Equal(t, title, replayed.Value.Draft.Title)
	require.Equal(t, creation.Draft.InstructionsMarkdown, replayed.Value.Draft.InstructionsMarkdown)
}

func testExamAuthoringAuditAtomicity(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "exam-rollback-unit")
	creator := saveUser(t, ctx, ss)
	creation := newExamAuthoringCreation(t, ctx, ss, unit.ID, creator.ID, model.NowUTC())
	creation.AuditEventID = model.NewAuditEventID()
	command := &store.CommandIdempotency{
		UserID: creator.ID, Operation: "exam.create", KeyDigest: sha256.Sum256([]byte("rollback-key")), Fingerprint: sha256.Sum256([]byte("rollback-command")),
		Retention: time.Hour, Wait: time.Second,
	}
	_, err := ss.ExamAuthoring().Create(ctx, creation, command)
	require.Error(t, err, "Create succeeded without its audit attempt")
	_, err = ss.ExamAuthoring().Get(ctx, creation.Exam.ID, creator.ID)
	require.True(t, store.IsNotFound(err), "exam survived audit rollback")
}

func examCommand(userID model.UserID, operation, key, fingerprint string) *store.CommandIdempotency {
	return &store.CommandIdempotency{
		UserID: userID, Operation: operation, KeyDigest: sha256.Sum256([]byte(key)), Fingerprint: sha256.Sum256([]byte(fingerprint)),
		Retention: time.Hour, Wait: time.Second,
	}
}

func newExamAuthoringCreation(t *testing.T, ctx context.Context, ss store.Store, unitID model.AcademicUnitID, creatorID model.UserID, at time.Time) *store.ExamAuthoringCreation {
	t.Helper()
	return newExamAuthoringCreationBy(t, ctx, ss, unitID, examCreationAuthority(t, ctx, ss, creatorID, unitID), at)
}

func newExamAuthoringCreationBy(
	t *testing.T, ctx context.Context, ss store.Store,
	unitID model.AcademicUnitID, authority store.ExamCreationAuthority, at time.Time,
) *store.ExamAuthoringCreation {
	t.Helper()
	creatorID := authority.Principal.UserID
	exam, err := model.NewExam(model.NewExamID(), unitID, creatorID, at)
	require.NoError(t, err)
	draft, err := model.NewExamDraft(exam.ID, "Programming Languages", "", model.DefaultExamPolicySet(), creatorID, at)
	require.NoError(t, err)
	manager, err := model.NewExamManager(exam.ID, creatorID, creatorID, at)
	require.NoError(t, err)
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{
		ActorID: creatorID, Action: string(model.ActionExamCreate),
		Resource:  model.Resource{Type: model.ResourceAcademicUnit, ID: unitID.String()},
		ScopeType: model.RoleScopeAcademicUnit, ScopeID: unitID.String(),
		Status: model.AuditStatusAttempt, NodeID: "test-node",
	})
	require.NoError(t, err)
	return &store.ExamAuthoringCreation{
		Exam: exam, Draft: draft, Manager: manager,
		Authority:    authority,
		AuditEventID: audit.ID,
	}
}
