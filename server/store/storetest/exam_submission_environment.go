// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// editorSealAccess is the voluntary seal access of the editor's connection.
func editorSealAccess(editor store.ExamAttemptWorkspaceEditorAccess, revisionID model.ExamRevisionID, cursor int64) store.ExamSubmissionSealAccess {
	return store.ExamSubmissionSealAccess{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                editor.AttemptID,
			ParticipationID:          editor.ParticipationID,
			Generation:               editor.Generation,
			ConnectionID:             editor.ConnectionID,
			CandidateUserID:          editor.CandidateUserID,
			SessionID:                editor.SessionID,
			ContinuityCredentialHash: editor.ContinuityCredentialHash,
		},
		ExpectedCurrentRevisionID: revisionID,
		ExpectedWorkspaceCursor:   cursor,
	}
}

// testEnvironmentChangesBeforeTheSeal checks that a voluntary seal's
// expected cursor fences the candidate's and assistant's changes: the environment's
// later changes are sealed, a later editor change still conflicts, and every
// seal stops the environment.
func testEnvironmentChangesBeforeTheSeal(t *testing.T, ctx context.Context, ss store.Store, submissions store.ExamSubmissionStore, probes ...ExamSubmissionSQLProbe) {
	t.Helper()
	directory := func(path string) store.ExamAttemptWorkspaceMutation {
		return store.ExamAttemptWorkspaceMutation{Operation: model.AttemptWorkspaceMutationCreateDirectory,
			EntryID: model.NewAttemptWorkspaceEntryID(), DestinationPath: path}
	}
	write := func(t *testing.T, fixture examAttemptFixture, access store.ExamAttemptWorkspaceWriteAccess, path string) int64 {
		t.Helper()
		applied, err := ss.ExamAttemptWorkspace().ApplyBatch(ctx, newAttemptWorkspaceBatch(t, ctx, ss, fixture, access, directory(path)),
			attemptWorkspaceBatchCommand(fixture.candidate.ID, path))
		require.NoError(t, err)
		return applied.Changes[0].Cursor
	}
	seal := func(t *testing.T, fixture examAttemptFixture, access store.ExamSubmissionSealAccess, key string) (*store.ExamSubmissionSealResult, error) {
		t.Helper()
		input := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
			Access: access, AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC(),
			DomainEventID: model.NewDomainEventID(), DomainEventJobID: model.NewJobID()}
		attachSubmissionReceipt(t, ctx, ss, fixture.candidate, input)
		return submissions.Seal(ctx, input, examCommand(fixture.candidate.ID, store.ExamSubmissionSealOperation, key, key))
	}

	// The owner wait may end before a pending settle completes. The seal
	// must then record its evidence before freezing the inventory.
	pendingSettle := func(t *testing.T, id model.ExamAttemptID) func() {
		t.Helper()
		requested, err := ss.AttemptEnvironment().RequestSettle(ctx, id)
		require.NoError(t, err)
		require.Positive(t, requested)
		return func() {
			t.Helper()
			env, readErr := ss.AttemptEnvironment().Get(ctx, id)
			require.NoError(t, readErr)
			require.Equal(t, requested, env.SettleRequested)
			require.Equal(t, requested, env.SettleCompleted)
		}
	}

	t.Run("voluntary seal takes the environment's later changes", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "seal-environment-connect")
		_, environment := ownTestEnvironment(t, ctx, ss, connected.Attempt.ID, fixture.sitting.ID, connected.Participation.Generation)
		edited := write(t, fixture, editor, "edited")
		harvested := write(t, fixture, environment, "harvested")
		require.Equal(t, edited+1, harvested)

		access := editorSealAccess(editor, fixture.sitting.ExamRevisionID, edited)
		target, err := submissions.ResolveSealTarget(ctx, access)
		require.NoError(t, err)
		checkSettle := pendingSettle(t, connected.Attempt.ID)
		sealed, err := seal(t, fixture, access, "seal-environment")
		require.NoError(t, err)
		require.True(t, sealed.ConsistentWith(target, access, sealed.Receipt.SubmissionID, sealed.Receipt.ReceiptCode))
		require.Equal(t, harvested, sealed.Receipt.WorkspaceCursor, "the harvested change is sealed")
		replayed, err := seal(t, fixture, access, "seal-environment")
		require.NoError(t, err)
		require.True(t, replayed.Replayed, "the same seal replays")
		checkSettle()
		requireEnvironmentRefused(t, ctx, ss, environment, "exam_attempt_state", "after the seal")
	})

	if len(probes) != 0 && probes[0].SetSittingDeadline != nil {
		testVoluntarySealAtSittingEnd(t, ctx, ss, submissions, probes[0])
	}

	t.Run("voluntary seal still fences the candidate's later change", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "seal-editor-connect")
		_, environment := ownTestEnvironment(t, ctx, ss, connected.Attempt.ID, fixture.sitting.ID, connected.Participation.Generation)
		edited := write(t, fixture, editor, "edited")
		write(t, fixture, environment, "harvested")
		write(t, fixture, editor, "edited-again")
		_, err := seal(t, fixture, editorSealAccess(editor, fixture.sitting.ExamRevisionID, edited), "seal-stale")
		requireConflictConstraint(t, err, "attempt_workspace_cursor")
		_, err = seal(t, fixture, editorSealAccess(editor, fixture.sitting.ExamRevisionID, edited+10), "seal-future")
		requireConflictConstraint(t, err, "attempt_workspace_cursor")
	})

	t.Run("assistant changes require the candidate's current seal cursor", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "seal-assistant-connect")
		assistant := store.ExamAttemptWorkspaceAssistantAccess{ExamAttemptWorkspaceEditorAccess: editor,
			ConversationID: model.NewAssistantConversationID(), TurnID: model.NewAssistantTurnID(), CallID: model.NewAssistantCallID()}
		edited := write(t, fixture, editor, "edited")
		object, applied := createAttemptWorkspaceTestFile(t, ctx, ss, fixture, assistant, "assistant.txt",
			model.AttemptWorkspaceContent{MediaType: "text/plain", SizeBytes: 4, SHA256: strings.Repeat("a", 64)}, "assistant-file")
		author := assistant.WorkspaceAuthor()
		require.Equal(t, author, applied.Changes[0].Author)
		candidate := journalAccess(editor)
		journal, err := ss.ExamAttemptWorkspace().ListJournal(ctx, store.CandidateWorkspaceJournalOptions{Access: candidate, AfterCursor: edited, Limit: 200})
		require.NoError(t, err)
		require.Len(t, journal.Entries, 1)
		require.Equal(t, author, journal.Entries[0].Author)
		live, err := ss.ExamAttemptWorkspace().ResolveFile(ctx, candidate, applied.Changes[0].EntryID)
		require.NoError(t, err)
		require.Equal(t, object.ContentVersion, live.ContentVersion)

		_, err = seal(t, fixture, editorSealAccess(editor, fixture.sitting.ExamRevisionID, edited), "seal-assistant-stale")
		requireConflictConstraint(t, err, "attempt_workspace_cursor")
		sealed, err := seal(t, fixture, editorSealAccess(editor, fixture.sitting.ExamRevisionID, applied.Changes[0].Cursor), "seal-assistant-current")
		require.NoError(t, err)
		manifest, err := submissions.ListManifest(ctx, store.ExamSubmissionManifestListOptions{SubmissionID: sealed.Receipt.SubmissionID, Limit: 200})
		require.NoError(t, err)
		var found bool
		for _, item := range manifest.Items {
			if item.EntryID == applied.Changes[0].EntryID {
				found = true
				require.Equal(t, author, item.Author)
			}
		}
		require.True(t, found)
		_, err = ss.ExamAttemptWorkspace().ReserveObjects(ctx, &store.ExamAttemptWorkspaceObjectReservation{Access: assistant})
		require.Error(t, err, "a sealed attempt refuses assistant writes")
		require.Equal(t, connected.Attempt.ID, assistant.WorkspaceAttemptID())
	})

	t.Run("manager end stops the environment", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "manager-end-environment-connect")
		_, environment := ownTestEnvironment(t, ctx, ss, connected.Attempt.ID, fixture.sitting.ID, connected.Participation.Generation)
		request := store.ExamSubmissionManagerEndRequest{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
			AttemptID: connected.Attempt.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage),
			ExpectedAttemptRevision: connected.Attempt.Revision, PrivateReason: "candidate requested an assisted early end"}
		preparation, err := submissions.PrepareManagerEnd(ctx, request)
		require.NoError(t, err)
		requireEnvironmentWrites(t, ctx, ss, fixture, environment, "before-manager-end", "the end is only prepared")
		checkSettle := pendingSettle(t, connected.Attempt.ID)
		AdvanceClock(t, ss, time.Second)
		renewal := newTestRenewal(t, ctx, ss, editor)
		renewed, err := ss.ExamAttemptParticipation().RenewParticipation(ctx, renewal)
		require.NoError(t, err)
		require.True(t, renewed.DatabaseTime.After(preparation.SealAt))
		input := &store.ExamSubmissionManagerEnd{Request: request, Target: preparation.Target,
			SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID,
			AuditAt:      preparation.SealAt}
		attachManagerEndedSubmissionReceipt(t, fixture.candidate, input)
		command := examCommand(fixture.manager.ID, store.ExamSubmissionManagerEndOperation, "manager-end-environment", "manager-end-environment")
		result, err := submissions.EndByManager(ctx, input, command)
		require.NoError(t, err)
		require.Equal(t, preparation.SealAt, result.Receipt.SubmittedAt)
		input.AuditEventID = saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID
		replay, err := submissions.EndByManager(ctx, input, command)
		require.NoError(t, err)
		require.True(t, replay.Replayed)
		require.Equal(t, result.Receipt, replay.Receipt)
		checkSettle()
		requireEnvironmentRefused(t, ctx, ss, environment, "exam_attempt_state", "after the manager end")
	})
}

func testVoluntarySealAtSittingEnd(t *testing.T, ctx context.Context, ss store.Store,
	submissions store.ExamSubmissionStore, probe ExamSubmissionSQLProbe,
) {
	t.Helper()
	for _, test := range []struct {
		name           string
		close          string
		late           bool
		automaticFirst bool
	}{
		{name: "settle crosses the deadline after a voluntary submit was admitted"},
		{name: "admitted submit survives scheduled Closing", close: "scheduled"},
		{name: "first resolve after the deadline fails", late: true},
		{name: "admission before early close is retained", close: "early"},
		{name: "first resolve after early close fails", close: "early", late: true},
		{name: "automatic seal commits before the voluntary seal", close: "scheduled", automaticFirst: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newExecutionAttemptFixture(t, ctx, ss)
			deadline := fixture.sitting.ScheduledEndAt
			if test.close != "early" {
				deadline = DatabaseNow(t, ss).Add(3 * time.Second)
				require.NoError(t, probe.SetSittingDeadline(ctx, fixture.sitting.ID, deadline))
			}
			connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "deadline-settle-connect")
			access := editorSealAccess(editor, fixture.sitting.ExamRevisionID, connected.Workspace.Cursor)
			command := examCommand(fixture.candidate.ID, store.ExamSubmissionSealOperation, "deadline-settle", "deadline-settle")
			access.KeyDigest = command.KeyDigest
			var target *store.ExamSubmissionSealTarget
			if !test.late {
				var resolveErr error
				target, resolveErr = submissions.ResolveSealTarget(ctx, access)
				require.NoError(t, resolveErr)
				require.True(t, target.SealAt.Before(deadline))
			}

			var closing *model.ExamSitting
			if test.close == "early" {
				closing = earlyCloseForVoluntarySeal(t, ctx, ss, fixture)
				require.True(t, closing.ClosingAt.Time.Before(deadline))
			}
			AdvanceClock(t, ss, 5*time.Second)
			if test.close != "early" {
				require.True(t, connected.Participation.LeaseExpiresAt.Equal(deadline))
				requireDeadlineLeaseLeftForSeal(t, ctx, ss, fixture, connected)
			}
			if test.close == "scheduled" {
				closing = advanceDeadlineForVoluntarySeal(t, ctx, ss, fixture, deadline)
			}
			if test.late {
				_, err := submissions.ResolveSealTarget(ctx, access)
				requireConflictConstraint(t, err, "exam_sitting_state")
				return
			}
			if closing != nil {
				require.True(t, target.SealAt.Before(closing.ClosingAt.Time))
			}
			repeated, err := submissions.ResolveSealTarget(ctx, access)
			require.NoError(t, err)
			require.True(t, target.SealAt.Equal(repeated.SealAt), "a retry keeps the first admission")

			_, err = ss.ExamAttemptWorkspace().ApplyBatch(ctx, newAttemptWorkspaceBatch(t, ctx, ss, fixture, editor,
				store.ExamAttemptWorkspaceMutation{Operation: model.AttemptWorkspaceMutationCreateDirectory,
					EntryID: model.NewAttemptWorkspaceEntryID(), DestinationPath: "late-edit"}),
				attemptWorkspaceBatchCommand(fixture.candidate.ID, "late-edit"))
			require.Error(t, err, "an admitted submit must not allow later edits")

			input := voluntarySealInput(t, ctx, ss, fixture, access, target.SealAt)
			var automatic *store.ExamSubmissionAutomaticSeal
			if closing != nil {
				automatic = automaticSealForVoluntaryRace(t, ctx, ss, submissions, fixture)
			}
			if test.automaticFirst {
				winner, sealErr := submissions.SealForSittingClose(ctx, automatic)
				require.NoError(t, sealErr)
				_, err = submissions.Seal(ctx, input, command)
				requireConflictConstraint(t, err, "exam_attempt_state")
				_, err = submissions.ResolveSealTarget(ctx, access)
				requireConflictConstraint(t, err, "exam_attempt_state")
				retained, getErr := submissions.Get(ctx, winner.Receipt.SubmissionID)
				require.NoError(t, getErr)
				require.Equal(t, model.ExamSubmissionSittingClosed, retained.Provenance)
				return
			}

			sealed, err := submissions.Seal(ctx, input, command)
			require.NoError(t, err)
			require.True(t, sealed.Receipt.SubmittedAt.Equal(target.SealAt))
			if automatic != nil {
				skipped, automaticErr := submissions.SealForSittingClose(ctx, automatic)
				require.NoError(t, automaticErr)
				require.True(t, skipped.Replayed)
				require.Equal(t, sealed.Receipt, skipped.Receipt)
				_, deliveryErr := ss.Mail().GetDelivery(ctx, automatic.Notice.Delivery.ID)
				require.True(t, store.IsNotFound(deliveryErr), "automatic replay must not queue a receipt")
				candidates, listErr := submissions.ListAutomaticSealTargets(ctx, store.ExamSubmissionAutomaticSealListOptions{
					SittingID: fixture.sitting.ID, Limit: 10,
				})
				require.NoError(t, listErr)
				require.Empty(t, candidates)
			}
			retained, err := submissions.Get(ctx, sealed.Receipt.SubmissionID)
			require.NoError(t, err)
			require.Equal(t, model.ExamSubmissionCandidateSubmitted, retained.Provenance)
			require.True(t, retained.SubmittedAt.Equal(target.SealAt))
		})
	}

	t.Run("manager preparation crossing a renewed lease at the cutoff leaves the automatic seal authoritative", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		deadline := DatabaseNow(t, ss).Add(8 * time.Second)
		require.NoError(t, probe.SetSittingDeadline(ctx, fixture.sitting.ID, deadline))
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "renew-at-cutoff")
		request := store.ExamSubmissionManagerEndRequest{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
			AttemptID: editor.AttemptID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedAttemptRevision: connected.Attempt.Revision,
			PrivateReason: "assisted end"}
		prepared, err := submissions.PrepareManagerEnd(ctx, request)
		require.NoError(t, err)
		renewed, err := ss.ExamAttemptParticipation().RenewParticipation(ctx, newTestRenewal(t, ctx, ss, editor))
		require.NoError(t, err)
		require.True(t, renewed.LeaseExpiresAt.Equal(deadline))
		AdvanceClockPast(t, ss, deadline)
		input := &store.ExamSubmissionManagerEnd{Request: request, Target: prepared.Target,
			SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID,
			AuditAt:      prepared.SealAt}
		attachManagerEndedSubmissionReceipt(t, fixture.candidate, input)
		_, err = submissions.EndByManager(ctx, input, examCommand(fixture.manager.ID, store.ExamSubmissionManagerEndOperation, "end-after-cutoff", "end-after-cutoff"))
		requireConflictConstraint(t, err, "exam_sitting_deadline_reached")
		advanceDeadlineForVoluntarySeal(t, ctx, ss, fixture, deadline)
		_, err = submissions.SealForSittingClose(ctx, automaticSealForVoluntaryRace(t, ctx, ss, submissions, fixture))
		require.NoError(t, err)
		attempt, err := ss.ExamAttemptView().Get(ctx, fixture.examID, editor.AttemptID)
		require.NoError(t, err)
		require.NotNil(t, attempt.LatestParticipation)
		require.Equal(t, model.AttemptParticipationEndSittingClosed, attempt.LatestParticipation.EndReason)
	})

	// A resolve that never sealed must not date a later submit.
	t.Run("a later submit refreshes an admission that never sealed", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "refresh-connect")
		access := editorSealAccess(editor, fixture.sitting.ExamRevisionID, connected.Workspace.Cursor)
		command := examCommand(fixture.candidate.ID, store.ExamSubmissionSealOperation, "refresh-seal", "refresh-seal")
		access.KeyDigest = command.KeyDigest
		abandoned, err := submissions.ResolveSealTarget(ctx, access)
		require.NoError(t, err)
		require.Equal(t, abandoned.SealAt, abandoned.SealAt.Truncate(time.Millisecond), "seal time is a millisecond action time")

		AdvanceClock(t, ss, 2*time.Second)
		retried, err := submissions.ResolveSealTarget(ctx, access)
		require.NoError(t, err)
		require.True(t, retried.SealAt.After(abandoned.SealAt), "a submit before the cutoff refreshes the admission")

		deadline := DatabaseNow(t, ss).Add(time.Second)
		require.NoError(t, probe.SetSittingDeadline(ctx, fixture.sitting.ID, deadline))
		AdvanceClockPast(t, ss, deadline)
		late, err := submissions.ResolveSealTarget(ctx, access)
		require.NoError(t, err)
		require.True(t, late.SealAt.Equal(retried.SealAt), "past the cutoff the latest admission seals")

		other := examCommand(fixture.candidate.ID, store.ExamSubmissionSealOperation, "another-key", "refresh-seal")
		changed := access
		changed.KeyDigest = other.KeyDigest
		_, err = submissions.ResolveSealTarget(ctx, changed)
		requireConflictConstraint(t, err, "exam_sitting_state")
		_, err = submissions.Seal(ctx, voluntarySealInput(t, ctx, ss, fixture, access, late.SealAt), other)
		requireConflictConstraint(t, err, "exam_sitting_state")
		changed = access
		changed.FinalFocusLossSequence++
		_, err = submissions.ResolveSealTarget(ctx, changed)
		requireConflictConstraint(t, err, "exam_sitting_state")

		sealed, err := submissions.Seal(ctx, voluntarySealInput(t, ctx, ss, fixture, access, late.SealAt), command)
		require.NoError(t, err)
		require.True(t, sealed.Receipt.SubmittedAt.Equal(retried.SealAt))
	})

	t.Run("a later candidate edit cannot inherit an abandoned submit", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "abandon-connect")
		access := editorSealAccess(editor, fixture.sitting.ExamRevisionID, connected.Workspace.Cursor)
		command := examCommand(fixture.candidate.ID, store.ExamSubmissionSealOperation, "abandoned", "abandoned")
		access.KeyDigest = command.KeyDigest
		target, err := submissions.ResolveSealTarget(ctx, access)
		require.NoError(t, err)
		edit, err := ss.ExamAttemptWorkspace().ApplyBatch(ctx, newAttemptWorkspaceBatch(t, ctx, ss, fixture, editor,
			store.ExamAttemptWorkspaceMutation{Operation: model.AttemptWorkspaceMutationCreateDirectory,
				EntryID: model.NewAttemptWorkspaceEntryID(), DestinationPath: "after-admission"}),
			attemptWorkspaceBatchCommand(fixture.candidate.ID, "after-admission"))
		require.NoError(t, err)
		deadline := DatabaseNow(t, ss).Add(time.Second)
		require.NoError(t, probe.SetSittingDeadline(ctx, fixture.sitting.ID, deadline))
		AdvanceClockPast(t, ss, deadline)

		_, err = submissions.ResolveSealTarget(ctx, access)
		requireConflictConstraint(t, err, "attempt_workspace_cursor")
		access.ExpectedWorkspaceCursor = edit.Changes[0].Cursor
		_, err = submissions.ResolveSealTarget(ctx, access)
		requireConflictConstraint(t, err, "exam_sitting_state")
		_, err = submissions.Seal(ctx, voluntarySealInput(t, ctx, ss, fixture, access, target.SealAt), command)
		requireConflictConstraint(t, err, "exam_sitting_state")
	})

	t.Run("an admission before the cutoff does not extend the lease", func(t *testing.T) {
		fixture := newExecutionAttemptFixture(t, ctx, ss)
		connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "lease-connect")
		require.True(t, connected.Participation.LeaseExpiresAt.Before(fixture.sitting.ScheduledEndAt))
		access := editorSealAccess(editor, fixture.sitting.ExamRevisionID, connected.Workspace.Cursor)
		target, err := submissions.ResolveSealTarget(ctx, access)
		require.NoError(t, err)

		AdvanceClockPast(t, ss, connected.Participation.LeaseExpiresAt)
		_, err = submissions.Seal(ctx, voluntarySealInput(t, ctx, ss, fixture, access, target.SealAt),
			examCommand(fixture.candidate.ID, store.ExamSubmissionSealOperation, "lease-seal", "lease-seal"))
		requireConflictConstraint(t, err, "attempt_participation_expired")
	})
}

func voluntarySealInput(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture,
	access store.ExamSubmissionSealAccess, sealAt time.Time,
) *store.ExamSubmissionSeal {
	t.Helper()
	input := &store.ExamSubmissionSeal{
		SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		Access: access, AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: sealAt,
		DomainEventID: model.NewDomainEventID(), DomainEventJobID: model.NewJobID(),
	}
	input.Notice = submissionReceiptNotice(t, fixture.candidate, input.SubmissionID, sealAt,
		model.MailTemplateExamSubmissionReceived)
	input.Recipient = new(*fixture.candidate)
	return input
}

func requireDeadlineLeaseLeftForSeal(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture,
	connected *store.ExamAttemptConnectResult,
) {
	t.Helper()
	participations := ss.ExamAttemptParticipation()
	due, err := participations.ListExpiredParticipations(ctx, 200)
	require.NoError(t, err)
	for _, item := range due {
		require.NotEqual(t, connected.Participation.ID, item.ParticipationID)
	}
	_, err = participations.ResolveParticipationExpiry(ctx, connected.Attempt.ID, connected.Participation.ID, connected.Participation.Generation)
	requireConflictConstraint(t, err, "attempt_participation_expired")
	expiry := &store.ExamAttemptParticipationExpiry{
		AttemptID: connected.Attempt.ID, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation,
		EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(), SuspensionID: model.NewAttemptSuspensionID(),
		AuditEventID: saveExamAttemptSystemAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
	_, err = participations.ExpireParticipation(ctx, expiry)
	requireConflictConstraint(t, err, "attempt_participation_not_expired")
}

func earlyCloseForVoluntarySeal(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) *model.ExamSitting {
	t.Helper()
	now := DatabaseNow(t, ss)
	delay := 5 * time.Second
	closing, err := ss.ExamSitting().EarlyClose(ctx, &store.ExamSittingManagerTransition{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage),
		ExpectedRevision: fixture.sitting.Revision, PrivateReason: "finish the sitting early", ChangedAt: now,
		FinalizeJob: newExamSittingFinalizeJob(t, fixture.sitting.ID, fixture.sitting.Revision+1, now.Add(delay)), FinalizeDelay: delay,
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID, AuditAt: now,
	}, examCommand(fixture.manager.ID, "exam.sitting.close", "early-close-voluntary", "early-close-voluntary"))
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingClosing, closing.Value.Sitting.State)
	return closing.Value.Sitting
}

func advanceDeadlineForVoluntarySeal(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture,
	deadline time.Time,
) *model.ExamSitting {
	t.Helper()
	delay := 5 * time.Second
	closing, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{
		SittingID: fixture.sitting.ID, FinalizeDelay: delay,
		FinalizeJob:  newExamSittingFinalizeJob(t, fixture.sitting.ID, fixture.sitting.Revision+1, deadline.Add(delay)),
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, fixture.sitting.ID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingClosing, closing.Value.Sitting.State)
	return closing.Value.Sitting
}

func automaticSealForVoluntaryRace(t *testing.T, ctx context.Context, ss store.Store,
	submissions store.ExamSubmissionStore, fixture examAttemptFixture,
) *store.ExamSubmissionAutomaticSeal {
	t.Helper()
	candidates, err := submissions.ListAutomaticSealTargets(ctx, store.ExamSubmissionAutomaticSealListOptions{
		SittingID: fixture.sitting.ID, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	preparation, err := submissions.PrepareAutomaticSeal(ctx, candidates[0])
	require.NoError(t, err)
	input := &store.ExamSubmissionAutomaticSeal{
		Target: candidates[0], SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, fixture.sitting.ID, fixture.unitID).ID, AuditAt: preparation.SealAt,
	}
	attachAutomaticSubmissionReceipt(t, fixture.candidate, input)
	return input
}
