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
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// RetentionSQLProbe changes only fixture dates or observes database guards.
// Production transitions always use the authoritative database clock.
type RetentionSQLProbe struct {
	AgeCompletion               func(*testing.T, context.Context, model.ExamSittingID)
	ExpireGrace                 func(*testing.T, context.Context, model.SubmissionID)
	AssertStaleReceiptConflict  func(*testing.T, context.Context, model.SubmissionID)
	AssertPrivateContentRemoved func(*testing.T, context.Context, model.SubmissionID)
	ConcurrentPeer              store.RetentionStore
}

func TestRetentionStore(t *testing.T, ss store.Store, probe RetentionSQLProbe) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	f, subID, objectID, sealInput, sealKey := newRetentionFixture(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{Name: model.SystemAdministratorRoleName, DisplayName: "System Administrator", Permissions: model.AllActions(), BuiltIn: true})
	require.NoError(t, err)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: f.manager.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution, ScopeID: f.institutionID.String(), StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
	require.NoError(t, err)
	_, err = seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{UserID: f.manager.ID, AcademicUnitID: f.unitID, StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
	require.NoError(t, err)
	principal := saveRecordsPrincipal(t, ctx, ss, f.manager.ID, true)
	scope := model.RetentionHoldScope{ExamID: f.examID, SittingID: f.sitting.ID, SubmissionID: subID}
	closeRecordsSitting(t, ctx, ss, &f)
	waiver := &store.ExamRecordsReviewWaiver{ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionExamRecordsComplete), ReasonCode: "review_not_required", PrivateReason: "Private waiver that must expire."}
	_, err = ss.ExamRecords().WaiveReview(ctx, waiver, examCommand(f.manager.ID, store.ExamRecordsWaiveReviewOperation, "retention-waiver", "retention-waiver"))
	require.NoError(t, err)
	completeScope := scope
	completeScope.SubmissionID = ""
	_, err = ss.ExamRecords().CompleteRecords(ctx, &store.ExamRecordsCompletion{ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, completeScope, principal, model.ActionExamRecordsComplete), ExpectedRevision: 1}, examCommand(f.manager.ID, store.ExamRecordsCompleteOperation, "retention-complete", "retention-complete"))
	require.NoError(t, err)
	control, err := ss.Retention().GetControl(ctx)
	require.NoError(t, err)
	require.Equal(t, model.RetentionControlDisabled, control.State, "new policy enabled cleanup")
	policy, err := ss.RetentionPolicy().Get(ctx)
	require.NoError(t, err)
	settings := model.RetentionPolicySettings{SubmissionRetentionDays: 1, IntegrityRetentionDays: 1, AuditRetentionDays: 1, ExportRetentionDays: 1, DeletionGraceDays: 1}
	replace := func(key string) {
		input := &store.RetentionPolicyReplacement{RetentionMutation: store.RetentionMutation{Principal: principal, RecentAuthenticationTTL: time.Hour}, ExpectedRevision: policy.Revision, Settings: settings}
		prepareRetentionPolicyAttempt(t, ctx, ss, f.institutionID, input)
		result, retentionErr := ss.RetentionPolicy().Replace(ctx, input, retentionPolicyCommand(f.manager.ID, key))
		require.NoError(t, retentionErr)
		policy = result.Policy
	}
	replace("retention-initial")
	mutation := func(action model.Action) store.RetentionMutation {
		a, auditErr := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: principal.UserID, SessionID: principal.SessionID, Action: string(action), Resource: model.Resource{Type: model.ResourceInstitution, ID: f.institutionID.String()}, ScopeType: model.RoleScopeInstitution, ScopeID: f.institutionID.String(), Status: model.AuditStatusAttempt, NodeID: "retention-test"})
		require.NoError(t, auditErr)
		return store.RetentionMutation{Principal: principal, AuditEventID: a.ID, AuditAt: DatabaseNow(t, ss), RecentAuthenticationTTL: 10 * time.Minute}
	}
	preview := func(key string) *model.RetentionPreview {
		p, retentionErr := ss.Retention().CreatePreview(ctx, &store.RetentionPreviewCreation{RetentionMutation: mutation(model.ActionRetentionPolicyView), PreviewID: model.NewRetentionPreviewID(), ExpectedPolicyRevision: policy.Revision}, examCommand(f.manager.ID, store.RetentionPreviewOperation, key, key))
		require.NoError(t, retentionErr)
		return p
	}
	before := preview("before-deadline")
	require.Equal(t, int64(0), before.Work.Eligible, "fresh completion was immediately eligible")
	require.Equal(t, int64(0), before.Integrity.Eligible, "fresh completion was immediately eligible")
	probe.AgeCompletion(t, ctx, f.sitting.ID)
	p := preview("eligible")
	require.Equal(t, int64(1), p.Work.Eligible)
	require.Equal(t, int64(1), p.Integrity.Eligible)
	require.Equal(t, int64(1), p.Work.EligibleExams, "the eligible record's Exam is counted once")
	require.False(t, p.Proposed)

	// A proposed policy counts the same records under unsaved settings and
	// can never approve cleanup.
	keepLonger := settings
	keepLonger.SubmissionRetentionDays, keepLonger.IntegrityRetentionDays = 3650, 3650
	proposedKey := examCommand(f.manager.ID, store.RetentionPreviewOperation, "proposed", "proposed")
	proposed, err := ss.Retention().CreatePreview(ctx, &store.RetentionPreviewCreation{RetentionMutation: mutation(model.ActionRetentionPolicyView),
		PreviewID: model.NewRetentionPreviewID(), ExpectedPolicyRevision: policy.Revision, Proposed: &keepLonger}, proposedKey)
	require.NoError(t, err)
	require.True(t, proposed.Proposed)
	require.Equal(t, int64(0), proposed.Work.Eligible, "the proposed settings keep the work longer")
	require.Equal(t, int64(0), proposed.Work.EligibleExams)
	stored, err := ss.Retention().GetPreview(ctx, proposed.ID)
	require.NoError(t, err)
	require.True(t, stored.Proposed)
	currentControl, err := ss.Retention().GetControl(ctx)
	require.NoError(t, err)
	_, err = ss.Retention().ChangeControl(ctx, &store.RetentionControlChange{RetentionMutation: mutation(model.ActionRetentionCleanupManage),
		ExpectedRevision: currentControl.Revision, ExpectedPolicyRevision: policy.Revision, State: model.RetentionControlEnabled, PreviewID: proposed.ID},
		examCommand(f.manager.ID, store.RetentionControlOperation, "proposed-enable", "proposed-enable"))
	require.True(t, store.IsConflict(err), "a proposed preview approved cleanup: %v", err)

	records, err := ss.Retention().ListRecords(ctx, store.RetentionRecordListOptions{Limit: 10})
	require.NoError(t, err)
	require.NotEmpty(t, records.Items)
	require.NotEmpty(t, records.ExamTitles[f.examID], "the records page names its Exams")
	summaries, err := ss.Retention().SummarizeRecordsByExam(ctx, store.RetentionExamSummaryOptions{Limit: 10})
	require.NoError(t, err)
	require.Len(t, summaries.Items, 1)
	require.Equal(t, f.examID, summaries.Items[0].ExamID)
	require.Equal(t, records.ExamTitles[f.examID], summaries.Items[0].Title)
	require.Equal(t, int64(1), summaries.Items[0].Work.Total)
	require.Equal(t, int64(1), summaries.Items[0].Work.Eligible)
	change := func(state model.RetentionControlState, key string) *model.RetentionControl {
		current, retentionErr := ss.Retention().GetControl(ctx)
		require.NoError(t, retentionErr)
		input := &store.RetentionControlChange{RetentionMutation: mutation(model.ActionRetentionCleanupManage), ExpectedRevision: current.Revision, ExpectedPolicyRevision: policy.Revision, State: state}
		if state == model.RetentionControlEnabled {
			input.PreviewID = preview(key + "-preview").ID
		}
		keyValue := examCommand(f.manager.ID, store.RetentionControlOperation, key, key)
		missing := *input
		missing.AuditEventID = model.NewAuditEventID()
		_, retentionErr = ss.Retention().ChangeControl(ctx, &missing, keyValue)
		require.Error(t, retentionErr, "control committed without critical audit")
		result, retentionErr := ss.Retention().ChangeControl(ctx, input, keyValue)
		require.NoError(t, retentionErr)
		input.RetentionMutation = mutation(model.ActionRetentionCleanupManage)
		replay, retentionErr := ss.Retention().ChangeControl(ctx, input, keyValue)
		require.NoError(t, retentionErr)
		require.True(t, replay.Replayed, "control retry reapplied mutation")
		require.Equal(t, result.Control.Revision, replay.Control.Revision, "control retry reapplied mutation")
		return result.Control
	}
	control = change(model.RetentionControlEnabled, "enable")
	storedPolicy, err := ss.RetentionPolicy().Get(ctx)
	require.NoError(t, err)
	require.True(t, control.Permits(storedPolicy), "approval projection disagrees")
	require.True(t, storedPolicy.AutomaticDeletionEnabled, "approval projection disagrees")
	reconcile := func(expected store.RetentionReconciliationResult) {
		a, auditErr := ss.Audit().Save(ctx, &model.AuditEvent{Action: string(model.ActionRetentionCleanupManage), Resource: model.Resource{Type: model.ResourceSubmission, ID: subID.String()}, ScopeType: model.RoleScopeInstitution, ScopeID: f.institutionID.String(), Status: model.AuditStatusAttempt, NodeID: "retention-job"})
		require.NoError(t, auditErr)
		result, auditErr := ss.Retention().ReconcileSubmission(ctx, &store.RetentionReconciliation{SubmissionID: subID, AuditEventID: a.ID, AuditAt: DatabaseNow(t, ss)})
		require.NoError(t, auditErr)
		require.NotNil(t, result, "reconcile")
		require.Equal(t, expected, *result, "reconcile")
	}
	reconcile(store.RetentionReconciliationResult{Scheduled: 2})
	reconcile(store.RetentionReconciliationResult{})
	probe.AssertStaleReceiptConflict(t, ctx, subID)

	notices, err := ss.Retention().ListNotices(ctx, principal.UserID, "", 100)
	require.NoError(t, err)
	require.Len(t, notices, 2, "manager/operator notices")
	revision, err := ss.ExamRevision().GetSummary(ctx, f.sitting.ExamID, f.sitting.ExamRevisionID)
	require.NoError(t, err)
	require.True(t, revision.ConsistentWith(f.sitting.ExamRevisionID, f.sitting.ExamID), "GetSummary returned a result inconsistent with its request")
	for _, n := range notices {
		require.Equal(t, revision.Title, n.ExamTitle, "notice exam title")
		require.True(t, f.sitting.ScheduledStartAt.Equal(n.SittingStartAt), "notice sitting start = %s", n.SittingStartAt)
		require.True(t, f.sitting.ScheduledEndAt.Equal(n.SittingEndAt), "notice sitting end = %s", n.SittingEndAt)
	}
	candidateNotices, err := ss.Retention().ListNotices(ctx, f.candidate.ID, "", 100)
	require.NoError(t, err)
	require.Empty(t, candidateNotices, "candidate notices enabled by default")
	var queuedNotice model.RetentionNotice
	for _, n := range notices {
		if n.Category == model.RetentionCategoryWork {
			queuedNotice = n
		} else {
			require.NoError(t, ss.Retention().CompleteNotice(ctx, &store.RetentionNoticeMail{RetirementID: n.RetirementID, RecipientUserID: principal.UserID, FailureCode: "mail.preparation_unavailable"}))
		}
	}
	occurrence, delivery, mailJob := userTokenMailFixture(t, principal.UserID, model.NewMailOccurrenceID(), model.MailOccurrenceExamManagement, model.MailTemplateExamRetentionScheduled, model.JobTypeMailDeliver, DatabaseNow(t, ss), queuedNotice.RetireAfter)
	prepareNotice := &store.RetentionNoticeMail{RetirementID: queuedNotice.RetirementID, RecipientUserID: principal.UserID, Mail: &store.PreparedMail{Occurrence: occurrence, Delivery: delivery, Job: mailJob}}
	wrong := *prepareNotice
	wrong.RecipientUserID = f.candidate.ID
	require.True(t, store.IsNotFound(ss.Retention().CompleteNotice(ctx, &wrong)), "unselected recipient accepted")
	require.NoError(t, ss.Retention().CompleteNotice(ctx, prepareNotice))
	// A retry with a freshly prepared delivery still keeps the first delivery.
	otherOccurrence, otherDelivery, otherJob := userTokenMailFixture(t, principal.UserID, model.NewMailOccurrenceID(), model.MailOccurrenceExamManagement, model.MailTemplateExamRetentionScheduled, model.JobTypeMailDeliver, DatabaseNow(t, ss), queuedNotice.RetireAfter)
	retryNotice := *prepareNotice
	retryNotice.Mail = &store.PreparedMail{Occurrence: otherOccurrence, Delivery: otherDelivery, Job: otherJob}
	require.NoError(t, ss.Retention().CompleteNotice(ctx, &retryNotice))
	_, err = ss.Mail().GetDelivery(ctx, otherDelivery.ID)
	require.True(t, store.IsNotFound(err), "notice retry created duplicate delivery")
	notices, err = ss.Retention().ListNotices(ctx, principal.UserID, "", 100)
	require.NoError(t, err)
	for _, n := range notices {
		if n.Category == model.RetentionCategoryIntegrity {
			require.Equal(t, "failed", n.DeliveryState, "delivery preparation failure not visible")
			require.Equal(t, "mail.preparation_unavailable", n.DeliveryErrorCode, "delivery preparation failure not visible")
		}
	}
	page, err := ss.Retention().ListRecords(ctx, store.RetentionRecordListOptions{Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 4)
	require.Equal(t, int64(1), page.Items[0].Record.SharedPublishedObjects)
	require.NotNil(t, page.Items[0].Retirement)
	firstRetirement := page.Items[0].Retirement.ID
	hold, err := ss.ExamRecords().CreateHold(ctx, &store.ExamRecordsHoldCreation{ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionExamRecordsHold), HoldID: model.NewRetentionHoldID(), ReasonCode: "records_review", PrivateReason: "Preserve while checking."}, examCommand(f.manager.ID, store.ExamRecordsCreateHoldOperation, "hold-during-grace", "hold-during-grace"))
	require.NoError(t, err)

	staleDelivery, err := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, model.MailDeliverySuppressed, staleDelivery.State, "held retirement sent a stale notice")
	require.Equal(t, model.MailDeliveryObsoleteCode, staleDelivery.PublicFailureCode, "held retirement sent a stale notice")
	notices, err = ss.Retention().ListNotices(ctx, principal.UserID, "", 100)
	require.NoError(t, err)
	for _, n := range notices {
		require.True(t, n.CanceledAt.Valid, "hold left notice date active")
		require.Equal(t, model.RetentionRetirementCanceled, n.State, "hold left notice date active")
	}
	page, err = ss.Retention().ListRecords(ctx, store.RetentionRecordListOptions{Limit: 1})
	require.NoError(t, err)
	for _, item := range page.Items {
		require.Nil(t, item.Retirement, "hold left a pending retirement")
		require.Equal(t, model.RetentionBlockerHold, item.Eligibility.Blocker, "hold left a pending retirement")
	}
	reconcile(store.RetentionReconciliationResult{})
	release := &store.ExamRecordsHoldRelease{ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionRetentionHoldRelease), HoldID: hold.Hold.ID, ExpectedRevision: hold.Hold.Revision, ReasonCode: "case_closed", PrivateReason: "Preservation review is finished.", RecentAuthenticationTTL: 10 * time.Minute}
	_, err = ss.ExamRecords().ReleaseHold(ctx, release, examCommand(f.manager.ID, store.ExamRecordsReleaseHoldOperation, "release-hold", "release-hold"))
	require.NoError(t, err)
	reconcile(store.RetentionReconciliationResult{Scheduled: 2})
	page, err = ss.Retention().ListRecords(ctx, store.RetentionRecordListOptions{Limit: 1})
	require.NoError(t, err)
	require.NotEqual(t, firstRetirement, page.Items[0].Retirement.ID, "released hold reused old grace")
	// Bulk suppression keeps the notice projection in step with its delivery.
	notices, err = ss.Retention().ListNotices(ctx, principal.UserID, "", 100)
	require.NoError(t, err)
	var pendingNotice *model.RetentionNotice
	for index := range notices {
		if notices[index].DeliveryState == "pending" && !notices[index].CanceledAt.Valid {
			pendingNotice = &notices[index]
			break
		}
	}
	require.NotNil(t, pendingNotice, "rescheduled grace has no pending notice")
	bulkOccurrence, bulkDelivery, bulkJob := userTokenMailFixture(t, principal.UserID, model.NewMailOccurrenceID(), model.MailOccurrenceExamManagement, model.MailTemplateExamRetentionScheduled, model.JobTypeMailDeliver, DatabaseNow(t, ss), pendingNotice.RetireAfter)
	require.NoError(t, ss.Retention().CompleteNotice(ctx, &store.RetentionNoticeMail{RetirementID: pendingNotice.RetirementID, RecipientUserID: principal.UserID,
		Mail: &store.PreparedMail{Occurrence: bulkOccurrence, Delivery: bulkDelivery, Job: bulkJob}}))
	_, err = ss.Mail().SuppressOutstanding(ctx, &store.MailOutstandingSuppression{Code: model.MailDeliveryDisabledCode, Limit: 500})
	require.NoError(t, err)
	notices, err = ss.Retention().ListNotices(ctx, principal.UserID, "", 100)
	require.NoError(t, err)
	bulkChecked := false
	for _, n := range notices {
		if n.RetirementID == pendingNotice.RetirementID {
			require.Equal(t, string(model.MailDeliverySuppressed), n.DeliveryState, "bulk suppression left the notice projection stale")
			require.Equal(t, model.MailDeliveryDisabledCode, n.DeliveryErrorCode, "bulk suppression left the notice projection stale")
			bulkChecked = true
		}
	}
	require.True(t, bulkChecked, "suppressed notice disappeared")
	settings.SubmissionRetentionDays = 2
	settings.CandidateNotices = true
	replace("longer-policy")
	control, err = ss.Retention().GetControl(ctx)
	require.NoError(t, err)
	require.Equal(t, model.RetentionControlPaused, control.State, "policy change retained approval")
	require.False(t, policy.AutomaticDeletionEnabled, "policy change retained approval")
	reconcile(store.RetentionReconciliationResult{})
	change(model.RetentionControlEnabled, "approve-longer")
	reconcile(store.RetentionReconciliationResult{Scheduled: 2})

	candidateNotices, err = ss.Retention().ListNotices(ctx, f.candidate.ID, "", 100)
	require.NoError(t, err)
	require.Len(t, candidateNotices, 2, "opt-in candidate notices missing")

	probe.ExpireGrace(t, ctx, subID)
	// Different callers race the authoritative hold and irreversible retirement
	// transitions. The hold covers all categories that survive the race.
	raceHold := &store.ExamRecordsHoldCreation{ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionExamRecordsHold), HoldID: model.NewRetentionHoldID(), ReasonCode: "records_review", PrivateReason: "Concurrent preservation request."}
	raceAudit, err := ss.Audit().Save(ctx, &model.AuditEvent{Action: string(model.ActionRetentionCleanupManage), Resource: model.Resource{Type: model.ResourceSubmission, ID: subID.String()}, ScopeType: model.RoleScopeInstitution, ScopeID: f.institutionID.String(), Status: model.AuditStatusAttempt, NodeID: "retention-peer"})
	require.NoError(t, err)
	holdResult := make(chan *store.ExamRecordsHoldResult, 1)
	holdError := make(chan error, 1)
	retireResult := make(chan *store.RetentionReconciliationResult, 1)
	retireError := make(chan error, 1)
	startRace := make(chan struct{})
	go func() {
		<-startRace
		r, e := ss.ExamRecords().CreateHold(ctx, raceHold, examCommand(f.manager.ID, store.ExamRecordsCreateHoldOperation, "racing-hold", "racing-hold"))
		holdResult <- r
		holdError <- e
	}()
	peer := probe.ConcurrentPeer
	if peer == nil {
		peer = ss.Retention()
	}
	raceAt := DatabaseNow(t, ss)
	go func() {
		<-startRace
		r, e := peer.ReconcileSubmission(ctx, &store.RetentionReconciliation{SubmissionID: subID, AuditEventID: raceAudit.ID, AuditAt: raceAt})
		retireResult <- r
		retireError <- e
	}()
	close(startRace)
	racedHold, racedHoldErr := <-holdResult, <-holdError
	racedRetirement, racedErr := <-retireResult, <-retireError
	require.NoError(t, racedErr)
	require.NoError(t, racedHoldErr)
	require.Equal(t, int64(racedRetirement.Retired), racedHold.Hold.WorkRetiredSubmissionCount+racedHold.Hold.IntegrityRetiredSubmissionCount)
	require.Contains(t, []int{0, 2}, racedRetirement.Retired)

	releaseRace := &store.ExamRecordsHoldRelease{ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionRetentionHoldRelease), HoldID: racedHold.Hold.ID, ExpectedRevision: racedHold.Hold.Revision, ReasonCode: "case_closed", PrivateReason: "Concurrent preservation review is finished.", RecentAuthenticationTTL: 10 * time.Minute}
	_, err = ss.ExamRecords().ReleaseHold(ctx, releaseRace, examCommand(f.manager.ID, store.ExamRecordsReleaseHoldOperation, "release-racing-hold", "release-racing-hold"))
	require.NoError(t, err)
	if racedRetirement.Retired == 0 {
		reconcile(store.RetentionReconciliationResult{Scheduled: 2})
		probe.ExpireGrace(t, ctx, subID)
		reconcile(store.RetentionReconciliationResult{Retired: 2})
	}
	reconcile(store.RetentionReconciliationResult{})
	page, err = ss.Retention().ListRecords(ctx, store.RetentionRecordListOptions{Limit: 1})
	require.NoError(t, err)
	for _, item := range page.Items {
		if item.Record.Category == model.RetentionCategoryBrowserActivity || item.Record.Category == model.RetentionCategorySecurityOperational {
			require.Equal(t, model.RetentionBlockerUnconfigured, item.Eligibility.Blocker)
			require.Nil(t, item.Retirement)
			continue
		}
		require.Equal(t, model.RetentionBlockerRetired, item.Eligibility.Blocker)
		require.Equal(t, model.RetentionRetirementCommitted, item.Retirement.State)
	}
	_, err = ss.ExamSubmission().Get(ctx, subID)
	require.True(t, store.IsNotFound(err), "retired work remained readable")
	_, err = ss.ExamIntegrityReview().Get(ctx, subID)
	if !store.IsNotFound(err) {
		require.True(t, store.IsConflict(err), "retired integrity remained readable")
	}
	sealInput.AuditEventID = saveExamAttemptAudit(t, ctx, ss, f).ID
	sealInput.AuditAt = DatabaseNow(t, ss)
	result, err := ss.ExamSubmission().Seal(ctx, sealInput, sealKey)
	if err == nil {
		require.Nil(t, result, "seal retry exposed a retired receipt")
	}
	probe.AssertPrivateContentRemoved(t, ctx, subID)
	at := DatabaseNow(t, ss)
	purgeJob, err := model.NewJob(model.NewJobID(), model.JobTypeRetentionPurge, json.RawMessage(`{"batch_size":100}`), "purge:atomic-selection", at, at, 3)
	require.NoError(t, err)
	_, _, err = ss.Job().Enqueue(ctx, &store.JobEnqueue{Job: purgeJob})
	require.NoError(t, err)
	token := mustClaimToken(t)
	claim, err := ss.Job().ClaimNext(ctx, &store.JobClaimRequest{Types: []model.JobType{purgeJob.Type}, NodeID: "purge-node", ClaimToken: token, LeaseDuration: time.Minute})
	require.NoError(t, err)
	request := &store.RetentionPurgeJobBatch{JobID: purgeJob.ID, AttemptID: claim.Attempt.ID, ClaimToken: mustClaimToken(t), Limit: 100}
	_, err = ss.Retention().BeginJobPurgeBatch(ctx, request)
	require.True(t, store.IsConflict(err), "the wrong claim token selected keys")
	request.ClaimToken = token
	selected, err := ss.Retention().BeginJobPurgeBatch(ctx, request)
	require.NoError(t, err)
	objects := selected.Pending
	require.Len(t, objects, 2)
	held, err := ss.Job().Get(ctx, purgeJob.ID)
	require.NoError(t, err)
	require.Equal(t, 100, held.WorkReserved)
	var checkpoint store.RetentionPurgeCheckpoint
	require.NoError(t, json.Unmarshal(held.Checkpoint, &checkpoint))
	require.Equal(t, selected, checkpoint)
	repeated, err := ss.Retention().BeginJobPurgeBatch(ctx, request)
	require.NoError(t, err)
	require.Equal(t, selected, repeated, "a retry selects exactly the committed keys")
	require.False(t, objects[0].ObjectID != objectID && objects[1].ObjectID != objectID)
	require.True(t, store.IsNotFound(ss.Retention().CompletePurge(ctx, &store.RetentionPurgeCompletion{RetirementID: model.NewRetentionRetirementID(), ObjectID: objectID})), "unrelated purge completion was accepted")
	for range 2 {
		for _, object := range objects {
			require.NoError(t, ss.Retention().CompletePurge(ctx, &store.RetentionPurgeCompletion{RetirementID: object.RetirementID, ObjectID: object.ObjectID}))
		}
	}
	objects, err = ss.Retention().BeginPurgeBatch(ctx, 100)
	require.NoError(t, err)
	require.Empty(t, objects, "observed objects ignored their retry interval")
	page, err = ss.Retention().ListRecords(ctx, store.RetentionRecordListOptions{Limit: 1})
	require.NoError(t, err)
	require.Equal(t, int64(1), page.Items[0].Retirement.PurgePending, "an unknown upload writer was reported as a completed purge")
	require.Equal(t, int64(1), page.Items[0].Retirement.PurgeVerified, "an unknown upload writer was reported as a completed purge")
	// A narrow hold can still protect the independently retained records.
	remaining, err := ss.ExamRecords().CreateHold(ctx, &store.ExamRecordsHoldCreation{
		ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionExamRecordsHold),
		HoldID:              model.NewRetentionHoldID(), ReasonCode: "records_review", PrivateReason: "Preserve remaining activity.",
	}, examCommand(f.manager.ID, store.ExamRecordsCreateHoldOperation, "hold-after-retirement", "hold-after-retirement"))
	require.NoError(t, err)
	require.Equal(t, int64(1), remaining.Hold.WorkRetiredSubmissionCount)
	require.Equal(t, int64(1), remaining.Hold.IntegrityRetiredSubmissionCount)
	reconcile(store.RetentionReconciliationResult{})
	page, err = ss.Retention().ListRecords(ctx, store.RetentionRecordListOptions{Limit: 1})
	require.NoError(t, err)
	protected := 0
	for _, item := range page.Items {
		if item.Record.Category == model.RetentionCategoryBrowserActivity || item.Record.Category == model.RetentionCategorySecurityOperational {
			require.Equal(t, model.RetentionBlockerHold, item.Eligibility.Blocker)
			protected++
		}
	}
	require.Equal(t, 2, protected)
	// The same scope protects retirement receipts until the review ends.
	// The receipt-expiry suite continues from this fixture after release.
	for _, item := range page.Items {
		if item.Record.Category == model.RetentionCategoryIntegrity {
			require.NotNil(t, item.Retirement)
			receipt := expiryRecord(t, ctx, ss, model.RetentionExpiryReceipt, item.Retirement.ID.String())
			require.Equal(t, model.RetentionExpiryHeld, receipt.Blocker)
		}
	}
	endReview := &store.ExamRecordsHoldRelease{
		ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionRetentionHoldRelease),
		HoldID:              remaining.Hold.ID, ExpectedRevision: remaining.Hold.Revision,
		ReasonCode: "case_closed", PrivateReason: "The remaining activity review is complete.",
		RecentAuthenticationTTL: 10 * time.Minute,
	}
	_, err = ss.ExamRecords().ReleaseHold(ctx, endReview, examCommand(f.manager.ID, store.ExamRecordsReleaseHoldOperation,
		"release-after-retirement", "release-after-retirement"))
	require.NoError(t, err)
}

func newRetentionFixture(t *testing.T, ctx context.Context, ss store.Store) (examAttemptFixture, model.SubmissionID, model.AttemptWorkspaceObjectID, *store.ExamSubmissionSeal, *store.CommandIdempotency) {
	t.Helper()
	f := newExamAttemptFixture(t, ctx, ss)
	connected, focus := connectFocusLossFixture(t, ctx, ss, f, "retention-connect")
	access := store.ExamAttemptWorkspaceEditorAccess{AttemptID: connected.Attempt.ID, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, CandidateUserID: f.candidate.ID, SessionID: f.session.ID, DesktopRegistrationID: f.session.DesktopRegistrationID, DPoPKeyThumbprint: f.session.DPoPKeyThumbprint, ConnectionID: connected.Connection.ID, ContinuityCredentialHash: focus.ContinuityCredentialHash}
	// This reservation models a remote write whose process disappeared before
	// confirming readiness. Retirement must keep its exact reconciliation key.
	stageAttemptWorkspaceReservations(t, ctx, ss.ExamAttemptWorkspace(), access, 1)
	object, created := createAttemptWorkspaceTestFile(t, ctx, ss, f, access, "private-answer.txt",
		model.AttemptWorkspaceContent{MediaType: "text/plain", SizeBytes: 12, SHA256: strings.Repeat("a", 64)}, "retention-file")
	sealAccess := store.ExamSubmissionSealAccess{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                connected.Attempt.ID,
			ParticipationID:          connected.Participation.ID,
			Generation:               connected.Participation.Generation,
			ConnectionID:             connected.Connection.ID,
			CandidateUserID:          f.candidate.ID,
			SessionID:                f.session.ID,
			ContinuityCredentialHash: focus.ContinuityCredentialHash,
		},
		ExpectedCurrentRevisionID: f.sitting.ExamRevisionID,
		ExpectedWorkspaceCursor:   created.Changes[0].Cursor,
	}
	target, err := ss.ExamSubmission().ResolveSealTarget(ctx, sealAccess)
	require.NoError(t, err)
	input := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), Access: sealAccess, AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: target.SealAt}
	attachSubmissionReceipt(t, ctx, ss, f.candidate, input)
	key := examCommand(f.candidate.ID, store.ExamSubmissionSealOperation, "retention-seal", "retention-seal")
	sealed, err := ss.ExamSubmission().Seal(ctx, input, key)
	require.NoError(t, err)
	return f, sealed.Receipt.SubmissionID, object.ObjectID, input, key
}
