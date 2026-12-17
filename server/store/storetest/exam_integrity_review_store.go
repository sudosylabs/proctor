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
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func attachResultReleaseMail(t *testing.T, candidate *model.User, input *store.ExamIntegrityReviewRelease) {
	t.Helper()
	at := input.ChangedAt
	occurrenceID, err := model.ResultReleaseOccurrenceID(input.ReviewID, input.ExpectedRevision)
	require.NoError(t, err)
	deliveryID, jobID := model.NewMailDeliveryID(), model.NewJobID()
	command, err := model.EncodeMailDeliveryCommand(model.MailDeliveryCommand{DeliveryID: deliveryID})
	require.NoError(t, err)
	job, err := model.NewJob(jobID, model.JobTypeMailDeliver, command, deliveryID.String(), at, at,
		model.MailMaximumAttempts)
	require.NoError(t, err)
	job, err = job.RequestCancellation(at)
	require.NoError(t, err)
	input.CandidateUserID = candidate.ID
	input.Recipient = new(*candidate)
	input.Notice = &store.PreparedMail{Occurrence: &model.MailOccurrence{ID: occurrenceID,
		Kind: model.MailOccurrenceResultRelease, TemplateKey: model.MailTemplateExamResultReleased,
		ActorUserID: candidate.ID, CreatedAt: at}, Delivery: &model.MailDelivery{ID: deliveryID,
		OccurrenceID: occurrenceID, JobID: jobID, TargetUserID: candidate.ID,
		TemplateKey: model.MailTemplateExamResultReleased, TemplateDigest: strings.Repeat("0", 64),
		MaskedRecipient: "c***@example.edu", State: model.MailDeliverySuppressed, CreatedAt: at, UpdatedAt: at,
		MessageDate: at, Deadline: at.Add(72 * time.Hour), MessageID: "<result." + deliveryID.String() + "@example.test>",
		PublicFailureCode: model.MailDeliveryDisabledCode, Revision: 1}, Job: job}
}

// ExamIntegrityReviewSQLProbe exposes only the independent adapter needed to
// characterize multi-node command convergence.
type ExamIntegrityReviewSQLProbe struct {
	ConcurrentPeer store.ExamIntegrityReviewStore
}

// TestExamIntegrityReviewStore verifies post-seal evidence inspection, the
// revision-fenced review lifecycle, and the deliberately narrow released
// student projection through the public store contract.
func TestExamIntegrityReviewStore(t *testing.T, ss store.Store, reviews store.ExamIntegrityReviewStore,
	probes ...ExamIntegrityReviewSQLProbe,
) {
	t.Helper()
	ctx := context.Background()
	fixture, connected, flagged, sealed, focusAccess := newIntegrityReviewFixture(t, ctx, ss, "review-main")

	lateInput := &store.ExamAttemptFocusLossDiscrepancy{Access: focusAccess,
		DiscrepancyID: model.NewIntegrityDiscrepancyID(),
		SignalID:      model.NewFocusLossSignalID(), Sequence: 3, DurationMilliseconds: 900,
		Source:       model.FocusLossSourceFullscreenExited,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)}
	lateTarget, err := ss.ExamFocusLoss().ResolveEndedFocusLossTarget(ctx, focusAccess)
	require.NoError(t, err)
	late, err := ss.ExamFocusLoss().RecordEndedFocusLoss(ctx, lateInput)
	require.NoError(t, err)
	require.True(t, late.ConsistentWith(lateTarget, focusAccess, lateInput.Sequence, lateInput.DurationMilliseconds, lateInput.Source, lateInput.DiscrepancyID, lateInput.SignalID),
		"RecordEndedFocusLoss returned a result inconsistent with its request")
	require.NotNil(t, lateTarget, "RecordEndedFocusLoss() target")
	require.NotNil(t, late, "RecordEndedFocusLoss() target")
	require.False(t, late.Duplicate, "RecordEndedFocusLoss() target")
	require.NotNil(t, late.Discrepancy, "RecordEndedFocusLoss() target")
	require.Equal(t, *lateTarget, late.Target, "RecordEndedFocusLoss() target")
	require.Equal(t, lateInput.DiscrepancyID, late.Discrepancy.ID, "RecordEndedFocusLoss() target")
	require.Equal(t, sealed.Receipt.SubmissionID, late.Discrepancy.SubmissionID, "RecordEndedFocusLoss() target")
	require.Equal(t, int64(1), late.Discrepancy.MissingBefore, "RecordEndedFocusLoss() target")
	requireSuccessfulAudit(t, ctx, ss, lateInput.AuditEventID)
	assertReviewAuditPrivate(t, ctx, ss, lateInput.AuditEventID, string(lateInput.Source))
	replayLateInput := *lateInput
	replayLateInput.DiscrepancyID, replayLateInput.SignalID = model.NewIntegrityDiscrepancyID(), model.NewFocusLossSignalID()
	replayLateInput.AuditEventID = saveExamAttemptAudit(t, ctx, ss, fixture).ID
	replayedLate, err := ss.ExamFocusLoss().RecordEndedFocusLoss(ctx, &replayLateInput)
	require.NoError(t, err)
	require.True(t, replayedLate.ConsistentWith(lateTarget, focusAccess, replayLateInput.Sequence, replayLateInput.DurationMilliseconds, replayLateInput.Source, replayLateInput.DiscrepancyID, replayLateInput.SignalID),
		"RecordEndedFocusLoss replay returned a result inconsistent with its request")
	require.NotNil(t, replayedLate)
	require.True(t, replayedLate.Duplicate)
	require.Equal(t, late.Discrepancy.ID, replayedLate.Discrepancy.ID)
	require.Equal(t, late.Discrepancy.SignalID, replayedLate.Discrepancy.SignalID)
	changedLateInput := replayLateInput
	changedLateInput.DurationMilliseconds++
	changedLateInput.AuditEventID = saveExamAttemptAudit(t, ctx, ss, fixture).ID
	_, changedErr := ss.ExamFocusLoss().RecordEndedFocusLoss(ctx, &changedLateInput)
	require.Error(t, changedErr, "RecordEndedFocusLoss(same sequence with changed semantics) succeeded")

	authorization, err := reviews.Resolve(ctx, sealed.Receipt.SubmissionID)
	require.NoError(t, err)
	require.True(t, authorization.ConsistentWith(sealed.Receipt.SubmissionID), "Resolve returned a result inconsistent with its request")
	require.NotNil(t, authorization)
	require.Equal(t, sealed.Receipt.SubmissionID, authorization.SubmissionID)
	require.Equal(t, fixture.examID, authorization.ExamID)
	require.Equal(t, fixture.sitting.ID, authorization.SittingID)
	require.Equal(t, connected.Attempt.ID, authorization.AttemptID)
	require.Equal(t, fixture.candidate.ID, authorization.CandidateUserID)
	require.Equal(t, fixture.unitID, authorization.AcademicUnitID)

	testSubmissionList(t, ctx, reviews, fixture, sealed.Receipt.SubmissionID, nil)
	testLiveEvidence(t, ctx, reviews, fixture, sealed.Receipt.SubmissionID, connected.Attempt.ID)
	snapshot, err := reviews.Get(ctx, sealed.Receipt.SubmissionID)
	require.NoError(t, err)
	require.True(t, snapshot.Authorization.ConsistentWith(sealed.Receipt.SubmissionID), "Get returned a result inconsistent with its request")
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.Submission)
	require.Equal(t, sealed.Receipt.SubmissionID, snapshot.Submission.ID)
	require.Nil(t, snapshot.Review)
	require.Empty(t, snapshot.Decisions)
	result, resultErr := reviews.GetReleasedStudentResult(ctx, connected.Attempt.ID, fixture.candidate.ID)
	require.True(t, store.IsNotFound(resultErr), "GetReleasedStudentResult(before release)")
	require.Nil(t, result, "GetReleasedStudentResult(before release)")

	flags, err := reviews.ListFlags(ctx, store.ExamIntegrityFlagListOptions{
		Scope: store.EvidenceScope{SubmissionID: sealed.Receipt.SubmissionID}, Limit: 1,
	})
	require.NoError(t, err)
	require.NotNil(t, flags, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	require.False(t, flags.HasMore, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	require.Len(t, flags.Items, 1, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	require.NotNil(t, flagged.Flag, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	require.Equal(t, flagged.Flag.ID, flags.Items[0].Flag.ID, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	require.Equal(t, 1, flags.Items[0].EvidenceCount, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	require.Equal(t, int64(0), flags.Items[0].OverflowCount, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	require.Equal(t, int64(0), flags.Items[0].UnresolvedMissingCount, "ListFlags() = %#v, flagged = %#v", flags, flagged)
	evidence, err := reviews.ListEvidence(ctx, store.ExamIntegrityEvidenceListOptions{
		Scope: store.EvidenceScope{SubmissionID: sealed.Receipt.SubmissionID}, FlagID: flagged.Flag.ID, Limit: 1,
	})
	require.NoError(t, err)
	require.NotNil(t, evidence)
	require.False(t, evidence.HasMore)
	require.Len(t, evidence.Items, 1)
	require.Equal(t, flagged.Flag.ID, evidence.Items[0].FlagID)
	require.Equal(t, connected.Attempt.ID, evidence.Items[0].AttemptID)
	discrepancies, err := reviews.ListDiscrepancies(ctx, store.ExamIntegrityDiscrepancyListOptions{
		SubmissionID: sealed.Receipt.SubmissionID, Limit: 1,
	})
	require.NoError(t, err)
	require.NotNil(t, discrepancies)
	require.False(t, discrepancies.HasMore)
	require.Len(t, discrepancies.Items, 1)
	require.Equal(t, late.Discrepancy.ID, discrepancies.Items[0].ID)

	settleReviewUploads(t, ctx, ss, fixture, connected.Attempt.ID)
	reviewID := model.NewSubmissionReviewID()
	decisionInput := &store.ExamIntegrityReviewDecisionMutation{
		SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID,
		DecisionID: model.NewIntegrityReviewDecisionID(), FlagID: flagged.Flag.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview), ExpectedReviewRevision: 0, ExpectedRevision: 0,
		Outcome: model.IntegrityReviewConfirmed, PrivateRationale: "server evidence is internally consistent",
		ChangedAt: DatabaseNow(t, ss), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture,
			sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss),
	}
	decisionCommand := examCommand(fixture.manager.ID, store.ExamIntegrityReviewDecisionOperation,
		"review-decision", "review-decision")
	decided, err := reviews.SaveDecision(ctx, decisionInput, decisionCommand)
	require.NoError(t, err)
	require.True(t, decided.ConsistentWith(sealed.Receipt.SubmissionID), "SaveDecision returned a result inconsistent with its request")
	require.NotNil(t, decided)
	require.False(t, decided.Replayed)
	require.NotNil(t, decided.Review)
	require.NotNil(t, decided.Decision)
	require.Equal(t, reviewID, decided.Review.ID)
	require.Equal(t, int64(1), decided.Review.Revision)
	require.Equal(t, decisionInput.DecisionID, decided.Decision.ID)
	require.Equal(t, int64(1), decided.Decision.Revision)
	require.Equal(t, decisionInput.PrivateRationale, decided.Decision.PrivateRationale)
	requireSuccessfulAudit(t, ctx, ss, decisionInput.AuditEventID)
	assertReviewAuditPrivate(t, ctx, ss, decisionInput.AuditEventID, decisionInput.PrivateRationale)

	replayInput := *decisionInput
	replayInput.DecisionID = model.NewIntegrityReviewDecisionID()
	replayInput.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID
	replayed, err := reviews.SaveDecision(ctx, &replayInput, decisionCommand)
	require.NoError(t, err)
	require.True(t, replayed.ConsistentWith(sealed.Receipt.SubmissionID), "SaveDecision replay returned a result inconsistent with its request")
	require.NotNil(t, replayed, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	require.True(t, replayed.Replayed, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	require.NotNil(t, replayed.Review, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	require.NotNil(t, replayed.Decision, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	require.Equal(t, decided.Review.ID, replayed.Review.ID, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	require.Equal(t, decided.Review.Revision, replayed.Review.Revision, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	require.Equal(t, decided.Decision.ID, replayed.Decision.ID, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	require.Equal(t, decided.Decision.PrivateRationale, replayed.Decision.PrivateRationale, "SaveDecision(exact replay) = %#v, first = %#v", replayed, decided)
	requireSuccessfulAudit(t, ctx, ss, replayInput.AuditEventID)

	draftInput := &store.ExamIntegrityReviewDraftMutation{
		SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview),
		ExpectedRevision: decided.Review.Revision, ManagerNotes: "private operational context",
		StudentRemarksMarkdown: "Your submission was reviewed. **No action is required.**",
		ChangedAt:              decided.Review.UpdatedAt.Add(-time.Hour), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture,
			sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss),
	}
	drafted, err := reviews.UpdateDraft(ctx, draftInput, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewDraftOperation, "review-draft", "review-draft"))
	require.NoError(t, err)
	require.True(t, drafted.ConsistentWith(sealed.Receipt.SubmissionID), "UpdateDraft returned a result inconsistent with its request")
	require.NotNil(t, drafted)
	require.NotNil(t, drafted.Review)
	require.Equal(t, int64(2), drafted.Review.Revision)
	require.False(t, drafted.Review.UpdatedAt.Before(decided.Review.UpdatedAt))
	require.Equal(t, draftInput.ManagerNotes, drafted.Review.ManagerNotes)
	require.Equal(t, draftInput.StudentRemarksMarkdown, drafted.Review.StudentRemarksMarkdown)
	assertReviewAuditPrivate(t, ctx, ss, draftInput.AuditEventID, draftInput.ManagerNotes, draftInput.StudentRemarksMarkdown)

	reviewScope := store.ExamListVisibility{ActorUserID: fixture.manager.ID, OverrideInstitutionWide: true}
	countOptions := store.ExamActionCountOptions{
		ExamIDs: []model.ExamID{fixture.examID}, ViewerUserID: fixture.manager.ID, Maximum: store.MaximumListCount,
		SittingVisibility: reviewScope, ReviewVisibility: reviewScope, SubmissionVisibility: reviewScope,
	}
	pending, err := ss.ExamAuthoring().CountExamActions(ctx, countOptions)
	require.NoError(t, err)
	require.Equal(t, new(1), pending[fixture.examID].PendingReview)
	ownScope := store.ExamListVisibility{ActorUserID: fixture.candidate.ID, OverrideInstitutionWide: true}
	countOptions.ViewerUserID = fixture.candidate.ID
	countOptions.SittingVisibility, countOptions.ReviewVisibility, countOptions.SubmissionVisibility = ownScope, ownScope, ownScope
	ownPending, err := ss.ExamAuthoring().CountExamActions(ctx, countOptions)
	require.NoError(t, err)
	require.Equal(t, new(0), ownPending[fixture.examID].PendingReview, "a viewer's own Submission is excluded")

	finalizeInput := &store.ExamIntegrityReviewFinalize{
		SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview),
		ExpectedRevision: drafted.Review.Revision, ChangedAt: DatabaseNow(t, ss).Add(2 * time.Millisecond),
		AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture,
			sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss),
	}
	finalized, err := reviews.Finalize(ctx, finalizeInput, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewFinalizeOperation, "review-finalize", "review-finalize"))
	require.NoError(t, err)
	require.True(t, finalized.ConsistentWith(sealed.Receipt.SubmissionID), "Finalize returned a result inconsistent with its request")
	require.NotNil(t, finalized)
	require.NotNil(t, finalized.Review)
	require.Equal(t, finalizeInput.ReviewID, finalized.Review.ID)
	require.Equal(t, model.SubmissionReviewFinalized, finalized.Review.State)
	require.Equal(t, model.SubmissionReviewWithheld, finalized.Review.ReleaseState)
	require.Equal(t, int64(3), finalized.Review.Revision)
	testSubmissionList(t, ctx, reviews, fixture, sealed.Receipt.SubmissionID, finalized.Review)
	require.Equal(t, 1, finalized.Review.FlagCount)
	require.Equal(t, 1, finalized.Review.EvidenceCount)
	require.Equal(t, 1, finalized.Review.DiscrepancyCount)
	require.True(t, validStoretestDigest(finalized.Review.EvidenceInventoryDigest))
	secondFinalize := *finalizeInput
	secondFinalize.ExpectedRevision = finalized.Review.Revision
	secondFinalize.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID
	_, err = reviews.Finalize(ctx, &secondFinalize, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewFinalizeOperation, "review-finalize-again", "review-finalize-again"))
	require.True(t, store.IsConflict(err), "Finalize on an already finalized Review returned %v", err)

	batchStart := &store.ExamResultReleaseBatchStart{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, AllFinalized: true,
		Audit: &model.AuditEvent{ActorID: fixture.manager.ID, Action: string(model.ActionSubmissionRelease),
			Resource:  model.Resource{Type: model.ResourceExamSitting, ID: fixture.sitting.ID.String()},
			ScopeType: model.RoleScopeAcademicUnit, ScopeID: fixture.unitID.String(),
			Status: model.AuditStatusAttempt, NodeID: "test-node"},
	}
	batchKey := examCommand(fixture.manager.ID, store.ExamResultReleaseBatchOperation, "review-bulk-release", "all-finalized")
	batch, err := reviews.ClaimResultReleaseBatch(ctx, batchStart, batchKey)
	require.NoError(t, err)
	require.NotEmpty(t, batch.Token)
	require.Equal(t, []model.SubmissionID{sealed.Receipt.SubmissionID}, batch.SubmissionIDs)
	_, err = reviews.ClaimResultReleaseBatch(ctx, batchStart, batchKey)
	require.ErrorAs(t, err, new(*store.ErrIdempotencyInProgress))
	conflictingBatchKey := examCommand(fixture.manager.ID, store.ExamResultReleaseBatchOperation, "review-bulk-release", "explicit-submissions")
	_, err = reviews.ClaimResultReleaseBatch(ctx, batchStart, conflictingBatchKey)
	require.ErrorAs(t, err, new(*store.ErrIdempotencyConflict))

	failedToken := batch.Token
	require.NoError(t, reviews.CompleteResultReleaseBatch(ctx, &store.ExamResultReleaseBatchCompletion{
		Token: failedToken, Failed: true,
	}, batchKey))
	failedAudits, err := ss.Audit().List(ctx, store.AuditListOptions{
		Resource: &model.Resource{Type: model.ResourceExamSitting, ID: fixture.sitting.ID.String()},
		Actions:  []string{string(model.ActionSubmissionRelease)}, Status: model.AuditStatusFail, Limit: 10,
		Visibility: store.AuditVisibilityScope{InstitutionWide: true},
	})
	require.NoError(t, err)
	require.Len(t, failedAudits, 1)
	require.Equal(t, "exam.integrity_review.unavailable", failedAudits[0].ErrorCode)
	batch, err = reviews.ClaimResultReleaseBatch(ctx, batchStart, batchKey)
	require.NoError(t, err)
	require.NotEqual(t, failedToken, batch.Token)
	require.Equal(t, []model.SubmissionID{sealed.Receipt.SubmissionID}, batch.SubmissionIDs)
	err = reviews.CompleteResultReleaseBatch(ctx, &store.ExamResultReleaseBatchCompletion{
		Token: failedToken, Failed: true,
	}, batchKey)
	require.ErrorAs(t, err, new(*store.ErrIdempotencyInProgress))

	lateDecision := *decisionInput
	lateDecision.ExpectedReviewRevision = finalized.Review.Revision
	lateDecision.ExpectedRevision = decided.Decision.Revision
	lateDecision.Outcome = model.IntegrityReviewDismissed
	lateDecision.PrivateRationale = "must not change a frozen Review"
	lateDecision.ChangedAt = DatabaseNow(t, ss).Add(3 * time.Millisecond)
	lateDecision.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID
	_, err = reviews.SaveDecision(ctx, &lateDecision, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewDecisionOperation, "review-late-decision", "review-late-decision"))
	require.Error(t, err, "SaveDecision(after finalization) succeeded")

	releasePreparation, err := reviews.PrepareRelease(ctx, &store.ExamIntegrityReviewReleasePrepare{Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionRelease), SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID, ExpectedRevision: finalized.Review.Revision})
	require.NoError(t, err)
	require.NotNil(t, releasePreparation)
	require.False(t, releasePreparation.Replayed)
	require.False(t, releasePreparation.ReleaseAt.IsZero())
	AdvanceClockPast(t, ss, releasePreparation.ReleaseAt.Add(time.Millisecond))
	retriedReleasePreparation, err := reviews.PrepareRelease(ctx, &store.ExamIntegrityReviewReleasePrepare{Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionRelease), SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID, ExpectedRevision: finalized.Review.Revision})
	require.NoError(t, err)
	require.NotNil(t, retriedReleasePreparation, "PrepareRelease(fresh retry)")
	require.False(t, retriedReleasePreparation.Replayed, "PrepareRelease(fresh retry)")
	require.True(t, retriedReleasePreparation.ReleaseAt.After(releasePreparation.ReleaseAt), "PrepareRelease(fresh retry)")
	releasePreparation = retriedReleasePreparation
	releaseInput := &store.ExamIntegrityReviewRelease{
		SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionRelease),
		ExpectedRevision: finalized.Review.Revision, ChangedAt: releasePreparation.ReleaseAt,
		AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture,
			sealed.Receipt.SubmissionID, model.ActionSubmissionRelease).ID,
		AuditAt: releasePreparation.ReleaseAt,
	}
	attachResultReleaseMail(t, fixture.candidate, releaseInput)
	beforeRelease, err := ss.Mail().ListDeliveries(ctx, store.MailDeliveryListOptions{
		TemplateKeys: []model.MailTemplateKey{model.MailTemplateExamResultReleased}, Limit: 200})
	require.NoError(t, err)
	require.Empty(t, beforeRelease)
	changedReleaseTime := *releaseInput
	changedReleaseTime.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionRelease).ID
	changedReleaseTime.ChangedAt = changedReleaseTime.ChangedAt.Add(24 * time.Hour)
	changedReleaseTime.AuditAt = changedReleaseTime.ChangedAt
	attachResultReleaseMail(t, fixture.candidate, &changedReleaseTime)
	if _, changedTimeErr := reviews.Release(ctx, &changedReleaseTime, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewReleaseOperation, "review-release-changed-time", "review-release-changed-time")); changedTimeErr == nil {
		require.FailNow(t, "Release(with self-consistent forged future PostgreSQL time) succeeded")
	} else {
		var conflict *store.ErrConflict
		require.ErrorAs(t, changedTimeErr, &conflict)
		require.Equal(t, "result_release_time", conflict.Constraint)
	}
	staleRecipient := *releaseInput
	staleRecipient.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionRelease).ID
	// The notice was written for a name the candidate no longer has.
	staleRecipient.Recipient = new(*releaseInput.Recipient)
	staleRecipient.Recipient.DisplayName += " (renamed)"
	_, staleErr := reviews.Release(ctx, &staleRecipient, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewReleaseOperation, "review-release-stale-recipient", "review-release-stale-recipient"))
	require.Error(t, staleErr, "Release(for a changed candidate) succeeded")
	delivery, deliveryErr := ss.Mail().GetDelivery(ctx, staleRecipient.Notice.Delivery.ID)
	require.True(t, store.IsNotFound(deliveryErr), "stale-recipient result mail")
	require.Nil(t, delivery, "stale-recipient result mail")
	rollbackInput := *releaseInput
	rollbackInput.AuditEventID = model.NewAuditEventID()
	_, rollbackErr := reviews.Release(ctx, &rollbackInput, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewReleaseOperation, "review-release-rollback", "review-release-rollback"))
	require.Error(t, rollbackErr, "Release(with missing audit) succeeded")
	delivery, deliveryErr = ss.Mail().GetDelivery(ctx, rollbackInput.Notice.Delivery.ID)
	require.True(t, store.IsNotFound(deliveryErr), "rolled-back result mail")
	require.Nil(t, delivery, "rolled-back result mail")
	stillWithheld, err := reviews.Get(ctx, sealed.Receipt.SubmissionID)
	require.NoError(t, err)
	require.Equal(t, model.SubmissionReviewWithheld, stillWithheld.Review.ReleaseState)
	released, err := reviews.Release(ctx, releaseInput, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewReleaseOperation, "review-release", "review-release"))
	require.NoError(t, err)
	require.True(t, released.ConsistentWith(sealed.Receipt.SubmissionID), "Release returned a result inconsistent with its request")
	require.NotNil(t, released)
	require.NotNil(t, released.Review)
	require.Equal(t, releaseInput.ReviewID, released.Review.ID)
	require.Equal(t, model.SubmissionReviewReleased, released.Review.ReleaseState)
	require.Equal(t, int64(4), released.Review.Revision)
	batchItems := []store.ExamResultReleaseBatchItem{{SubmissionID: sealed.Receipt.SubmissionID, Outcome: store.ExamResultReleased}}
	require.NoError(t, reviews.CompleteResultReleaseBatch(ctx, &store.ExamResultReleaseBatchCompletion{
		Token: batch.Token, Items: batchItems,
	}, batchKey))
	replayedBatch, err := reviews.ClaimResultReleaseBatch(ctx, batchStart, batchKey)
	require.NoError(t, err)
	require.Empty(t, replayedBatch.Token)
	require.Equal(t, batchItems, replayedBatch.Items, "completed all_finalized replays the now released Submission")

	testSubmissionList(t, ctx, reviews, fixture, sealed.Receipt.SubmissionID, released.Review)
	require.True(t, released.Review.ReleasedAt.Valid)
	require.True(t, released.Review.ReleasedAt.Time.Equal(releaseInput.Notice.Occurrence.CreatedAt))
	releaseDelivery, err := ss.Mail().GetDelivery(ctx, releaseInput.Notice.Delivery.ID)
	require.NoError(t, err)
	require.Equal(t, releaseInput.Notice.Occurrence.ID, releaseDelivery.OccurrenceID)
	require.Equal(t, fixture.candidate.ID, releaseDelivery.TargetUserID)
	require.Equal(t, model.MailTemplateExamResultReleased, releaseDelivery.TemplateKey)
	studentResult, err := reviews.GetReleasedStudentResult(ctx, connected.Attempt.ID, fixture.candidate.ID)
	require.NoError(t, err)
	require.Equal(t, sealed.Receipt.ReceiptCode, studentResult.ReceiptCode, "the released result names the Submission's receipt")
	replayPreparation, err := reviews.PrepareRelease(ctx, &store.ExamIntegrityReviewReleasePrepare{Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionRelease), SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID, ExpectedRevision: finalized.Review.Revision})
	require.NoError(t, err)
	require.NotNil(t, replayPreparation)
	require.True(t, replayPreparation.Replayed)
	replayRelease := *releaseInput
	replayRelease.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionRelease).ID
	replayRelease.ChangedAt, replayRelease.AuditAt = replayPreparation.ReleaseAt,
		replayPreparation.ReleaseAt
	replayRelease.Notice, replayRelease.Recipient = nil, nil
	replayedRelease, err := reviews.Release(ctx, &replayRelease, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewReleaseOperation, "review-release", "review-release"))
	require.NoError(t, err)
	require.True(t, replayedRelease.ConsistentWith(sealed.Receipt.SubmissionID), "Release replay returned a result inconsistent with its request")
	require.NotNil(t, replayedRelease)
	require.True(t, replayedRelease.Replayed)
	require.NotNil(t, replayedRelease.Review)
	require.Equal(t, replayRelease.ReviewID, replayedRelease.Review.ID)
	require.Equal(t, released.Review.ID, replayedRelease.Review.ID)
	revokeIntegrityReviewManager(t, ctx, ss, fixture)
	revokedReplay := replayRelease
	revokedReplay.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionRelease).ID
	// The application authorizes every request before it asks the Store, a retry
	// included. The Store then only reports what the first one did.
	stillReplayed, err := reviews.Release(ctx, &revokedReplay, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewReleaseOperation, "review-release", "review-release"))
	require.NoError(t, err)
	require.True(t, stillReplayed.Replayed)
	require.Equal(t, released.Review.ID, stillReplayed.Review.ID)
	refused := *releaseInput
	refused.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture, sealed.Receipt.SubmissionID, model.ActionSubmissionRelease).ID
	_, err = reviews.Release(ctx, &refused, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewReleaseOperation, "review-release-revoked", "review-release-revoked"))
	requireCommandAuthorityRefused(t, err)
	result, err = reviews.GetReleasedStudentResult(ctx, connected.Attempt.ID, fixture.candidate.ID)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, reviewID, result.ReviewID)
	require.Equal(t, sealed.Receipt.SubmissionID, result.SubmissionID)
	require.Equal(t, connected.Attempt.ID, result.AttemptID)
	require.Equal(t, fixture.candidate.ID, result.CandidateUserID)
	require.Equal(t, draftInput.StudentRemarksMarkdown, result.StudentRemarksMarkdown)
	require.False(t, result.ReleasedAt.IsZero())
	foreign, foreignErr := reviews.GetReleasedStudentResult(ctx, connected.Attempt.ID, model.NewUserID())
	require.True(t, store.IsNotFound(foreignErr), "GetReleasedStudentResult(foreign candidate)")
	require.Nil(t, foreign, "GetReleasedStudentResult(foreign candidate)")
	digestBeforeLate := released.Review.EvidenceInventoryDigest
	postReleaseInput := *lateInput
	postReleaseInput.DiscrepancyID, postReleaseInput.SignalID = model.NewIntegrityDiscrepancyID(), model.NewFocusLossSignalID()
	postReleaseInput.Sequence = 4
	postReleaseInput.AuditEventID = saveExamAttemptAudit(t, ctx, ss, fixture).ID
	postRelease, err := ss.ExamFocusLoss().RecordEndedFocusLoss(ctx, &postReleaseInput)
	require.NoError(t, err)
	require.True(t, postRelease.ConsistentWith(lateTarget, focusAccess, postReleaseInput.Sequence, postReleaseInput.DurationMilliseconds, postReleaseInput.Source, postReleaseInput.DiscrepancyID, postReleaseInput.SignalID),
		"RecordEndedFocusLoss returned a result inconsistent with its request")
	require.NotNil(t, postRelease)
	require.False(t, postRelease.Duplicate)
	require.Equal(t, int64(4), postRelease.Discrepancy.Sequence)
	unchanged, err := reviews.Get(ctx, sealed.Receipt.SubmissionID)
	require.NoError(t, err)
	require.NotNil(t, unchanged.Review)
	require.Equal(t, released.Review.Revision, unchanged.Review.Revision)
	require.Equal(t, 1, unchanged.Review.DiscrepancyCount)
	require.Equal(t, digestBeforeLate, unchanged.Review.EvidenceInventoryDigest)
	allDiscrepancies, err := reviews.ListDiscrepancies(ctx, store.ExamIntegrityDiscrepancyListOptions{
		SubmissionID: sealed.Receipt.SubmissionID, Limit: 10,
	})
	require.NoError(t, err)
	seenBefore, seenAfter := false, false
	if allDiscrepancies != nil {
		for _, item := range allDiscrepancies.Items {
			seenBefore = seenBefore || item.ID == late.Discrepancy.ID
			seenAfter = seenAfter || item.ID == postRelease.Discrepancy.ID
		}
	}
	require.NotNil(t, allDiscrepancies)
	require.False(t, allDiscrepancies.HasMore)
	require.Len(t, allDiscrepancies.Items, 2)
	require.True(t, seenBefore)
	require.True(t, seenAfter)

	testIntegrityReviewIncomplete(t, ctx, ss, reviews)
	testIntegrityReviewGappedFinalization(t, ctx, ss, reviews)
	testEndedFocusLossAfterAutomaticSeal(t, ctx, ss)
	if len(probes) > 0 && probes[0].ConcurrentPeer != nil {
		testIntegrityReviewMultiNodeReplay(t, ctx, ss, reviews, probes[0].ConcurrentPeer)
	}
}

func revokeIntegrityReviewManager(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) {
	t.Helper()
	replacement := saveUser(t, ctx, ss)
	_, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: fixture.unitID, UserID: replacement.ID, StartsAt: DatabaseNow(t, ss).Add(-time.Hour),
	})
	require.NoError(t, err)
	access, err := ss.ExamAuthoring().Access(ctx, fixture.examID, fixture.manager.ID)
	require.NoError(t, err)
	require.True(t, access.ConsistentWith(fixture.examID, fixture.unitID), "Access returned a result inconsistent with its request")
	at := DatabaseNow(t, ss)
	add := newExamManagerMutation(t, ctx, ss, fixture.examID, fixture.manager.ID, replacement.ID,
		access.Exam.Revision, false)
	add.Notices = examManagerMailNotices(t, at,
		examManagerMailRecipient{replacement.ID, model.MailTemplateExamManagerAdded})
	added, err := ss.ExamAuthoring().AddManager(ctx, add,
		examCommand(fixture.manager.ID, "exam.manager.add", "review-release-authority-add", "review-release-authority-add"))
	require.NoError(t, err)
	transferAt := at.Add(time.Millisecond)
	transfer := newExamManagerMutation(t, ctx, ss, fixture.examID, fixture.manager.ID, replacement.ID,
		added.Exam.Revision, false)
	transfer.Notices = examManagerMailNotices(t, transferAt,
		examManagerMailRecipient{fixture.manager.ID, model.MailTemplateExamOwnershipTransferredFromYou},
		examManagerMailRecipient{replacement.ID, model.MailTemplateExamOwnershipTransferredToYou})
	transferred, err := ss.ExamAuthoring().TransferOwner(ctx, transfer,
		examCommand(fixture.manager.ID, "exam.owner.transfer", "review-release-authority-transfer", "review-release-authority-transfer"))
	require.NoError(t, err)
	removeAt := transferAt.Add(time.Millisecond)
	remove := newExamManagerMutation(t, ctx, ss, fixture.examID, replacement.ID, fixture.manager.ID,
		transferred.Exam.Revision, false)
	remove.Notices = examManagerMailNotices(t, removeAt,
		examManagerMailRecipient{fixture.manager.ID, model.MailTemplateExamManagerRemoved})
	_, err = ss.ExamAuthoring().RemoveManager(ctx, remove,
		examCommand(replacement.ID, "exam.manager.remove", "review-release-authority-remove", "review-release-authority-remove"))
	require.NoError(t, err)
	revoked, err := ss.ExamAuthoring().Access(ctx, fixture.examID, fixture.manager.ID)
	require.NoError(t, err)
	require.False(t, revoked.ActorIsManager)
	require.NotEqual(t, fixture.manager.ID, revoked.Exam.OwnerUserID)
}

func testEndedFocusLossAfterAutomaticSeal(t *testing.T, ctx context.Context, ss store.Store) {
	t.Helper()
	newSuspended := func(t *testing.T, prefix string) (examAttemptFixture, *store.ExamAttemptFocusLossResult,
		store.CandidateAttemptProof) {
		t.Helper()
		policy := model.FocusLossPolicy{Enabled: true, MinimumDuration: 500 * time.Millisecond, IncidentCount: 1,
			Window: 10 * time.Second, Outcome: model.IntegrityOutcomeFlagAndSuspend}
		fixture := newExamAttemptFixtureWithFocusLoss(t, ctx, ss, &policy)
		_, access := connectFocusLossFixture(t, ctx, ss, fixture, prefix+"-connect")
		suspended := recordFocusLoss(t, ctx, ss, fixture, access, 1, 500,
			model.FocusLossSourceApplicationBackgrounded)
		require.NotNil(t, suspended.Attempt)
		require.Equal(t, model.ExamAttemptSuspended, suspended.Attempt.State)
		require.NotNil(t, suspended.Participation)
		require.Equal(t, model.AttemptParticipationEndPolicySuspended, suspended.Participation.EndReason)
		require.NotNil(t, suspended.Connection)
		require.Equal(t, model.AttemptConnectionClosePolicySuspended, suspended.Connection.CloseReason)
		require.NotNil(t, suspended.Suspension)
		return fixture, suspended, access
	}
	automaticSeal := func(t *testing.T, prefix string, fixture examAttemptFixture, attemptID model.ExamAttemptID) *store.ExamSubmissionAutomaticSealResult {
		t.Helper()
		at := DatabaseNow(t, ss)
		closing, err := ss.ExamSitting().EarlyClose(ctx, &store.ExamSittingManagerTransition{
			ExamID: fixture.examID, SittingID: fixture.sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage),
			ExpectedRevision: fixture.sitting.Revision,
			FinalizeJob:      newExamSittingFinalizeJob(t, fixture.sitting.ID, fixture.sitting.Revision+1, at),
			PrivateReason:    "seal retained late Focus Loss fixture", ChangedAt: at,
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID,
			AuditAt:      DatabaseNow(t, ss),
		}, examCommand(fixture.manager.ID, "exam.sitting.close", prefix+"-close", prefix+"-close"))
		require.NoError(t, err)
		require.NotNil(t, closing)
		require.True(t, closing.Changed)
		require.Equal(t, model.ExamSittingClosing, closing.Value.Sitting.State)
		targets, err := ss.ExamSubmission().ListAutomaticSealTargets(ctx,
			store.ExamSubmissionAutomaticSealListOptions{SittingID: fixture.sitting.ID, Limit: 10})
		require.NoError(t, err)
		require.Len(t, targets, 1, "automatic late-discrepancy targets")
		require.Equal(t, attemptID, targets[0].AttemptID, "automatic late-discrepancy targets")
		audit := saveExamSittingSystemAudit(t, ctx, ss, fixture.sitting.ID, fixture.unitID)
		preparation, err := ss.ExamSubmission().PrepareAutomaticSeal(ctx, targets[0])
		require.NoError(t, err)
		input := &store.ExamSubmissionAutomaticSeal{Target: targets[0], SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
			AuditEventID: audit.ID, AuditAt: preparation.SealAt}
		attachAutomaticSubmissionReceipt(t, fixture.candidate, input)
		sealed, err := ss.ExamSubmission().SealForSittingClose(ctx, input)
		require.NoError(t, err)
		return sealed
	}

	t.Run("preserved suspension causes remain eligible", func(t *testing.T) {
		fixture, suspended, access := newSuspended(t, "review-automatic-suspended")
		sealed := automaticSeal(t, "review-automatic-suspended", fixture, suspended.Attempt.ID)
		require.NotNil(t, sealed)
		require.True(t, sealed.Receipt.SubmissionID.IsValid())
		require.False(t, sealed.ConnectionClosed)
		target, err := ss.ExamFocusLoss().ResolveEndedFocusLossTarget(ctx, access)
		require.NoError(t, err)
		input := &store.ExamAttemptFocusLossDiscrepancy{Access: access,
			DiscrepancyID: model.NewIntegrityDiscrepancyID(),
			SignalID:      model.NewFocusLossSignalID(), Sequence: 2, DurationMilliseconds: 700,
			Source:       model.FocusLossSourceFullscreenExited,
			AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)}
		recorded, err := ss.ExamFocusLoss().RecordEndedFocusLoss(ctx, input)
		require.NoError(t, err)
		require.True(t, recorded.ConsistentWith(target, access, input.Sequence, input.DurationMilliseconds, input.Source, input.DiscrepancyID, input.SignalID),
			"RecordEndedFocusLoss returned a result inconsistent with its request")
		require.NotNil(t, target, "automatic suspended late discrepancy target")
		require.Equal(t, sealed.Receipt.SubmissionID, target.SubmissionID, "automatic suspended late discrepancy target")
		require.NotNil(t, recorded, "automatic suspended late discrepancy target")
		require.NotNil(t, recorded.Discrepancy, "automatic suspended late discrepancy target")
		require.Equal(t, sealed.Receipt.SubmissionID, recorded.Discrepancy.SubmissionID, "automatic suspended late discrepancy target")
	})

	t.Run("selector is pinned to submission generation", func(t *testing.T) {
		fixture, suspended, oldAccess := newSuspended(t, "review-automatic-selector")
		reallow := &store.ExamAttemptReallow{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
			AttemptID: suspended.Attempt.ID, SuspensionID: suspended.Suspension.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage),
			ExpectedRevision: suspended.Attempt.Revision, PrivateReason: "resume exact retained generation",
			AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID,
			AuditAt:      DatabaseNow(t, ss)}
		_, err := ss.ExamAttemptSupervision().ReallowAttempt(ctx, reallow, examCommand(fixture.manager.ID,
			store.ExamAttemptReallowOperation, "review-automatic-selector-reallow", "review-automatic-selector-reallow"))
		require.NoError(t, err)
		connected, currentAccess := connectFocusLossFixture(t, ctx, ss, fixture, "review-automatic-selector-reconnect")
		sealed := automaticSeal(t, "review-automatic-selector", fixture, connected.Attempt.ID)
		_, err = ss.ExamFocusLoss().ResolveEndedFocusLossTarget(ctx, oldAccess)
		require.Error(t, err, "ResolveEndedFocusLossTarget(previous generation) succeeded")
		current, err := ss.ExamFocusLoss().ResolveEndedFocusLossTarget(ctx, currentAccess)
		require.NoError(t, err)
		require.NotNil(t, current)
		require.Equal(t, sealed.Receipt.SubmissionID, current.SubmissionID)
		require.Equal(t, connected.Participation.ID, current.ParticipationID)
		require.Equal(t, connected.Participation.Generation, current.Generation)
	})
}

func newIntegrityReviewFixture(t *testing.T, ctx context.Context, ss store.Store, prefix string) (
	examAttemptFixture, *store.ExamAttemptConnectResult, *store.ExamAttemptFocusLossResult, *store.ExamSubmissionSealResult,
	store.CandidateAttemptProof,
) {
	return newIntegrityReviewFixtureWithFinalSequence(t, ctx, ss, prefix, 1)
}

func newIntegrityReviewFixtureWithFinalSequence(t *testing.T, ctx context.Context, ss store.Store, prefix string,
	finalSequence int64,
) (
	examAttemptFixture, *store.ExamAttemptConnectResult, *store.ExamAttemptFocusLossResult, *store.ExamSubmissionSealResult,
	store.CandidateAttemptProof,
) {
	t.Helper()
	policy := model.FocusLossPolicy{Enabled: true, MinimumDuration: 500 * time.Millisecond, IncidentCount: 1,
		Window: 10 * time.Second, Outcome: model.IntegrityOutcomeFlag}
	fixture := newExamAttemptFixtureWithFocusLoss(t, ctx, ss, &policy)
	connected, access := connectFocusLossFixture(t, ctx, ss, fixture, prefix+"-connect")
	flagged := recordFocusLoss(t, ctx, ss, fixture, access, 1, 500, model.FocusLossSourceApplicationBackgrounded)
	require.NotNil(t, flagged.Flag)
	require.True(t, flagged.FlagCreated)
	require.True(t, flagged.ThresholdCrossed)
	sealAccess := store.ExamSubmissionSealAccess{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                connected.Attempt.ID,
			ParticipationID:          connected.Participation.ID,
			Generation:               connected.Participation.Generation,
			ConnectionID:             connected.Connection.ID,
			CandidateUserID:          fixture.candidate.ID,
			SessionID:                fixture.session.ID,
			ContinuityCredentialHash: access.ContinuityCredentialHash,
		},
		ExpectedCurrentRevisionID: fixture.sitting.ExamRevisionID,
		ExpectedWorkspaceCursor:   connected.Workspace.Cursor,
		FinalFocusLossSequence:    finalSequence,
	}
	sealTarget, err := ss.ExamSubmission().ResolveSealTarget(ctx, sealAccess)
	require.NoError(t, err)
	sealInput := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), Access: sealAccess,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID,
		AuditAt:      sealTarget.SealAt}
	attachSubmissionReceipt(t, ctx, ss, fixture.candidate, sealInput)
	sealed, err := ss.ExamSubmission().Seal(ctx, sealInput, examCommand(fixture.candidate.ID,
		store.ExamSubmissionSealOperation, prefix+"-seal", prefix+"-seal"))
	require.NoError(t, err)
	return fixture, connected, flagged, sealed, access
}

func testIntegrityReviewGappedFinalization(t *testing.T, ctx context.Context, ss store.Store,
	reviews store.ExamIntegrityReviewStore,
) {
	t.Helper()
	fixture, connected, flagged, sealed, _ := newIntegrityReviewFixtureWithFinalSequence(t, ctx, ss, "review-gapped", 2)
	settleReviewUploads(t, ctx, ss, fixture, connected.Attempt.ID)
	snapshot, err := reviews.Get(ctx, sealed.Receipt.SubmissionID)
	require.NoError(t, err)
	require.True(t, snapshot.Authorization.ConsistentWith(sealed.Receipt.SubmissionID), "Get returned a result inconsistent with its request")
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.Submission)
	require.Equal(t, model.SubmissionIntegrityGapped, snapshot.Submission.IntegrityState)
	require.Equal(t, int64(1), snapshot.Submission.UnresolvedIntegrityCount)
	reviewID := model.NewSubmissionReviewID()
	decisionInput := &store.ExamIntegrityReviewDecisionMutation{SubmissionID: sealed.Receipt.SubmissionID,
		ReviewID: reviewID, DecisionID: model.NewIntegrityReviewDecisionID(), FlagID: flagged.Flag.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview), Outcome: model.IntegrityReviewInconclusive,
		PrivateRationale: "The final client sequence retained one explicit gap.", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture, sealed.Receipt.SubmissionID,
			model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}
	decided, err := reviews.SaveDecision(ctx, decisionInput, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewDecisionOperation, "review-gapped-decision", "review-gapped-decision"))
	require.NoError(t, err)
	finalize := &store.ExamIntegrityReviewFinalize{SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview), ExpectedRevision: decided.Review.Revision, ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture, sealed.Receipt.SubmissionID,
			model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}
	finalized, err := reviews.Finalize(ctx, finalize, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewFinalizeOperation, "review-gapped-finalize", "review-gapped-finalize"))
	require.NoError(t, err)
	require.NotNil(t, finalized)
	require.NotNil(t, finalized.Review)
	require.Equal(t, finalize.ReviewID, finalized.Review.ID)
	require.Equal(t, model.SubmissionReviewFinalized, finalized.Review.State)
}

func testIntegrityReviewIncomplete(t *testing.T, ctx context.Context, ss store.Store, reviews store.ExamIntegrityReviewStore) {
	t.Helper()
	fixture, connected, _, sealed, _ := newIntegrityReviewFixture(t, ctx, ss, "review-incomplete")
	settleReviewUploads(t, ctx, ss, fixture, connected.Attempt.ID)
	reviewID := model.NewSubmissionReviewID()
	draft := &store.ExamIntegrityReviewDraftMutation{SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview), ExpectedRevision: 0, ManagerNotes: "awaiting evidence decision",
		ChangedAt: DatabaseNow(t, ss), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture,
			sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}
	created, err := reviews.UpdateDraft(ctx, draft, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewDraftOperation, "review-incomplete-draft", "review-incomplete-draft"))
	require.NoError(t, err)
	finalize := &store.ExamIntegrityReviewFinalize{SubmissionID: sealed.Receipt.SubmissionID, ReviewID: reviewID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview), ExpectedRevision: created.Review.Revision, ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture,
			sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}
	_, err = reviews.Finalize(ctx, finalize, examCommand(fixture.manager.ID,
		store.ExamIntegrityReviewFinalizeOperation, "review-incomplete-finalize", "review-incomplete-finalize"))
	require.Error(t, err, "Finalize(with undecided Flag) succeeded")
}

func testIntegrityReviewMultiNodeReplay(t *testing.T, ctx context.Context, ss store.Store,
	reviews, peer store.ExamIntegrityReviewStore,
) {
	t.Helper()
	fixture, _, flagged, sealed, _ := newIntegrityReviewFixture(t, ctx, ss, "review-peer")
	input := &store.ExamIntegrityReviewDecisionMutation{SubmissionID: sealed.Receipt.SubmissionID,
		ReviewID: model.NewSubmissionReviewID(), DecisionID: model.NewIntegrityReviewDecisionID(), FlagID: flagged.Flag.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionSubmissionReview), Outcome: model.IntegrityReviewInconclusive, PrivateRationale: "bounded uncertainty remains",
		ChangedAt: DatabaseNow(t, ss), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, fixture,
			sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}
	command := examCommand(fixture.manager.ID, store.ExamIntegrityReviewDecisionOperation,
		"review-peer-decision", "review-peer-decision")
	first, err := reviews.SaveDecision(ctx, input, command)
	require.NoError(t, err)
	replay := *input
	replay.ReviewID, replay.DecisionID = model.NewSubmissionReviewID(), model.NewIntegrityReviewDecisionID()
	replay.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, fixture,
		sealed.Receipt.SubmissionID, model.ActionSubmissionReview).ID
	second, err := peer.SaveDecision(ctx, &replay, command)
	require.NoError(t, err)
	require.NotNil(t, first, "multi-node Review replay = first")
	require.NotNil(t, second, "multi-node Review replay = first")
	require.False(t, first.Replayed, "multi-node Review replay = first")
	require.True(t, second.Replayed, "multi-node Review replay = first")
	require.Equal(t, second.Review.ID, first.Review.ID, "multi-node Review replay = first")
	require.Equal(t, second.Decision.ID, first.Decision.ID, "multi-node Review replay = first")
}

func saveIntegrityReviewAudit(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture,
	submissionID model.SubmissionID, action model.Action,
) *model.AuditEvent {
	t.Helper()
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: fixture.manager.ID, Action: string(action),
		Resource:  model.Resource{Type: model.ResourceSubmission, ID: submissionID.String()},
		ScopeType: model.RoleScopeAcademicUnit, ScopeID: fixture.unitID.String(), Status: model.AuditStatusAttempt,
		NodeID: "test-node"})
	require.NoError(t, err)
	return audit
}

func assertReviewAuditPrivate(t *testing.T, ctx context.Context, ss store.Store, auditID model.AuditEventID, forbidden ...string) {
	t.Helper()
	audit, err := ss.Audit().Get(ctx, auditID)
	require.NoError(t, err)
	for _, value := range forbidden {
		if value != "" {
			require.False(t, bytes.Contains(audit.Parameters, []byte(value)), "Integrity Review audit exposed private text %q: parameters=%s result=%s", value, audit.Parameters, audit.Result)
			require.False(t, bytes.Contains(audit.Result, []byte(value)), "Integrity Review audit exposed private text %q: parameters=%s result=%s", value, audit.Parameters, audit.Result)
		}
	}
}

// testSubmissionList checks the sitting's one sealed Submission as the
// submission lists read it, whose review is review, or none when nil.
func testSubmissionList(
	t *testing.T,
	ctx context.Context,
	reviews store.ExamIntegrityReviewStore,
	fixture examAttemptFixture,
	submissionID model.SubmissionID,
	review *model.SubmissionReview,
) {
	t.Helper()
	sitting := func(reviewVisible bool, filter store.SubmissionListFilter) *store.SubmissionListPage {
		t.Helper()
		page, err := reviews.ListSubmissions(ctx, store.SubmissionListOptions{
			ExamID: fixture.examID, SittingID: fixture.sitting.ID, ReviewVisible: reviewVisible,
			ExcludeCandidateUserID: fixture.manager.ID, Filter: filter, Sort: store.SubmissionListBySubmitted,
			IncludeCounts: true, Limit: 10,
		})
		require.NoError(t, err)
		require.NotNil(t, page.Counts)
		require.Equal(t, int64(1), page.Counts.Total, "counts ignore the filter")
		return page
	}

	page := sitting(true, store.SubmissionListFilter{})
	require.Len(t, page.Items, 1)
	item := page.Items[0]
	require.Equal(t, submissionID, item.SubmissionID)
	require.Equal(t, fixture.candidate.ID, item.Candidate.UserID)
	require.True(t, item.ReceiptCode.IsValid())
	require.Equal(t, fixture.examID, item.ExamID)
	require.Equal(t, fixture.sitting.ID, item.SittingID)
	require.Equal(t, item.FlagCount, page.Counts.Flags)
	require.True(t, item.ReviewVisible)
	state := store.SubmissionListReviewNone
	released := int64(0)
	if review == nil {
		require.Nil(t, item.Review)
	} else {
		require.NotNil(t, item.Review)
		require.Equal(t, review.ID, item.Review.ID)
		require.Equal(t, review.State, item.Review.State)
		require.Equal(t, review.ReleaseState, item.Review.ReleaseState)
		require.Equal(t, review.Revision, item.Review.Revision)
		state = store.SubmissionListReviewState(review.State)
		if review.ReleaseState == model.SubmissionReviewReleased {
			released = 1
		}
	}
	require.NotNil(t, page.Counts.Released)
	require.Equal(t, released, *page.Counts.Released)
	require.Len(t, sitting(true, store.SubmissionListFilter{ReviewStates: []store.SubmissionListReviewState{state}}).Items, 1)
	other := store.SubmissionListReviewDraft
	if state == store.SubmissionListReviewDraft {
		other = store.SubmissionListReviewNone
	}
	require.Empty(t, sitting(true, store.SubmissionListFilter{ReviewStates: []store.SubmissionListReviewState{other}}).Items)
	hasFlags := item.FlagCount > 0
	require.Len(t, sitting(true, store.SubmissionListFilter{HasFlags: &hasFlags}).Items, 1)

	hidden := sitting(false, store.SubmissionListFilter{})
	require.Len(t, hidden.Items, 1)
	require.False(t, hidden.Items[0].ReviewVisible)
	require.Nil(t, hidden.Items[0].Review, "a reader who may not see reviews gets none")
	require.Nil(t, hidden.Counts.Reviewed)
	require.Empty(t, sitting(false, store.SubmissionListFilter{ReviewStates: []store.SubmissionListReviewState{state}}).Items,
		"a review filter never matches a review the reader may not see")

	namePage, err := reviews.ListSubmissions(ctx, store.SubmissionListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		Sort: store.SubmissionListByName, Limit: 1,
	})
	require.NoError(t, err)
	require.Len(t, namePage.Items, 1)
	nextNamePage, err := reviews.ListSubmissions(ctx, store.SubmissionListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		Sort: store.SubmissionListByName, Limit: 1, After: &store.SubmissionListCursor{SubmissionID: namePage.Items[0].SubmissionID},
	})
	require.NoError(t, err)
	require.Empty(t, nextNamePage.Items, "the name cursor seeks by the referenced Submission")
	_, err = reviews.ListSubmissions(ctx, store.SubmissionListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		Sort: store.SubmissionListByName, Limit: 1, After: &store.SubmissionListCursor{SubmissionID: model.NewSubmissionID()},
	})
	var staleCursor *store.ErrInvalidInput
	require.ErrorAs(t, err, &staleCursor, "a stale anchor must not silently end the list")
	require.Equal(t, "cursor", staleCursor.Field)

	own, err := reviews.ListSubmissions(ctx, store.SubmissionListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.candidate.ID,
		Sort: store.SubmissionListByName, Limit: 10,
	})
	require.NoError(t, err)
	require.Empty(t, own.Items, "a reader never lists their own Submission")

	everyone := store.ExamListVisibility{ActorUserID: fixture.manager.ID, OverrideInstitutionWide: true}
	nobody := store.ExamListVisibility{ActorUserID: fixture.manager.ID}
	across := func(view, review store.ExamListVisibility, filter store.SubmissionListFilter) []store.SubmissionListItem {
		t.Helper()
		page, err := reviews.ListSubmissions(ctx, store.SubmissionListOptions{
			Visibility: &view, ReviewVisibility: &review, ExcludeCandidateUserID: fixture.manager.ID,
			Filter: filter, Sort: store.SubmissionListBySubmitted, Limit: 200,
		})
		require.NoError(t, err)
		require.Nil(t, page.Counts)
		var mine []store.SubmissionListItem
		for _, item := range page.Items {
			if item.SittingID == fixture.sitting.ID {
				mine = append(mine, item)
			}
		}
		return mine
	}
	listed := across(everyone, everyone, store.SubmissionListFilter{})
	require.Len(t, listed, 1)
	require.NotEmpty(t, listed[0].ExamTitle)
	require.True(t, listed[0].ReviewVisible)
	require.Empty(t, across(nobody, everyone, store.SubmissionListFilter{}), "a scoped viewer sees nothing outside their scopes")
	viewOnly := across(everyone, nobody, store.SubmissionListFilter{})
	require.Len(t, viewOnly, 1)
	require.False(t, viewOnly[0].ReviewVisible)
	require.Nil(t, viewOnly[0].Review)
	require.Empty(t, across(everyone, nobody, store.SubmissionListFilter{ReviewStates: []store.SubmissionListReviewState{state}}),
		"review filters reach only rows whose review the reader may see")
}

// testLiveEvidence reads a sealed attempt's evidence through the live,
// attempt-scoped reads, which agree with the Submission's reads.
func testLiveEvidence(
	t *testing.T,
	ctx context.Context,
	reviews store.ExamIntegrityReviewStore,
	fixture examAttemptFixture,
	submissionID model.SubmissionID,
	attemptID model.ExamAttemptID,
) {
	t.Helper()
	scope, err := reviews.ResolveLiveEvidence(ctx, attemptID)
	require.NoError(t, err)
	require.Equal(t, fixture.examID, scope.ExamID)
	require.Equal(t, fixture.sitting.ID, scope.SittingID)
	require.Equal(t, fixture.candidate.ID, scope.CandidateUserID)
	require.True(t, scope.Submitted)
	require.False(t, scope.Retired)
	require.False(t, scope.AsOf.IsZero())
	_, err = reviews.ResolveLiveEvidence(ctx, model.NewExamAttemptID())
	require.True(t, store.IsNotFound(err))

	sealedFlags, err := reviews.ListFlags(ctx, store.ExamIntegrityFlagListOptions{Scope: store.EvidenceScope{SubmissionID: submissionID}, Limit: 100})
	require.NoError(t, err)
	live, err := reviews.ListFlags(ctx, store.ExamIntegrityFlagListOptions{Scope: store.EvidenceScope{AttemptID: attemptID}, Limit: 100})
	require.NoError(t, err)
	require.Equal(t, sealedFlags.Items, live.Items, "the live read shows what the Submission's read shows")
	require.NotEmpty(t, live.Items)

	_, err = reviews.ListFlags(ctx, store.ExamIntegrityFlagListOptions{
		Scope: store.EvidenceScope{AttemptID: attemptID, SubmissionID: submissionID}, Limit: 100,
	})
	var invalidScope *store.ErrInvalidInput
	require.ErrorAs(t, err, &invalidScope, "a scope must name just one lineage")

	future := store.LiveEvidenceWindow{From: model.NowUTC().Add(time.Hour)}
	none, err := reviews.ListFlags(ctx, store.ExamIntegrityFlagListOptions{Scope: store.EvidenceScope{AttemptID: attemptID}, Window: future, Limit: 100})
	require.NoError(t, err)
	require.Empty(t, none.Items, "the window keeps only records inside it")

	evidence, err := reviews.ListEvidence(ctx, store.ExamIntegrityEvidenceListOptions{Scope: store.EvidenceScope{AttemptID: attemptID},
		FlagID: live.Items[0].Flag.ID, Limit: 100})
	require.NoError(t, err)
	require.Len(t, evidence.Items, live.Items[0].EvidenceCount)

	conditions, err := reviews.ListNativeConditions(ctx, store.NativeConditionListOptions{Scope: store.EvidenceScope{AttemptID: attemptID}, Limit: 100})
	require.NoError(t, err)
	require.NotNil(t, conditions.Items)

	timeline, err := reviews.ListLiveTimeline(ctx, store.LiveTimelineListOptions{AttemptID: attemptID, Limit: 100})
	require.NoError(t, err)
	flags := 0
	for i, item := range timeline.Items {
		if i > 0 {
			require.False(t, item.At.Before(timeline.Items[i-1].At), "the timeline is in time order")
		}
		if item.Kind == store.LiveTimelineFlag {
			flags++
			require.NotNil(t, item.Flag)
		}
	}
	require.Equal(t, len(live.Items), flags)
	if len(timeline.Items) > 1 {
		first, err := reviews.ListLiveTimeline(ctx, store.LiveTimelineListOptions{AttemptID: attemptID, Limit: 1})
		require.NoError(t, err)
		require.True(t, first.HasMore)
		id := ""
		switch head := first.Items[0]; {
		case head.Flag != nil:
			id = head.Flag.Flag.ID.String()
		case head.Evidence != nil:
			id = head.Evidence.ID.String()
		default:
			id = head.NativeCondition.ID.String()
		}
		rest, err := reviews.ListLiveTimeline(ctx, store.LiveTimelineListOptions{AttemptID: attemptID, Limit: 100,
			After: &store.LiveTimelineCursor{At: first.Items[0].At, Kind: first.Items[0].Kind, ID: id}})
		require.NoError(t, err)
		require.Len(t, rest.Items, len(timeline.Items)-1, "the keyset resumes after the last entry")
	}
}
