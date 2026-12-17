// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// connectHelpCandidate admits the fixture's candidate and returns the proof of
// the live participation.
func connectHelpCandidate(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) (*store.ExamAttemptConnectResult, store.CandidateAttemptProof) {
	t.Helper()
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC(),
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "help-connect", "help-connect"))
	require.NoError(t, err)
	return connected, store.CandidateAttemptProof{
		AttemptID: connected.Attempt.ID, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation,
		CandidateUserID: fixture.candidate.ID, SessionID: fixture.session.ID,
		DesktopRegistrationID: fixture.session.DesktopRegistrationID, DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint,
		ConnectionID: connected.Connection.ID, ContinuityCredentialHash: input.ContinuityCredentialHash,
	}
}

func requestHelp(ctx context.Context, ss store.Store, fixture examAttemptFixture, proof store.CandidateAttemptProof, key string) (*store.ExamAttemptHelpRequestResult, error) {
	return ss.ExamAttemptParticipation().RequestHelp(ctx, &store.ExamAttemptHelpRequestCreation{
		Access: proof, RequestID: model.NewHelpRequestID(), AuditEvent: newExamAttemptAudit(fixture),
	}, examCommand(fixture.candidate.ID, store.ExamAttemptHelpRequestOperation, key, key))
}

func answerHelp(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture, authority store.ExamAuthority,
	attemptID model.ExamAttemptID, requestID model.HelpRequestID, state model.HelpRequestState, key string,
) (*store.ExamAttemptHelpAnswerResult, *store.ExamAttemptHelpAnswer, error) {
	t.Helper()
	input := &store.ExamAttemptHelpAnswer{ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: attemptID,
		RequestID: requestID, State: state, Authority: authority,
		AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)}
	result, err := ss.ExamAttemptSupervision().AnswerHelpRequest(ctx, input,
		examCommand(authority.UserID(), store.ExamAttemptHelpAnswerOperation, key, key))
	return result, input, err
}

// TestExamAttemptHelpStore verifies help requests: the exam's policy decides
// whether a candidate may ask and how often, one request waits at a time,
// managers answer once, and every read shows the same state.
func TestExamAttemptHelpStore(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()

	t.Run("Disabled", func(t *testing.T) {
		fixture := newExamAttemptFixture(t, ctx, ss)
		_, proof := connectHelpCandidate(t, ctx, ss, fixture)
		_, err := requestHelp(ctx, ss, fixture, proof, "help-disabled")
		requireConflictConstraint(t, err, "help_disabled")
	})

	fixture := newExamAttemptFixtureWithHelp(t, ctx, ss, model.HelpPolicy{Enabled: true, Requests: 2})
	manage := examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage)
	self := supervisingCandidate(t, ctx, ss, fixture)
	connected, proof := connectHelpCandidate(t, ctx, ss, fixture)
	attemptID := connected.Attempt.ID

	stale := proof
	stale.Generation++
	_, err := requestHelp(ctx, ss, fixture, stale, "help-stale")
	require.Error(t, err, "a request from another generation must fail")

	first, err := requestHelp(ctx, ss, fixture, proof, "help-first")
	require.NoError(t, err)
	require.True(t, first.ConsistentWith(attemptID))
	require.False(t, first.Replayed)
	require.Equal(t, 1, first.Request.Sequence)
	require.Equal(t, model.HelpRequestWaiting, first.Request.State)
	require.Equal(t, 2, first.Limit)
	require.Equal(t, fixture.candidate.ID, first.CandidateUserID)
	requireSuccessfulAudit(t, ctx, ss, first.MutationAuditEventID)

	replayed, err := requestHelp(ctx, ss, fixture, proof, "help-first")
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, first.Request.ID, replayed.Request.ID)

	_, err = requestHelp(ctx, ss, fixture, proof, "help-while-waiting")
	requireConflictConstraint(t, err, "help_request_waiting")

	snapshot, err := ss.ExamAttemptView().Get(ctx, fixture.examID, attemptID)
	require.NoError(t, err)
	require.Equal(t, 2, snapshot.Help.Limit)
	require.Equal(t, 1, snapshot.Help.Used)
	require.NotNil(t, snapshot.Help.Waiting)
	require.Equal(t, first.Request.ID, snapshot.Help.Waiting.ID)
	statuses, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		ReallowAuthorized: true, IncludeCounts: true, Limit: 50})
	require.NoError(t, err)
	require.Len(t, statuses.Items, 1)
	boardHelp := statuses.Items[0].Help
	require.NotNil(t, boardHelp)
	require.Equal(t, 2, boardHelp.Limit)
	require.Equal(t, 1, boardHelp.Used)
	require.NotNil(t, boardHelp.Waiting)
	require.Equal(t, first.Request.ID, boardHelp.Waiting.ID)
	require.NotNil(t, statuses.Counts)
	require.Equal(t, int64(1), statuses.Counts.HelpWaiting)
	waiting := &store.NotificationSittingProjection{
		SittingID: fixture.sitting.ID, ID: model.NewNotificationID(),
		Kind: model.NotificationExamSittingHelpWaiting, Recipients: []model.UserID{fixture.manager.ID},
	}
	opened, err := ss.Notification().ReconcileSittingAttention(ctx, waiting)
	require.NoError(t, err)
	require.Len(t, opened.Changed, 1)
	item, err := ss.Notification().MarkRead(ctx, fixture.manager.ID, opened.NotificationID)
	require.NoError(t, err)
	require.Equal(t, "1", item.Notification.Params["count"], "the inbox counts the request the board shows")
	managers, err := ss.Notification().ListExamManagers(ctx, fixture.sitting.ID, "", 500)
	require.NoError(t, err)
	require.Contains(t, managers, fixture.manager.ID)
	require.NotContains(t, managers, fixture.candidate.ID)

	// The candidate can't answer their own request, whatever else they may
	// supervise.
	_, _, err = answerHelp(t, ctx, ss, fixture, self, attemptID, first.Request.ID, model.HelpRequestAcknowledged, "help-self")
	require.True(t, store.IsNotFound(err), "self answer error=%v", err)
	_, _, err = answerHelp(t, ctx, ss, fixture, manage, attemptID, model.NewHelpRequestID(), model.HelpRequestAcknowledged, "help-unknown")
	require.True(t, store.IsNotFound(err), "unknown request error=%v", err)

	acknowledged, input, err := answerHelp(t, ctx, ss, fixture, manage, attemptID, first.Request.ID, model.HelpRequestAcknowledged, "help-ack")
	require.NoError(t, err)
	require.True(t, acknowledged.ConsistentWith(input))
	require.False(t, acknowledged.Replayed)
	require.True(t, acknowledged.Request.AnsweredAt.Valid)
	requireSuccessfulAudit(t, ctx, ss, input.AuditEventID)
	replayedAnswer, replayInput, err := answerHelp(t, ctx, ss, fixture, manage, attemptID, first.Request.ID, model.HelpRequestAcknowledged, "help-ack")
	require.NoError(t, err)
	require.True(t, replayedAnswer.Replayed)
	require.Equal(t, acknowledged.Request.AnsweredAt, replayedAnswer.Request.AnsweredAt)
	requireSuccessfulAudit(t, ctx, ss, replayInput.AuditEventID)
	answered, err := ss.Notification().ReconcileSittingAttention(ctx, waiting)
	require.NoError(t, err)
	require.Equal(t, opened.NotificationID, answered.NotificationID)
	require.Len(t, answered.Changed, 1, "an answered request waits no longer")
	_, _, err = answerHelp(t, ctx, ss, fixture, manage, attemptID, first.Request.ID, model.HelpRequestDisregarded, "help-second-answer")
	requireConflictConstraint(t, err, "help_request_state")

	presentation, err := ss.ExamAttemptView().GetCandidatePresentation(ctx, connectionProof(proof))
	require.NoError(t, err)
	help := presentation.RuntimeCapabilities.Help
	require.True(t, help.Enabled)
	require.Equal(t, 2, help.Limit)
	require.Equal(t, 1, help.Used)
	require.Nil(t, help.Waiting)
	require.NotNil(t, help.LastAnswer)
	require.Equal(t, model.HelpRequestAcknowledged, help.LastAnswer.State)

	// Once answered, the candidate may ask again until the limit is used.
	second, err := requestHelp(ctx, ss, fixture, proof, "help-second")
	require.NoError(t, err)
	require.Equal(t, 2, second.Request.Sequence)
	projection := &store.NotificationSittingProjection{
		SittingID: fixture.sitting.ID, ID: model.NewNotificationID(),
		Kind: model.NotificationExamSittingHelpWaiting, Recipients: []model.UserID{fixture.manager.ID},
	}
	projected, err := ss.Notification().ReconcileSittingAttention(ctx, projection)
	require.NoError(t, err)
	_, err = ss.Notification().MarkRead(ctx, fixture.manager.ID, projected.NotificationID)
	require.NoError(t, err)
	late, err := ss.Notification().ReconcileSittingAttention(ctx, projection)
	require.NoError(t, err)
	require.Equal(t, projected.NotificationID, late.NotificationID)
	require.Empty(t, late.Changed, "a repeated or earlier recount leaves the open request and read marker intact")
	_, _, err = answerHelp(t, ctx, ss, fixture, manage, attemptID, second.Request.ID, model.HelpRequestDisregarded, "help-disregard")
	require.NoError(t, err)
	resolved, err := ss.Notification().ReconcileSittingAttention(ctx, projection)
	require.NoError(t, err)
	require.Equal(t, projected.NotificationID, resolved.NotificationID)
	require.Len(t, resolved.Changed, 1)
	_, err = requestHelp(ctx, ss, fixture, proof, "help-third")
	requireConflictConstraint(t, err, "help_limit")
}

// TestExamAttemptHelpConcurrentRequests verifies that two requests sent at
// once leave exactly one waiting.
func TestExamAttemptHelpConcurrentRequests(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()
	fixture := newExamAttemptFixtureWithHelp(t, ctx, ss, model.HelpPolicy{Enabled: true, Requests: 5})
	connected, proof := connectHelpCandidate(t, ctx, ss, fixture)

	const racers = 2
	results := make([]error, racers)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for index := range racers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, results[index] = requestHelp(ctx, ss, fixture, proof, fmt.Sprintf("help-race-%d", index))
		}()
	}
	close(start)
	wait.Wait()

	succeeded := 0
	for _, err := range results {
		if err == nil {
			succeeded++
			continue
		}
		requireConflictConstraint(t, err, "help_request_waiting")
	}
	require.Equal(t, 1, succeeded, "results=%v", results)
	snapshot, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
	require.NoError(t, err)
	require.Equal(t, 1, snapshot.Help.Used)
}

// TestExamAttemptHelpSurvivesSuspension verifies that a manager can still
// answer a waiting request after suspending the attempt, while the candidate
// can't ask again from the ended participation.
func TestExamAttemptHelpSurvivesSuspension(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()
	fixture := newExamAttemptFixtureWithHelp(t, ctx, ss, model.HelpPolicy{Enabled: true, Requests: 3})
	manage := examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage)
	connected, proof := connectHelpCandidate(t, ctx, ss, fixture)
	waiting, err := requestHelp(ctx, ss, fixture, proof, "help-before-kick")
	require.NoError(t, err)

	_, err = ss.ExamAttemptSupervision().SuspendAttempt(ctx, &store.ExamAttemptManualSuspension{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID, SuspensionID: model.NewAttemptSuspensionID(),
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedRevision: connected.Attempt.Revision, PrivateReason: "left the room",
		AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC()},
		examCommand(fixture.manager.ID, store.ExamAttemptSuspendOperation, "help-kick", "help-kick"))
	require.NoError(t, err)

	snapshot, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
	require.NoError(t, err)
	require.NotNil(t, snapshot.Help.Waiting, "a suspended attempt's request still waits")
	_, err = requestHelp(ctx, ss, fixture, proof, "help-after-kick")
	require.Error(t, err, "the kicked participation can't ask again")

	_, _, err = answerHelp(t, ctx, ss, fixture, manage, connected.Attempt.ID, waiting.Request.ID, model.HelpRequestAcknowledged, "help-ack-suspended")
	require.NoError(t, err)
}

// TestExamAttemptHelpClosesWithTheAttempt verifies that a request still
// waiting when the attempt is submitted can no longer be answered.
func TestExamAttemptHelpClosesWithTheAttempt(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()
	fixture := newExamAttemptFixtureWithHelp(t, ctx, ss, model.HelpPolicy{Enabled: true, Requests: 3})
	manage := examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage)
	connected, proof := connectHelpCandidate(t, ctx, ss, fixture)
	waiting, err := requestHelp(ctx, ss, fixture, proof, "help-before-end")
	require.NoError(t, err)

	submissions := ss.ExamSubmission()
	request := store.ExamSubmissionManagerEndRequest{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
		AttemptID: connected.Attempt.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage),
		ExpectedAttemptRevision: connected.Attempt.Revision, PrivateReason: "time is up"}
	preparation, err := submissions.PrepareManagerEnd(ctx, request)
	require.NoError(t, err)
	input := &store.ExamSubmissionManagerEnd{Request: request, Target: preparation.Target,
		SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID, AuditAt: preparation.SealAt}
	attachManagerEndedSubmissionReceipt(t, fixture.candidate, input)
	_, err = submissions.EndByManager(ctx, input,
		examCommand(fixture.manager.ID, store.ExamSubmissionManagerEndOperation, "help-end", "help-end"))
	require.NoError(t, err)

	_, _, err = answerHelp(t, ctx, ss, fixture, manage, connected.Attempt.ID, waiting.Request.ID, model.HelpRequestAcknowledged, "help-ack-ended")
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "exam_attempt_state", conflict.Constraint)
	snapshot, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
	require.NoError(t, err)
	require.Nil(t, snapshot.Help.Waiting, "a submitted attempt shows no waiting request")
	require.Equal(t, 1, snapshot.Help.Used)
}

// connectionProof is the proof without its participation fence, as reads take it.
func connectionProof(proof store.CandidateAttemptProof) store.CandidateAttemptProof {
	proof.ParticipationID, proof.Generation = "", 0
	return proof
}
