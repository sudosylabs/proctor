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

// settleReviewUploads advances beyond the delivery window and runs the same
// audited expiry transitions that make a sealed attempt ready for review.
func settleReviewUploads(t *testing.T, ctx context.Context, ss store.Store, f examAttemptFixture, attemptID model.ExamAttemptID) {
	t.Helper()
	deadline := DatabaseNow(t, ss).Add(time.Second).Truncate(time.Millisecond)
	require.NoError(t, seeder(ss).SeedDeliveryUploadDeadline(ctx, attemptID, deadline))
	AdvanceClockPast(t, ss, deadline)
	due, err := ss.DeliveryBudget().ListExpiredDeliveries(ctx, 200)
	require.NoError(t, err)
	for _, delivery := range due {
		if delivery.AttemptID != attemptID {
			continue
		}
		changed, expireErr := ss.DeliveryBudget().ExpireDelivery(ctx, &store.DeliveryExpiry{
			Due: delivery, AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: DatabaseNow(t, ss),
		})
		require.NoError(t, expireErr)
		require.True(t, changed)
	}
}

// TestDeliveryExpiryStore verifies abandoned delivery converges without a client
// status request, a fabricated receipt, quota refund or sealed-content mutation.
func TestDeliveryExpiryStore(t *testing.T, ss store.Store, corrupt ...func(string, string) func()) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f, connected, access := newBrowserActivityFixture(t, ctx, ss, "delivery-expiry")
	source := browserSourceID(7001)
	_, err := startBrowserSourceFixture(t, ctx, ss, &store.BrowserActivitySourceStart{Access: access, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, SourceSessionID: source})
	require.NoError(t, err)
	_, err = appendBrowserActivityFixture(t, ctx, ss, &store.BrowserActivityAppend{Access: access, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, SourceSessionID: source, Events: []model.BrowserActivityEvent{browserActivityEvent(2, model.BrowserActivityOpened, f.revisionID)}})
	require.NoError(t, err)
	native := store.NativeDeliveryAccess{Access: access, StreamID: connected.Security.DeliveryStreamID, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation}
	_, err = ss.NativeDelivery().DeclareNativeDeliveryGaps(ctx, &store.NativeDeliveryGapDeclaration{Access: native, Declaration: model.DeclareDeliveryGaps{DeclarationID: model.NewID(), AllocatedThroughSequence: 4, Ranges: []model.SequenceRange{{First: 1, Last: 1}}, Reason: "spool_lost"}, AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: DatabaseNow(t, ss)}, examCommand(f.candidate.ID, store.NativeDeliveryGapsOperation, "expiry-gap", "expiry-gap"))
	require.NoError(t, err)
	seal := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), Access: store.ExamSubmissionSealAccess{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                connected.Attempt.ID,
			ParticipationID:          connected.Participation.ID,
			Generation:               connected.Participation.Generation,
			ConnectionID:             connected.Connection.ID,
			CandidateUserID:          f.candidate.ID,
			SessionID:                f.session.ID,
			ContinuityCredentialHash: access.ContinuityCredentialHash,
		},
		ExpectedCurrentRevisionID: f.revisionID,
		ExpectedWorkspaceCursor:   connected.Workspace.Cursor,
	}, AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: DatabaseNow(t, ss)}
	attachSubmissionReceipt(t, ctx, ss, f.candidate, seal)
	sealed, err := ss.ExamSubmission().Seal(ctx, seal, examCommand(f.candidate.ID, store.ExamSubmissionSealOperation, "expiry-seal", "expiry-seal"))
	require.NoError(t, err)
	due, err := ss.DeliveryBudget().ListExpiredDeliveries(ctx, 200)
	require.NoError(t, err)
	require.Empty(t, due, "unexpired upload selected")
	subID := sealed.Receipt.SubmissionID
	draft, err := ss.ExamIntegrityReview().UpdateDraft(ctx, &store.ExamIntegrityReviewDraftMutation{SubmissionID: subID, ReviewID: model.NewSubmissionReviewID(), Authority: examAuthority(t, ctx, ss, f.examID, f.manager.ID, model.ActionSubmissionReview), ChangedAt: DatabaseNow(t, ss), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, f, subID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}, examCommand(f.manager.ID, store.ExamIntegrityReviewDraftOperation, "expiry-review", "expiry-review"))
	require.NoError(t, err)
	finalize := func(revision int64, key string) (*store.ExamIntegrityReviewMutationResult, error) {
		return ss.ExamIntegrityReview().Finalize(ctx, &store.ExamIntegrityReviewFinalize{
			SubmissionID: subID, ReviewID: draft.Review.ID, ExpectedRevision: revision, Authority: examAuthority(t, ctx, ss, f.examID, f.manager.ID, model.ActionSubmissionReview),
			ChangedAt: DatabaseNow(t, ss), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, f, subID, model.ActionSubmissionReview).ID,
			AuditAt: DatabaseNow(t, ss),
		}, examCommand(f.manager.ID, store.ExamIntegrityReviewFinalizeOperation, key, key))
	}
	_, err = finalize(draft.Review.Revision, "expiry-review-open")
	requireConflictConstraint(t, err, "integrity_review_uploads_open")
	// A short upload window isolates expiry from the Session's own deadline.
	deadline := DatabaseNow(t, ss).Add(time.Minute).Truncate(time.Millisecond)
	require.NoError(t, seeder(ss).SeedDeliveryUploadDeadline(ctx, connected.Attempt.ID, deadline))
	AdvanceClockPast(t, ss, deadline)
	_, err = finalize(draft.Review.Revision, "expiry-review-before-sweep")
	requireConflictConstraint(t, err, "integrity_review_uploads_open")
	readAccess := access
	readAccess.ConnectionID = ""
	readAccess.ContinuityCredentialHash = ""
	preview, err := ss.BrowserDelivery().BrowserSourceStatus(ctx, store.BrowserDeliveryAccess{Access: readAccess, SourceSessionID: source, ParticipationID: connected.Participation.ID})
	require.NoError(t, err)
	require.True(t, preview.Closure.UnknownTail, "status did not project elapsed deadline")
	nativePreviewAccess := native
	nativePreviewAccess.Access = readAccess
	nativePreview, err := ss.NativeDelivery().NativeDeliveryStatus(ctx, nativePreviewAccess)
	require.NoError(t, err)
	require.True(t, nativePreview.Closure.UnknownTail, "native status did not project expiry")
	require.Equal(t, int64(4), nativePreview.TerminalMissingThroughSequence, "native status did not project expiry")
	_, err = ss.NativeDelivery().ResolveNativeDeliveryTarget(ctx, nativePreviewAccess)
	require.NoError(t, err)
	untouched, err := ss.ExamIntegrityReview().Get(ctx, subID)
	require.NoError(t, err)
	require.Equal(t, model.SubmissionReviewDraft, untouched.Review.State)
	require.Equal(t, draft.Review.Revision, untouched.Review.Revision, "read-only status changed the Review")

	due, err = ss.DeliveryBudget().ListExpiredDeliveries(ctx, 200)
	require.NoError(t, err)
	require.Len(t, due, 2)
	for _, d := range due {
		input := &store.DeliveryExpiry{Due: d, AuditEventID: model.NewAuditEventID(), AuditAt: DatabaseNow(t, ss)}
		_, err = ss.DeliveryBudget().ExpireDelivery(ctx, input)
		require.Error(t, err, "expiry committed without audit")
		input.AuditEventID = saveExamAttemptAudit(t, ctx, ss, f).ID
		if d.Family == "native" && len(corrupt) > 0 {
			for _, raw := range []string{`{`, `{}`, `{"closed_at":"2026-09-09T12:00:00Z"}`} {
				restore := corrupt[0](d.SourceID, raw)
				changed, corruptErr := ss.DeliveryBudget().ExpireDelivery(ctx, input)
				restore()
				require.False(t, changed, "corrupt expiry closure: changed")
				require.ErrorIs(t, corruptErr, store.ErrInvalidState, "corrupt expiry closure: changed")
			}
		}
		changed, expireErr := ss.DeliveryBudget().ExpireDelivery(ctx, input)
		require.NoError(t, expireErr)
		require.True(t, changed, "first expiry was not committed")
		input.AuditEventID = saveExamAttemptAudit(t, ctx, ss, f).ID
		changed, expireErr = ss.DeliveryBudget().ExpireDelivery(ctx, input)
		require.NoError(t, expireErr)
		require.False(t, changed, "expiry replay repeated transition")
	}
	due, err = ss.DeliveryBudget().ListExpiredDeliveries(ctx, 200)
	require.NoError(t, err)
	require.Empty(t, due, "settled owners remain in expiry scan")
	access.ConnectionID = ""
	access.ContinuityCredentialHash = ""
	status, err := ss.BrowserDelivery().BrowserSourceStatus(ctx, store.BrowserDeliveryAccess{Access: access, SourceSessionID: source, ParticipationID: connected.Participation.ID})
	require.NoError(t, err)
	require.Equal(t, int64(0), status.HighestContiguous)
	require.Equal(t, int64(2), status.HighestSeen)
	require.Equal(t, int64(2), status.SettledThrough)
	require.Equal(t, int64(2), status.TerminalMissingThrough)
	require.True(t, status.Closure.UnknownTail)
	native.Access = access
	nativeStatus, err := ss.NativeDelivery().NativeDeliveryStatus(ctx, native)
	require.NoError(t, err)
	require.Equal(t, int64(0), nativeStatus.HighestContiguousBatchSequence)
	require.Equal(t, int64(4), nativeStatus.SettledThroughBatchSequence)
	require.Equal(t, int64(4), nativeStatus.TerminalMissingThroughSequence)
	settled, err := ss.ExamIntegrityReview().Get(ctx, subID)
	require.NoError(t, err)
	require.Equal(t, model.SubmissionReviewDraft, settled.Review.State)
	require.Greater(t, settled.Review.Revision, draft.Review.Revision, "audited expiry failed to invalidate changed settlement")
	submission, err := ss.ExamSubmission().Get(ctx, sealed.Receipt.SubmissionID)
	require.NoError(t, err)
	require.Equal(t, sealed.Receipt.ManifestDigest, submission.ManifestDigest)
	require.Equal(t, "incomplete", submission.BrowserActivity.State)
	require.Equal(t, int64(0), submission.BrowserActivity.PendingSourceCount)
	require.Equal(t, int64(1), submission.BrowserActivity.SourceCount)

	finalized, err := finalize(settled.Review.Revision, "expiry-review-final")
	require.NoError(t, err)
	prepared, err := ss.ExamIntegrityReview().PrepareRelease(ctx, &store.ExamIntegrityReviewReleasePrepare{Authority: examAuthority(t, ctx, ss, f.examID, f.manager.ID, model.ActionSubmissionRelease),
		SubmissionID: subID, ReviewID: finalized.Review.ID, ExpectedRevision: finalized.Review.Revision,
	})
	require.NoError(t, err)
	release := &store.ExamIntegrityReviewRelease{
		SubmissionID: subID, ReviewID: finalized.Review.ID, ExpectedRevision: finalized.Review.Revision,
		Authority: examAuthority(t, ctx, ss, f.examID, f.manager.ID, model.ActionSubmissionRelease), ChangedAt: prepared.ReleaseAt, AuditAt: prepared.ReleaseAt,
		AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, f, subID, model.ActionSubmissionRelease).ID,
	}
	attachResultReleaseMail(t, f.candidate, release)
	released, err := ss.ExamIntegrityReview().Release(ctx, release,
		examCommand(f.manager.ID, store.ExamIntegrityReviewReleaseOperation, "expiry-review-release", "expiry-review-release"))
	require.NoError(t, err)

	nextSweep, err := ss.DeliveryBudget().ListExpiredDeliveries(ctx, 200)
	require.NoError(t, err)
	require.Empty(t, nextSweep)
	result, err := ss.ExamIntegrityReview().GetReleasedStudentResult(ctx, connected.Attempt.ID, f.candidate.ID)
	require.NoError(t, err)
	require.Equal(t, subID, result.SubmissionID)
	unchanged, err := ss.ExamIntegrityReview().Get(ctx, subID)
	require.NoError(t, err)
	require.Equal(t, model.SubmissionReviewReleased, unchanged.Review.ReleaseState)
	require.Equal(t, released.Review.Revision, unchanged.Review.Revision)
}
