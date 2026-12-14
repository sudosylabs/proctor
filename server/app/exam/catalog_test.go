// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestListCatalogUsesAuthorizedPersistenceVisibilityAndBoundedSummary(t *testing.T) {
	t.Parallel()
	// exam.view alone in one unit lists only as a current Manager there.
	fixture := newAuthoringFixture(t, model.ActionExamView)
	visibility := store.ExamListVisibility{ActorUserID: fixture.userID, OrdinaryMembershipAt: authoringNow(), OrdinaryAcademicUnitRootIDs: []model.AcademicUnitID{fixture.unitID}}
	updatedAt := time.Date(2026, 8, 14, 7, 0, 0, 0, time.UTC)
	fixture.persistence.summaries = []store.ExamSummary{{ID: fixture.examID, AcademicUnitID: fixture.unitID, CreatorUserID: fixture.userID,
		OwnerUserID: fixture.userID, Title: "Systems", UpdatedAt: updatedAt, Revision: 3, ManagerCount: 2}}
	page, err := fixture.service.ListExams(context.Background(), fixture.inv, ListQuery{AcademicUnitID: fixture.unitID, Query: "  Systems  ",
		ArchiveFilter: store.ExamArchiveActive, Limit: 50})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "Systems", page.Items[0].Title)
	require.Equal(t, 2, page.Items[0].ManagerCount)
	require.Equal(t, fixture.userID, fixture.persistence.listOptions.Visibility.ActorUserID)
	require.Equal(t, visibility, fixture.persistence.listOptions.Visibility)
	require.Equal(t, fixture.unitID, fixture.persistence.listOptions.AcademicUnitID)
	require.Equal(t, "Systems", fixture.persistence.listOptions.Query)
	require.Equal(t, []string{
		decided(model.ActionExamView, model.Resource{Type: model.ResourceInstitution, ID: fixture.access.Institution.ID.String()}, model.AuditStatusSuccess),
	}, fixture.decisions(), "the collection decision is recorded at the Institution")
	// Contract: list visibility is authorized before the Store lists Exams.
	// The ordinary and override grants are both read.
	// Action counts then read ordinary and override scopes for sitting view,
	// submission review and submission view without recording a decision.
	require.Equal(t, []string{"grants", "grants", "decision:exam.view:success", "store.list",
		"grants", "grants", "grants", "grants", "grants", "grants"}, *fixture.order)
	require.NotNil(t, fixture.persistence.actionOptions)
	require.Equal(t, fixture.userID, fixture.persistence.actionOptions.SubmissionVisibility.ActorUserID)
	require.Empty(t, fixture.persistence.actionOptions.SubmissionVisibility.OrdinaryAcademicUnitRootIDs)
	require.False(t, fixture.persistence.actionOptions.SubmissionVisibility.OrdinaryInstitutionWide)
}

func TestArchiveOwnsAuthorizationAuditPersistenceAndSafeEffect(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	fixture.persistence.actorIsManager = true
	fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
	result, err := fixture.service.ArchiveExam(context.Background(), fixture.inv, ArchiveCommand{ExamID: fixture.examID,
		ExpectedExamRevision: 1, IdempotencyKey: "test-key"})
	require.NoError(t, err)
	require.True(t, result.IsArchived(), "archive = %#v store=%#v effect", result, fixture.persistence.archive)
	require.Equal(t, int64(2), result.Revision, "archive = %#v store=%#v effect", result, fixture.persistence.archive)
	require.NotNil(t, fixture.persistence.archive, "archive = %#v store=%#v effect", result, fixture.persistence.archive)
	archived, eventErr := realtime.NewExamArchivedEvent(fixture.examID, 2, result.ArchivedAt.Time)
	require.NoError(t, eventErr)
	// Contract: the archive publishes the archived fact at the committed
	// revision; this Exam has no Sitting, so nothing else is invalidated.
	require.Equal(t, []realtimetest.Call{{Method: realtimetest.Publish, Event: archived}}, fixture.publisher.Calls())
	require.Equal(t, []string{decided(model.ActionExamManage, fixture.examResource(), model.AuditStatusSuccess)}, fixture.decisions(), "authorization/audit")
	value := fixture.attemptValue(t)
	require.Len(t, value, 3, "authorization/audit")
	require.Equal(t, fixture.examID.String(), value["exam_id"], "authorization/audit")
	require.Equal(t, int64(1), value["expected_exam_revision"], "authorization/audit")
	require.Equal(t, int64(2), value["exam_revision"], "authorization/audit")
	assertStoreIdempotency(t, fixture.persistence.idempotency, fixture.userID, idempotencyOperationArchive, "test-key",
		fmt.Sprintf(`{"exam_id":%q,"expected_exam_revision":1}`, fixture.examID))
	// Contract (guardrails 8 and 14): authorization precedes the audit, the audit
	// begins before the durable write, and the write commits before its effect;
	// the Exam's Sittings are read only after the archived fact is published.
	require.Equal(t, []string{"store.access", "membership", "grants", "decision:exam.manage:success", "audit-begin:exam.manage", "store.archive", "effect.archived", "store.archived_sittings"}, *fixture.order)
}

func TestArchiveReplayAfterCurrentArchiveDoesNotRepublish(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	fixture.persistence.actorIsManager = true
	fixture.persistence.archived = true
	fixture.persistence.replayed = true
	fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
	_, err := fixture.service.ArchiveExam(context.Background(), fixture.inv, ArchiveCommand{ExamID: fixture.examID,
		ExpectedExamRevision: 1, IdempotencyKey: "test-key"})
	require.NoError(t, err)
	require.NotNil(t, fixture.persistence.archive, "replay store/effect")
	require.Empty(t, fixture.publisher.Calls(), "replay store/effect")
}

func TestArchiveNewAttemptRejectsArchivedAndStaleExamThroughAuditedStoreGuard(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		archived bool
		revision int64
		want     string
	}{{"archived", true, 1, "exam.archived"}, {"stale", false, 2, "exam.revision_conflict"}} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAuthoringFixture(t)
			fixture.persistence.actorIsManager = true
			fixture.persistence.archived = test.archived
			fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
			_, err := fixture.service.ArchiveExam(context.Background(), fixture.inv, ArchiveCommand{ExamID: fixture.examID,
				ExpectedExamRevision: test.revision, IdempotencyKey: "test-key"})
			var fault *apperror.Error
			require.ErrorAs(t, err, &fault, "archive error/audit")
			require.Equal(t, test.want, fault.Code(), "archive error/audit")
			require.Equal(t, test.want, fixture.failedCode(t), "archive error/audit")
		})
	}
}

func TestUnarchiveAuditsPersistsAndPublishesTheActiveExam(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	fixture.persistence.actorIsManager = true
	fixture.persistence.archived = true
	fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
	result, err := fixture.service.UnarchiveExam(context.Background(), fixture.inv, ArchiveCommand{ExamID: fixture.examID,
		ExpectedExamRevision: 2, IdempotencyKey: "test-key"})
	require.NoError(t, err)
	require.False(t, result.IsArchived())
	require.Equal(t, int64(3), result.Revision)
	unarchived, eventErr := realtime.NewExamUnarchivedEvent(fixture.examID, 3)
	require.NoError(t, eventErr)
	require.Equal(t, []realtimetest.Call{{Method: realtimetest.Publish, Event: unarchived}}, fixture.publisher.Calls())
	require.Equal(t, []string{decided(model.ActionExamManage, fixture.examResource(), model.AuditStatusSuccess)}, fixture.decisions())
	require.Equal(t, "unarchive", fixture.onlyAttempt(t).Operation())
	assertStoreIdempotency(t, fixture.persistence.idempotency, fixture.userID, idempotencyOperationUnarchive, "test-key",
		fmt.Sprintf(`{"exam_id":%q,"expected_exam_revision":2}`, fixture.examID))
	require.Equal(t, []string{"store.access", "membership", "grants", "decision:exam.manage:success", "audit-begin:exam.manage", "store.unarchive", "effect.unarchived", "store.archived_sittings"}, *fixture.order)
}

func TestUnarchiveRejectsActiveAndStaleExamsThroughAuditedStoreGuard(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		archived bool
		revision int64
		want     string
	}{{"active", false, 2, "exam.active"}, {"stale", true, 1, "exam.revision_conflict"}} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAuthoringFixture(t)
			fixture.persistence.actorIsManager = true
			fixture.persistence.archived = test.archived
			fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
			_, err := fixture.service.UnarchiveExam(context.Background(), fixture.inv, ArchiveCommand{ExamID: fixture.examID,
				ExpectedExamRevision: test.revision, IdempotencyKey: "test-key"})
			var fault *apperror.Error
			require.ErrorAs(t, err, &fault)
			require.Equal(t, test.want, fault.Code())
			require.Equal(t, test.want, fixture.failedCode(t))
			require.Empty(t, fixture.publisher.Calls())
		})
	}
}

func TestListExamsDefaultsLimitAndActiveArchiveFilter(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	_, err := fixture.service.ListExams(context.Background(), fixture.inv, ListQuery{})
	require.NoError(t, err)
	options := fixture.persistence.listOptions
	require.Equal(t, 51, options.Limit, "list options = %#v, want limit 50 and active archive filter", options)
	require.Equal(t, store.ExamArchiveActive, options.ArchiveFilter, "list options = %#v, want limit 50 and active archive filter", options)
}

func TestListExamsReportsMoreOnlyWhenTheProbeRowExists(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	fixture.persistence.summaries = []store.ExamSummary{{ID: model.NewExamID()}, {ID: model.NewExamID()}}
	full, err := fixture.service.ListExams(context.Background(), fixture.inv, ListQuery{Limit: 2})
	require.NoError(t, err)
	require.Len(t, full.Items, 2)
	require.False(t, full.HasMore, "an exactly full final page has no successor")
	more, err := fixture.service.ListExams(context.Background(), fixture.inv, ListQuery{Limit: 1})
	require.NoError(t, err)
	require.Equal(t, fixture.persistence.summaries[:1], more.Items)
	require.True(t, more.HasMore)
}
