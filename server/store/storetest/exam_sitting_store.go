// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestExamSittingStore(t *testing.T, ss store.Store) {
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	start := fixture.period.StartsAt.Add(time.Hour)
	end := start.Add(2 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID, fixture.class.ID, start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
	scheduleMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)
	scheduleAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	command := examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-schedule", "sitting-schedule-command")
	created, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: scheduleAudit.ID, AuditAt: DatabaseNow(t, ss), Mail: scheduleMail}, command)
	require.NoError(t, err)
	require.True(t, created.Value.ConsistentAndValid(), "Schedule returned a result inconsistent with its request")
	requireSittingCommandFor(t, created, fixture.examID, sitting.ID)
	require.False(t, created.Replayed)
	require.NotNil(t, created.Value)
	require.NotNil(t, created.Value.Sitting)
	require.Equal(t, sitting.ID, created.Value.Sitting.ID)
	require.Equal(t, int64(1), created.Value.Sitting.Revision)
	fanout, err := ss.ExamSitting().GetMailFanout(ctx, scheduleMail.Occurrence.ID)
	require.NoError(t, err)
	require.Equal(t, sitting.ID, fanout.SittingID)
	require.Equal(t, int64(1), fanout.SittingRevision)
	require.Equal(t, store.ExamSittingMailScheduled, fanout.ChangeKind)
	require.NotNil(t, fanout.Bundle)
	require.Equal(t, scheduleMail.Occurrence.ID, fanout.Bundle.ID)
	require.False(t, fanout.CompletedAt.Valid)
	require.True(t, fanout.Deadline.Equal(fanout.Occurrence.CreatedAt.Add(72*time.Hour)))
	queued, getErr := ss.Job().Get(ctx, scheduleMail.ExpansionJob.ID)
	require.NoError(t, getErr, "expansion Job=(%#v,%v)", queued, getErr)
	require.Equal(t, model.JobTypeMailExpandSitting, queued.Type, "expansion Job=(%#v,%v)", queued, getErr)
	candidateInput := newUser()
	candidateInput.EmailVerified = true
	candidate, err := createUser(t, ctx, ss, candidateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	membership := &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	membership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	membershipAudit := saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String())
	_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: membership,
		Recipient:    new(*candidate),
		Notice:       classMemberPreparedMail(t, membership, model.MailTemplateAcademicClassEnrolled, membership.CreatedAt),
		AuditEventID: membershipAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	candidateInvalidations, err := ss.ExamSitting().ListInvalidationTargets(ctx, store.SittingCandidateInvalidationScope{
		SittingID: sitting.ID, Limit: 200,
	})
	require.NoError(t, err)
	require.Len(t, candidateInvalidations, 1)
	require.Equal(t, candidate.ID, candidateInvalidations[0].CandidateUserID)
	board := store.ExamSittingInvalidationTarget{ExamID: fixture.examID, SittingID: sitting.ID}
	boardInvalidations, err := ss.ExamSitting().ListInvalidationTargets(ctx, store.ExamBoardInvalidationScope{
		ExamID: fixture.examID, Limit: 200,
	})
	require.NoError(t, err)
	require.Equal(t, []store.ExamSittingInvalidationTarget{board}, boardInvalidations)
	boardInvalidations, err = ss.ExamSitting().ListInvalidationTargets(ctx, store.ClassBoardInvalidationScope{
		ClassID: fixture.class.ID, Limit: 1,
	})
	require.NoError(t, err)
	require.Equal(t, []store.ExamSittingInvalidationTarget{board}, boardInvalidations)
	boardInvalidations, err = ss.ExamSitting().ListInvalidationTargets(ctx, store.ClassBoardInvalidationScope{
		ClassID: fixture.class.ID, AfterSittingID: sitting.ID, Limit: 1,
	})
	require.NoError(t, err)
	require.Empty(t, boardInvalidations)
	mailPage, err := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: scheduleMail.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	require.Len(t, mailPage.Recipients, 1)
	require.Equal(t, candidate.ID, mailPage.Recipients[0].User.ID)
	require.Equal(t, model.MailTemplateExamSittingScheduled, mailPage.Recipients[0].TemplateKey)
	delivery, deliveryJob := newExamSittingMailDelivery(t, fanout, candidate, mailPage.Recipients[0].TemplateKey)
	// A change the mail never reads moves the revision between the listing and
	// the commit, as a default profile picture does just after an account is
	// created; the candidate still gets the mail.
	firstName := "Renamed"
	renamed, err := ss.User().UpdateProfile(ctx, &store.UserProfileUpdate{
		UserID: candidate.ID, Changes: model.UserProfileChanges{FirstName: &firstName}, ExpectedRevision: candidate.Revision,
		AuditEventID: saveUserProfileAuditAttempt(t, ctx, ss, candidate.ID.String()).ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)
	require.Greater(t, renamed.Revision, candidate.Revision)
	committed, err := ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
		OccurrenceID: fanout.Occurrence.ID, SittingRevision: fanout.SittingRevision, Recipient: candidate,
		Delivery: delivery, DeliveryJob: deliveryJob})
	require.NoError(t, err)
	require.True(t, committed.Inserted)
	require.NotNil(t, committed.Delivery)
	require.Equal(t, delivery.ID, committed.Delivery.ID)
	sending, err := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	accepted, err := ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: delivery.ID,
		ExpectedRevision: sending.Revision, Kind: store.MailDeliveryCompletionAccepted, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, model.MailDeliveryAccepted, accepted.State)
	mailPage, err = ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: scheduleMail.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	require.Len(t, mailPage.Recipients, 1)
	require.Empty(t, mailPage.Recipients[0].TemplateKey)
	completedFanout, err := ss.ExamSitting().CompleteMailExpansion(ctx,
		&store.ExamSittingMailExpansionCompletion{OccurrenceID: fanout.Occurrence.ID})
	require.NoError(t, err)
	require.True(t, completedFanout.CompletedAt.Valid)
	require.Nil(t, completedFanout.Bundle)
	persistedFanout, err := ss.ExamSitting().GetMailFanout(ctx, fanout.Occurrence.ID)
	require.NoError(t, err)
	require.Nil(t, persistedFanout.Bundle, "completion left the fan-out attached to its bundle")
	lateInput := newUser()
	lateInput.EmailVerified = true
	lateCandidate, err := createUser(t, ctx, ss, lateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: lateCandidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	lateMembership := &model.ClassMember{ClassID: fixture.class.ID, UserID: lateCandidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	lateMembership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	lateAudit := saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String())
	_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: lateMembership,
		Recipient:    new(*lateCandidate),
		Notice:       classMemberPreparedMail(t, lateMembership, model.MailTemplateAcademicClassEnrolled, lateMembership.CreatedAt),
		AuditEventID: lateAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	due, err := ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	var dueSitting *store.ExamSittingMailReconciliationCandidate
	for index := range due {
		if due[index].Sitting.ID == sitting.ID {
			dueSitting = &due[index]
		}
	}
	require.NotNil(t, dueSitting)
	require.Equal(t, fixture.actor.ID, dueSitting.ActorUserID)
	reconciliationMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled,
		model.MailTemplateExamSittingScheduled)
	reconciled, err := ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
		SittingID: sitting.ID, ExpectedRevision: sitting.Revision, ActorUserID: fixture.actor.ID, Mail: reconciliationMail})
	require.NoError(t, err)
	mailPage, err = ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: reconciled.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	keys := make(map[model.UserID]model.MailTemplateKey, len(mailPage.Recipients))
	for _, recipient := range mailPage.Recipients {
		keys[recipient.User.ID] = recipient.TemplateKey
	}
	require.Empty(t, keys[candidate.ID])
	require.Equal(t, model.MailTemplateExamSittingScheduled, keys[lateCandidate.ID])
	_, err = ss.ExamSitting().CompleteMailExpansion(ctx,
		&store.ExamSittingMailExpansionCompletion{OccurrenceID: reconciled.Occurrence.ID})
	require.NoError(t, err)
	exact, err := ss.ExamSitting().Get(ctx, fixture.examID, sitting.ID)
	require.NoError(t, err)
	require.True(t, exact.ConsistentAndValid(), "Get returned a result inconsistent with its request")
	require.True(t, exact.ConsistentAndValidWith(sitting.ID, fixture.examID), "Get returned a result inconsistent with its request")
	require.True(t, exact.ConsistentWithOwningClass(sitting.ID), "Get returned a result inconsistent with its request")
	require.True(t, exact.ConsistentWithOwningUnit(sitting.ID), "Get returned a result inconsistent with its request")
	require.Equal(t, fixture.unitID, exact.AcademicUnitID)
	require.Equal(t, fixture.revisionID, exact.Sitting.ExamRevisionID)
	require.Equal(t, fixture.class.ID, exact.Sitting.ClassID)
	require.Equal(t, end, exact.Sitting.ScheduledEndAt)
	resolved, err := ss.ExamSitting().Resolve(ctx, sitting.ID)
	require.NoError(t, err)
	require.True(t, resolved.ConsistentAndValid(), "Resolve returned a result inconsistent with its request")
	require.True(t, resolved.ConsistentAndValidWith(sitting.ID, fixture.examID), "Resolve returned a result inconsistent with its request")
	require.True(t, resolved.ConsistentWithOwningClass(sitting.ID), "Resolve returned a result inconsistent with its request")
	require.True(t, resolved.ConsistentWithOwningUnit(sitting.ID), "Resolve returned a result inconsistent with its request")
	require.Equal(t, fixture.unitID, resolved.AcademicUnitID)
	require.Equal(t, sitting.ID, resolved.Sitting.ID)
	require.Equal(t, fixture.examID, resolved.Sitting.ExamID)
	_, err = ss.ExamSitting().Get(ctx, model.NewExamID(), sitting.ID)
	require.True(t, store.IsNotFound(err), "Get(foreign Exam) error")

	// A sealed revision is not transferable between exams, even when both
	// exams belong to the same academic unit. The store returns one stable
	// lineage conflict without disclosing the foreign snapshot.
	foreignExam := createCatalogExam(t, ctx, ss, fixture.unitID, fixture.actor.ID, DatabaseNow(t, ss), "sitting-foreign-exam")
	foreignPublication := examRevisionPublication(t, ctx, ss, foreignExam.Value.Exam.ID, fixture.actor.ID, fixture.unitID, 1)
	foreignRevision, err := ss.ExamRevision().Publish(ctx, foreignPublication,
		examCommand(fixture.actor.ID, "exam.revision.publish", "sitting-foreign-revision", "sitting-foreign-revision-command"))
	require.NoError(t, err)
	foreignSelection, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, foreignRevision.Revision.ID,
		fixture.class.ID, start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	foreignOpen, foreignDeadline := newExamSittingLifecycleJobs(t, foreignSelection.ID, 1, start, end)
	_, err = ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: foreignSelection, OpenJob: foreignOpen, DeadlineJob: foreignDeadline, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-foreign-selection", "sitting-foreign-selection-command"))
	requireConflictConstraint(t, err, "exam_sitting_revision_lineage")

	newStart, newEnd := start.Add(time.Hour), end.Add(time.Hour)
	updatedOpen, updatedDeadline := newExamSittingLifecycleJobs(t, sitting.ID, 2, newStart, newEnd)
	updateAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	rescheduledMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailRescheduled, model.MailTemplateExamSittingRescheduled)
	updated, err := ss.ExamSitting().UpdateSchedule(ctx, &store.ExamSittingScheduleUpdate{ExamID: fixture.examID, SittingID: sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 1, ExamRevisionID: fixture.revisionID, ClassID: fixture.class.ID,
		ScheduledStartAt: newStart, ScheduledEndAt: newEnd, OpenJob: updatedOpen, DeadlineJob: updatedDeadline,
		AuditEventID: updateAudit.ID, AuditAt: DatabaseNow(t, ss),
		Mail: rescheduledMail},
		examCommand(fixture.actor.ID, "exam.sitting.schedule.update", "sitting-update", "sitting-update-command"))
	require.NoError(t, err)
	require.True(t, updated.Value.ConsistentAndValid(), "UpdateSchedule returned a result inconsistent with its request")
	requireSittingCommandFor(t, updated, fixture.examID, sitting.ID)
	require.Equal(t, int64(2), updated.Value.Sitting.Revision)
	require.Equal(t, newStart, updated.Value.Sitting.ScheduledStartAt)
	require.Equal(t, newEnd, updated.Value.Sitting.ScheduledEndAt)

	// Asking for what the sitting already is succeeds and changes nothing: no
	// revision, jobs or mail.
	sameOpen, sameDeadline := newExamSittingLifecycleJobs(t, sitting.ID, 3, newStart, newEnd)
	sameAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	sameMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailRescheduled, model.MailTemplateExamSittingRescheduled)
	same, err := ss.ExamSitting().UpdateSchedule(ctx, &store.ExamSittingScheduleUpdate{ExamID: fixture.examID, SittingID: sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 2, ExamRevisionID: fixture.revisionID, ClassID: fixture.class.ID,
		ScheduledStartAt: newStart, ScheduledEndAt: newEnd, OpenJob: sameOpen, DeadlineJob: sameDeadline,
		AuditEventID: sameAudit.ID, AuditAt: DatabaseNow(t, ss), Mail: sameMail},
		examCommand(fixture.actor.ID, "exam.sitting.schedule.update", "sitting-same", "sitting-same-command"))
	require.NoError(t, err)
	require.Equal(t, updated.Value.Sitting, same.Value.Sitting)
	requireSuccessfulAudit(t, ctx, ss, sameAudit.ID)
	_, err = ss.Job().Get(ctx, sameOpen.ID)
	require.True(t, store.IsNotFound(err), "an unchanged schedule enqueued a job: %v", err)
	_, err = ss.ExamSitting().GetMailFanout(ctx, sameMail.Occurrence.ID)
	require.True(t, store.IsNotFound(err), "an unchanged schedule sent mail: %v", err)

	cancelAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	cancelCommand := examCommand(fixture.actor.ID, "exam.sitting.cancel", "sitting-cancel", "sitting-cancel-command")
	canceled, err := ss.ExamSitting().Cancel(ctx, &store.ExamSittingCancellation{ExamID: fixture.examID, SittingID: sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 2, PrivateReason: "Room unavailable",
		AuditEventID: cancelAudit.ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailCanceled, model.MailTemplateExamSittingCanceled)}, cancelCommand)
	require.NoError(t, err)
	require.True(t, canceled.Value.ConsistentAndValid(), "Cancel returned a result inconsistent with its request")
	requireSittingCommandFor(t, canceled, fixture.examID, sitting.ID)
	require.Equal(t, model.ExamSittingCanceled, canceled.Value.Sitting.State)
	require.Equal(t, model.ExamSittingReasonManagerCanceled, canceled.Value.Sitting.ReasonCode)
	require.Equal(t, int64(3), canceled.Value.Sitting.Revision)
	supersededFanout, err := ss.ExamSitting().GetMailFanout(ctx, rescheduledMail.Occurrence.ID)
	require.NoError(t, err)
	require.True(t, supersededFanout.CompletedAt.Valid)
	require.Nil(t, supersededFanout.Bundle, "supersession left the fan-out attached to its bundle")
	audit, err := ss.Audit().Get(ctx, cancelAudit.ID)
	require.NoError(t, err)
	require.False(t, bytes.Contains(audit.Result, []byte("Room unavailable")))
	require.False(t, bytes.Contains(audit.Parameters, []byte("Room unavailable")))
	history, err := ss.ExamSitting().ListHistory(ctx, sitting.ID, store.ExamSittingHistoryMaximum)
	require.NoError(t, err)
	require.Len(t, history, 1, "the cancellation is the sitting's one manager action")
	require.Equal(t, store.ExamSittingHistoryCanceled, history[0].Kind)
	require.Equal(t, fixture.actor.ID, history[0].ActorUserID)
	require.Equal(t, "Room unavailable", history[0].Reason)
	counts, err := ss.ExamSitting().CountCandidates(ctx, []model.ExamSittingID{sitting.ID}, fixture.actor.ID)
	require.NoError(t, err)
	require.Contains(t, counts, sitting.ID, "every asked sitting is counted")
	require.GreaterOrEqual(t, counts[sitting.ID], 0)
	corrections, err := ss.ExamSitting().ListCorrections(ctx, sitting.ID)
	require.NoError(t, err)
	require.Empty(t, corrections, "a sitting never corrected has no corrections")
	targets, err := ss.ExamSitting().ListCandidateBoardTargets(ctx, fixture.actor.ID, "", 10)
	require.NoError(t, err)
	for _, target := range targets {
		require.NotEqual(t, sitting.ID, target.SittingID, "a canceled sitting's board is not a target")
	}

	// The committed schedule result wins before the now-canceled state and
	// stale relationship/revision fences.
	retry, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss), Mail: scheduleMail}, command)
	require.NoError(t, err)
	require.True(t, retry.Value.ConsistentAndValid(), "Schedule replay returned a result inconsistent with its request")
	requireSittingCommandFor(t, retry, fixture.examID, sitting.ID)
	require.True(t, retry.Replayed)
	require.Equal(t, model.ExamSittingScheduled, retry.Value.Sitting.State)
	require.Equal(t, int64(1), retry.Value.Sitting.Revision)

	staleAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	_, err = ss.ExamSitting().Cancel(ctx, &store.ExamSittingCancellation{ExamID: fixture.examID, SittingID: sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage),
		ExpectedRevision: 2, PrivateReason: "stale", AuditEventID: staleAudit.ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailCanceled, model.MailTemplateExamSittingCanceled)},
		examCommand(fixture.actor.ID, "exam.sitting.cancel", "sitting-cancel-stale", "sitting-cancel-stale-command"))
	requireConflictConstraint(t, err, "exam_sitting_revision")

	// A second sitting makes list filtering and tuple pagination observable.
	secondStart := newStart.Add(24 * time.Hour)
	second, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID, fixture.class.ID, secondStart, secondStart.Add(time.Hour), model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	secondOpen, secondDeadline := newExamSittingLifecycleJobs(t, second.ID, 1, second.ScheduledStartAt, second.ScheduledEndAt)
	secondResult, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: second, OpenJob: secondOpen, DeadlineJob: secondDeadline, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-second", "sitting-second-command"))
	require.NoError(t, err)
	page, err := ss.ExamSitting().List(ctx, store.ExamSittingListOptions{ExamID: fixture.examID, ClassID: fixture.class.ID,
		States: []model.ExamSittingState{model.ExamSittingScheduled}, OverlapStartAt: secondStart.Add(-time.Minute), OverlapEndAt: secondStart.Add(30 * time.Minute), Limit: 1})
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, secondResult.Value.Sitting.ID, page[0].Sitting.ID)
	page, err = ss.ExamSitting().List(ctx, store.ExamSittingListOptions{ExamID: fixture.examID,
		BeforeScheduledStartAt: page[0].Sitting.ScheduledStartAt, BeforeSittingID: page[0].Sitting.ID, Limit: 201})
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, sitting.ID, page[0].Sitting.ID)
}

// TestExamSittingMailReconciliationAfterObsoleteSuppression proves that a
// delivery suppressed by the authoritative pre-send membership fence does not
// strand the candidate's desired projection. A later eligible enrollment must
// make the unchanged upcoming sitting due for reconciliation again.
func TestExamSittingMailReconciliationAfterObsoleteSuppression(t *testing.T, ss store.Store) {
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	start := fixture.period.StartsAt.Add(4 * time.Hour)
	end := start.Add(2 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID,
		fixture.class.ID, start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
	prepared := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
		model.MailTemplateExamSittingScheduled)
	created, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting,
		OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
		AuditAt:      DatabaseNow(t, ss), Mail: prepared},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-membership-reconcile", "sitting-membership-reconcile-command"))
	require.NoError(t, err)

	candidateInput := newUser()
	candidateInput.EmailVerified = true
	candidate, err := createUser(t, ctx, ss, candidateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	membership := &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	membership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	enrolled, err := ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: membership,
		Recipient:    new(*candidate),
		Notice:       classMemberPreparedMail(t, membership, model.MailTemplateAcademicClassEnrolled, membership.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)

	fanout, err := ss.ExamSitting().GetMailFanout(ctx, prepared.Occurrence.ID)
	require.NoError(t, err)
	page, err := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: prepared.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	require.Len(t, page.Recipients, 1)
	require.Equal(t, candidate.ID, page.Recipients[0].User.ID)
	delivery, deliveryJob := newExamSittingMailDelivery(t, fanout, candidate, page.Recipients[0].TemplateKey)
	_, err = ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
		OccurrenceID: fanout.Occurrence.ID, SittingRevision: fanout.SittingRevision, Recipient: candidate,
		Delivery: delivery, DeliveryJob: deliveryJob})
	require.NoError(t, err)
	_, err = ss.ExamSitting().CompleteMailExpansion(ctx,
		&store.ExamSittingMailExpansionCompletion{OccurrenceID: fanout.Occurrence.ID})
	require.NoError(t, err)

	changeAt := start.Add(-time.Hour)
	_, err = ss.ClassMember().End(ctx, &store.ClassMemberEnd{ID: enrolled.Membership.ID,
		ExpectedRevision: enrolled.Membership.Revision, Recipient: new(*candidate),
		EndAt:        changeAt,
		Notice:       classMemberPreparedMail(t, enrolled.Membership, model.MailTemplateAcademicClassEnrollmentEnded, changeAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	suppressed, err := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, model.MailDeliverySuppressed, suppressed.State)
	require.Equal(t, model.MailDeliveryObsoleteCode, suppressed.PublicFailureCode)

	restored := &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: changeAt}
	restored.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: restored,
		Recipient:    new(*candidate),
		Notice:       classMemberPreparedMail(t, restored, model.MailTemplateAcademicClassEnrolled, restored.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	due, err := ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	for _, item := range due {
		if item.Sitting.ID == created.Value.Sitting.ID {
			return
		}
	}
	require.FailNow(t, fmt.Sprintf("restored candidate did not make Sitting due for reconciliation: %#v", due))
}

// ExamSittingDisabledMailSQLProbe ages terminal fan-outs past their mail
// history cutoff.
type ExamSittingDisabledMailSQLProbe struct {
	AgeTerminalFanout func(*testing.T, context.Context, model.MailOccurrenceID)
}

// ExamSittingDisabledEligibilityRaceFixture exposes only the public aggregate
// inputs needed by the SQL adapter's deterministic chronology race tests.
type ExamSittingDisabledEligibilityRaceFixture struct {
	SittingID    model.ExamSittingID
	Schedule     *store.ExamSittingSchedule
	Command      *store.CommandIdempotency
	Verification *store.PrivilegedEmailVerification
}

type ExamSittingInvitationLockOrderFixture struct {
	Acceptance     *store.StudentClassInvitationAcceptance
	Reconciliation *store.ExamSittingMailReconciliation
}

func PrepareExamSittingInvitationLockOrderFixture(t *testing.T, ss store.Store) ExamSittingInvitationLockOrderFixture {
	t.Helper()
	ctx := context.Background()
	verifiedInviter := newUser()
	verifiedInviter.EmailVerified = true
	creation, err := ss.User().Create(ctx, testUserCreation(verifiedInviter, &model.PasswordCredential{PasswordHash: "$argon2id$existing-test-method"}))
	require.NoError(t, err)
	fixture := newExamSittingFixtureWithActor(t, ctx, ss, model.ExamCapacityPolicy{}, creation.User)
	role, err := SaveRole(ctx, ss, &model.Role{Name: "sitting-inviter-" + model.NewID(), DisplayName: "Sitting inviter",
		Permissions: []string{string(model.ActionInvitationCreate), string(model.ActionClassMembersManage)}})
	require.NoError(t, err)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: fixture.actor.ID, RoleID: role.ID,
		ScopeType: model.RoleScopeClass, ScopeID: fixture.class.ID.String(), StartsAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	issue := studentClassInvitationIssueFixture(t, ss, fixture.actor, fixture.class, fixture.period, DatabaseNow(t, ss))
	issue.Invitation.TargetEmail = fixture.actor.Email
	invitationIssued, err := ss.Invitation().IssueStudentClass(ctx, issue, nil)
	require.NoError(t, err)
	invitation := invitationIssued.Invitation
	acceptance := studentClassInvitationAcceptanceFixture(t, invitation, DatabaseNow(t, ss))

	start := fixture.period.StartsAt.Add(20 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID,
		fixture.class.ID, start, start.Add(2*time.Hour), model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, sitting.ScheduledStartAt, sitting.ScheduledEndAt)
	initialMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
		model.MailTemplateExamSittingScheduled)
	_, err = ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob,
		DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
		AuditAt:      DatabaseNow(t, ss), Mail: initialMail},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-invitation-lock-order", "sitting-invitation-lock-order-command"))
	require.NoError(t, err)
	_, err = ss.ExamSitting().CompleteMailExpansion(ctx,
		&store.ExamSittingMailExpansionCompletion{OccurrenceID: initialMail.Occurrence.ID})
	require.NoError(t, err)
	lateInput := newUser()
	lateInput.EmailVerified = true
	late, err := createUser(t, ctx, ss, lateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: late.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	membership := &model.ClassMember{ClassID: fixture.class.ID, UserID: late.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	membership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: membership,
		Recipient:    new(*late),
		Notice:       classMemberPreparedMail(t, membership, model.MailTemplateAcademicClassEnrolled, membership.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	return ExamSittingInvitationLockOrderFixture{
		Acceptance: acceptance,
		Reconciliation: &store.ExamSittingMailReconciliation{SittingID: sitting.ID, ExpectedRevision: sitting.Revision,
			ActorUserID: fixture.actor.ID, Mail: newExamSittingMailFanout(t, fixture.actor.ID,
				store.ExamSittingMailReconciled, model.MailTemplateExamSittingScheduled)},
	}
}

func PrepareExamSittingDisabledEligibilityRaceFixture(t *testing.T, ss store.Store,
	key string,
) ExamSittingDisabledEligibilityRaceFixture {
	t.Helper()
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	candidate, err := createUser(t, ctx, ss, newUser())
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	membership := &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	membership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: membership,
		Recipient:    new(*candidate),
		Notice:       classMemberPreparedMail(t, membership, model.MailTemplateAcademicClassEnrolled, membership.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	start := fixture.period.StartsAt.Add(18 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID,
		fixture.class.ID, start, start.Add(2*time.Hour), model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, sitting.ScheduledStartAt, sitting.ScheduledEndAt)
	mail := newDisabledExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
		model.MailTemplateExamSittingScheduled)
	verificationAt := DatabaseNow(t, ss)
	occurrence, delivery, job := userTokenMailFixture(t, candidate.ID, model.NewMailOccurrenceID(),
		model.MailOccurrenceSecurityNotice, model.MailTemplateIdentityEmailVerifiedByAdmin, model.JobTypeMailDeliver,
		verificationAt, verificationAt.Add(24*time.Hour))
	return ExamSittingDisabledEligibilityRaceFixture{
		SittingID: sitting.ID,
		Schedule: &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob, DeadlineJob: deadlineJob,
			Authority:    examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
			AuditAt:      DatabaseNow(t, ss), Mail: mail},
		Command: examCommand(fixture.actor.ID, "exam.sitting.schedule", key, key+"-command"),
		Verification: &store.PrivilegedEmailVerification{UserID: candidate.ID, ExpectedRevision: candidate.Revision,
			Occurrence: occurrence, Delivery: delivery, Job: job,
			AuditEventID: saveUserProfileAuditAttempt(t, ctx, ss, candidate.ID.String()).ID,
			AuditAt:      verificationAt},
	}
}

// TestExamSittingDisabledMailReconciliationConverges proves that the terminal
// suppression a sitting transition records while mail is disabled is
// authoritative for that revision: repeated reconcilers, including concurrent
// nodes whose mail later becomes enabled, must not create another occurrence.
func TestExamSittingDisabledMailReconciliationConverges(t *testing.T, ss store.Store, probe ExamSittingDisabledMailSQLProbe) {
	require.NotNil(t, probe.AgeTerminalFanout, "disabled Sitting mail retention SQL probe is required")
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	candidateInput := newUser()
	candidateInput.EmailVerified = true
	candidate, err := createUser(t, ctx, ss, candidateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	membership := &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	membership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: membership,
		Recipient:    new(*candidate),
		Notice:       classMemberPreparedMail(t, membership, model.MailTemplateAcademicClassEnrolled, membership.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	prepareCandidate := func(emailVerified bool) (*model.User, *model.ClassMember) {
		input := newUser()
		input.EmailVerified = emailVerified
		user, createErr := createUser(t, ctx, ss, input)
		require.NoError(t, createErr)
		_, createErr = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: user.ID, Kind: model.AffiliationStudent,
			StartsAt: fixture.period.StartsAt})
		require.NoError(t, createErr)
		member := &model.ClassMember{ClassID: fixture.class.ID, UserID: user.ID,
			AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
		member.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
		enrolled, createErr := ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: member,
			Recipient:    new(*user),
			Notice:       classMemberPreparedMail(t, member, model.MailTemplateAcademicClassEnrolled, member.CreatedAt),
			AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
		require.NoError(t, createErr)
		return user, enrolled.Membership
	}
	unverifiedCandidate, _ := prepareCandidate(false)
	disabledCandidate, _ := prepareCandidate(true)
	disableAt := DatabaseNow(t, ss).Add(1 * time.Millisecond)
	disabledResult, err := ss.User().SetDisabled(ctx, userDisabledStateChangeWithNotice(t, &store.UserDisabledStateChange{
		ID: disabledCandidate.ID, ExpectedRevision: disabledCandidate.Revision, Disabled: true,
		ChangedAt: disableAt, RevocationReason: model.SessionRevocationAccountDisabled, AuditEventID: saveUserProfileAuditAttempt(t, ctx, ss, disabledCandidate.ID.String()).ID, AuditAt: disableAt,
	}))
	require.NoError(t, err)

	start := fixture.period.StartsAt.Add(5 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID,
		fixture.class.ID, start, start.Add(2*time.Hour), model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, sitting.ScheduledStartAt, sitting.ScheduledEndAt)
	disabledMail := newDisabledExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
		model.MailTemplateExamSittingScheduled)
	created, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting,
		OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
		AuditAt:      DatabaseNow(t, ss), Mail: disabledMail},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-disabled-mail", "sitting-disabled-mail-command"))
	require.NoError(t, err)
	terminal, err := ss.ExamSitting().GetMailFanout(ctx, disabledMail.Occurrence.ID)
	require.NoError(t, err)
	require.Nil(t, terminal.Bundle)
	require.True(t, terminal.CompletedAt.Valid)

	// Two nodes may observe the same installation after mail is re-enabled.
	// The store is the authoritative terminal fence even if both bypass their
	// empty due page and race an enabled prepared fan-out directly.
	prepared := []*store.ExamSittingMailFanout{
		newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled, model.MailTemplateExamSittingScheduled),
		newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled, model.MailTemplateExamSittingScheduled),
	}
	errs := make([]error, len(prepared))
	var wait sync.WaitGroup
	for index := range prepared {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, errs[index] = ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
				SittingID: created.Value.Sitting.ID, ExpectedRevision: created.Value.Sitting.Revision,
				ActorUserID: fixture.actor.ID, Mail: prepared[index],
			})
		}()
	}
	wait.Wait()
	for index, reconcileErr := range errs {
		require.True(t, store.IsConflict(reconcileErr), "node %d ReconcileMail(disabled revision) error", index)
		_, getErr := ss.ExamSitting().GetMailFanout(ctx, prepared[index].Occurrence.ID)
		require.True(t, store.IsNotFound(getErr), "node %d duplicate fan-out error", index)
		_, getErr = ss.Job().Get(ctx, prepared[index].ExpansionJob.ID)
		require.True(t, store.IsNotFound(getErr), "node %d duplicate expansion Job error", index)
	}
	for pass := 0; pass < 2; pass++ {
		due, listErr := ss.ExamSitting().ListMailReconciliationDue(ctx,
			store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
		require.NoError(t, listErr)
		for _, item := range due {
			require.NotEqual(t, sitting.ID, item.Sitting.ID, "pass %d returned terminally suppressed Sitting as due: %#v", pass, due)
		}
	}

	// User mail eligibility is independent of class membership chronology. A
	// verification or account-enable transition after the disabled watermark is
	// a new audience fact at the same sitting revision, while the unchanged
	// candidate covered by the watermark remains converged.
	verificationAt := DatabaseNow(t, ss)
	verificationOccurrence, verificationDelivery, verificationJob := userTokenMailFixture(t, unverifiedCandidate.ID,
		model.NewMailOccurrenceID(), model.MailOccurrenceSecurityNotice, model.MailTemplateIdentityEmailVerifiedByAdmin,
		model.JobTypeMailDeliver, verificationAt, verificationAt.Add(24*time.Hour))
	verifiedCandidate, err := ss.UserToken().VerifyEmailPrivileged(ctx, &store.PrivilegedEmailVerification{
		UserID: unverifiedCandidate.ID, ExpectedRevision: unverifiedCandidate.Revision,
		Occurrence: verificationOccurrence, Delivery: verificationDelivery, Job: verificationJob,
		AuditEventID: saveUserProfileAuditAttempt(t, ctx, ss, unverifiedCandidate.ID.String()).ID,
		AuditAt:      verificationAt,
	})
	require.NoError(t, err)
	enableAt := disableAt.Add(1 * time.Millisecond)
	enabledResult, err := ss.User().SetDisabled(ctx, userDisabledStateChangeWithNotice(t, &store.UserDisabledStateChange{
		ID: disabledCandidate.ID, ExpectedRevision: disabledResult.User.Revision, Disabled: false,
		ChangedAt: enableAt, AuditEventID: saveUserProfileAuditAttempt(t, ctx, ss, disabledCandidate.ID.String()).ID, AuditAt: enableAt,
	}))
	require.NoError(t, err)
	due, err := ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	requireSittingMailReconciliationDue(t, due, sitting.ID)
	eligibilityMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled,
		model.MailTemplateExamSittingScheduled)
	eligibilityFanout, err := ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
		SittingID: sitting.ID, ExpectedRevision: sitting.Revision, ActorUserID: fixture.actor.ID, Mail: eligibilityMail,
	})
	require.NoError(t, err)
	eligibilityPage, err := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: eligibilityFanout.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	wantEligibility := map[model.UserID]model.MailTemplateKey{
		candidate.ID:          "",
		verifiedCandidate.ID:  model.MailTemplateExamSittingScheduled,
		enabledResult.User.ID: model.MailTemplateExamSittingScheduled,
	}
	for _, recipient := range eligibilityPage.Recipients {
		want, ok := wantEligibility[recipient.User.ID]
		if ok {
			require.Equal(t, want, recipient.TemplateKey, "eligibility recipient %s template", recipient.User.ID)
		}
	}
	for userID, want := range wantEligibility {
		if want == "" {
			continue
		}
		var found bool
		for _, recipient := range eligibilityPage.Recipients {
			found = found || recipient.User.ID == userID
		}
		require.True(t, found, "eligible recipient %s missing from page: %#v", userID, eligibilityPage.Recipients)
	}
	for _, recipient := range eligibilityPage.Recipients {
		if recipient.TemplateKey == "" {
			continue
		}
		delivery, job := newExamSittingMailDelivery(t, eligibilityFanout, recipient.User, recipient.TemplateKey)
		_, err = ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
			OccurrenceID: eligibilityFanout.Occurrence.ID, SittingRevision: eligibilityFanout.SittingRevision,
			Recipient: recipient.User, Delivery: delivery, DeliveryJob: job})
		require.NoError(t, err)
		sending, startErr := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
		require.NoError(t, startErr)
		_, err = ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: delivery.ID,
			ExpectedRevision: sending.Revision, Kind: store.MailDeliveryCompletionAccepted, At: DatabaseNow(t, ss)})
		require.NoError(t, err)
	}
	_, err = ss.ExamSitting().CompleteMailExpansion(ctx,
		&store.ExamSittingMailExpansionCompletion{OccurrenceID: eligibilityFanout.Occurrence.ID})
	require.NoError(t, err)

	// Mail history observes the ordinary 90-day cutoff. Its removal must not
	// erase the durable decision that this sitting revision was terminally
	// suppressed while mail was disabled.
	probe.AgeTerminalFanout(t, ctx, disabledMail.Occurrence.ID)
	cleaned, err := ss.Mail().CleanupTerminal(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, cleaned.Affected)
	_, getErr := ss.ExamSitting().GetMailFanout(ctx, disabledMail.Occurrence.ID)
	require.True(t, store.IsNotFound(getErr), "retired disabled fan-out error")
	afterRetention := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled,
		model.MailTemplateExamSittingScheduled)
	_, reconcileErr := ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
		SittingID: created.Value.Sitting.ID, ExpectedRevision: created.Value.Sitting.Revision,
		ActorUserID: fixture.actor.ID, Mail: afterRetention,
	})
	require.True(t, store.IsConflict(reconcileErr), "ReconcileMail(after disabled history retention) error")
	due, err = ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	for _, item := range due {
		require.NotEqual(t, sitting.ID, item.Sitting.ID, "retired disabled history resurrected Sitting reconciliation: %#v", due)
	}

	// A later membership mutation is a new audience fact even though the
	// sitting revision is unchanged. Re-enablement must notify only that new
	// audience, without resurrecting candidates covered by the disabled fact.
	newCandidateInput := newUser()
	newCandidateInput.EmailVerified = true
	newCandidate, err := createUser(t, ctx, ss, newCandidateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: newCandidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	newMembership := &model.ClassMember{ClassID: fixture.class.ID, UserID: newCandidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	newMembership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	enrolled, err := ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: newMembership,
		Recipient:    new(*newCandidate),
		Notice:       classMemberPreparedMail(t, newMembership, model.MailTemplateAcademicClassEnrolled, newMembership.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	due, err = ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	requireSittingMailReconciliationDue(t, due, sitting.ID)

	enrollmentMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled,
		model.MailTemplateExamSittingScheduled)
	enrollmentFanout, err := ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
		SittingID: sitting.ID, ExpectedRevision: sitting.Revision, ActorUserID: fixture.actor.ID, Mail: enrollmentMail,
	})
	require.NoError(t, err)
	page, err := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: enrollmentFanout.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	var newRecipient *store.ExamSittingMailRecipient
	for index := range page.Recipients {
		recipient := &page.Recipients[index]
		switch recipient.User.ID {
		case candidate.ID:
			require.Empty(t, recipient.TemplateKey)
		case newCandidate.ID:
			require.Equal(t, model.MailTemplateExamSittingScheduled, recipient.TemplateKey)
			newRecipient = recipient
		}
	}
	require.NotNil(t, newRecipient, "new candidate missing from reconciliation page: %#v", page.Recipients)
	delivery, deliveryJob := newExamSittingMailDelivery(t, enrollmentFanout, newRecipient.User, newRecipient.TemplateKey)
	_, err = ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
		OccurrenceID: enrollmentFanout.Occurrence.ID, SittingRevision: enrollmentFanout.SittingRevision,
		Recipient: newRecipient.User, Delivery: delivery, DeliveryJob: deliveryJob})
	require.NoError(t, err)
	sending, err := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	_, err = ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: sending.ID,
		ExpectedRevision: sending.Revision, Kind: store.MailDeliveryCompletionAccepted, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	_, err = ss.ExamSitting().CompleteMailExpansion(ctx,
		&store.ExamSittingMailExpansionCompletion{OccurrenceID: enrollmentFanout.Occurrence.ID})
	require.NoError(t, err)

	// Ending that same membership is another audience fact without a sitting
	// revision change and must yield the assignment-removed projection.
	_, err = ss.ClassMember().End(ctx, &store.ClassMemberEnd{ID: enrolled.Membership.ID,
		ExpectedRevision: enrolled.Membership.Revision, Recipient: new(*newCandidate),
		EndAt:        start.Add(-time.Hour),
		Notice:       classMemberPreparedMail(t, enrolled.Membership, model.MailTemplateAcademicClassEnrollmentEnded, start.Add(-time.Hour)),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	due, err = ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	requireSittingMailReconciliationDue(t, due, sitting.ID)
	removalMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled,
		model.MailTemplateExamSittingScheduled)
	removalFanout, err := ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
		SittingID: sitting.ID, ExpectedRevision: sitting.Revision, ActorUserID: fixture.actor.ID, Mail: removalMail,
	})
	require.NoError(t, err)
	page, err = ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: removalFanout.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	var removedRecipient *store.ExamSittingMailRecipient
	for index := range page.Recipients {
		recipient := &page.Recipients[index]
		if recipient.User.ID == newCandidate.ID {
			require.Equal(t, model.MailTemplateExamSittingAssignmentRemoved, recipient.TemplateKey)
		}
		if recipient.User.ID == newCandidate.ID {
			removedRecipient = recipient
		}
		if recipient.User.ID == candidate.ID {
			require.Empty(t, recipient.TemplateKey)
		}
	}
	require.NotNil(t, removedRecipient, "ended candidate missing from reconciliation page: %#v", page.Recipients)
	removedDelivery, removedJob := newExamSittingMailDelivery(t, removalFanout, removedRecipient.User, removedRecipient.TemplateKey)
	_, err = ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
		OccurrenceID: removalFanout.Occurrence.ID, SittingRevision: removalFanout.SittingRevision,
		Recipient: removedRecipient.User, Delivery: removedDelivery, DeliveryJob: removedJob})
	require.NoError(t, err)
	startedRemoval, err := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: removedDelivery.ID, ExpectedRevision: removedDelivery.Revision, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, model.MailDeliverySending, startedRemoval.State)
}

// TestExamSittingClassTransferMailReconciliation proves that one future-dated
// transfer advances both affected class audiences. The source sitting emits an
// assignment removal while the destination sitting emits a new schedule, and
// replay cannot create another reconciliation occurrence.
func TestExamSittingClassTransferMailReconciliation(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	destinationClass := saveClass(t, ctx, ss, fixture.levelID.String(), fixture.period.ID.String(), "sitting-transfer-destination")
	start, end := fixture.period.StartsAt.Add(12*time.Hour), fixture.period.StartsAt.Add(14*time.Hour)

	candidateInput := newUser()
	candidateInput.EmailVerified = true
	candidate, err := createUser(t, ctx, ss, candidateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	sourceMember := &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.period.ID, StartsAt: fixture.period.StartsAt}
	sourceMember.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	sourceEnrollment, err := ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{
		Member: sourceMember, Recipient: new(*candidate),
		Notice:       classMemberPreparedMail(t, sourceMember, model.MailTemplateAcademicClassEnrolled, sourceMember.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)

	schedule := func(class *model.Class, suffix string) (*model.ExamSitting, *store.ExamSittingMailFanoutSnapshot) {
		t.Helper()
		sitting, sittingErr := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID, class.ID,
			start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
		require.NoError(t, sittingErr)
		openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
		fanout := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)
		created, scheduleErr := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting,
			OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
			AuditAt:      DatabaseNow(t, ss), Mail: fanout},
			examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-transfer-"+suffix, "sitting-transfer-command-"+suffix))
		require.NoError(t, scheduleErr)
		snapshot, getErr := ss.ExamSitting().GetMailFanout(ctx, fanout.Occurrence.ID)
		require.NoError(t, getErr)
		return created.Value.Sitting, snapshot
	}
	sourceSitting, sourceFanout := schedule(fixture.class, "source")
	destinationSitting, destinationFanout := schedule(destinationClass, "destination")

	sourcePage, err := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: sourceFanout.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	require.Len(t, sourcePage.Recipients, 1)
	require.Equal(t, candidate.ID, sourcePage.Recipients[0].User.ID)
	require.Equal(t, model.MailTemplateExamSittingScheduled, sourcePage.Recipients[0].TemplateKey)
	delivery, deliveryJob := newExamSittingMailDelivery(t, sourceFanout, candidate, sourcePage.Recipients[0].TemplateKey)
	_, err = ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
		OccurrenceID: sourceFanout.Occurrence.ID, SittingRevision: 1, Recipient: candidate,
		Delivery: delivery, DeliveryJob: deliveryJob})
	require.NoError(t, err)
	sending, err := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	_, err = ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: delivery.ID,
		ExpectedRevision: sending.Revision, Kind: store.MailDeliveryCompletionAccepted, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	for _, occurrenceID := range []model.MailOccurrenceID{sourceFanout.Occurrence.ID, destinationFanout.Occurrence.ID} {
		_, err = ss.ExamSitting().CompleteMailExpansion(ctx, &store.ExamSittingMailExpansionCompletion{OccurrenceID: occurrenceID})
		require.NoError(t, err)
	}

	transferAt := start.Add(-time.Hour)
	destinationMember := &model.ClassMember{ClassID: destinationClass.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.period.ID, StartsAt: transferAt}
	destinationMember.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	destinationAudit := saveClassMemberAuditAttempt(t, ctx, ss, destinationClass.ID.String())
	sourceAudit := saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String())
	transferNotice := classMemberPreparedMail(t, destinationMember, model.MailTemplateAcademicClassTransferred, destinationMember.CreatedAt)
	transferred, err := ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{
		Member: destinationMember, ExpectedPreviousID: sourceEnrollment.Membership.ID,
		Recipient: new(*candidate), Notice: transferNotice,
		AuditEventID: destinationAudit.ID, PreviousAuditEventID: sourceAudit.ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)
	require.NotNil(t, transferred.Previous)
	require.Equal(t, sourceEnrollment.Membership.ID, transferred.Previous.ID)
	require.Equal(t, transferAt, transferred.Previous.EndsAt.Time)
	require.NoError(t, requireClassMemberMail(t, ctx, ss, transferNotice, model.MailTemplateAcademicClassTransferred))

	due, err := ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	requireSittingMailReconciliationDue(t, due, sourceSitting.ID)
	requireSittingMailReconciliationDue(t, due, destinationSitting.ID)

	reconcile := func(sitting *model.ExamSitting, want model.MailTemplateKey, suffix string) model.MailOccurrenceID {
		t.Helper()
		mail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled, model.MailTemplateExamSittingScheduled)
		fanout, reconcileErr := ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
			SittingID: sitting.ID, ExpectedRevision: sitting.Revision, ActorUserID: fixture.actor.ID, Mail: mail})
		require.NoError(t, reconcileErr)
		page, pageErr := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
			OccurrenceID: fanout.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
		require.NoError(t, pageErr)
		require.Len(t, page.Recipients, 1, "%s transfer reconciliation recipients", suffix)
		require.Equal(t, candidate.ID, page.Recipients[0].User.ID, "%s transfer reconciliation recipients", suffix)
		require.Equal(t, want, page.Recipients[0].TemplateKey, "%s transfer reconciliation recipients", suffix)
		delivery, deliveryJob := newExamSittingMailDelivery(t, fanout, page.Recipients[0].User, page.Recipients[0].TemplateKey)
		_, commitErr := ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
			OccurrenceID: fanout.Occurrence.ID, SittingRevision: fanout.SittingRevision,
			Recipient: page.Recipients[0].User, Delivery: delivery, DeliveryJob: deliveryJob})
		require.NoError(t, commitErr)
		sending, startErr := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
		require.NoError(t, startErr)
		_, acceptErr := ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: delivery.ID,
			ExpectedRevision: sending.Revision, Kind: store.MailDeliveryCompletionAccepted, At: DatabaseNow(t, ss)})
		require.NoError(t, acceptErr)
		_, completeErr := ss.ExamSitting().CompleteMailExpansion(ctx,
			&store.ExamSittingMailExpansionCompletion{OccurrenceID: fanout.Occurrence.ID})
		require.NoError(t, completeErr)
		return fanout.Occurrence.ID
	}
	reconcile(sourceSitting, model.MailTemplateExamSittingAssignmentRemoved, "source")
	reconcile(destinationSitting, model.MailTemplateExamSittingScheduled, "destination")

	replayMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailReconciled, model.MailTemplateExamSittingScheduled)
	_, err = ss.ExamSitting().ReconcileMail(ctx, &store.ExamSittingMailReconciliation{
		SittingID: sourceSitting.ID, ExpectedRevision: sourceSitting.Revision, ActorUserID: fixture.actor.ID,
		Mail: replayMail,
	})
	require.True(t, store.IsConflict(err), "source reconciliation replay error")
}

func requireSittingMailReconciliationDue(t *testing.T, candidates []store.ExamSittingMailReconciliationCandidate,
	sittingID model.ExamSittingID,
) {
	t.Helper()
	for _, candidate := range candidates {
		if candidate.Sitting != nil && candidate.Sitting.ID == sittingID {
			return
		}
	}
	require.FailNow(t, fmt.Sprintf("Sitting %s is not due for mail reconciliation: %#v", sittingID, candidates))
}

// TestExamSittingMailExpansionMaintenance proves that a permanently failed
// expansion releases reconciliation without retaining its shared ciphertext
// or leaving already-created recipient work runnable.
func TestExamSittingMailExpansionMaintenance(t *testing.T, ss store.Store) {
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	start := fixture.period.StartsAt.Add(6 * time.Hour)
	end := start.Add(2 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID,
		fixture.class.ID, start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
	prepared := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
		model.MailTemplateExamSittingScheduled)
	created, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting,
		OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
		AuditAt:      DatabaseNow(t, ss), Mail: prepared},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-mail-maintenance", "sitting-mail-maintenance-command"))
	require.NoError(t, err)

	candidateInput := newUser()
	candidateInput.EmailVerified = true
	candidate, err := createUser(t, ctx, ss, candidateInput)
	require.NoError(t, err)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: fixture.period.StartsAt})
	require.NoError(t, err)
	membership := &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
	membership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
	_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: membership,
		Recipient:    new(*candidate),
		Notice:       classMemberPreparedMail(t, membership, model.MailTemplateAcademicClassEnrolled, membership.CreatedAt),
		AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)

	fanout, err := ss.ExamSitting().GetMailFanout(ctx, prepared.Occurrence.ID)
	require.NoError(t, err)
	page, err := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: fanout.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	delivery, deliveryJob := newExamSittingMailDelivery(t, fanout, candidate, page.Recipients[0].TemplateKey)
	_, err = ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
		OccurrenceID: fanout.Occurrence.ID, SittingRevision: fanout.SittingRevision, Recipient: candidate,
		Delivery: delivery, DeliveryJob: deliveryJob})
	require.NoError(t, err)

	token, err := model.NewJobClaimToken()
	require.NoError(t, err)
	claim, err := ss.Job().ClaimNext(ctx, &store.JobClaimRequest{Types: []model.JobType{model.JobTypeMailExpandSitting},
		NodeID: "sitting-mail-maintenance", ClaimToken: token, LeaseDuration: time.Minute})
	require.NoError(t, err)
	require.Equal(t, prepared.ExpansionJob.ID, claim.Job.ID, "claimed expansion Job")
	failed, err := ss.Job().Complete(ctx, &store.JobCompletion{AttemptID: claim.Attempt.ID,
		ClaimToken: token, Kind: store.JobCompletionPermanentFailure, PublicErrorCode: "mail.sitting.unavailable"})
	require.NoError(t, err)
	require.Equal(t, model.JobStatusFailed, failed.Status)

	first, err := ss.ExamSitting().MaintainMailExpansions(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, first.FanoutsTerminalized)
	require.Equal(t, 0, first.DeliveriesSuppressed)
	require.True(t, first.More)
	terminal, err := ss.ExamSitting().GetMailFanout(ctx, fanout.Occurrence.ID)
	require.NoError(t, err)
	require.True(t, terminal.CompletedAt.Valid)
	require.Nil(t, terminal.Bundle)
	second, err := ss.ExamSitting().MaintainMailExpansions(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 0, second.FanoutsTerminalized)
	require.Equal(t, 1, second.DeliveriesSuppressed)
	require.False(t, second.More)
	suppressed, err := ss.Mail().GetDelivery(ctx, delivery.ID)
	require.NoError(t, err)
	require.Equal(t, model.MailDeliverySuppressed, suppressed.State)
	require.Equal(t, model.MailDeliveryObsoleteCode, suppressed.PublicFailureCode)
	require.Empty(t, suppressed.EncryptedPayload)
	canceledJob, err := ss.Job().Get(ctx, deliveryJob.ID)
	require.NoError(t, err)
	require.Equal(t, model.JobStatusCanceled, canceledJob.Status)
	due, err := ss.ExamSitting().ListMailReconciliationDue(ctx,
		store.ExamSittingMailReconciliationOptions{Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	for _, item := range due {
		if item.Sitting.ID == created.Value.Sitting.ID {
			return
		}
	}
	require.FailNow(t, fmt.Sprintf("terminal expansion did not release reconciliation: %#v", due))
}

type ExamSittingMailRetentionSQLProbe struct {
	AgeDeliveries func(*testing.T, context.Context, model.MailDeliveryID, model.MailDeliveryID, model.MailDeliveryID)
	AssertRetired func(*testing.T, context.Context, model.ExamSittingID, model.MailOccurrenceID, []model.UserID)
}

type ExamSittingMailRecoveryFixture struct {
	ExpiredOccurrence model.MailOccurrenceID
	ExpiredJob        model.JobID
	OrphanOccurrence  model.MailOccurrenceID
	OrphanJob         model.JobID
}

// PrepareExamSittingMailRecoveryFixture creates two active, recipient-free
// expansions through the public aggregate. SQL tests may then move only their
// durable job/deadline facts to exercise otherwise unreachable recovery paths.
func PrepareExamSittingMailRecoveryFixture(t *testing.T, ss store.Store) ExamSittingMailRecoveryFixture {
	t.Helper()
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	create := func(key string, offset time.Duration) (*store.ExamSittingMailFanout, *store.ExamSittingCommandResult) {
		start := fixture.period.StartsAt.Add(offset)
		sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID,
			fixture.class.ID, start, start.Add(time.Hour), model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
		require.NoError(t, err)
		openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, sitting.ScheduledStartAt, sitting.ScheduledEndAt)
		mail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
			model.MailTemplateExamSittingScheduled)
		result, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting,
			OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
			AuditAt:      DatabaseNow(t, ss), Mail: mail},
			examCommand(fixture.actor.ID, "exam.sitting.schedule", key, key+"-command"))
		require.NoError(t, err)
		return mail, result
	}
	expired, _ := create("sitting-mail-expired-recovery", 10*time.Hour)
	orphan, _ := create("sitting-mail-orphan-recovery", 12*time.Hour)
	return ExamSittingMailRecoveryFixture{ExpiredOccurrence: expired.Occurrence.ID, ExpiredJob: expired.ExpansionJob.ID,
		OrphanOccurrence: orphan.Occurrence.ID, OrphanJob: orphan.ExpansionJob.ID}
}

// TestExamSittingMailRetentionCleanup proves retention through the public Mail
// store while the SQL probe only moves immutable terminal timestamps beyond
// their documented cutoffs and observes the FK/projection result.
func TestExamSittingMailRetentionCleanup(t *testing.T, ss store.Store, probe ExamSittingMailRetentionSQLProbe) {
	require.NotNil(t, probe.AgeDeliveries, "complete Sitting mail retention SQL probe is required")
	require.NotNil(t, probe.AssertRetired, "complete Sitting mail retention SQL probe is required")
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	start := fixture.period.StartsAt.Add(8 * time.Hour)
	end := start.Add(2 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID,
		fixture.class.ID, start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
	prepared := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
		model.MailTemplateExamSittingScheduled)
	_, err = ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting,
		OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
		AuditAt:      DatabaseNow(t, ss), Mail: prepared},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-mail-retention", "sitting-mail-retention-command"))
	require.NoError(t, err)

	users := make([]*model.User, 3)
	for index := range users {
		input := newUser()
		input.EmailVerified = true
		users[index], err = createUser(t, ctx, ss, input)
		require.NoError(t, err)
		_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: users[index].ID,
			Kind: model.AffiliationStudent, StartsAt: fixture.period.StartsAt})
		require.NoError(t, err)
		membership := &model.ClassMember{ClassID: fixture.class.ID, UserID: users[index].ID,
			AcademicPeriodID: fixture.class.AcademicPeriodID, StartsAt: fixture.period.StartsAt}
		membership.PrepareCreate(model.NewClassMemberID(), DatabaseNow(t, ss))
		_, err = ss.ClassMember().Enroll(ctx, &store.ClassMemberEnrollment{Member: membership,
			Recipient:    new(*users[index]),
			Notice:       classMemberPreparedMail(t, membership, model.MailTemplateAcademicClassEnrolled, membership.CreatedAt),
			AuditEventID: saveClassMemberAuditAttempt(t, ctx, ss, fixture.class.ID.String()).ID, AuditAt: DatabaseNow(t, ss)})
		require.NoError(t, err)
	}
	fanout, err := ss.ExamSitting().GetMailFanout(ctx, prepared.Occurrence.ID)
	require.NoError(t, err)
	page, err := ss.ExamSitting().ListMailRecipients(ctx, store.ExamSittingMailRecipientPageRequest{
		OccurrenceID: fanout.Occurrence.ID, Limit: model.SittingMailExpansionPageSize})
	require.NoError(t, err)
	require.Len(t, page.Recipients, len(users))
	deliveries := make(map[model.UserID]*model.MailDelivery, len(users))
	for _, recipient := range page.Recipients {
		delivery, job := newExamSittingMailDelivery(t, fanout, recipient.User, recipient.TemplateKey)
		_, err = ss.ExamSitting().CommitMailRecipient(ctx, &store.ExamSittingMailRecipientCommit{
			OccurrenceID: fanout.Occurrence.ID, SittingRevision: fanout.SittingRevision, Recipient: recipient.User,
			Delivery: delivery, DeliveryJob: job})
		require.NoError(t, err)
		sending, startErr := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
		require.NoError(t, startErr)
		deliveries[recipient.User.ID] = sending
	}
	accepted, err := ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: deliveries[users[0].ID].ID,
		ExpectedRevision: deliveries[users[0].ID].Revision, Kind: store.MailDeliveryCompletionAccepted, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	suppressed, err := ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: deliveries[users[1].ID].ID,
		ExpectedRevision: deliveries[users[1].ID].Revision, Kind: store.MailDeliveryCompletionSuppress,
		PublicFailureCode: model.MailDeliveryObsoleteCode, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	failed, err := ss.Mail().CompleteDelivery(ctx, &store.MailDeliveryCompletion{DeliveryID: deliveries[users[2].ID].ID,
		ExpectedRevision: deliveries[users[2].ID].Revision, Kind: store.MailDeliveryCompletionFailed,
		PublicFailureCode: "mail.transport.permanent", At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	_, err = ss.ExamSitting().CompleteMailExpansion(ctx,
		&store.ExamSittingMailExpansionCompletion{OccurrenceID: fanout.Occurrence.ID})
	require.NoError(t, err)

	probe.AgeDeliveries(t, ctx, accepted.ID, suppressed.ID, failed.ID)
	cleaned, err := ss.Mail().CleanupTerminal(ctx, 3)
	require.NoError(t, err)
	require.Equal(t, 3, cleaned.Affected)
	require.False(t, cleaned.More)
	for _, delivery := range []*model.MailDelivery{accepted, suppressed, failed} {
		_, getErr := ss.Mail().GetDelivery(ctx, delivery.ID)
		require.True(t, store.IsNotFound(getErr), "retained Sitting delivery %s error", delivery.ID)
	}
	ids := []model.UserID{users[0].ID, users[1].ID, users[2].ID}
	probe.AssertRetired(t, ctx, sitting.ID, fanout.Occurrence.ID, ids)
}

// ExamSittingSQLProbe exposes only the corruption/race setup that cannot be
// reached through the public store because normal lifecycle guards correctly
// prevent archiving an ancestor with a live class.
type ExamSittingSQLProbe struct {
	ArchiveProgrammeLevel func(*testing.T, context.Context, model.ProgrammeLevelID)
}

type ExamSittingPrivateActionProbe struct {
	ActionCode    string
	PrivateReason string
	Revision      int64
}

type ExamSittingLifecycleSQLProbe struct {
	ForceArchiveClass func(*testing.T, context.Context, model.ClassID)
	FinalizeDelay     time.Duration
	FinalizeJob       func(model.ExamSittingID, int64, time.Time) (*model.Job, error)
	SetSchedule       func(*testing.T, context.Context, model.ExamSittingID, time.Time, time.Time)
	PrivateActions    func(*testing.T, context.Context, model.ExamSittingID) []ExamSittingPrivateActionProbe
	AssertAppendOnly  func(*testing.T, context.Context, model.ExamSittingID)
}

func scheduleLifecycleTestSitting(
	t *testing.T, ctx context.Context, ss store.Store, fixture examSittingFixture, key string,
	classID model.ClassID, startAt, endAt time.Time,
) *store.ExamSittingCommandResult {
	t.Helper()
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID, classID, startAt, endAt, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, startAt, endAt)
	result, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob, DeadlineJob: deadlineJob,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate), AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
		AuditAt: DatabaseNow(t, ss), Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
			model.MailTemplateExamSittingScheduled)}, examCommand(fixture.actor.ID, "exam.sitting.schedule", key, key+"-command"))
	require.NoError(t, err)
	return result
}

// TestExamSittingScheduledSealing exercises a caller's lifecycle factory
// against the real Store using PostgreSQL time for both lifecycle transitions.
func TestExamSittingScheduledSealing(t *testing.T, ss store.Store,
	finalize func(model.ExamSittingID, int64, time.Time) (*model.Job, error), delay time.Duration,
) {
	t.Helper()
	ctx := t.Context()
	fixture := newExamSittingFixture(t, ctx, ss)
	start := fixture.period.StartsAt.Add(time.Hour)
	end := start.Add(time.Hour)
	scheduled := scheduleLifecycleTestSitting(t, ctx, ss, fixture, "sitting-scheduled-sealing", fixture.class.ID, start, end)
	id := scheduled.Value.Sitting.ID

	AdvanceClockPast(t, ss, start)
	open, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: id,
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, id, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingOpen, open.Value.Sitting.State)

	AdvanceClockPast(t, ss, end)
	sealing, err := finalize(id, open.Value.Sitting.Revision+1, end)
	require.NoError(t, err)
	closing, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: id,
		FinalizeJob: sealing, FinalizeDelay: delay,
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, id, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingClosing, closing.Value.Sitting.State)
	queued, err := ss.Job().Get(ctx, sealing.ID)
	require.NoError(t, err)
	require.Equal(t, end.Add(delay), queued.AvailableAt)
}

func TestExamSittingLifecycleStore(t *testing.T, ss store.Store, probe ExamSittingLifecycleSQLProbe) {
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	require.NotNil(t, probe.FinalizeJob, "Exam Sitting sealing Job factory is required")
	require.NotNil(t, probe.SetSchedule, "complete Exam Sitting lifecycle SQL probe is required")
	require.NotNil(t, probe.PrivateActions, "complete Exam Sitting lifecycle SQL probe is required")
	require.NotNil(t, probe.AssertAppendOnly, "complete Exam Sitting lifecycle SQL probe is required")

	schedule := func(key string, classID model.ClassID, startAt, endAt time.Time) *store.ExamSittingCommandResult {
		t.Helper()
		return scheduleLifecycleTestSitting(t, ctx, ss, fixture, key, classID, startAt, endAt)
	}

	// A prepared-job collision rolls back the sitting and its second job.
	rollbackStart := fixture.period.StartsAt.Add(time.Hour)
	rollbackEnd := rollbackStart.Add(time.Hour)
	rollbackSitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID, fixture.class.ID,
		rollbackStart, rollbackEnd, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	reservedOpen, _ := newExamSittingLifecycleJobs(t, rollbackSitting.ID, 1, rollbackStart, rollbackEnd)
	_, inserted, err := ss.Job().Enqueue(ctx, &store.JobEnqueue{Job: reservedOpen})
	require.NoError(t, err)
	require.True(t, inserted, "failed to reserve conflicting lifecycle Job")
	conflictOpen, conflictDeadline := newExamSittingLifecycleJobs(t, rollbackSitting.ID, 1, rollbackStart, rollbackEnd)
	_, err = ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: rollbackSitting, OpenJob: conflictOpen, DeadlineJob: conflictDeadline,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate), AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID,
		AuditAt: DatabaseNow(t, ss), Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled,
			model.MailTemplateExamSittingScheduled)}, examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-job-rollback", "sitting-job-rollback-command"))
	requireConflictConstraint(t, err, "exam_sitting_job_mismatch")
	_, err = ss.ExamSitting().Get(ctx, fixture.examID, rollbackSitting.ID)
	require.True(t, store.IsNotFound(err), "Sitting survived prepared-Job rollback")

	startAt := fixture.period.StartsAt.Add(3 * time.Hour)
	endAt := startAt.Add(2 * time.Hour)
	active := schedule("sitting-lifecycle", fixture.class.ID, startAt, endAt)
	beforeAudit := saveExamSittingSystemAudit(t, ctx, ss, active.Value.Sitting.ID, fixture.unitID)
	before, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: active.Value.Sitting.ID,
		AuditEventID: beforeAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.True(t, before.Value.ConsistentAndValid(), "AdvanceDue returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, before, fixture.examID, active.Value.Sitting.ID)
	require.False(t, before.Changed)
	require.Equal(t, model.ExamSittingScheduled, before.Value.Sitting.State)

	dueStart, dueEnd := DatabaseNow(t, ss).Add(-time.Minute), DatabaseNow(t, ss).Add(time.Hour)
	probe.SetSchedule(t, ctx, active.Value.Sitting.ID, dueStart, dueEnd)
	due, err := ss.ExamSitting().ListLifecycleDue(ctx, store.ExamSittingLifecycleDueOptions{Limit: 201})
	require.NoError(t, err)
	found := false
	for _, item := range due {
		if item.Value.Sitting.ID == active.Value.Sitting.ID && item.DueAt.Equal(dueStart) {
			found = true
		}
	}
	require.True(t, found, "ListLifecycleDue()=%#v", due)
	openAudit := saveExamSittingSystemAudit(t, ctx, ss, active.Value.Sitting.ID, fixture.unitID)
	opened, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: active.Value.Sitting.ID,
		AuditEventID: openAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.True(t, opened.Value.ConsistentAndValid(), "AdvanceDue returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, opened, fixture.examID, active.Value.Sitting.ID)
	require.True(t, opened.Changed)
	require.Equal(t, store.ExamSittingTransitionOpened, opened.Transition)
	require.Equal(t, model.ExamSittingOpen, opened.Value.Sitting.State)
	require.Equal(t, int64(2), opened.Value.Sitting.Revision)
	_, err = ArchiveClass(ctx, ss, fixture.class.ID, DatabaseNow(t, ss))
	requireConflictConstraint(t, err, "class_has_active_dependents")
	// A successful schedule replay is the exact committed outcome even after a
	// later lifecycle transaction advances the current row.
	replayScheduled := *active.Value.Sitting
	replayOpenJob, replayDeadlineJob := newExamSittingLifecycleJobs(t, replayScheduled.ID, replayScheduled.Revision,
		replayScheduled.ScheduledStartAt, replayScheduled.ScheduledEndAt)
	scheduleReplay, err := ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: &replayScheduled,
		OpenJob: replayOpenJob, DeadlineJob: replayDeadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-lifecycle", "sitting-lifecycle-command"))
	require.NoError(t, err)
	require.True(t, scheduleReplay.Value.ConsistentAndValid(), "Schedule replay returned a result inconsistent with its request")
	requireSittingCommandFor(t, scheduleReplay, fixture.examID, replayScheduled.ID)
	require.True(t, scheduleReplay.Replayed)
	require.Equal(t, model.ExamSittingScheduled, scheduleReplay.Value.Sitting.State)
	require.Equal(t, int64(1), scheduleReplay.Value.Sitting.Revision)

	pauseAt := DatabaseNow(t, ss)
	pauseAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	pauseInput := &store.ExamSittingManagerTransition{ExamID: fixture.examID, SittingID: active.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 2, PrivateReason: "investigate candidate report", ChangedAt: pauseAt,
		AuditEventID: pauseAudit.ID, AuditAt: DatabaseNow(t, ss)}
	pauseCommand := examCommand(fixture.actor.ID, "exam.sitting.pause", "sitting-pause", "sitting-pause-command")
	paused, err := ss.ExamSitting().Pause(ctx, pauseInput, pauseCommand)
	require.NoError(t, err)
	require.True(t, paused.Value.ConsistentAndValid(), "Pause returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, paused, fixture.examID, active.Value.Sitting.ID)
	require.Equal(t, store.ExamSittingTransitionManagerPaused, paused.Transition)
	require.Equal(t, model.ExamSittingPaused, paused.Value.Sitting.State)
	require.Equal(t, int64(3), paused.Value.Sitting.Revision)
	replayInput := *pauseInput
	replayInput.AuditEventID = saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID
	replayed, err := ss.ExamSitting().Pause(ctx, &replayInput, pauseCommand)
	require.NoError(t, err)
	require.True(t, replayed.Value.ConsistentAndValid(), "Pause replay returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, replayed, fixture.examID, active.Value.Sitting.ID)
	require.True(t, replayed.Replayed)
	require.Equal(t, int64(3), replayed.Value.Sitting.Revision)

	resumeAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	resumed, err := ss.ExamSitting().Resume(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID, SittingID: active.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 3, PrivateReason: "candidate may continue", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: resumeAudit.ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.resume", "sitting-resume", "sitting-resume-command"))
	require.NoError(t, err)
	require.True(t, resumed.Value.ConsistentAndValid(), "Resume returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, resumed, fixture.examID, active.Value.Sitting.ID)
	require.Equal(t, model.ExamSittingOpen, resumed.Value.Sitting.State)
	require.Equal(t, int64(4), resumed.Value.Sitting.Revision)

	extendedEnd := dueEnd.Add(time.Hour)
	_, extendedDeadline := newExamSittingLifecycleJobs(t, active.Value.Sitting.ID, 5, dueStart, extendedEnd)
	extendAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	extended, err := ss.ExamSitting().Extend(ctx, &store.ExamSittingExtension{ExamID: fixture.examID, SittingID: active.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 4, ScheduledEndAt: extendedEnd, DeadlineJob: extendedDeadline,
		PrivateReason: "grant additional coding time", ChangedAt: DatabaseNow(t, ss), AuditEventID: extendAudit.ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.extend", "sitting-extend", "sitting-extend-command"))
	require.NoError(t, err)
	require.True(t, extended.Value.ConsistentAndValid(), "Extend returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, extended, fixture.examID, active.Value.Sitting.ID)
	require.Equal(t, extendedEnd, extended.Value.Sitting.ScheduledEndAt)
	require.Equal(t, int64(5), extended.Value.Sitting.Revision)
	_, equalDeadline := newExamSittingLifecycleJobs(t, active.Value.Sitting.ID, 6, dueStart, extendedEnd)
	_, err = ss.ExamSitting().Extend(ctx, &store.ExamSittingExtension{ExamID: fixture.examID, SittingID: active.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 5, ScheduledEndAt: extendedEnd, DeadlineJob: equalDeadline,
		PrivateReason: "no actual extension", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.extend", "sitting-extend-equal", "sitting-extend-equal-command"))
	requireConflictConstraint(t, err, "exam_sitting_extension_not_later")
	beyondPeriod := fixture.period.EndsAt.Add(time.Second)
	_, beyondDeadline := newExamSittingLifecycleJobs(t, active.Value.Sitting.ID, 6, dueStart, beyondPeriod)
	_, err = ss.ExamSitting().Extend(ctx, &store.ExamSittingExtension{ExamID: fixture.examID, SittingID: active.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 5, ScheduledEndAt: beyondPeriod, DeadlineJob: beyondDeadline,
		PrivateReason: "invalid extension", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.extend", "sitting-extend-period", "sitting-extend-period-command"))
	requireConflictConstraint(t, err, "exam_sitting_schedule_outside_period")
	laterReplayInput := *pauseInput
	laterReplayInput.AuditEventID = saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID
	laterReplay, err := ss.ExamSitting().Pause(ctx, &laterReplayInput, pauseCommand)
	require.NoError(t, err)
	require.True(t, laterReplay.Value.ConsistentAndValid(), "Pause replay returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, laterReplay, fixture.examID, active.Value.Sitting.ID)
	require.True(t, laterReplay.Replayed)
	require.Equal(t, model.ExamSittingPaused, laterReplay.Value.Sitting.State)
	require.Equal(t, int64(3), laterReplay.Value.Sitting.Revision)
	currentAfterReplay, err := ss.ExamSitting().Get(ctx, fixture.examID, active.Value.Sitting.ID)
	require.NoError(t, err)
	require.True(t, currentAfterReplay.ConsistentAndValidWith(active.Value.Sitting.ID, fixture.examID), "Get returned a result inconsistent with its request")
	require.Equal(t, model.ExamSittingOpen, currentAfterReplay.Sitting.State)
	require.Equal(t, int64(5), currentAfterReplay.Sitting.Revision)

	closeAt := DatabaseNow(t, ss)
	closeAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	earlyFinalize, err := probe.FinalizeJob(active.Value.Sitting.ID, 6, closeAt)
	require.NoError(t, err)
	closing, err := ss.ExamSitting().EarlyClose(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: active.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 5,
		FinalizeJob: earlyFinalize, FinalizeDelay: probe.FinalizeDelay, PrivateReason: "end session early",
		ChangedAt: closeAt, AuditEventID: closeAudit.ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.close", "sitting-early-close", "sitting-early-close-command"))
	require.NoError(t, err)
	require.True(t, closing.Value.ConsistentAndValid(), "EarlyClose returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, closing, fixture.examID, active.Value.Sitting.ID)
	require.Equal(t, model.ExamSittingClosing, closing.Value.Sitting.State)
	require.Equal(t, model.ExamSittingReasonManagerClosed, closing.Value.Sitting.ReasonCode)
	queuedEarlyFinalize, err := ss.Job().Get(ctx, earlyFinalize.ID)
	require.NoError(t, err)
	require.Equal(t, closing.Value.Sitting.ClosingAt.Time.Add(probe.FinalizeDelay), queuedEarlyFinalize.AvailableAt)
	closingDue, err := ss.ExamSitting().ListLifecycleDue(ctx, store.ExamSittingLifecycleDueOptions{Limit: 201})
	require.NoError(t, err)
	foundClosing := false
	for _, item := range closingDue {
		if item.Value.Sitting.ID == closing.Value.Sitting.ID && item.Value.Sitting.State == model.ExamSittingClosing &&
			item.DueAt.Equal(closing.Value.Sitting.ClosingAt.Time) {
			foundClosing = true
		}
	}
	require.True(t, foundClosing, "ListLifecycleDue() omitted Closing recovery row: %#v", closingDue)

	recoveryFinalize, err := probe.FinalizeJob(closing.Value.Sitting.ID, closing.Value.Sitting.Revision, closing.Value.Sitting.ClosingAt.Time)
	require.NoError(t, err)
	recoveryAudit := saveExamSittingSystemAudit(t, ctx, ss, closing.Value.Sitting.ID, fixture.unitID)
	recovered, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: closing.Value.Sitting.ID,
		FinalizeJob: recoveryFinalize, FinalizeDelay: probe.FinalizeDelay,
		AuditEventID: recoveryAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.False(t, recovered.Changed)
	require.Equal(t, closing.Value.Sitting.Revision, recovered.Value.Sitting.Revision)
	stillQueued, err := ss.Job().Get(ctx, earlyFinalize.ID)
	require.NoError(t, err)
	require.Equal(t, model.JobStatusQueued, stillQueued.Status)
	require.Equal(t, queuedEarlyFinalize.AvailableAt, stillQueued.AvailableAt)
	_, err = ss.Job().Get(ctx, recoveryFinalize.ID)
	require.True(t, store.IsNotFound(err))
	closedAudit := saveExamSittingSystemAudit(t, ctx, ss, active.Value.Sitting.ID, fixture.unitID)
	closed, err := ss.ExamSitting().FinishSealing(ctx, &store.ExamSittingFinishSealing{SittingID: active.Value.Sitting.ID,
		AuditEventID: closedAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.True(t, closed.Value.ConsistentAndValid(), "FinishSealing returned a result inconsistent with its request")
	requireSittingLifecycleFor(t, closed, fixture.examID, active.Value.Sitting.ID)
	require.True(t, closed.Changed)
	require.Equal(t, model.ExamSittingClosed, closed.Value.Sitting.State)
	require.Equal(t, int64(7), closed.Value.Sitting.Revision)

	actions := probe.PrivateActions(t, ctx, active.Value.Sitting.ID)
	wantActions := []ExamSittingPrivateActionProbe{
		{ActionCode: "manager_paused", PrivateReason: "investigate candidate report", Revision: 3},
		{ActionCode: "manager_resumed", PrivateReason: "candidate may continue", Revision: 4},
		{ActionCode: "manager_extended", PrivateReason: "grant additional coding time", Revision: 5},
		{ActionCode: "manager_closed", PrivateReason: "end session early", Revision: 6},
	}
	require.Len(t, actions, len(wantActions))
	for index := range wantActions {
		require.Equal(t, wantActions[index], actions[index], "private action[%d]", index)
	}
	probe.AssertAppendOnly(t, ctx, active.Value.Sitting.ID)

	// Entirely elapsed schedules cancel without opening.
	elapsed := schedule("sitting-elapsed", fixture.class.ID, fixture.period.StartsAt.Add(8*time.Hour), fixture.period.StartsAt.Add(9*time.Hour))
	probe.SetSchedule(t, ctx, elapsed.Value.Sitting.ID, DatabaseNow(t, ss).Add(-2*time.Hour), DatabaseNow(t, ss).Add(-time.Hour))
	elapsedAudit := saveExamSittingSystemAudit(t, ctx, ss, elapsed.Value.Sitting.ID, fixture.unitID)
	elapsedResult, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: elapsed.Value.Sitting.ID,
		AuditEventID: elapsedAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, store.ExamSittingTransitionScheduleElapsed, elapsedResult.Transition)
	require.Equal(t, model.ExamSittingCanceled, elapsedResult.Value.Sitting.State)

	// Normal archival refuses scheduled dependencies. An already damaged
	// lineage still cancels safely at opening revalidation.
	invalidClass := saveClass(t, ctx, ss, fixture.levelID.String(), fixture.period.ID.String(), "sitting-lifecycle-invalid-class")
	invalid := schedule("sitting-invalid-structure", invalidClass.ID, fixture.period.StartsAt.Add(10*time.Hour), fixture.period.StartsAt.Add(11*time.Hour))
	_, err = ArchiveClass(ctx, ss, invalidClass.ID, DatabaseNow(t, ss))
	requireConflictConstraint(t, err, "class_has_active_dependents")
	probe.ForceArchiveClass(t, ctx, invalidClass.ID)
	probe.SetSchedule(t, ctx, invalid.Value.Sitting.ID, DatabaseNow(t, ss).Add(-time.Minute), DatabaseNow(t, ss).Add(time.Hour))
	invalidAudit := saveExamSittingSystemAudit(t, ctx, ss, invalid.Value.Sitting.ID, fixture.unitID)
	invalidResult, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: invalid.Value.Sitting.ID,
		AuditEventID: invalidAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, store.ExamSittingTransitionAcademicStructureInvalid, invalidResult.Transition)
	require.Equal(t, model.ExamSittingCanceled, invalidResult.Value.Sitting.State)

	// Deadline processing treats Paused exactly like Open and enqueues the
	// revision-keyed finalize occurrence in the same transaction.
	deadline := schedule("sitting-paused-deadline", fixture.class.ID, fixture.period.StartsAt.Add(12*time.Hour), fixture.period.StartsAt.Add(13*time.Hour))
	deadlineStart, deadlineEnd := DatabaseNow(t, ss).Add(-time.Minute), DatabaseNow(t, ss).Add(time.Hour)
	probe.SetSchedule(t, ctx, deadline.Value.Sitting.ID, deadlineStart, deadlineEnd)
	deadlineOpenAudit := saveExamSittingSystemAudit(t, ctx, ss, deadline.Value.Sitting.ID, fixture.unitID)
	deadlineOpen, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: deadline.Value.Sitting.ID,
		AuditEventID: deadlineOpenAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	deadlinePauseAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	deadlinePaused, err := ss.ExamSitting().Pause(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: deadline.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: deadlineOpen.Value.Sitting.Revision,
		PrivateReason: "pause through deadline", ChangedAt: DatabaseNow(t, ss), AuditEventID: deadlinePauseAudit.ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.pause", "sitting-deadline-pause", "sitting-deadline-pause-command"))
	require.NoError(t, err)
	pastDeadline := DatabaseNow(t, ss).Add(-time.Second)
	probe.SetSchedule(t, ctx, deadline.Value.Sitting.ID, deadlineStart, pastDeadline)
	_, err = ss.ExamSitting().Resume(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: deadline.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: deadlinePaused.Value.Sitting.Revision,
		PrivateReason: "too late", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.resume", "sitting-resume-after-deadline", "sitting-resume-after-deadline-command"))
	requireConflictConstraint(t, err, "exam_sitting_deadline_reached")
	_, err = ss.ExamSitting().Pause(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: deadline.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: deadlinePaused.Value.Sitting.Revision,
		PrivateReason: "wrong state", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.pause", "sitting-pause-after-deadline", "sitting-pause-after-deadline-command"))
	requireConflictConstraint(t, err, "exam_sitting_state")
	staleFinalizeAudit := saveExamSittingSystemAudit(t, ctx, ss, deadline.Value.Sitting.ID, fixture.unitID)
	staleFinalize, err := probe.FinalizeJob(deadline.Value.Sitting.ID, deadlineOpen.Value.Sitting.Revision+1, pastDeadline)
	require.NoError(t, err)
	_, err = ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: deadline.Value.Sitting.ID,
		FinalizeJob: staleFinalize, FinalizeDelay: probe.FinalizeDelay,
		AuditEventID: staleFinalizeAudit.ID, AuditAt: DatabaseNow(t, ss)})
	requireConflictConstraint(t, err, "exam_sitting_revision")
	afterStaleFinalize, err := ss.ExamSitting().Get(ctx, fixture.examID, deadline.Value.Sitting.ID)
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingPaused, afterStaleFinalize.Sitting.State)
	require.Equal(t, deadlinePaused.Value.Sitting.Revision, afterStaleFinalize.Sitting.Revision)
	deadlineAudit := saveExamSittingSystemAudit(t, ctx, ss, deadline.Value.Sitting.ID, fixture.unitID)
	deadlineFinalize, err := probe.FinalizeJob(deadline.Value.Sitting.ID, deadlinePaused.Value.Sitting.Revision+1, pastDeadline)
	require.NoError(t, err)
	deadlineClosing, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: deadline.Value.Sitting.ID,
		FinalizeJob: deadlineFinalize, FinalizeDelay: probe.FinalizeDelay,
		AuditEventID: deadlineAudit.ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, store.ExamSittingTransitionScheduledEndReached, deadlineClosing.Transition)
	require.Equal(t, model.ExamSittingClosing, deadlineClosing.Value.Sitting.State)
	require.Equal(t, model.ExamSittingReasonScheduledEndReached, deadlineClosing.Value.Sitting.ReasonCode)
	queuedDeadlineFinalize, err := ss.Job().Get(ctx, deadlineFinalize.ID)
	require.NoError(t, err)
	require.Equal(t, pastDeadline.Add(probe.FinalizeDelay), queuedDeadlineFinalize.AvailableAt)

	// Competing manager transitions share the sitting revision fence. Exactly
	// one commits, and the winner's returned value remains coherent with its own
	// transition even while the loser observes the later row.
	managerRace := schedule("sitting-manager-race", fixture.class.ID, fixture.period.StartsAt.Add(16*time.Hour), fixture.period.StartsAt.Add(17*time.Hour))
	managerRaceStart, managerRaceEnd := DatabaseNow(t, ss).Add(-time.Minute), DatabaseNow(t, ss).Add(time.Hour)
	probe.SetSchedule(t, ctx, managerRace.Value.Sitting.ID, managerRaceStart, managerRaceEnd)
	managerRaceOpen, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: managerRace.Value.Sitting.ID,
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, managerRace.Value.Sitting.ID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	raceRevision := managerRaceOpen.Value.Sitting.Revision
	raceCloseAt := DatabaseNow(t, ss)
	pauseRaceInput := &store.ExamSittingManagerTransition{ExamID: fixture.examID, SittingID: managerRace.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: raceRevision, PrivateReason: "concurrent pause", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)}
	closeRaceInput := &store.ExamSittingManagerTransition{ExamID: fixture.examID, SittingID: managerRace.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: raceRevision,
		FinalizeJob:   newExamSittingFinalizeJob(t, managerRace.Value.Sitting.ID, raceRevision+1, raceCloseAt),
		PrivateReason: "concurrent close", ChangedAt: raceCloseAt,
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)}
	type lifecycleRaceResult struct {
		value *store.ExamSittingLifecycleResult
		err   error
	}
	raceResults := make(chan lifecycleRaceResult, 2)
	go func() {
		value, raceErr := ss.ExamSitting().Pause(ctx, pauseRaceInput,
			examCommand(fixture.actor.ID, "exam.sitting.pause", "sitting-manager-race-pause", "sitting-manager-race-pause-command"))
		raceResults <- lifecycleRaceResult{value: value, err: raceErr}
	}()
	go func() {
		value, raceErr := ss.ExamSitting().EarlyClose(ctx, closeRaceInput,
			examCommand(fixture.actor.ID, "exam.sitting.close", "sitting-manager-race-close", "sitting-manager-race-close-command"))
		raceResults <- lifecycleRaceResult{value: value, err: raceErr}
	}()
	firstRace, secondRace := <-raceResults, <-raceResults
	require.NotEqual(t, secondRace.err == nil, firstRace.err == nil, "manager transition race results: first=%#v/%v second=%#v/%v", firstRace.value, firstRace.err, secondRace.value, secondRace.err)
	winner, loser := firstRace, secondRace
	if winner.err != nil {
		winner, loser = secondRace, firstRace
	}
	require.Equal(t, raceRevision+1, winner.value.Value.Sitting.Revision)
	require.False(t, winner.value.Transition == store.ExamSittingTransitionManagerPaused && winner.value.Value.Sitting.State != model.ExamSittingPaused)
	require.False(t, winner.value.Transition == store.ExamSittingTransitionManagerClosed && winner.value.Value.Sitting.State != model.ExamSittingClosing)
	var loserConflict *store.ErrConflict
	require.ErrorAs(t, loser.err, &loserConflict)
	require.False(t, loserConflict.Constraint != "exam_sitting_revision" && loserConflict.Constraint != "exam_sitting_state")

	// An archived exam may still be paused or closed when already live, but it
	// cannot be resumed or extended into further participation.
	archivedLive := schedule("sitting-archived-live", fixture.class.ID, fixture.period.StartsAt.Add(14*time.Hour), fixture.period.StartsAt.Add(15*time.Hour))
	archivedStart, archivedEnd := DatabaseNow(t, ss).Add(-time.Minute), DatabaseNow(t, ss).Add(time.Hour)
	probe.SetSchedule(t, ctx, archivedLive.Value.Sitting.ID, archivedStart, archivedEnd)
	archivedOpen, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: archivedLive.Value.Sitting.ID,
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, archivedLive.Value.Sitting.ID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	examBeforeArchive, err := ss.ExamAuthoring().Resolve(ctx, fixture.examID)
	require.NoError(t, err)
	_, err = ss.ExamAuthoring().Archive(ctx,
		newExamArchive(t, ctx, ss, fixture.examID, fixture.actor.ID, examBeforeArchive.Revision),
		examCommand(fixture.actor.ID, "exam.archive", "sitting-live-archive", "sitting-live-archive-command"))
	require.NoError(t, err)
	archivedPaused, err := ss.ExamSitting().Pause(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: archivedLive.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: archivedOpen.Value.Sitting.Revision,
		PrivateReason: "pause archived live Sitting", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.pause", "sitting-archived-pause", "sitting-archived-pause-command"))
	require.NoError(t, err)
	_, err = ss.ExamSitting().Resume(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: archivedLive.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: archivedPaused.Value.Sitting.Revision,
		PrivateReason: "resume archived Sitting", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.resume", "sitting-archived-resume", "sitting-archived-resume-command"))
	requireConflictConstraint(t, err, "exam_archived")
	archivedCloseAt := DatabaseNow(t, ss)
	archivedClosing, err := ss.ExamSitting().EarlyClose(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: archivedLive.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: archivedPaused.Value.Sitting.Revision,
		FinalizeJob:   newExamSittingFinalizeJob(t, archivedLive.Value.Sitting.ID, archivedPaused.Value.Sitting.Revision+1, archivedCloseAt),
		PrivateReason: "close archived live Sitting", ChangedAt: archivedCloseAt,
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.actor.ID, "exam.sitting.close", "sitting-archived-close", "sitting-archived-close-command"))
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingClosing, archivedClosing.Value.Sitting.State)
	require.Equal(t, model.ExamSittingReasonManagerClosed, archivedClosing.Value.Sitting.ReasonCode)
}

// TestExamSittingStoreSQLGuards characterizes PostgreSQL-backed aggregate
// guards whose ordering and DB-clock behavior are part of the contract.
func TestExamSittingStoreSQLGuards(t *testing.T, ss store.Store, probe ExamSittingSQLProbe) {
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)

	schedule := func(key string, actor model.UserID, revisionID model.ExamRevisionID, classID model.ClassID, start, end time.Time) (*store.ExamSittingCommandResult, error) {
		sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, revisionID, classID, start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
		require.NoError(t, err)
		openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
		return ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob, DeadlineJob: deadlineJob,
			Authority:    examAuthority(t, ctx, ss, fixture.examID, actor, model.ActionExamSittingCreate),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, actor, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
			Mail: newExamSittingMailFanout(t, actor, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)},
			examCommand(actor, "exam.sitting.schedule", key, key+"-command"))
	}
	requireScheduleConflict := func(key, constraint string, revisionID model.ExamRevisionID, classID model.ClassID, start, end time.Time) {
		t.Helper()
		_, err := schedule(key, fixture.actor.ID, revisionID, classID, start, end)
		requireConflictConstraint(t, err, constraint)
	}

	// A class in another academic unit of the same institution still does not
	// belong to the exam's exact ownership scope.
	foreignUnit := saveAcademicUnit(t, ctx, ss, fixture.institutionID.String(), "", "sitting-foreign-unit")
	foreignProgramme := saveProgramme(t, ctx, ss, foreignUnit.ID.String(), "sitting-foreign-programme")
	foreignLevel := saveProgrammeLevel(t, ctx, ss, foreignProgramme.ID.String(), "sitting-foreign-level")
	foreignClass := saveClass(t, ctx, ss, foreignLevel.ID.String(), fixture.period.ID.String(), "sitting-foreign-class")
	requireScheduleConflict("sitting-foreign-au", "exam_sitting_class_lineage", fixture.revisionID, foreignClass.ID,
		fixture.period.StartsAt.Add(time.Hour), fixture.period.StartsAt.Add(2*time.Hour))

	archivedClass := saveClass(t, ctx, ss, fixture.levelID.String(), fixture.period.ID.String(), "sitting-archived-class")
	_, err := ArchiveClass(ctx, ss, archivedClass.ID, DatabaseNow(t, ss))
	require.NoError(t, err)
	requireScheduleConflict("sitting-archived-class", "exam_sitting_class_lineage", fixture.revisionID, archivedClass.ID,
		fixture.period.StartsAt.Add(3*time.Hour), fixture.period.StartsAt.Add(4*time.Hour))

	require.NotNil(t, probe.ArchiveProgrammeLevel, "ArchiveProgrammeLevel probe is required")
	ancestorProgramme := saveProgramme(t, ctx, ss, fixture.unitID.String(), "sitting-archived-ancestor-programme")
	ancestorLevel := saveProgrammeLevel(t, ctx, ss, ancestorProgramme.ID.String(), "sitting-archived-ancestor-level")
	ancestorClass := saveClass(t, ctx, ss, ancestorLevel.ID.String(), fixture.period.ID.String(), "sitting-archived-ancestor-class")
	probe.ArchiveProgrammeLevel(t, ctx, ancestorLevel.ID)
	requireScheduleConflict("sitting-archived-ancestor", "exam_sitting_class_lineage", fixture.revisionID, ancestorClass.ID,
		fixture.period.StartsAt.Add(5*time.Hour), fixture.period.StartsAt.Add(6*time.Hour))

	// Academic period containment is inclusive at both outer boundaries while
	// the sitting interval itself remains nonempty and half-open.
	boundary, err := schedule("sitting-period-boundaries", fixture.actor.ID, fixture.revisionID, fixture.class.ID,
		fixture.period.StartsAt, fixture.period.EndsAt)
	require.NoError(t, err)
	require.Equal(t, fixture.period.StartsAt, boundary.Value.Sitting.ScheduledStartAt)
	require.Equal(t, fixture.period.EndsAt, boundary.Value.Sitting.ScheduledEndAt)
	requireScheduleConflict("sitting-before-period", "exam_sitting_period_containment", fixture.revisionID, fixture.class.ID,
		fixture.period.StartsAt.Add(-time.Hour), fixture.period.StartsAt.Add(time.Hour))
	requireScheduleConflict("sitting-after-period", "exam_sitting_period_containment", fixture.revisionID, fixture.class.ID,
		fixture.period.EndsAt.Add(-time.Hour), fixture.period.EndsAt.Add(time.Hour))

	// Use a currently active period to isolate the database-clock fence from
	// containment. A client-side "now" is necessarily equal to or behind the
	// statement timestamp by the time the locked SQL guard executes.
	now := DatabaseNow(t, ss)
	currentPeriod := saveAcademicPeriod(t, ctx, ss, fixture.institutionID.String(), "sitting-current-period",
		model.MillisFromTime(now.Add(-24*time.Hour)))
	currentClass := saveClass(t, ctx, ss, fixture.levelID.String(), currentPeriod.ID.String(), "sitting-current-class")
	requireScheduleConflict("sitting-past-start", "exam_sitting_not_future", fixture.revisionID, currentClass.ID,
		now.Add(-time.Minute), now.Add(time.Hour))
	equalNow := DatabaseNow(t, ss)
	requireScheduleConflict("sitting-equal-now-start", "exam_sitting_not_future", fixture.revisionID, currentClass.ID,
		equalNow, equalNow.Add(time.Hour))

	// Manager eligibility is rechecked inside the scheduling transaction.
	removedManager := saveUser(t, ctx, ss)
	_, err = seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{AcademicUnitID: fixture.unitID,
		UserID: removedManager.ID, StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
	require.NoError(t, err)
	exam, err := ss.ExamAuthoring().Resolve(ctx, fixture.examID)
	require.NoError(t, err)
	addManager := newExamManagerMutation(t, ctx, ss, fixture.examID, fixture.actor.ID, removedManager.ID, exam.Revision, false)
	addManager.Notices = examManagerMailNotices(t, DatabaseNow(t, ss),
		examManagerMailRecipient{userID: removedManager.ID, key: model.MailTemplateExamManagerAdded})
	added, err := ss.ExamAuthoring().AddManager(ctx, addManager,
		examCommand(fixture.actor.ID, "exam.manager.add", "sitting-manager-add", "sitting-manager-add-command"))
	require.NoError(t, err)
	removeManager := newExamManagerMutation(t, ctx, ss, fixture.examID, fixture.actor.ID, removedManager.ID, added.Exam.Revision, false)
	removeManager.Notices = examManagerMailNotices(t, DatabaseNow(t, ss),
		examManagerMailRecipient{userID: removedManager.ID, key: model.MailTemplateExamManagerRemoved})
	_, err = ss.ExamAuthoring().RemoveManager(ctx, removeManager,
		examCommand(fixture.actor.ID, "exam.manager.remove", "sitting-manager-remove", "sitting-manager-remove-command"))
	require.NoError(t, err)
	_, err = schedule("sitting-removed-manager", removedManager.ID, fixture.revisionID, fixture.class.ID,
		fixture.period.StartsAt.Add(7*time.Hour), fixture.period.StartsAt.Add(8*time.Hour))
	requireCommandAuthorityRefused(t, err)

	// Once both aggregate rows are locked, stale revision and current state
	// precede validation of the proposed foreign selection.
	precedence, err := schedule("sitting-precedence", fixture.actor.ID, fixture.revisionID, fixture.class.ID,
		fixture.period.StartsAt.Add(9*time.Hour), fixture.period.StartsAt.Add(10*time.Hour))
	require.NoError(t, err)
	_, err = ss.ExamSitting().Cancel(ctx, &store.ExamSittingCancellation{ExamID: fixture.examID, SittingID: precedence.Value.Sitting.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: 1, PrivateReason: "precedence",
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailCanceled, model.MailTemplateExamSittingCanceled)},
		examCommand(fixture.actor.ID, "exam.sitting.cancel", "sitting-precedence-cancel", "sitting-precedence-cancel-command"))
	require.NoError(t, err)
	invalidUpdate := func(expected int64, key string) error {
		openJob, deadlineJob := newExamSittingLifecycleJobs(t, precedence.Value.Sitting.ID, expected+1,
			fixture.period.StartsAt.Add(11*time.Hour), fixture.period.StartsAt.Add(12*time.Hour))
		_, updateErr := ss.ExamSitting().UpdateSchedule(ctx, &store.ExamSittingScheduleUpdate{ExamID: fixture.examID,
			SittingID: precedence.Value.Sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage), ExpectedRevision: expected,
			ExamRevisionID: fixture.revisionID, ClassID: foreignClass.ID, ScheduledStartAt: fixture.period.StartsAt.Add(11 * time.Hour),
			ScheduledEndAt: fixture.period.StartsAt.Add(12 * time.Hour), OpenJob: openJob, DeadlineJob: deadlineJob,
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
			Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailRescheduled, model.MailTemplateExamSittingRescheduled)},
			examCommand(fixture.actor.ID, "exam.sitting.schedule.update", key, key+"-command"))
		return updateErr
	}
	requireConflictConstraint(t, invalidUpdate(1, "sitting-precedence-stale"), "exam_sitting_revision")
	requireConflictConstraint(t, invalidUpdate(2, "sitting-precedence-state"), "exam_sitting_state")

	// Competing mutations serialize on exam then sitting. Exactly one commits;
	// the loser observes the advanced optimistic revision (or lifecycle state).
	race, err := schedule("sitting-race", fixture.actor.ID, fixture.revisionID, fixture.class.ID,
		fixture.period.StartsAt.Add(13*time.Hour), fixture.period.StartsAt.Add(14*time.Hour))
	require.NoError(t, err)
	updateAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	cancelAudit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	raceOpenJob, raceDeadlineJob := newExamSittingLifecycleJobs(t, race.Value.Sitting.ID, 2,
		fixture.period.StartsAt.Add(15*time.Hour), fixture.period.StartsAt.Add(16*time.Hour))
	rescheduledMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailRescheduled, model.MailTemplateExamSittingRescheduled)
	canceledMail := newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailCanceled, model.MailTemplateExamSittingCanceled)
	auditAt := DatabaseNow(t, ss)
	authority := examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingManage)
	var updateErr, cancelErr error
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		_, updateErr = ss.ExamSitting().UpdateSchedule(ctx, &store.ExamSittingScheduleUpdate{ExamID: fixture.examID,
			SittingID: race.Value.Sitting.ID, Authority: authority, ExpectedRevision: 1,
			ExamRevisionID: fixture.revisionID, ClassID: fixture.class.ID, ScheduledStartAt: fixture.period.StartsAt.Add(15 * time.Hour),
			ScheduledEndAt: fixture.period.StartsAt.Add(16 * time.Hour), OpenJob: raceOpenJob, DeadlineJob: raceDeadlineJob,
			AuditEventID: updateAudit.ID, AuditAt: auditAt,
			Mail: rescheduledMail},
			examCommand(fixture.actor.ID, "exam.sitting.schedule.update", "sitting-race-update", "sitting-race-update-command"))
	}()
	go func() {
		defer wait.Done()
		_, cancelErr = ss.ExamSitting().Cancel(ctx, &store.ExamSittingCancellation{ExamID: fixture.examID,
			SittingID: race.Value.Sitting.ID, Authority: authority, ExpectedRevision: 1,
			PrivateReason: "race", AuditEventID: cancelAudit.ID, AuditAt: auditAt,
			Mail: canceledMail},
			examCommand(fixture.actor.ID, "exam.sitting.cancel", "sitting-race-cancel", "sitting-race-cancel-command"))
	}()
	wait.Wait()
	require.NotEqual(t, cancelErr == nil, updateErr == nil, "race update error=%v cancel error=%v; want exactly one winner", updateErr, cancelErr)
	loser := updateErr
	if loser == nil {
		loser = cancelErr
	}
	var conflict *store.ErrConflict
	require.ErrorAs(t, loser, &conflict)
	require.False(t, conflict.Constraint != "exam_sitting_revision" && conflict.Constraint != "exam_sitting_state")
}

type examSittingFixture struct {
	actor         *model.User
	institutionID model.InstitutionID
	unitID        model.AcademicUnitID
	levelID       model.ProgrammeLevelID
	examID        model.ExamID
	revisionID    model.ExamRevisionID
	class         *model.Class
	period        *model.AcademicPeriod
}

func newExamSittingFixture(t *testing.T, ctx context.Context, ss store.Store) examSittingFixture {
	return newExamSittingFixtureWithCapacity(t, ctx, ss, model.ExamCapacityPolicy{})
}

func newExamSittingFixtureWithCapacity(t *testing.T, ctx context.Context, ss store.Store, capacity model.ExamCapacityPolicy) examSittingFixture {
	t.Helper()
	return newExamSittingFixtureWithActor(t, ctx, ss, capacity, nil)
}

func newExamSittingFixtureWithActor(t *testing.T, ctx context.Context, ss store.Store, capacity model.ExamCapacityPolicy, actor *model.User) examSittingFixture {
	t.Helper()
	savedClass := saveClassFixture(t, ctx, ss)
	if !capacity.IsZero() {
		institution, err := ss.Institution().GetSingleton(ctx)
		require.NoError(t, err)
		institution.ExamCapacity = capacity
		_, err = UpdateInstitution(ctx, ss, institution)
		require.NoError(t, err)
	}
	class := saveClass(t, ctx, ss, savedClass.level.ID.String(), savedClass.period.ID.String(), "sitting-class")
	if actor == nil {
		actor = saveUser(t, ctx, ss)
	}
	created := createCatalogExam(t, ctx, ss, savedClass.programme.AcademicUnitID, actor.ID, DatabaseNow(t, ss), "sitting-exam")
	publication := examRevisionPublication(t, ctx, ss, created.Value.Exam.ID, actor.ID, savedClass.programme.AcademicUnitID, 1)
	published, err := ss.ExamRevision().Publish(ctx, publication, examCommand(actor.ID, "exam.revision.publish", "sitting-revision", "sitting-revision-command"))
	require.NoError(t, err)
	return examSittingFixture{actor: actor, institutionID: savedClass.institution.ID, unitID: savedClass.programme.AcademicUnitID,
		levelID: savedClass.level.ID, examID: created.Value.Exam.ID,
		revisionID: published.Revision.ID, class: class, period: savedClass.period}
}

func saveExamSittingAudit(t *testing.T, ctx context.Context, ss store.Store, actor model.UserID, exam model.ExamID, unit model.AcademicUnitID) *model.AuditEvent {
	t.Helper()
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: actor, Action: "exam.sitting.manage",
		Resource: model.Resource{Type: model.ResourceExam, ID: exam.String()}, ScopeType: model.RoleScopeAcademicUnit,
		ScopeID: unit.String(), Status: model.AuditStatusAttempt, NodeID: "test-node"})
	require.NoError(t, err)
	return audit
}

func saveExamSittingSystemAudit(t *testing.T, ctx context.Context, ss store.Store, sitting model.ExamSittingID, unit model.AcademicUnitID) *model.AuditEvent {
	t.Helper()
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{Action: string(model.ActionExamSittingManage),
		Resource: model.Resource{Type: model.ResourceExamSitting, ID: sitting.String()}, ScopeType: model.RoleScopeAcademicUnit,
		ScopeID: unit.String(), Status: model.AuditStatusAttempt, NodeID: "test-node"})
	require.NoError(t, err)
	return audit
}

func newExamSittingLifecycleJobs(t *testing.T, sittingID model.ExamSittingID, revision int64, startAt, endAt time.Time) (*model.Job, *model.Job) {
	t.Helper()
	command, err := model.EncodeExamSittingLifecycleCommand(model.ExamSittingLifecycleCommand{ExamSittingID: sittingID})
	require.NoError(t, err)
	createdAt := model.NowUTC()
	newJob := func(phase model.ExamSittingLifecycleJobPhase, availableAt time.Time) *model.Job {
		key, keyErr := model.ExamSittingLifecycleDedupeKey(sittingID, phase, revision)
		require.NoError(t, keyErr)
		job, jobErr := model.NewJobWithDedupePolicy(model.NewJobID(), model.JobTypeExamSittingLifecycle, command,
			key, model.JobDedupeActive, createdAt, availableAt, 8)
		require.NoError(t, jobErr)
		return job
	}
	return newJob(model.ExamSittingLifecycleJobOpen, startAt), newJob(model.ExamSittingLifecycleJobDeadline, endAt)
}

func newExamSittingMailFanout(t *testing.T, actorID model.UserID, change store.ExamSittingMailChangeKind,
	templateKey model.MailTemplateKey,
) *store.ExamSittingMailFanout {
	t.Helper()
	at := model.NowUTC().Add(-2 * time.Hour)
	occurrenceID := model.NewMailOccurrenceID()
	occurrence := &model.MailOccurrence{ID: occurrenceID, Kind: model.MailOccurrenceSittingSchedule,
		TemplateKey: templateKey, ActorUserID: actorID, CreatedAt: at}
	bundle := &model.MailFanoutBundle{ID: occurrenceID,
		EncryptedPayload: []byte(`{"key_id":"11111111111111111111111111111111","version":1,"nonce":"n","ciphertext":"c"}`),
		CreatedAt:        at, Revision: 1}
	command, err := model.EncodeSittingMailExpansionCommand(model.SittingMailExpansionCommand{OccurrenceID: occurrenceID})
	require.NoError(t, err)
	dedupe, err := model.SittingMailExpansionDedupeKey(occurrenceID)
	require.NoError(t, err)
	job, err := model.NewJobWithDedupePolicy(model.NewJobID(), model.JobTypeMailExpandSitting, command, dedupe,
		model.JobDedupePermanent, at, at, model.MailMaximumAttempts)
	require.NoError(t, err)
	return &store.ExamSittingMailFanout{Occurrence: occurrence, Bundle: bundle, ExpansionJob: job,
		ChangeKind: change, DeliveryLifetime: 72 * time.Hour}
}

func newDisabledExamSittingMailFanout(t *testing.T, actorID model.UserID, change store.ExamSittingMailChangeKind,
	templateKey model.MailTemplateKey,
) *store.ExamSittingMailFanout {
	t.Helper()
	prepared := newExamSittingMailFanout(t, actorID, change, templateKey)
	canceled, err := prepared.ExpansionJob.RequestCancellation(prepared.ExpansionJob.CreatedAt)
	require.NoError(t, err)
	prepared.Bundle = nil
	prepared.ExpansionJob = canceled
	return prepared
}

func newExamSittingMailDelivery(t *testing.T, fanout *store.ExamSittingMailFanoutSnapshot, user *model.User,
	templateKey model.MailTemplateKey,
) (*model.MailDelivery, *model.Job) {
	t.Helper()
	deliveryID, jobID := model.NewMailDeliveryID(), model.NewJobID()
	command, err := model.EncodeMailDeliveryCommand(model.MailDeliveryCommand{DeliveryID: deliveryID})
	require.NoError(t, err)
	job, err := model.NewJob(jobID, model.JobTypeMailDeliver, command, deliveryID.String(),
		fanout.Occurrence.CreatedAt, fanout.Occurrence.CreatedAt, model.MailMaximumAttempts)
	require.NoError(t, err)
	delivery := &model.MailDelivery{ID: deliveryID, OccurrenceID: fanout.Occurrence.ID, JobID: jobID,
		TargetUserID: user.ID, TemplateKey: templateKey, TemplateDigest: strings.Repeat("a", 64),
		MaskedRecipient: "***@example.edu", State: model.MailDeliveryQueued,
		CreatedAt: fanout.Occurrence.CreatedAt, UpdatedAt: fanout.Occurrence.CreatedAt, MessageDate: fanout.Occurrence.CreatedAt,
		Deadline: fanout.Deadline, MessageID: "<" + deliveryID.String() + "@example.edu>",
		EncryptedPayload: []byte(`{"key_id":"11111111111111111111111111111111","version":1,"nonce":"n","ciphertext":"c"}`), Revision: 1}
	require.NoError(t, delivery.Validate())
	return delivery, job
}

func newExamSittingFinalizeJob(t *testing.T, sittingID model.ExamSittingID, revision int64, availableAt time.Time) *model.Job {
	t.Helper()
	command, err := model.EncodeExamSittingLifecycleCommand(model.ExamSittingLifecycleCommand{ExamSittingID: sittingID})
	require.NoError(t, err)
	key, err := model.ExamSittingLifecycleDedupeKey(sittingID, model.ExamSittingLifecycleJobFinalize, revision)
	require.NoError(t, err)
	job, err := model.NewJobWithDedupePolicy(model.NewJobID(), model.JobTypeExamSittingSealing, command, key,
		model.JobDedupeActive, model.NowUTC(), availableAt, 8)
	require.NoError(t, err)
	return job
}

// requireSittingCommandFor asserts what the application no longer re-checks
// on a sitting command result: it carries its snapshot and names the
// commanded exam and sitting.
func requireSittingCommandFor(t *testing.T, result *store.ExamSittingCommandResult, examID model.ExamID, sittingID model.ExamSittingID) {
	t.Helper()
	require.NotNil(t, result)
	require.NotNil(t, result.Value)
	require.NotNil(t, result.Value.Sitting)
	require.Equal(t, examID, result.Value.Sitting.ExamID)
	require.Equal(t, sittingID, result.Value.Sitting.ID)
}

// requireSittingLifecycleFor asserts what the application no longer re-checks
// on a sitting lifecycle result: it carries its snapshot, names the commanded
// exam and sitting, and a change names a known transition.
func requireSittingLifecycleFor(t *testing.T, result *store.ExamSittingLifecycleResult, examID model.ExamID, sittingID model.ExamSittingID) {
	t.Helper()
	require.NotNil(t, result)
	require.NotNil(t, result.Value)
	require.NotNil(t, result.Value.Sitting)
	require.Equal(t, examID, result.Value.Sitting.ExamID)
	require.Equal(t, sittingID, result.Value.Sitting.ID)
	if result.Changed {
		require.Contains(t, []store.ExamSittingLifecycleTransitionCode{
			store.ExamSittingTransitionOpened,
			store.ExamSittingTransitionManagerPaused,
			store.ExamSittingTransitionManagerResumed,
			store.ExamSittingTransitionManagerExtended,
			store.ExamSittingTransitionManagerClosed,
			store.ExamSittingTransitionAcademicStructureInvalid,
			store.ExamSittingTransitionScheduleElapsed,
			store.ExamSittingTransitionScheduledEndReached,
			store.ExamSittingTransitionClosedNoAttempts,
			store.ExamSittingTransitionSealingCompleted,
		}, result.Transition)
	}
}

// ScheduledExamSitting is a scheduled sitting and where it sits, for a test
// outside this package that authorizes against one.
type ScheduledExamSitting struct {
	SittingID      model.ExamSittingID
	InstitutionID  model.InstitutionID
	AcademicUnitID model.AcademicUnitID
}

// ScheduleExamSittingFixture schedules a sitting of a new exam for a new
// class, seeding the institution the fixture needs.
func ScheduleExamSittingFixture(t *testing.T, ss store.Store) ScheduledExamSitting {
	t.Helper()
	ctx := context.Background()
	fixture := newExamSittingFixture(t, ctx, ss)
	start := fixture.period.StartsAt.Add(time.Hour)
	end := start.Add(2 * time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), fixture.examID, fixture.revisionID, fixture.class.ID, start, end, model.ExamSittingJoinWindow{}, DatabaseNow(t, ss))
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
	audit := saveExamSittingAudit(t, ctx, ss, fixture.actor.ID, fixture.examID, fixture.unitID)
	_, err = ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob, DeadlineJob: deadlineJob, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.actor.ID, model.ActionExamSittingCreate),
		AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, fixture.actor.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)},
		examCommand(fixture.actor.ID, "exam.sitting.schedule", "sitting-fixture", "sitting-fixture-"+model.NewID()))
	require.NoError(t, err)
	return ScheduledExamSitting{SittingID: sitting.ID, InstitutionID: fixture.institutionID, AcademicUnitID: fixture.unitID}
}
