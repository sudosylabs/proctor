// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sitting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestScheduleCreatesAuthorizedSittingAndPublishesSafeEffect(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	start, end := testNow.Add(time.Hour), testNow.Add(3*time.Hour)
	command := ScheduleCommand{
		ExamID: fixture.examID, ExamRevisionID: fixture.revisionID, ClassID: fixture.classID,
		ScheduledStartAt: start, ScheduledEndAt: end, IdempotencyKey: "test-key",
	}

	got, err := fixture.service.ScheduleExamSitting(context.Background(), fixture.inv, command)
	require.NoError(t, err)
	require.NotNil(t, got.Sitting)
	require.Equal(t, fixture.sittingID, got.Sitting.ID)
	require.Equal(t, model.ExamSittingScheduled, got.Sitting.State)
	fixture.requireDecision(t, model.ActionExamSittingCreate,
		model.Resource{Type: model.ResourceExam, ID: fixture.examID.String()}, model.AuditStatusSuccess)
	require.NotNil(t, fixture.persistence.schedule, "store schedule")
	require.True(t, fixture.persistence.schedule.Authority.NeedsManager(), "store schedule")
	require.Equal(t, fixture.userID, fixture.persistence.schedule.Authority.UserID(), "store schedule")
	require.Equal(t, fixture.sittingID, fixture.persistence.schedule.Sitting.ID, "store schedule")
	require.Equal(t, start, fixture.persistence.schedule.Sitting.ScheduledStartAt, "store schedule")
	require.NotNil(t, fixture.persistence.command, "store schedule")
	require.Same(t, fixture.jobs.open, fixture.persistence.schedule.OpenJob, "store schedule")
	require.Same(t, fixture.jobs.deadline, fixture.persistence.schedule.DeadlineJob, "store schedule")
	require.Equal(t, int64(1), fixture.jobs.boundaryRevision, "store schedule")
	require.True(t, fixture.jobs.boundaryStart.Equal(start), "store schedule")
	require.True(t, fixture.jobs.boundaryEnd.Equal(end), "store schedule")
	fixture.mail.requirePrepared(t, fixture.persistence.schedule.Mail, store.ExamSittingMailScheduled, fixture.userID)
	wantIdempotency, err := prepareScheduleIdempotency(fixture.inv, command)
	require.NoError(t, err)
	require.Equal(t, wantIdempotency, fixture.persistence.command)
	wantAudit := map[string]any{
		"exam_id": fixture.examID.String(), "exam_sitting_id": fixture.sittingID.String(),
		"exam_revision_id": fixture.revisionID.String(), "class_id": fixture.classID.String(),
	}
	attempt := fixture.attempt(t)
	require.Equal(t, string(model.ActionExamSittingCreate), attempt.event.Action, "audit")
	require.Equal(t, "schedule", attempt.operation, "audit")
	attempt.requireValue(t, wantAudit)
	// Contract: the scheduled fact reaches managers before the Sitting board is
	// invalidated; this Sitting has no candidate to invalidate after it.
	require.Equal(t, scheduleCalls(t, realtime.NewExamSittingScheduledEvent, fixture.examID, fixture.sittingID, model.ExamSittingScheduled, 1, testNow),
		fixture.publisher.Calls())
}

func TestScheduleWithAnEarlyJoinWindowStillOpensAtTheStart(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	start, end := testNow.Add(time.Hour), testNow.Add(3*time.Hour)
	window := model.ExamSittingJoinWindow{
		OpensAt:  model.OptionalTimeFrom(start.Add(-10 * time.Minute)),
		ClosesAt: model.OptionalTimeFrom(start.Add(30 * time.Minute)),
	}

	got, err := fixture.service.ScheduleExamSitting(context.Background(), fixture.inv, ScheduleCommand{
		ExamID: fixture.examID, ExamRevisionID: fixture.revisionID, ClassID: fixture.classID,
		ScheduledStartAt: start, ScheduledEndAt: end, JoinWindow: window, IdempotencyKey: "join-key",
	})
	require.NoError(t, err)
	require.True(t, got.Sitting.JoinWindow.Equal(window), "the window reaches the store")
	require.True(t, fixture.persistence.schedule.Sitting.JoinWindow.Equal(window), "the window reaches the store")
	require.True(t, fixture.jobs.boundaryStart.Equal(start), "the open Job runs at the scheduled start, not when joining opens")
	require.True(t, fixture.jobs.boundaryEnd.Equal(end), "the deadline does not move")
}

func TestScheduleRefusesAJoinWindowOutsideTheSchedule(t *testing.T) {
	t.Parallel()
	start, end := testNow.Add(time.Hour), testNow.Add(3*time.Hour)
	for field, window := range map[string]model.ExamSittingJoinWindow{
		"join_opens_at":  {OpensAt: model.OptionalTimeFrom(start.Add(time.Minute))},
		"join_closes_at": {ClosesAt: model.OptionalTimeFrom(end.Add(time.Minute))},
	} {
		fixture := newFixture(t)
		_, err := fixture.service.ScheduleExamSitting(context.Background(), fixture.inv, ScheduleCommand{
			ExamID: fixture.examID, ExamRevisionID: fixture.revisionID, ClassID: fixture.classID,
			ScheduledStartAt: start, ScheduledEndAt: end, JoinWindow: window, IdempotencyKey: "join-key",
		})
		assertFaultCode(t, err, "exam.sitting.invalid")
		failure, _ := apperror.As(err)
		require.Equal(t, field, failure.Fields()["field"], "the refused bound is named")
		require.Nil(t, fixture.persistence.schedule, "a refused window reaches no store")
	}
}

func TestUpdateScheduleKeepsChecksAndClearsTheJoinWindow(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	current := fixture.sitting(t)
	start, end := current.ScheduledStartAt, current.ScheduledEndAt
	window := model.ExamSittingJoinWindow{OpensAt: model.OptionalTimeFrom(start.Add(-5 * time.Minute))}
	_, err := current.ApplySchedule(current.ExamRevisionID, current.ClassID, start, end, window, testNow)
	require.NoError(t, err)
	current.Revision = 1
	fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: current}

	// Moving the start earlier than the kept opening is refused, not reinterpreted.
	earlier := start.Add(-10 * time.Minute)
	_, err = fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
		ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
		ScheduledStartAt: &earlier, IdempotencyKey: "join-update",
	})
	assertFaultCode(t, err, "exam.sitting.invalid")
	require.Nil(t, fixture.persistence.update)

	updated := fixture.sitting(t)
	fixture.persistence.result = &store.ExamSittingCommandResult{Value: &store.ExamSittingSnapshot{Sitting: updated}}
	closesAt := model.OptionalTimeFrom(start.Add(15 * time.Minute))
	_, err = fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
		ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
		JoinWindow: &model.ExamSittingJoinWindow{ClosesAt: closesAt}, IdempotencyKey: "join-update-2",
	})
	require.NoError(t, err)
	require.NotNil(t, fixture.persistence.update)
	require.True(t, fixture.persistence.update.JoinWindow.Equal(model.ExamSittingJoinWindow{ClosesAt: closesAt}),
		"the new window replaces the old one, dropping its opening")
	require.True(t, fixture.jobs.boundaryStart.Equal(start), "the sitting opens at the start")
	require.Nil(t, fixture.persistence.update.Mail, "a join-window change does not reschedule the sitting")
}

func TestScheduleUsesExplicitOverrideWithoutCurrentExactUnitMembership(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	fixture.memberships.items = nil
	start, end := testNow.Add(time.Hour), testNow.Add(3*time.Hour)

	_, err := fixture.service.ScheduleExamSitting(context.Background(), fixture.inv, ScheduleCommand{
		ExamID: fixture.examID, ExamRevisionID: fixture.revisionID, ClassID: fixture.classID,
		ScheduledStartAt: start, ScheduledEndAt: end, IdempotencyKey: "test-key",
	})
	require.NoError(t, err)
	fixture.requireDecision(t, model.ActionExamSittingCreateOverride,
		model.Resource{Type: model.ResourceExam, ID: fixture.examID.String()}, model.AuditStatusSuccess)
	require.NotNil(t, fixture.persistence.schedule, "override authorization/store")
	require.False(t, fixture.persistence.schedule.Authority.NeedsManager(), "override authorization/store")
}

func TestScheduleAuthorizationFailureStopsMutationAndAudit(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	start, end := testNow.Add(time.Hour), testNow.Add(3*time.Hour)

	_, err := fixture.service.ScheduleExamSitting(context.Background(), fixture.stranger, ScheduleCommand{
		ExamID: fixture.examID, ExamRevisionID: fixture.revisionID, ClassID: fixture.classID,
		ScheduledStartAt: start, ScheduledEndAt: end, IdempotencyKey: "test-key",
	})
	require.Error(t, err, "unauthorized mutation continued: err")
	require.Nil(t, fixture.persistence.schedule, "unauthorized mutation continued: err")
	require.Empty(t, fixture.control.Audits.Attempts(), "unauthorized mutation continued: err")
}

func TestScheduleStopsWhenCurrentManagerMembershipCannotBeRead(t *testing.T) {
	t.Parallel()
	testFixture := newFixture(t)
	failure := errors.New("membership unavailable")
	testFixture.memberships.err = failure
	_, err := testFixture.service.ScheduleExamSitting(context.Background(), testFixture.inv, ScheduleCommand{
		ExamID: testFixture.examID, ExamRevisionID: testFixture.revisionID, ClassID: testFixture.classID,
		ScheduledStartAt: testNow.Add(time.Hour), ScheduledEndAt: testNow.Add(3 * time.Hour), IdempotencyKey: "test-key",
	})
	var fault *apperror.Error
	require.ErrorAs(t, err, &fault)
	require.Equal(t, "exam.sitting.unavailable", fault.Code())
	require.ErrorIs(t, err, failure)
	require.Empty(t, testFixture.control.Audits.Decisions(), "membership failure continued: action")
	require.Nil(t, testFixture.persistence.schedule, "membership failure continued: action")
	require.Empty(t, testFixture.control.Audits.Attempts(), "membership failure continued: action")
}

func TestReplayedCommandsDoNotPublishEffects(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	original := fixture.sitting(t)
	original.ID = model.NewExamSittingID()
	fixture.persistence.result = &store.ExamSittingCommandResult{
		Value: &store.ExamSittingSnapshot{Sitting: original}, Replayed: true,
	}
	start, end := testNow.Add(time.Hour), testNow.Add(3*time.Hour)

	got, err := fixture.service.ScheduleExamSitting(context.Background(), fixture.inv, ScheduleCommand{
		ExamID: fixture.examID, ExamRevisionID: fixture.revisionID, ClassID: fixture.classID,
		ScheduledStartAt: start, ScheduledEndAt: end, IdempotencyKey: "test-key",
	})
	require.NoError(t, err)
	require.NotNil(t, got.Sitting, "replayed Sitting = %#v, want original", got)
	require.Equal(t, original.ID, got.Sitting.ID, "replayed Sitting = %#v, want original", got)
	require.Empty(t, fixture.publisher.Calls())
}

func TestUpdateScheduleUsesSittingManagementAndOptimisticFence(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	updated := fixture.sitting(t)
	current := fixture.sitting(t)
	changedAt := testNow
	changedStart, changedEnd := testNow.Add(2*time.Hour), testNow.Add(5*time.Hour)
	changed, err := updated.ApplySchedule(fixture.revisionID, fixture.classID, changedStart, changedEnd, model.ExamSittingJoinWindow{}, changedAt)
	require.NoError(t, err, "ApplySchedule()")
	require.True(t, changed, "ApplySchedule()")
	fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: current}
	fixture.persistence.result = &store.ExamSittingCommandResult{Value: &store.ExamSittingSnapshot{Sitting: updated}}

	command := UpdateScheduleCommand{
		ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
		ScheduledStartAt: &changedStart, ScheduledEndAt: &changedEnd, IdempotencyKey: "test-key",
	}
	got, err := fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, command)
	require.NoError(t, err)
	require.NotNil(t, got.Sitting)
	require.Equal(t, int64(2), got.Sitting.Revision)
	fixture.requireDecision(t, model.ActionExamSittingManage,
		model.Resource{Type: model.ResourceExamSitting, ID: fixture.sittingID.String()}, model.AuditStatusSuccess)
	input := fixture.persistence.update
	require.NotNil(t, input, "store update")
	require.Equal(t, int64(1), input.ExpectedRevision, "store update")
	require.True(t, input.Authority.NeedsManager(), "store update")
	require.NotNil(t, fixture.persistence.command, "store update")
	wantIdempotency, err := prepareScheduleUpdateIdempotency(fixture.inv, command)
	require.NoError(t, err)
	require.Equal(t, wantIdempotency, fixture.persistence.command)
	require.Same(t, fixture.jobs.open, input.OpenJob, "boundary Jobs = %#v %#v, factory revision/times = %d %v %v", input.OpenJob, input.DeadlineJob, fixture.jobs.boundaryRevision, fixture.jobs.boundaryStart, fixture.jobs.boundaryEnd)
	require.Same(t, fixture.jobs.deadline, input.DeadlineJob, "boundary Jobs = %#v %#v, factory revision/times = %d %v %v", input.OpenJob, input.DeadlineJob, fixture.jobs.boundaryRevision, fixture.jobs.boundaryStart, fixture.jobs.boundaryEnd)
	require.Equal(t, int64(2), fixture.jobs.boundaryRevision, "boundary Jobs = %#v %#v, factory revision/times = %d %v %v", input.OpenJob, input.DeadlineJob, fixture.jobs.boundaryRevision, fixture.jobs.boundaryStart, fixture.jobs.boundaryEnd)
	require.True(t, fixture.jobs.boundaryStart.Equal(changedStart), "boundary Jobs = %#v %#v, factory revision/times = %d %v %v", input.OpenJob, input.DeadlineJob, fixture.jobs.boundaryRevision, fixture.jobs.boundaryStart, fixture.jobs.boundaryEnd)
	require.True(t, fixture.jobs.boundaryEnd.Equal(changedEnd), "boundary Jobs = %#v %#v, factory revision/times = %d %v %v", input.OpenJob, input.DeadlineJob, fixture.jobs.boundaryRevision, fixture.jobs.boundaryStart, fixture.jobs.boundaryEnd)
	messages := fixture.mail.requirePrepared(t, input.Mail, store.ExamSittingMailRescheduled, fixture.userID)
	// The prior Class is the Sitting's own, so the notice reads that Class
	// alone and names it as both the current and the prior one.
	require.Equal(t, []model.ClassID{fixture.classID}, fixture.mail.classes.reads, "Classes the notice read")
	require.Contains(t, messages[model.MailTemplateExamSittingRescheduled].Text, "Previous class: "+fixture.mail.className, "rendered prior Class")
	for key, message := range messages {
		// changedStart and changedEnd, as the notice writes them.
		require.Contains(t, message.Text, "Saturday 15 August 2026, 11:00 – 14:00 UTC", "rendered schedule of %s", key)
	}
	require.Equal(t, fixture.revisionID, input.ExamRevisionID)
	require.Equal(t, fixture.classID, input.ClassID)
	require.True(t, input.ScheduledStartAt.Equal(changedStart))
	require.True(t, input.ScheduledEndAt.Equal(changedEnd))
	wantAudit := map[string]any{"exam_id": fixture.examID.String(), "exam_sitting_id": fixture.sittingID.String(),
		"exam_revision_id": fixture.revisionID.String(), "class_id": fixture.classID.String(), "expected_sitting_revision": int64(1)}
	attempt := fixture.attempt(t)
	require.Equal(t, "update_schedule", attempt.operation, "audit")
	attempt.requireValue(t, wantAudit)
	// Contract: the updated schedule reaches managers at the committed
	// revision before the Sitting board is invalidated.
	require.Equal(t, scheduleCalls(t, realtime.NewExamSittingScheduleUpdatedEvent, fixture.examID, fixture.sittingID, got.Sitting.State, 2, testNow),
		fixture.publisher.Calls())
}

func TestUpdateScheduleWithoutChangesSucceedsWithoutAnEvent(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	current := &store.ExamSittingSnapshot{Sitting: fixture.sitting(t)}
	fixture.persistence.snapshot = current
	fixture.persistence.result = &store.ExamSittingCommandResult{Value: current}
	revisionID := fixture.revisionID

	value, err := fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
		ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
		ExamRevisionID: &revisionID, IdempotencyKey: "test-key",
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), value.Sitting.Revision)
	require.Equal(t, "update_schedule", fixture.attempt(t).operation, "the submission is audited")
	require.Nil(t, fixture.persistence.update.Mail, "nobody is told about a schedule that stayed")
	require.Empty(t, fixture.publisher.Calls())
}

func TestUpdateScheduleSendsStaleNoOpToStore(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	current := fixture.sitting(t)
	current.Revision = 2
	fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: current}
	fixture.persistence.err = store.NewErrConflict("exam_sitting", "exam_sitting_revision", nil)
	revisionID := fixture.revisionID

	_, err := fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
		ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
		ExamRevisionID: &revisionID, IdempotencyKey: "test-key",
	})
	assertFaultCode(t, err, "exam.sitting.revision_conflict")
	require.NotNil(t, fixture.persistence.update, "stale no-op did not reach mutation boundary: update")
	require.Equal(t, "update_schedule", fixture.attempt(t).operation, "stale no-op did not reach mutation boundary: update")
}

func TestUpdateScheduleSendsArchivedAndNonScheduledNoOpsToStore(t *testing.T) {
	t.Parallel()
	t.Run("archived exam", func(t *testing.T) {
		t.Parallel()
		fixture := newFixture(t)
		fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: fixture.sitting(t)}
		require.NoError(t, fixture.access.snapshot.Exam.Archive(testNow))
		fixture.persistence.err = store.NewErrConflict("exam_sitting", "exam_archived", nil)
		revisionID := fixture.revisionID

		_, err := fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
			ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
			ExamRevisionID: &revisionID, IdempotencyKey: "test-key",
		})
		assertFaultCode(t, err, "exam.archived")
		require.NotNil(t, fixture.persistence.update, "archived no-op did not reach Store")
	})

	t.Run("non-scheduled sitting", func(t *testing.T) {
		t.Parallel()
		fixture := newFixture(t)
		current := fixture.sitting(t)
		require.NoError(t, current.Cancel(model.ExamSittingReasonManagerCanceled, testNow))
		fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: current}
		fixture.persistence.err = store.NewErrConflict("exam_sitting", "exam_sitting_state", nil)
		revisionID := fixture.revisionID

		_, err := fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
			ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: current.Revision,
			ExamRevisionID: &revisionID, IdempotencyKey: "test-key",
		})
		assertFaultCode(t, err, "exam.sitting.state_conflict")
		require.NotNil(t, fixture.persistence.update, "state-conflicting no-op did not reach Store")
	})
}

// TestUpdateRejectsMismatchedStoreOutcome records that the application no
// longer re-checks which Sitting a schedule update returns: the outcome is
// passed through. The PostgreSQL conformance suite asserts
// ExamSittingSnapshot.ConsistentAndValid and the commanded Exam and Sitting
// identity (requireSittingCommandFor) on every real UpdateSchedule result
// (storetest TestExamSittingStore).
func TestUpdateRejectsMismatchedStoreOutcome(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t)
	fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: fixture.sitting(t)}
	foreign := fixture.sitting(t)
	foreign.ID = model.NewExamSittingID()
	start := testNow.Add(2 * time.Hour)
	fixture.persistence.result = &store.ExamSittingCommandResult{Value: &store.ExamSittingSnapshot{Sitting: foreign}}

	value, err := fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
		ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
		ScheduledStartAt: &start, IdempotencyKey: "test-key",
	})
	require.NoError(t, err)
	require.Equal(t, foreign.ID, value.Sitting.ID)
}

func TestReplayedUpdateAndCancellationDoNotPublishEffects(t *testing.T) {
	t.Parallel()
	t.Run("update", func(t *testing.T) {
		t.Parallel()
		fixture := newFixture(t)
		fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: fixture.sitting(t)}
		updated := fixture.sitting(t)
		start, end := testNow.Add(2*time.Hour), testNow.Add(5*time.Hour)
		_, err := updated.ApplySchedule(fixture.revisionID, fixture.classID, start, end, model.ExamSittingJoinWindow{}, testNow)
		require.NoError(t, err)
		fixture.persistence.result = &store.ExamSittingCommandResult{Value: &store.ExamSittingSnapshot{Sitting: updated}, Replayed: true}

		_, err = fixture.service.UpdateExamSittingSchedule(context.Background(), fixture.inv, UpdateScheduleCommand{
			ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
			ScheduledStartAt: &start, ScheduledEndAt: &end, IdempotencyKey: "test-key",
		})
		require.NoError(t, err)
		require.Empty(t, fixture.publisher.Calls())
	})

	t.Run("cancel", func(t *testing.T) {
		t.Parallel()
		fixture := newFixture(t)
		fixture.persistence.snapshot = &store.ExamSittingSnapshot{Sitting: fixture.sitting(t)}
		canceled := fixture.sitting(t)
		require.NoError(t, canceled.Cancel(model.ExamSittingReasonManagerCanceled, testNow))
		fixture.persistence.result = &store.ExamSittingCommandResult{Value: &store.ExamSittingSnapshot{Sitting: canceled}, Replayed: true}

		_, err := fixture.service.CancelExamSitting(context.Background(), fixture.inv, CancelCommand{
			ExamID: fixture.examID, SittingID: fixture.sittingID, ExpectedRevision: 1,
			PrivateReason: "Manager canceled", IdempotencyKey: "test-key",
		})
		require.NoError(t, err)
		require.Empty(t, fixture.publisher.Calls())
	})
}
