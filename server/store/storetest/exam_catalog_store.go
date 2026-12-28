// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func testExamCatalogListAndArchive(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "exam-catalog-unit")
	creator := saveUser(t, ctx, ss)
	firstAt := time.Date(2026, 8, 14, 8, 0, 0, 0, time.UTC)
	membershipBase := model.NowUTC()
	membership, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: creator.ID, StartsAt: membershipBase.Add(-time.Minute),
	})
	require.NoError(t, err)
	first := createCatalogExam(t, ctx, ss, unit.ID, creator.ID, firstAt, "catalog-first_100%")
	second := createCatalogExam(t, ctx, ss, unit.ID, creator.ID, firstAt.Add(time.Minute), "catalog!second")

	visibility := store.ExamListVisibility{ActorUserID: creator.ID, OrdinaryMembershipAt: membershipBase.Add(10 * time.Minute), OrdinaryInstitutionWide: true}
	page, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveActive, Limit: 1, Visibility: visibility})
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, second.Value.Exam.ID, page[0].ID)
	require.Equal(t, second.Value.Draft.Title, page[0].Title)
	require.Equal(t, 1, page[0].ManagerCount)
	require.False(t, page[0].ArchivedAt.Valid)
	catalogTotal, err := ss.ExamAuthoring().Count(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveActive, Limit: 1, Visibility: visibility}, 10)
	require.NoError(t, err)
	require.Equal(t, 2, catalogTotal, "the count ignores the page limit")
	capped, err := ss.ExamAuthoring().Count(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveActive, Visibility: visibility}, 1)
	require.NoError(t, err)
	require.Equal(t, 1, capped, "the count stops at its bound")
	unscheduled := false
	withoutSittings, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveActive, HasSittings: &unscheduled,
		Limit: 10, Visibility: visibility})
	require.NoError(t, err)
	require.Len(t, withoutSittings, 2, "neither exam has a sitting")
	scheduled := true
	withSittings, err := ss.ExamAuthoring().Count(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveActive, HasSittings: &scheduled,
		Visibility: visibility}, 10)
	require.NoError(t, err)
	require.Zero(t, withSittings)
	stranger := saveUser(t, ctx, ss)
	strangerTotal, err := ss.ExamAuthoring().Count(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveActive,
		Visibility: store.ExamListVisibility{ActorUserID: stranger.ID, OrdinaryMembershipAt: membershipBase, OrdinaryInstitutionWide: true}}, 10)
	require.NoError(t, err)
	require.Zero(t, strangerTotal, "a viewer who manages no exam counts none")
	actions, err := ss.ExamAuthoring().CountExamActions(ctx, store.ExamActionCountOptions{
		ExamIDs: []model.ExamID{first.Value.Exam.ID}, ViewerUserID: creator.ID,
		SittingVisibility: visibility, ReviewVisibility: visibility, SubmissionVisibility: store.ExamListVisibility{ActorUserID: creator.ID},
		Maximum: store.MaximumListCount,
	})
	require.NoError(t, err)
	require.NotNil(t, actions[first.Value.Exam.ID].NeedsAttention, "a manager with sitting view gets the attention count")
	require.Zero(t, *actions[first.Value.Exam.ID].NeedsAttention, "an exam with no open sitting needs no one")
	require.Nil(t, actions[first.Value.Exam.ID].PendingReview, "no submission view scope, no review count")
	strangerActions, err := ss.ExamAuthoring().CountExamActions(ctx, store.ExamActionCountOptions{
		ExamIDs: []model.ExamID{first.Value.Exam.ID}, ViewerUserID: stranger.ID,
		SittingVisibility:    store.ExamListVisibility{ActorUserID: stranger.ID, OrdinaryMembershipAt: membershipBase, OrdinaryInstitutionWide: true},
		ReviewVisibility:     store.ExamListVisibility{ActorUserID: stranger.ID, OrdinaryMembershipAt: membershipBase, OrdinaryInstitutionWide: true},
		SubmissionVisibility: store.ExamListVisibility{ActorUserID: stranger.ID, OrdinaryMembershipAt: membershipBase, OrdinaryInstitutionWide: true},
		Maximum:              store.MaximumListCount,
	})
	require.NoError(t, err)
	require.Nil(t, strangerActions[first.Value.Exam.ID].NeedsAttention, "a scope can't widen to an exam the viewer doesn't manage")
	require.Nil(t, strangerActions[first.Value.Exam.ID].PendingReview)
	next, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{
		ArchiveFilter: store.ExamArchiveActive, Limit: 1, Visibility: visibility,
		After: &store.ExamListCursor{UpdatedAt: page[0].UpdatedAt, ExamID: page[0].ID},
	})
	require.NoError(t, err)
	require.Len(t, next, 1)
	require.Equal(t, first.Value.Exam.ID, next[0].ID)
	for _, search := range []struct {
		query string
		want  model.ExamID
	}{
		{query: "SECOND", want: second.Value.Exam.ID},
		{query: "_", want: first.Value.Exam.ID},
		{query: "%", want: first.Value.Exam.ID},
		{query: "!", want: second.Value.Exam.ID},
	} {
		found, searchErr := ss.ExamAuthoring().List(ctx, store.ExamListOptions{
			Query: search.query, ArchiveFilter: store.ExamArchiveActive, Limit: 50, Visibility: visibility,
		})
		require.NoError(t, searchErr)
		require.Len(t, found, 1, "search %q", search.query)
		require.Equal(t, search.want, found[0].ID, "search %q", search.query)
	}

	outsider := saveUser(t, ctx, ss)
	hidden, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveAll, Limit: 50,
		Visibility: store.ExamListVisibility{ActorUserID: outsider.ID, OrdinaryMembershipAt: membershipBase.Add(10 * time.Minute), OrdinaryInstitutionWide: true}})
	require.NoError(t, err)
	require.Empty(t, hidden)
	overridden, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{AcademicUnitID: unit.ID, ArchiveFilter: store.ExamArchiveAll, Limit: 50,
		Visibility: store.ExamListVisibility{ActorUserID: outsider.ID, OverrideInstitutionWide: true}})
	require.NoError(t, err)
	require.Len(t, overridden, 2)
	otherUnit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "exam-catalog-other-unit")
	_ = createCatalogExam(t, ctx, ss, otherUnit.ID, creator.ID, firstAt.Add(2*time.Minute), "catalog-other-unit")
	exact, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{AcademicUnitID: unit.ID, ArchiveFilter: store.ExamArchiveAll, Limit: 50, Visibility: visibility})
	require.NoError(t, err)
	require.Len(t, exact, 2)
	require.Equal(t, unit.ID, exact[0].AcademicUnitID)
	require.Equal(t, unit.ID, exact[1].AcademicUnitID)
	_, err = EndAcademicUnitMember(ctx, ss, membership.ID, membership.Revision, membershipBase.Add(5*time.Minute))
	require.NoError(t, err)
	revokedMembership, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{AcademicUnitID: unit.ID, ArchiveFilter: store.ExamArchiveAll, Limit: 50, Visibility: visibility})
	require.NoError(t, err)
	require.Empty(t, revokedMembership)
	_, err = seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: creator.ID, StartsAt: membershipBase.Add(6 * time.Minute),
	})
	require.NoError(t, err)

	beforeArchive := DatabaseNow(t, ss)
	archive := newExamArchive(t, ctx, ss, first.Value.Exam.ID, creator.ID, 1)
	command := examCommand(creator.ID, "exam.archive", "archive-key", "archive-command")
	archived, err := ss.ExamAuthoring().Archive(ctx, archive, command)
	require.NoError(t, err)
	require.False(t, archived.Replayed)
	require.True(t, archived.Value.IsArchived())
	require.Equal(t, int64(2), archived.Value.Revision)
	require.False(t, archived.Value.ArchivedAt.Time.Before(beforeArchive), "the archive time is the Store's")
	replay := newExamArchive(t, ctx, ss, first.Value.Exam.ID, creator.ID, 1)
	replayed, err := ss.ExamAuthoring().Archive(ctx, replay, command)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, int64(2), replayed.Value.Revision)
	archivedPage, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveArchived, Limit: 50, Visibility: visibility})
	require.NoError(t, err)
	require.Len(t, archivedPage, 1)
	require.Equal(t, first.Value.Exam.ID, archivedPage[0].ID)
	_, err = ss.ExamAuthoring().Archive(ctx, newExamArchive(t, ctx, ss, first.Value.Exam.ID, creator.ID, 2), examCommand(creator.ID, "exam.archive", "archive-again", "archive-again-command"))
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "exam_archived", conflict.Constraint)

	unarchive := newExamArchive(t, ctx, ss, first.Value.Exam.ID, creator.ID, 2)
	unarchived, err := ss.ExamAuthoring().Unarchive(ctx, unarchive, examCommand(creator.ID, "exam.unarchive", "unarchive", "unarchive-command"))
	require.NoError(t, err)
	require.False(t, unarchived.Value.IsArchived())
	require.Equal(t, int64(3), unarchived.Value.Revision)
	stored, err := ss.ExamAuthoring().Resolve(ctx, first.Value.Exam.ID)
	require.NoError(t, err)
	require.False(t, stored.IsArchived(), "the cleared archive time did not persist")
	activePage, err := ss.ExamAuthoring().List(ctx, store.ExamListOptions{ArchiveFilter: store.ExamArchiveActive, Limit: 50, Visibility: visibility})
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(activePage, func(summary store.ExamSummary) bool { return summary.ID == first.Value.Exam.ID }),
		"the unarchived exam is missing from the active list")
	_, err = ss.ExamAuthoring().Unarchive(ctx, newExamArchive(t, ctx, ss, first.Value.Exam.ID, creator.ID, 3),
		examCommand(creator.ID, "exam.unarchive", "unarchive-again", "unarchive-again-command"))
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "exam_active", conflict.Constraint)
	reArchived, err := ss.ExamAuthoring().Archive(ctx, newExamArchive(t, ctx, ss, first.Value.Exam.ID, creator.ID, 3),
		examCommand(creator.ID, "exam.archive", "archive-after-restore", "archive-after-restore-command"))
	require.NoError(t, err)
	require.Equal(t, int64(4), reArchived.Value.Revision)

	concurrent := createCatalogExam(t, ctx, ss, unit.ID, creator.ID, firstAt.Add(3*time.Minute), "catalog-concurrent")
	left := newExamArchive(t, ctx, ss, concurrent.Value.Exam.ID, creator.ID, 1)
	right := newExamArchive(t, ctx, ss, concurrent.Value.Exam.ID, creator.ID, 1)
	commands := []*store.CommandIdempotency{
		examCommand(creator.ID, "exam.archive", "archive-concurrent-left", "archive-concurrent-left-command"),
		examCommand(creator.ID, "exam.archive", "archive-concurrent-right", "archive-concurrent-right-command"),
	}
	inputs := []*store.ExamArchive{left, right}
	type archiveResult struct {
		result *store.ExamArchiveCommandResult
		err    error
	}
	results := make(chan archiveResult, 2)
	var workers sync.WaitGroup
	for index := range inputs {
		workers.Add(1)
		go func(index int) {
			defer workers.Done()
			result, archiveErr := ss.ExamAuthoring().Archive(ctx, inputs[index], commands[index])
			results <- archiveResult{result: result, err: archiveErr}
		}(index)
	}
	workers.Wait()
	close(results)
	succeeded, conflicted := 0, 0
	for result := range results {
		if result.err == nil && result.result != nil && result.result.Value.IsArchived() {
			succeeded++
			continue
		}
		var archiveConflict *store.ErrConflict
		if errors.As(result.err, &archiveConflict) && archiveConflict.Constraint == "exam_archived" {
			conflicted++
			continue
		}
		require.FailNow(t, fmt.Sprintf("concurrent archive result = %#v, err = %v", result.result, result.err))
	}
	require.Equal(t, 1, succeeded, "concurrent archives: successes")
	require.Equal(t, 1, conflicted, "concurrent archives: successes")
}

func createCatalogExam(t *testing.T, ctx context.Context, ss store.Store, unitID model.AcademicUnitID, creatorID model.UserID, at time.Time, key string) *store.ExamCreationResult {
	t.Helper()
	creation := newExamAuthoringCreation(t, ctx, ss, unitID, creatorID, at)
	creation.Draft.Title = key
	created, err := ss.ExamAuthoring().Create(ctx, creation, examCommand(creatorID, "exam.create", key, key+"-command"))
	require.NoError(t, err)
	return created
}

func newExamArchive(t *testing.T, ctx context.Context, ss store.Store, examID model.ExamID, actorID model.UserID, expectedRevision int64) *store.ExamArchive {
	t.Helper()
	exam, err := ss.ExamAuthoring().Resolve(ctx, examID)
	require.NoError(t, err)
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: actorID, Action: string(model.ActionExamManage),
		Resource: model.Resource{Type: model.ResourceExam, ID: examID.String()}, ScopeType: model.RoleScopeAcademicUnit,
		ScopeID: exam.AcademicUnitID.String(), Status: model.AuditStatusAttempt, NodeID: "test-node"})
	require.NoError(t, err)
	return &store.ExamArchive{ExamID: examID, Authority: examAuthority(t, ctx, ss, examID, actorID, model.ActionExamManage),
		ExpectedRevision: expectedRevision, AuditEventID: audit.ID}
}

// testExamCatalogSittingOrder lists exams by their summarized Sitting: the
// four groups in order, each in its own direction, ties by exam ID, and the
// same order when read a page at a time.
func testExamCatalogSittingOrder(t *testing.T, ss store.Store) {
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	base := fixture.period.StartsAt.Add(time.Hour)
	at := DatabaseNow(t, ss)
	published := 0
	revisions := map[model.ExamID]model.ExamRevisionID{}
	publishedExam := func(key string) model.ExamID {
		t.Helper()
		published++
		created := createCatalogExam(t, ctx, ss, fixture.unitID, fixture.actor.ID, at.Add(time.Duration(published)*time.Second), "sitting-order-"+key)
		examID := created.Value.Exam.ID
		publication, err := ss.ExamRevision().Publish(ctx, examRevisionPublication(t, ctx, ss, examID, fixture.actor.ID, fixture.unitID, 1),
			examCommand(fixture.actor.ID, "exam.revision.publish", "sitting-order-publish-"+key, "sitting-order-publish-"+key+"-command"))
		require.NoError(t, err)
		revisions[examID] = publication.Revision.ID
		return examID
	}
	scheduled := 0
	sitting := func(examID model.ExamID, startAt time.Time, state model.ExamSittingState) {
		t.Helper()
		scheduled++
		key := fmt.Sprintf("sitting-order-sitting-%d", scheduled)
		endAt := startAt.Add(time.Hour)
		value, err := model.NewExamSitting(model.NewExamSittingID(), examID, revisions[examID], fixture.class.ID, startAt, endAt,
			model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
		require.NoError(t, err)
		openJob, deadlineJob := newExamSittingLifecycleJobs(t, value.ID, value.Revision, startAt, endAt)
		_, err = ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: value, OpenJob: openJob, DeadlineJob: deadlineJob,
			Authority:    examAuthority(t, ctx, ss, examID, fixture.actor.ID, model.ActionExamSittingCreate),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
			Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)},
			examCommand(fixture.actor.ID, "exam.sitting.schedule", key, key+"-command"))
		require.NoError(t, err)
		if state != model.ExamSittingScheduled {
			require.NoError(t, seeder(ss).SeedExamSittingState(ctx, value.ID, state))
		}
	}

	// Each Sitting lasts an hour, so a running or ended one's end is its
	// start plus an hour.
	runningLater := publishedExam("running-later")
	sitting(runningLater, base.Add(4*time.Hour), model.ExamSittingOpen)
	runningSooner := publishedExam("running-sooner")
	sitting(runningSooner, base.Add(2*time.Hour), model.ExamSittingPaused)
	closingLast := publishedExam("closing-last")
	sitting(closingLast, base.Add(9*time.Hour), model.ExamSittingClosing)
	scheduledLater := publishedExam("scheduled-later")
	sitting(scheduledLater, base.Add(3*time.Hour), model.ExamSittingScheduled)
	scheduledSooner := publishedExam("scheduled-sooner")
	sitting(scheduledSooner, base.Add(time.Hour), model.ExamSittingScheduled)
	scheduledTieA, scheduledTieB := publishedExam("scheduled-tie-a"), publishedExam("scheduled-tie-b")
	sitting(scheduledTieA, base.Add(5*time.Hour), model.ExamSittingScheduled)
	sitting(scheduledTieB, base.Add(5*time.Hour), model.ExamSittingScheduled)
	// A later scheduled Sitting is summarized over an earlier closed one, so
	// the exam lists with the scheduled.
	closedThenScheduled := publishedExam("closed-then-scheduled")
	sitting(closedThenScheduled, base, model.ExamSittingClosed)
	sitting(closedThenScheduled, base.Add(6*time.Hour), model.ExamSittingScheduled)
	endedEarlier := publishedExam("ended-earlier")
	sitting(endedEarlier, base.Add(7*time.Hour), model.ExamSittingClosed)
	endedLater := publishedExam("ended-later")
	sitting(endedLater, base.Add(8*time.Hour), model.ExamSittingCanceled)
	unscheduledOlder := createCatalogExam(t, ctx, ss, fixture.unitID, fixture.actor.ID, at.Add(time.Hour), "sitting-order-unscheduled-older").Value.Exam.ID
	unscheduledNewer := createCatalogExam(t, ctx, ss, fixture.unitID, fixture.actor.ID, at.Add(2*time.Hour), "sitting-order-unscheduled-newer").Value.Exam.ID

	tieFirst, tieSecond := scheduledTieA, scheduledTieB
	if tieSecond < tieFirst {
		tieFirst, tieSecond = tieSecond, tieFirst
	}
	// The fixture's own exam has a published Revision and no Sitting.
	want := []model.ExamID{
		runningSooner, runningLater, closingLast,
		scheduledSooner, scheduledLater, tieFirst, tieSecond, closedThenScheduled,
		endedLater, endedEarlier,
	}
	wantGroups := []int{1, 1, 1, 2, 2, 2, 2, 2, 3, 3}
	options := store.ExamListOptions{
		AcademicUnitID: fixture.unitID, ArchiveFilter: store.ExamArchiveAll, Sort: store.ExamListBySitting, Limit: 50,
		Visibility: store.ExamListVisibility{ActorUserID: fixture.actor.ID, OverrideAcademicUnitRootIDs: []model.AcademicUnitID{fixture.unitID}},
	}
	whole, err := ss.ExamAuthoring().List(ctx, options)
	require.NoError(t, err)
	ids := make([]model.ExamID, len(whole))
	groups := make([]int, len(whole))
	for index, summary := range whole {
		ids[index], groups[index] = summary.ID, summary.SittingOrder.Group
	}
	require.Equal(t, want, ids[:len(want)], "exams with a Sitting, in order")
	require.Equal(t, wantGroups, groups[:len(want)])
	unscheduled := ids[len(want):]
	require.Len(t, unscheduled, 3, "the two unscheduled exams and the fixture's")
	require.Equal(t, []int{4, 4, 4}, groups[len(want):])
	require.Less(t, slices.Index(unscheduled, unscheduledNewer), slices.Index(unscheduled, unscheduledOlder),
		"the most recently updated unscheduled exam first")
	for index := 1; index < len(unscheduled); index++ {
		require.False(t, whole[len(want)+index].UpdatedAt.After(whole[len(want)+index-1].UpdatedAt), "unscheduled exams by last update")
	}

	total, err := ss.ExamAuthoring().Count(ctx, options, store.MaximumListCount)
	require.NoError(t, err)
	require.Equal(t, len(whole), total, "the count is the sort's whole list")

	for _, limit := range []int{1, 2, 3} {
		paged := []model.ExamID{}
		page := options
		page.Limit = limit
		for range len(whole) + 1 {
			items, listErr := ss.ExamAuthoring().List(ctx, page)
			require.NoError(t, listErr)
			for _, item := range items {
				paged = append(paged, item.ID)
			}
			if len(items) < limit {
				break
			}
			last := items[len(items)-1]
			page.After = &store.ExamListCursor{Sitting: last.SittingOrder, ExamID: last.ID}
		}
		require.Equal(t, ids, paged, "pages of %d", limit)
	}

	var invalid *store.ErrInvalidInput
	_, err = ss.ExamAuthoring().List(ctx, store.ExamListOptions{
		ArchiveFilter: store.ExamArchiveAll, Sort: store.ExamListBySitting, Limit: 2, Visibility: options.Visibility,
		After: &store.ExamListCursor{UpdatedAt: whole[0].UpdatedAt, ExamID: whole[0].ID},
	})
	require.ErrorAs(t, err, &invalid, "an updated cursor under the sitting sort")
	_, err = ss.ExamAuthoring().List(ctx, store.ExamListOptions{
		ArchiveFilter: store.ExamArchiveAll, Sort: store.ExamListByUpdated, Limit: 2, Visibility: options.Visibility,
		After: &store.ExamListCursor{Sitting: whole[0].SittingOrder, ExamID: whole[0].ID},
	})
	require.ErrorAs(t, err, &invalid, "a sitting cursor under the updated sort")
}
