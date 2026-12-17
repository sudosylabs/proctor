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

// ExamAuthoritySQLProbe runs change while another transaction holds the exam
// and has taken userID off its managers. That transaction commits once change
// waits for it. The probe makes them a manager again and returns change's error.
type ExamAuthoritySQLProbe func(t *testing.T, examID model.ExamID, userID model.UserID, change func() error) error

// TestExamChangesSeeAManagerRemovedWhileTheyWaited verifies that no change made
// as a manager goes through for someone who stopped being one before it could
// begin. Waiting for the exam's row rereads the row, not who manages it, so a
// change that looks for both at once would still find them.
func TestExamChangesSeeAManagerRemovedWhileTheyWaited(t *testing.T, ss store.Store, removed ExamAuthoritySQLProbe) {
	ctx := context.Background()
	f := newManagedExam(t, ctx, ss)
	for name, change := range f.changes(t, ctx, ss) {
		t.Run(name, func(t *testing.T) {
			requireCommandAuthorityRefused(t, removed(t, f.examID, f.manager.ID, change))
		})
	}
	after, err := ss.ExamAuthoring().Get(ctx, f.examID, f.manager.ID)
	require.NoError(t, err)
	require.Equal(t, f.draftRevision, after.Draft.Revision)
	require.Equal(t, f.examRevision, after.Exam.Revision)

	t.Run("take out of the archive", func(t *testing.T) {
		archived, err := ss.ExamAuthoring().Archive(ctx, newExamArchive(t, ctx, ss, f.examID, f.owner.ID, f.examRevision),
			examCommand(f.owner.ID, "exam.archive", "managed-archive", "managed-archive"))
		require.NoError(t, err)
		unarchive := newExamArchive(t, ctx, ss, f.examID, f.manager.ID, archived.Value.Revision)
		requireCommandAuthorityRefused(t, removed(t, f.examID, f.manager.ID, func() error {
			_, err := ss.ExamAuthoring().Unarchive(ctx, unarchive, examCommand(f.manager.ID, "exam.unarchive", "waited", "waited"))
			return err
		}))
	})
}

// managedExam is an exam with a resource, a starter file and a published
// revision, and a manager who does not own it.
type managedExam struct {
	examID         model.ExamID
	unitID         model.AcademicUnitID
	owner, manager *model.User
	revisionID     model.ExamRevisionID
	resource       store.ExamResourceRecord
	file           *store.ExamStarterWorkspaceMutationResult
	examRevision   int64
	draftRevision  int64
}

func newManagedExam(t *testing.T, ctx context.Context, ss store.Store) managedExam {
	t.Helper()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "managed-exam")
	f := managedExam{unitID: unit.ID, owner: saveUser(t, ctx, ss), manager: saveUser(t, ctx, ss)}
	at := DatabaseNow(t, ss)
	f.examID = createCatalogExam(t, ctx, ss, unit.ID, f.owner.ID, at, "managed-exam").Value.Exam.ID

	currentUnitMember(t, ctx, ss, f.manager.ID, unit.ID)
	add := newExamManagerMutation(t, ctx, ss, f.examID, f.owner.ID, f.manager.ID, 1, false)
	add.Notices = examManagerMailNotices(t, at, examManagerMailRecipient{f.manager.ID, model.MailTemplateExamManagerAdded})
	_, err := ss.ExamAuthoring().AddManager(ctx, add, examCommand(f.owner.ID, "exam.manager.add", "managed-add", "managed-add"))
	require.NoError(t, err)

	upload := reserveExamResource(t, ctx, ss, f.examID, f.manager.ID, model.NewExamResourceID(), "Reference", 0, 1, at, model.ExamResourceMediaText, nil)
	resource, err := ss.ExamResource().FinalizeUpload(ctx, upload.finalization, examCommand(f.manager.ID, "exam.resource.add", "managed-resource", "managed-resource"))
	require.NoError(t, err)
	f.resource = *examResourceAfter(t, ctx, ss, f.examID, resource)
	f.file, err = ss.ExamStarterWorkspace().CreateFile(ctx,
		reserveStarterWorkspaceObject(t, ctx, ss, f.examID, f.manager.ID, unit.ID, 2, model.NewStarterWorkspaceEntryID(), "main.go", at, 12),
		examCommand(f.manager.ID, "exam.starter_workspace.file.create", "managed-file", "managed-file"))
	require.NoError(t, err)
	published, err := ss.ExamRevision().Publish(ctx, examRevisionPublication(t, ctx, ss, f.examID, f.manager.ID, unit.ID, 3),
		examCommand(f.manager.ID, "exam.revision.publish", "managed-publish", "managed-publish"))
	require.NoError(t, err)
	f.revisionID, f.examRevision, f.draftRevision = published.Revision.ID, published.ExamRevision, published.DraftRevision
	return f
}

// changes is every change the manager can make to the exam itself, each from
// the state the fixture left and under a key of its own.
func (f managedExam) changes(t *testing.T, ctx context.Context, ss store.Store) map[string]func() error {
	t.Helper()
	at := DatabaseNow(t, ss)
	command := func(operation string) *store.CommandIdempotency {
		return examCommand(f.manager.ID, operation, "waited", "waited")
	}
	content := func() store.ExamDraftContentChange {
		return examDraftContentChange(t, ctx, ss, f.examID, f.manager.ID, f.draftRevision, model.ActionExamManage)
	}
	entry := func(path string) *store.ExamStarterWorkspaceMutation {
		return starterWorkspaceMutation(t, ctx, ss, f.examID, f.manager.ID, f.unitID, f.draftRevision, f.file.Entry.ID, path)
	}

	title := "Another title"
	edit := newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, f.draftRevision, model.ExamDraftText{Title: &title})
	archive := newExamArchive(t, ctx, ss, f.examID, f.manager.ID, f.examRevision)
	addTarget := saveUser(t, ctx, ss)
	currentUnitMember(t, ctx, ss, addTarget.ID, f.unitID)
	add := newExamManagerMutation(t, ctx, ss, f.examID, f.manager.ID, addTarget.ID, f.examRevision, false)
	add.Notices = examManagerMailNotices(t, at, examManagerMailRecipient{addTarget.ID, model.MailTemplateExamManagerAdded})
	takeOver := newExamManagerMutation(t, ctx, ss, f.examID, f.manager.ID, f.manager.ID, f.examRevision, false)
	takeOver.Notices = examManagerMailNotices(t, at,
		examManagerMailRecipient{f.owner.ID, model.MailTemplateExamOwnershipTransferredFromYou},
		examManagerMailRecipient{f.manager.ID, model.MailTemplateExamOwnershipTransferredToYou})
	remove := newExamManagerMutation(t, ctx, ss, f.examID, f.manager.ID, f.manager.ID, f.examRevision, false)
	publication := examRevisionPublication(t, ctx, ss, f.examID, f.manager.ID, f.unitID, f.draftRevision)

	added := reserveExamResource(t, ctx, ss, f.examID, f.manager.ID, model.NewExamResourceID(), "Second", 1, f.draftRevision, at, model.ExamResourceMediaText, nil)
	replaced := reserveExamResource(t, ctx, ss, f.examID, f.manager.ID, f.resource.Resource.ID, "Reference", 0, f.draftRevision, at, model.ExamResourceMediaText, &f.resource)
	metadata := &store.ExamResourceMetadataUpdate{ExamDraftContentChange: content(), ResourceID: f.resource.Resource.ID, DisplayName: &title}
	restoredResource := &store.ExamResourceContentRestore{ExamDraftContentChange: content(), ResourceID: f.resource.Resource.ID, FromRevisionID: f.revisionID}
	order := &store.ExamResourceReorder{ExamDraftContentChange: content(), ResourceIDs: []model.ExamResourceID{f.resource.Resource.ID}}
	removedResource := &store.ExamResourceRemoval{ExamDraftContentChange: content(), ResourceID: f.resource.Resource.ID}

	directory := entry("cmd")
	directory.EntryID = model.NewStarterWorkspaceEntryID()
	file := reserveStarterWorkspaceObject(t, ctx, ss, f.examID, f.manager.ID, f.unitID, f.draftRevision, model.NewStarterWorkspaceEntryID(), "lib.go", at, 5)
	replacement := reserveStarterWorkspaceObject(t, ctx, ss, f.examID, f.manager.ID, f.unitID, f.draftRevision, f.file.Entry.ID, "", at, 5)
	replacement.ExpectedContentVersion = f.file.Object.ContentVersion
	moved, removedEntry, restoredFile := entry("moved.go"), entry(""), entry("")
	restoredFile.FromRevisionID = f.revisionID
	moves := &store.ExamStarterWorkspaceMoves{ExamDraftContentChange: content(), Moves: []store.StarterWorkspaceMove{{EntryID: f.file.Entry.ID, Path: "moved.go"}}}

	commit := newExamCopyCommit(t, ctx, ss, f.examID, f.unitID, f.draftRevision, reserveExamCopy(t, ctx, ss, f.unitID, f.manager.ID, at),
		examPrincipal(t, ctx, ss, f.manager.ID, f.unitID), f.unitID)

	return map[string]func() error{
		"edit the draft": func() error {
			_, err := ss.ExamAuthoring().EditDraft(ctx, edit, command("exam.draft.edit"))
			return err
		},
		"archive": func() error {
			_, err := ss.ExamAuthoring().Archive(ctx, archive, command("exam.archive"))
			return err
		},
		"add a manager": func() error {
			_, err := ss.ExamAuthoring().AddManager(ctx, add, command("exam.manager.add"))
			return err
		},
		"take over ownership": func() error {
			_, err := ss.ExamAuthoring().TransferOwner(ctx, takeOver, command("exam.owner.transfer"))
			return err
		},
		"leave": func() error {
			_, err := ss.ExamAuthoring().RemoveManager(ctx, remove, command("exam.manager.remove"))
			return err
		},
		"check before publishing": func() error {
			_, err := ss.ExamRevision().CheckPublication(ctx, examPublicationCheck(publication))
			return err
		},
		"publish": func() error {
			_, err := ss.ExamRevision().Publish(ctx, publication, command("exam.revision.publish"))
			return err
		},
		"add a resource": func() error {
			_, err := ss.ExamResource().FinalizeUpload(ctx, added.finalization, command("exam.resource.add"))
			return err
		},
		"replace a resource": func() error {
			_, err := ss.ExamResource().FinalizeUpload(ctx, replaced.finalization, command("exam.resource.replace"))
			return err
		},
		"edit a resource": func() error {
			_, err := ss.ExamResource().UpdateMetadata(ctx, metadata, command("exam.resource.metadata"))
			return err
		},
		"restore a resource": func() error {
			_, err := ss.ExamResource().RestoreContent(ctx, restoredResource, command("exam.resource.restore"))
			return err
		},
		"order the resources": func() error {
			_, err := ss.ExamResource().Reorder(ctx, order, command("exam.resource.reorder"))
			return err
		},
		"remove a resource": func() error {
			_, err := ss.ExamResource().Remove(ctx, removedResource, command("exam.resource.remove"))
			return err
		},
		"create a starter directory": func() error {
			_, err := ss.ExamStarterWorkspace().CreateDirectory(ctx, directory, command("exam.starter_workspace.directory.create"))
			return err
		},
		"create a starter file": func() error {
			_, err := ss.ExamStarterWorkspace().CreateFile(ctx, file, command("exam.starter_workspace.file.create"))
			return err
		},
		"replace a starter file": func() error {
			_, err := ss.ExamStarterWorkspace().ReplaceFile(ctx, replacement, command("exam.starter_workspace.file.replace"))
			return err
		},
		"restore a starter file": func() error {
			_, err := ss.ExamStarterWorkspace().RestoreFile(ctx, restoredFile, command("exam.starter_workspace.file.restore"))
			return err
		},
		"move a starter entry": func() error {
			_, err := ss.ExamStarterWorkspace().MoveEntry(ctx, moved, command("exam.starter_workspace.entry.move"))
			return err
		},
		"move starter entries": func() error {
			_, err := ss.ExamStarterWorkspace().MoveEntries(ctx, moves, command("exam.starter_workspace.entries.move"))
			return err
		},
		"remove a starter entry": func() error {
			_, err := ss.ExamStarterWorkspace().RemoveEntry(ctx, removedEntry, command("exam.starter_workspace.entry.remove"))
			return err
		},
		"copy": func() error {
			_, err := ss.ExamAuthoring().CommitCopy(ctx, commit, command("exam.copy"))
			return err
		},
	}
}

// TestExamSupervisionSeesAManagerRemovedWhileTheyWaited verifies the same of
// running an exam's sittings and judging its submissions.
func TestExamSupervisionSeesAManagerRemovedWhileTheyWaited(t *testing.T, ss store.Store, removed ExamAuthoritySQLProbe) {
	ctx := context.Background()
	f, connected, flagged, sealed, _ := newIntegrityReviewFixture(t, ctx, ss, "supervised")
	exam, err := ss.ExamAuthoring().Resolve(ctx, f.examID)
	require.NoError(t, err)
	owner := f.manager
	f.manager = saveUser(t, ctx, ss)
	currentUnitMember(t, ctx, ss, f.manager.ID, f.unitID)
	add := newExamManagerMutation(t, ctx, ss, f.examID, owner.ID, f.manager.ID, exam.Revision, false)
	add.Notices = examManagerMailNotices(t, DatabaseNow(t, ss), examManagerMailRecipient{f.manager.ID, model.MailTemplateExamManagerAdded})
	_, err = ss.ExamAuthoring().AddManager(ctx, add, examCommand(owner.ID, "exam.manager.add", "supervised-add", "supervised-add"))
	require.NoError(t, err)

	for name, change := range supervisionChanges(t, ctx, ss, f, connected, sealed.Receipt.SubmissionID, flagged.Flag.ID) {
		t.Run(name, func(t *testing.T) {
			requireCommandAuthorityRefused(t, removed(t, f.examID, f.manager.ID, change))
		})
	}
	after, err := ss.ExamSitting().Get(ctx, f.examID, f.sitting.ID)
	require.NoError(t, err)
	require.Equal(t, f.sitting.Revision, after.Sitting.Revision)
}

// supervisionChanges is every change the fixture's manager can ask for while an
// exam runs and after it. The candidate has submitted, so most would then be
// refused for that; whether their manager still may ask comes first.
func supervisionChanges(
	t *testing.T, ctx context.Context, ss store.Store,
	f examAttemptFixture, connected *store.ExamAttemptConnectResult, submissionID model.SubmissionID, flagID model.IntegrityFlagID,
) map[string]func() error {
	t.Helper()
	at := DatabaseNow(t, ss)
	attemptID := connected.Attempt.ID
	authority := func(action model.Action) store.ExamAuthority {
		return examAuthority(t, ctx, ss, f.examID, f.manager.ID, action)
	}
	manage, review := authority(model.ActionExamSittingManage), authority(model.ActionSubmissionReview)
	command := func(operation string) *store.CommandIdempotency {
		return examCommand(f.manager.ID, operation, "waited", "waited")
	}
	audit := func() model.AuditEventID {
		return saveExamSittingAudit(t, ctx, ss, f.manager.ID, f.examID, f.unitID).ID
	}
	const reason = "the manager was removed meanwhile"
	next := f.sitting.Revision + 1

	start, end := at.Add(time.Minute), at.Add(time.Hour)
	planned, err := model.NewExamSitting(model.NewExamSittingID(), f.examID, f.revisionID, f.class.ID, start, end, model.ExamSittingJoinWindow{}, at)
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, planned.ID, 1, start, end)
	schedule := &store.ExamSittingSchedule{Sitting: planned, OpenJob: openJob, DeadlineJob: deadlineJob,
		Authority: authority(model.ActionExamSittingCreate), AuditEventID: audit(), AuditAt: at,
		Mail: newExamSittingMailFanout(t, f.manager.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)}
	openJob, deadlineJob = newExamSittingLifecycleJobs(t, f.sitting.ID, next, start, end)
	reschedule := &store.ExamSittingScheduleUpdate{ExamID: f.examID, SittingID: f.sitting.ID, Authority: manage,
		ExpectedRevision: f.sitting.Revision, ExamRevisionID: f.revisionID, ClassID: f.class.ID, ScheduledStartAt: start, ScheduledEndAt: end,
		OpenJob: openJob, DeadlineJob: deadlineJob, AuditEventID: audit(), AuditAt: at,
		Mail: newExamSittingMailFanout(t, f.manager.ID, store.ExamSittingMailRescheduled, model.MailTemplateExamSittingRescheduled)}
	cancel := &store.ExamSittingCancellation{ExamID: f.examID, SittingID: f.sitting.ID, Authority: manage,
		ExpectedRevision: f.sitting.Revision, PrivateReason: reason, AuditEventID: audit(), AuditAt: at,
		Mail: newExamSittingMailFanout(t, f.manager.ID, store.ExamSittingMailCanceled, model.MailTemplateExamSittingCanceled)}
	transition := func(finalize *model.Job) *store.ExamSittingManagerTransition {
		return &store.ExamSittingManagerTransition{ExamID: f.examID, SittingID: f.sitting.ID, Authority: manage,
			ExpectedRevision: f.sitting.Revision, PrivateReason: reason, ChangedAt: at, FinalizeJob: finalize, AuditEventID: audit(), AuditAt: at}
	}
	pause, resume := transition(nil), transition(nil)
	earlyClose := transition(newExamSittingFinalizeJob(t, f.sitting.ID, next, at))
	extendedEnd := f.sitting.ScheduledEndAt.Add(time.Hour)
	_, extendedDeadline := newExamSittingLifecycleJobs(t, f.sitting.ID, next, f.sitting.ScheduledStartAt, extendedEnd)
	extend := &store.ExamSittingExtension{ExamID: f.examID, SittingID: f.sitting.ID, Authority: manage,
		ExpectedRevision: f.sitting.Revision, ScheduledEndAt: extendedEnd, DeadlineJob: extendedDeadline,
		PrivateReason: reason, ChangedAt: at, AuditEventID: audit(), AuditAt: at}

	instructions := "Read the corrected instructions."
	correct := &store.ExamCorrectionApplication{RevisionID: model.NewExamRevisionID(), ExamID: f.examID, SittingID: f.sitting.ID,
		CurrentRevisionID: f.revisionID, ExpectedSittingRevision: f.sitting.Revision, Authority: manage,
		InstructionsMarkdown: &instructions, Resources: []store.ExamCorrectionResourceManifestItem{},
		AffectedCapabilities: []model.CandidateCapability{}, CandidateSummary: "Updated instructions.", PrivateReason: reason,
		AppliedAt: at, AuditEventID: audit(), AuditAt: at}
	entry, err := model.NewFileEntryForPurpose(model.NewFileEntryID(), model.FilePurposeExamResource, model.FileIndexingNone, at)
	require.NoError(t, err)
	revision, err := model.NewFileRevision(model.NewFileRevisionID(), entry.ID, model.FileAvailabilityPending, model.FileIndexingNotRequired, at)
	require.NoError(t, err)
	lease, err := model.NewUploadLease(model.NewUploadLeaseID(), revision.ID, f.manager.ID, at, at.Add(model.UploadLeaseMaximumLifetime))
	require.NoError(t, err)
	stage := &store.ExamCorrectionResourceStageReservation{StageID: model.NewExamCorrectionResourceStageID(), ExamID: f.examID, SittingID: f.sitting.ID,
		BaseRevisionID: f.revisionID, Target: store.ExamCorrectionResourceAddition, ResourceID: model.NewExamResourceID(), Entry: entry,
		FileEntryID: entry.ID, Revision: revision, Lease: lease, RenditionID: model.NewFileRenditionID(), Authority: manage, CreatedAt: at,
		AuditEventID: audit(), AuditAt: at}

	suspend := &store.ExamAttemptManualSuspension{ExamID: f.examID, SittingID: f.sitting.ID, AttemptID: attemptID,
		SuspensionID: model.NewAttemptSuspensionID(), Authority: manage, ExpectedRevision: 1, PrivateReason: reason, AuditEventID: audit(), AuditAt: at}
	reallow := &store.ExamAttemptReallow{ExamID: f.examID, SittingID: f.sitting.ID, AttemptID: attemptID,
		SuspensionID: model.NewAttemptSuspensionID(), Authority: manage, ExpectedRevision: 1, PrivateReason: reason, AuditEventID: audit(), AuditAt: at}
	help := &store.ExamAttemptHelpAnswer{ExamID: f.examID, SittingID: f.sitting.ID, AttemptID: attemptID, RequestID: model.NewHelpRequestID(),
		State: model.HelpRequestAcknowledged, Authority: manage, AuditEventID: audit(), AuditAt: at}
	replace := &store.AttemptEnvironmentReplacement{ExamID: f.examID, SittingID: f.sitting.ID, AttemptID: attemptID, Authority: manage,
		AuditEventID: audit(), AuditAt: at}
	clip := screenClipRequest(t, ctx, ss, f, attemptID)
	endRequest := store.ExamSubmissionManagerEndRequest{ExamID: f.examID, SittingID: f.sitting.ID, AttemptID: attemptID, Authority: manage,
		ExpectedAttemptRevision: 1, PrivateReason: reason}
	ending := &store.ExamSubmissionManagerEnd{Request: endRequest, SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		Target: store.ExamSubmissionAutomaticSealTarget{AttemptID: attemptID, ExamID: f.examID, SittingID: f.sitting.ID, ClassID: f.class.ID,
			AcademicUnitID: f.unitID, CandidateUserID: f.candidate.ID, WorkspaceID: connected.Workspace.ID, CurrentRevisionID: f.revisionID,
			ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, ConnectionID: connected.Connection.ID},
		AuditEventID: audit(), AuditAt: at}
	attachManagerEndedSubmissionReceipt(t, f.candidate, ending)

	reviewID := model.NewSubmissionReviewID()
	decide := &store.ExamIntegrityReviewDecisionMutation{SubmissionID: submissionID, ReviewID: reviewID, DecisionID: model.NewIntegrityReviewDecisionID(),
		FlagID: flagID, Authority: review, Outcome: model.IntegrityReviewInconclusive, PrivateRationale: reason, ChangedAt: at, AuditEventID: audit(), AuditAt: at}
	draft := &store.ExamIntegrityReviewDraftMutation{SubmissionID: submissionID, ReviewID: reviewID, Authority: review, ManagerNotes: reason,
		ChangedAt: at, AuditEventID: audit(), AuditAt: at}
	finalize := &store.ExamIntegrityReviewFinalize{SubmissionID: submissionID, ReviewID: reviewID, Authority: review, ExpectedRevision: 1,
		ChangedAt: at, AuditEventID: audit(), AuditAt: at}
	reopen := &store.ExamIntegrityReviewReopen{SubmissionID: submissionID, ReviewID: reviewID, Authority: review, ExpectedRevision: 1,
		Reason: reason, ChangedAt: at, AuditEventID: audit(), AuditAt: at}
	release := &store.ExamIntegrityReviewRelease{SubmissionID: submissionID, ReviewID: reviewID, Authority: authority(model.ActionSubmissionRelease),
		ExpectedRevision: 1, ChangedAt: at, AuditEventID: audit(), AuditAt: at}
	attachResultReleaseMail(t, f.candidate, release)
	prepareRelease := &store.ExamIntegrityReviewReleasePrepare{Authority: release.Authority, SubmissionID: submissionID, ReviewID: reviewID, ExpectedRevision: 1}

	return map[string]func() error{
		"schedule a sitting": func() error {
			_, err := ss.ExamSitting().Schedule(ctx, schedule, command("exam.sitting.schedule"))
			return err
		},
		"reschedule": func() error {
			_, err := ss.ExamSitting().UpdateSchedule(ctx, reschedule, command("exam.sitting.update_schedule"))
			return err
		},
		"cancel": func() error {
			_, err := ss.ExamSitting().Cancel(ctx, cancel, command("exam.sitting.cancel"))
			return err
		},
		"pause": func() error {
			_, err := ss.ExamSitting().Pause(ctx, pause, command("exam.sitting.pause"))
			return err
		},
		"resume": func() error {
			_, err := ss.ExamSitting().Resume(ctx, resume, command("exam.sitting.resume"))
			return err
		},
		"extend": func() error {
			_, err := ss.ExamSitting().Extend(ctx, extend, command("exam.sitting.extend"))
			return err
		},
		"close early": func() error {
			_, err := ss.ExamSitting().EarlyClose(ctx, earlyClose, command("exam.sitting.close"))
			return err
		},
		"upload a corrected resource": func() error {
			_, err := ss.ExamCorrection().ReserveResourceStage(ctx, stage, command(store.ExamCorrectionResourceStageOperation))
			return err
		},
		"correct": func() error {
			_, err := ss.ExamCorrection().Apply(ctx, correct, command("exam.correction.apply"))
			return err
		},
		"suspend an attempt": func() error {
			_, err := ss.ExamAttemptSupervision().SuspendAttempt(ctx, suspend, command(store.ExamAttemptSuspendOperation))
			return err
		},
		"let a candidate back in": func() error {
			_, err := ss.ExamAttemptSupervision().ReallowAttempt(ctx, reallow, command(store.ExamAttemptReallowOperation))
			return err
		},
		"answer a help request": func() error {
			_, err := ss.ExamAttemptSupervision().AnswerHelpRequest(ctx, help, command(store.ExamAttemptHelpAnswerOperation))
			return err
		},
		"replace an environment": func() error {
			_, err := ss.AttemptEnvironment().Replace(ctx, replace, command(store.AttemptEnvironmentReplaceOperation))
			return err
		},
		"ask for a screen clip": func() error {
			_, err := ss.ExamAttemptScreenClip().RequestScreenClip(ctx, clip, command(store.ExamAttemptScreenClipRequestOperation))
			return err
		},
		"prepare to end an attempt": func() error {
			_, err := ss.ExamSubmission().PrepareManagerEnd(ctx, endRequest)
			return err
		},
		"end an attempt": func() error {
			_, err := ss.ExamSubmission().EndByManager(ctx, ending, command(store.ExamSubmissionManagerEndOperation))
			return err
		},
		"judge a flag": func() error {
			_, err := ss.ExamIntegrityReview().SaveDecision(ctx, decide, command(store.ExamIntegrityReviewDecisionOperation))
			return err
		},
		"draft a review": func() error {
			_, err := ss.ExamIntegrityReview().UpdateDraft(ctx, draft, command(store.ExamIntegrityReviewDraftOperation))
			return err
		},
		"finalize a review": func() error {
			_, err := ss.ExamIntegrityReview().Finalize(ctx, finalize, command(store.ExamIntegrityReviewFinalizeOperation))
			return err
		},
		"reopen a review": func() error {
			_, err := ss.ExamIntegrityReview().Reopen(ctx, reopen, command(store.ExamIntegrityReviewReopenOperation))
			return err
		},
		"prepare to release a result": func() error {
			_, err := ss.ExamIntegrityReview().PrepareRelease(ctx, prepareRelease)
			return err
		},
		"release a result": func() error {
			_, err := ss.ExamIntegrityReview().Release(ctx, release, command(store.ExamIntegrityReviewReleaseOperation))
			return err
		},
	}
}

// ExamCreatorSQLProbe runs commit while another transaction has locked the
// membership for change. Once commit waits for it, that transaction changes the
// user's role bindings too, as ending a membership does, and commits.
type ExamCreatorSQLProbe func(t *testing.T, membershipID model.AcademicUnitMemberID, userID model.UserID, commit func() error) error

// TestExamCreationAuthority verifies that creating an exam in a unit, from
// nothing or as a copy of an exam in another unit, takes both a membership of
// that unit and a role there.
func TestExamCreationAuthority(t *testing.T, ss store.Store, probe ExamCreatorSQLProbe) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	from := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "creation-from")
	into := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "creation-into")

	create := func(t *testing.T, principal model.Principal) error {
		t.Helper()
		creation := newExamAuthoringCreationBy(t, ctx, ss, into.ID,
			store.ExamCreationAuthority{Principal: principal, Action: model.ActionExamCreate}, DatabaseNow(t, ss))
		key := creation.Exam.ID.String()
		_, err := ss.ExamAuthoring().Create(ctx, creation, examCommand(principal.UserID, "exam.create", key, key))
		return err
	}
	copyInto := func(t *testing.T, principal model.Principal) func() error {
		t.Helper()
		at := DatabaseNow(t, ss)
		source := createCatalogExam(t, ctx, ss, from.ID, principal.UserID, at, "creation-"+principal.UserID.String()).Value.Exam.ID
		commit := newExamCopyCommit(t, ctx, ss, source, from.ID, 1, reserveExamCopy(t, ctx, ss, into.ID, principal.UserID, at), principal, into.ID)
		key := commit.ExamID.String()
		return func() error {
			_, err := ss.ExamAuthoring().CommitCopy(ctx, commit, examCommand(principal.UserID, "exam.copy", key, key))
			return err
		}
	}
	t.Run("a role without a membership", func(t *testing.T) {
		principal := examAuthorPrincipal(t, ctx, ss, saveUser(t, ctx, ss).ID, from.ID, model.ActionExamManage)
		grantInUnit(t, ctx, ss, principal.UserID, into.ID, model.ActionExamCreate)
		requireCommandAuthorityRefused(t, create(t, principal))
		requireCommandAuthorityRefused(t, copyInto(t, principal)())
	})
	t.Run("a membership without a role", func(t *testing.T) {
		principal := examAuthorPrincipal(t, ctx, ss, saveUser(t, ctx, ss).ID, from.ID, model.ActionExamManage)
		currentUnitMember(t, ctx, ss, principal.UserID, into.ID)
		requireCommandAuthorityRefused(t, create(t, principal))
		requireCommandAuthorityRefused(t, copyInto(t, principal)())
	})
	t.Run("both, while the membership changes", func(t *testing.T) {
		principal := examAuthorPrincipal(t, ctx, ss, saveUser(t, ctx, ss).ID, from.ID, model.ActionExamManage)
		membership := currentUnitMember(t, ctx, ss, principal.UserID, into.ID)
		grantInUnit(t, ctx, ss, principal.UserID, into.ID, model.ActionExamCreate)
		require.NoError(t, create(t, principal))
		require.NoError(t, probe(t, membership.ID, principal.UserID, copyInto(t, principal)))
	})
}

func newExamCopyCommit(
	t *testing.T, ctx context.Context, ss store.Store,
	sourceID model.ExamID, sourceUnitID model.AcademicUnitID, sourceRevision int64,
	reserved reservedExamCopy, principal model.Principal, unitID model.AcademicUnitID,
) *store.ExamCopyCommit {
	t.Helper()
	return &store.ExamCopyCommit{SourceExamID: sourceID, ExpectedSourceDraftRevision: sourceRevision,
		SourceAuthority: store.ExamAuthority{Principal: principal, Action: model.ActionExamManage}, CreationAction: model.ActionExamCreate,
		ExamID: reserved.exam.ID, Resources: reserved.resources, StarterEntries: reserved.entries,
		CreateAuditEventID: saveExamCopyAudit(t, ctx, ss, principal.UserID, model.ResourceAcademicUnit, unitID.String(), unitID),
		SourceAuditEventID: saveExamCopyAudit(t, ctx, ss, principal.UserID, model.ResourceExam, sourceID.String(), sourceUnitID)}
}
