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

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Exercise the expiry worker on both sides of terminal sealing, including
// the case where the worker and seal contend for the same generation.
func testSubmissionParticipationExpiry(t *testing.T, ctx context.Context, ss store.Store, submissions store.ExamSubmissionStore) {
	t.Helper()
	for _, path := range []string{"automatic", "manager"} {
		for _, order := range []string{"delayed", "completed", "concurrent"} {
			t.Run("expired participation at "+path+" seal with "+order+" worker", func(t *testing.T) {
				fixture := newExamAttemptFixture(t, ctx, ss)
				connected, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "loss-connect")
				AdvanceClockPast(t, ss, connected.Participation.LeaseExpiresAt)
				attempts := ss.ExamAttemptParticipation()
				due, err := attempts.ResolveParticipationExpiry(ctx, editor.AttemptID, editor.ParticipationID, editor.Generation)
				require.NoError(t, err)
				expiry := func() *store.ExamAttemptParticipationExpiry {
					audit := saveExamAttemptSystemAudit(t, ctx, ss, fixture)
					return &store.ExamAttemptParticipationExpiry{
						AttemptID: editor.AttemptID, ParticipationID: editor.ParticipationID, Generation: editor.Generation,
						EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(),
						SuspensionID: model.NewAttemptSuspensionID(), AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss),
					}
				}
				revision := connected.Attempt.Revision
				var worker *store.ExamAttemptParticipationExpiryResult
				if order == "completed" {
					worker, err = attempts.ExpireParticipation(ctx, expiry())
					require.NoError(t, err)
					revision = worker.Attempt.Revision
				}
				var automatic *store.ExamSubmissionAutomaticSeal
				if path == "automatic" {
					earlyCloseForVoluntarySeal(t, ctx, ss, fixture)
					automatic = automaticSealForVoluntaryRace(t, ctx, ss, submissions, fixture)
				}
				done := make(chan error, 1)
				if order == "concurrent" {
					input := expiry()
					go func() {
						var expiryErr error
						worker, expiryErr = attempts.ExpireParticipation(ctx, input)
						done <- expiryErr
					}()
				}

				if automatic != nil {
					_, err = submissions.SealForSittingClose(ctx, automatic)
				} else {
					err = managerSealAfterLoss(t, ctx, ss, submissions, fixture, editor.AttemptID, revision)
				}
				if order == "concurrent" {
					require.NoError(t, <-done)
					if err != nil && automatic == nil {
						// A worker that won the lock advanced the authoritative
						// revision. A stale manager command must refetch.
						requireConflictConstraint(t, err, "exam_attempt_revision")
						err = managerSealAfterLoss(t, ctx, ss, submissions, fixture, editor.AttemptID, worker.Attempt.Revision)
					}
				}
				require.NoError(t, err)
				replay, err := attempts.ExpireParticipation(ctx, expiry())
				require.NoError(t, err)
				require.True(t, replay.Replayed)
				requireExpiryLinks(t, replay, *due)
				require.Equal(t, model.AttemptParticipationEndLeaseExpired, replay.Participation.EndReason)
				require.Equal(t, model.AttemptConnectionCloseLeaseExpired, replay.Connection.CloseReason)
				require.True(t, replay.Evidence.ObservedAt.Equal(due.LeaseExpiresAt))
				if worker != nil {
					require.Equal(t, worker.Flag.ID, replay.Flag.ID)
					require.Equal(t, worker.Evidence.ID, replay.Evidence.ID)
				}
			})
		}
	}
}

// testManagerEndOnArchivedExam covers an exam archived while an attempt is
// still open: its manager can end the attempt, which keeps the candidate's work.
func testManagerEndOnArchivedExam(t *testing.T, ctx context.Context, ss store.Store, submissions store.ExamSubmissionStore) {
	t.Helper()
	t.Run("a manager ends an attempt on an archived exam", func(t *testing.T) {
		fixture := newExamAttemptFixture(t, ctx, ss)
		connected, _ := connectFocusLossFixture(t, ctx, ss, fixture, "archived-end-connect")
		exam, err := ss.ExamAuthoring().Resolve(ctx, fixture.examID)
		require.NoError(t, err)
		archived, err := ss.ExamAuthoring().Archive(ctx,
			newExamArchive(t, ctx, ss, fixture.examID, fixture.manager.ID, exam.Revision),
			examCommand(fixture.manager.ID, "exam.archive", "archived-end", "archived-end"))
		require.NoError(t, err)
		require.True(t, archived.Value.IsArchived())

		require.NoError(t, managerSealAfterLoss(t, ctx, ss, submissions, fixture, connected.Attempt.ID, connected.Attempt.Revision))
		ended, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
		require.NoError(t, err)
		require.Equal(t, model.ExamAttemptSubmitted, ended.Attempt.State)
	})
}

func managerSealAfterLoss(t *testing.T, ctx context.Context, ss store.Store, submissions store.ExamSubmissionStore,
	fixture examAttemptFixture, attemptID model.ExamAttemptID, revision int64,
) error {
	t.Helper()
	request := store.ExamSubmissionManagerEndRequest{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
		AttemptID: attemptID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedAttemptRevision: revision, PrivateReason: "assisted end"}
	preparation, err := submissions.PrepareManagerEnd(ctx, request)
	if err != nil {
		return err
	}
	input := &store.ExamSubmissionManagerEnd{Request: request, Target: preparation.Target,
		SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID,
		AuditAt:      preparation.SealAt}
	attachManagerEndedSubmissionReceipt(t, fixture.candidate, input)
	_, err = submissions.EndByManager(ctx, input,
		examCommand(fixture.manager.ID, store.ExamSubmissionManagerEndOperation, "manager-loss", "manager-loss"))
	if err != nil {
		return err
	}
	replay, err := submissions.PrepareManagerEnd(ctx, request)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	return nil
}
