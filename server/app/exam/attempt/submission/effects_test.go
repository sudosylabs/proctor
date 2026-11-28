// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package submission

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// requireEventDataOmits fails when any published event's payload contains a
// forbidden word.
func requireEventDataOmits(t *testing.T, calls []realtimetest.Call, forbidden ...string) {
	t.Helper()
	for _, call := range calls {
		encoded := strings.ToLower(string(call.Event.Data))
		for _, word := range forbidden {
			require.NotContains(t, encoded, word, "%s event contains %q: %s", call.Event.Name, word, call.Event.Data)
		}
	}
}

// submittedCalls are the calls of a sealed Submission: the manager fact, the
// candidate fact, the sitting's submission list refresh, any connection the
// automatic seal closed, the operational invalidations, and unbinding.
func submittedCalls(t *testing.T, result SubmissionResult, sittingClosedConnection bool) []realtimetest.Call {
	t.Helper()
	pub := published(t)
	calls := []realtimetest.Call{
		pub(realtime.NewExamAttemptSubmittedEvent(result.ExamID, result.SittingID, result.Receipt.AttemptID, result.CandidateUserID, result.Receipt.SubmissionID,
			result.Receipt.WorkspaceCursor, result.Receipt.ManifestDigest, result.Receipt.AssistantTranscriptDigest, result.Provenance, result.Receipt.SubmittedAt)),
		pub(realtime.NewCandidateExamAttemptSubmittedEvent(
			result.ExamID, result.SittingID, result.Receipt.AttemptID, result.CandidateUserID, result.Receipt.SubmissionID,
			result.Receipt.WorkspaceCursor, result.Receipt.ManifestDigest, result.Receipt.AssistantTranscriptDigest, result.Provenance, result.Receipt.SubmittedAt,
		)),
		pub(realtime.NewSittingSubmissionsChangedEvent(result.ExamID, result.SittingID)),
	}
	if sittingClosedConnection {
		calls = append(calls, pub(realtime.NewExamAttemptConnectionClosedEvent(result.ExamID, result.SittingID, result.Receipt.AttemptID, result.CandidateUserID,
			result.ConnectionID, model.AttemptConnectionCloseSittingClosed, result.Receipt.SubmittedAt)))
	}
	calls = append(calls, operationalInvalidationCalls(t, result.ExamID, result.SittingID, result.CandidateUserID)...)
	return append(calls, realtimetest.Call{Method: realtimetest.Unbind, BindingKey: attempteffects.ConnectionBindingKey, BindingID: result.ConnectionID.String()})
}

// published returns a function that turns a constructed event into the call
// that publishes it, failing the test when the event could not be built.
func published(t *testing.T) func(realtime.Event, error) realtimetest.Call {
	t.Helper()
	return func(event realtime.Event, err error) realtimetest.Call {
		t.Helper()
		require.NoError(t, err)
		return realtimetest.Call{Method: realtimetest.Publish, Event: event}
	}
}

// sittingBoardChangedCall is the Sitting board invalidation.
func sittingBoardChangedCall(t *testing.T, examID model.ExamID, sittingID model.ExamSittingID) realtimetest.Call {
	t.Helper()
	return published(t)(realtime.NewManagerSittingBoardChangedEvent(examID, sittingID))
}

// operationalInvalidationCalls follow every change to what an Attempt may do:
// the candidate's Exam activity, the Sitting board, then the candidate's
// current-user context.
func operationalInvalidationCalls(
	t *testing.T,
	examID model.ExamID,
	sittingID model.ExamSittingID,
	candidateID model.UserID,
) []realtimetest.Call {
	t.Helper()
	return []realtimetest.Call{
		published(t)(realtime.NewCandidateExamActivityChangedEvent(candidateID)),
		sittingBoardChangedCall(t, examID, sittingID),
		published(t)(realtime.NewCurrentUserContextChangedEvent(candidateID)),
	}
}

func TestSubmissionEffectPublishesSafeManagerAndCandidateFactsThenUnbindsExactConnection(t *testing.T) {
	t.Parallel()
	publisher := &realtimetest.Publisher{}
	service := &Service{publisher: publisher, bindings: publisher}
	result := SubmissionResult{Receipt: store.ExamSubmissionReceipt{
		AssistantTranscriptDigest: model.NewAssistantInventory().Digest,
		BrowserActivity:           model.BrowserSubmissionSettlement{State: "not_applicable", InventoryRevision: 1},
		SubmissionID:              model.NewSubmissionID(), AttemptID: model.NewExamAttemptID(), State: model.ExamAttemptSubmitted,
		WorkspaceCursor: 13, ManifestDigest: strings.Repeat("d", 64),
		SubmittedAt: time.Date(2026, time.August, 21, 11, 0, 0, 0, time.UTC),
	}, Provenance: model.ExamSubmissionCandidateSubmitted, ExamID: model.NewExamID(), SittingID: model.NewExamSittingID(), CandidateUserID: model.NewUserID(),
		ConnectionID: model.NewAttemptConnectionID()}

	require.NoError(t, service.publishAttemptSubmitted(context.Background(), result))
	calls := publisher.Calls()
	// Contract: managers learn of the Submission before the candidate, the
	// operational invalidations follow, and the submitting Connection is
	// unbound last.
	require.Equal(t, submittedCalls(t, result, false), calls)
	require.Len(t, calls, 7)
	require.Equal(t, "exam_attempt_submitted", calls[0].Event.Name)
	require.Empty(t, calls[0].Event.UserID)
	require.Equal(t, "exam_attempt_submitted", calls[1].Event.Name)
	require.Equal(t, result.CandidateUserID, calls[1].Event.UserID)
	require.Equal(t, "exam_sitting.submissions.changed", calls[2].Event.Name)
	require.Empty(t, calls[2].Event.UserID)
	require.Equal(t, "candidate.exam_activity.changed", calls[3].Event.Name)
	require.Equal(t, "manager.sitting_board.changed", calls[4].Event.Name)
	require.Equal(t, published(t)(realtime.NewCurrentUserContextChangedEvent(result.CandidateUserID)), calls[5])
	require.Equal(t, realtimetest.Call{
		Method: realtimetest.Unbind, BindingKey: attempteffects.ConnectionBindingKey, BindingID: result.ConnectionID.String(),
	}, calls[6])
	requireEventDataOmits(t, calls, "path", "content", "source", "evidence", "sequence", "credential", "session", "private")
}

func TestAutomaticSubmissionEffectPublishesSittingClosedFactsAndUnbindsExactConnection(t *testing.T) {
	t.Parallel()
	publisher := &realtimetest.Publisher{}
	service := &Service{publisher: publisher, bindings: publisher}
	result := AutomaticSubmissionResult{SubmissionResult: SubmissionResult{
		Receipt: store.ExamSubmissionReceipt{
			AssistantTranscriptDigest: model.NewAssistantInventory().Digest,
			BrowserActivity:           model.BrowserSubmissionSettlement{State: "not_applicable", InventoryRevision: 1},
			SubmissionID:              model.NewSubmissionID(), AttemptID: model.NewExamAttemptID(),
			State: model.ExamAttemptSubmitted, WorkspaceCursor: 21, ManifestDigest: strings.Repeat("e", 64),
			SubmittedAt: time.Date(2026, time.August, 22, 11, 0, 0, 0, time.UTC)},
		Provenance: model.ExamSubmissionSittingClosed, ExamID: model.NewExamID(), SittingID: model.NewExamSittingID(),
		CandidateUserID: model.NewUserID(), ConnectionID: model.NewAttemptConnectionID()},
		ConnectionClosed: true}
	require.NoError(t, service.publishAttemptSealedForSittingClose(context.Background(), result))
	calls := publisher.Calls()
	// Contract: the Submission facts precede the Connection close, the
	// operational invalidations follow, and the Connection is unbound last.
	require.Equal(t, submittedCalls(t, result.SubmissionResult, true), calls)
	require.Len(t, calls, 8)
	require.Equal(t, "exam_attempt_submitted", calls[0].Event.Name)
	require.Empty(t, calls[0].Event.UserID)
	require.Equal(t, "exam_attempt_submitted", calls[1].Event.Name)
	require.Equal(t, result.CandidateUserID, calls[1].Event.UserID)
	require.Equal(t, "exam_sitting.submissions.changed", calls[2].Event.Name)
	require.Equal(t, "exam_attempt_connection_closed", calls[3].Event.Name)
	require.Equal(t, "candidate.exam_activity.changed", calls[4].Event.Name)
	require.Equal(t, "manager.sitting_board.changed", calls[5].Event.Name)
	require.Equal(t, published(t)(realtime.NewCurrentUserContextChangedEvent(result.CandidateUserID)), calls[6])
	require.Equal(t, realtimetest.Call{
		Method: realtimetest.Unbind, BindingKey: attempteffects.ConnectionBindingKey, BindingID: result.ConnectionID.String(),
	}, calls[7])
	require.Contains(t, string(calls[3].Event.Data), `"close_reason":"sitting_closed"`)
	requireEventDataOmits(t, calls, "path", "content", "source", "evidence", "sequence", "credential", "session", "private")
}
