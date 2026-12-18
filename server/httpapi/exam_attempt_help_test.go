// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
)

func TestCandidateRequestsHelpThroughTheLiveParticipation(t *testing.T) {
	t.Parallel()
	f := newAttemptFixture(t)
	httpAPI := f.api(t, f.resource())
	send := func(body, key string) *httptest.ResponseRecorder {
		request := f.candidateRequest(t, http.MethodPost, f.candidatePath("/help-requests"))
		request.Body = io.NopCloser(strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		httpAPI.ServeHTTP(response, request)
		return response
	}

	response := send(`{"participation_id":"`+f.participation.ID.String()+`","generation":1}`, "help-once")
	require.Equal(t, http.StatusCreated, response.Code, "body=%s", response.Body.String())
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	require.Len(t, f.attemptStore.helpRequests, 1)
	input := f.attemptStore.helpRequests[0]
	require.Equal(t, f.attempt.ID, input.Access.AttemptID)
	require.Equal(t, f.participation.ID, input.Access.ParticipationID)
	require.Equal(t, int64(1), input.Access.Generation)
	require.True(t, input.RequestID.IsValid())
	require.Equal(t, sha256.Sum256([]byte("help-once")), f.attemptStore.lastCommand(t).KeyDigest)

	var payload struct {
		HelpRequest map[string]json.RawMessage `json:"help_request"`
		Used        int                        `json:"used"`
		Limit       int                        `json:"limit"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.Equal(t, 1, payload.Used)
	require.Equal(t, 3, payload.Limit)
	require.Equal(t, `"waiting"`, string(payload.HelpRequest["state"]))
	require.NotContains(t, payload.HelpRequest, "answered_at")
	assertNoForbiddenJSONTerms(t, response.Body.Bytes(), "participation", "generation", "credential", "connection", "audit")

	assertHTTPProblem(t, send(`{"participation_id":"`+f.participation.ID.String()+`","generation":1,"urgent":true}`, "help-extra"),
		http.StatusBadRequest, "request.invalid")
	assertHTTPProblem(t, send(`{"participation_id":"`+f.participation.ID.String()+`","generation":1}`, ""),
		http.StatusBadRequest, "idempotency.key_required")
	require.Len(t, f.attemptStore.helpRequests, 1)
}

func TestManagerAnswersHelpByPathAndIsNamed(t *testing.T) {
	t.Parallel()
	for action, state := range map[string]model.HelpRequestState{
		"acknowledge": model.HelpRequestAcknowledged,
		"disregard":   model.HelpRequestDisregarded,
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			f := newAttemptFixture(t)
			httpAPI := f.api(t, f.resource())
			requestID := model.NewHelpRequestID()
			request := newJSONRequest(http.MethodPost, f.managerPath("/help-requests/"+requestID.String()+"/"+action), nil)
			request.Header.Set("Authorization", "Bearer credential")
			request.Header.Set("Idempotency-Key", "answer-once")
			response := httptest.NewRecorder()
			httpAPI.ServeHTTP(response, request)
			require.Equal(t, http.StatusOK, response.Code, "body=%s", response.Body.String())
			require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
			require.Len(t, f.attemptStore.helpAnswers, 1)
			input := f.attemptStore.helpAnswers[0]
			require.Equal(t, f.examID, input.ExamID)
			require.Equal(t, f.sitting.ID, input.SittingID)
			require.Equal(t, f.attempt.ID, input.AttemptID)
			require.Equal(t, requestID, input.RequestID)
			require.Equal(t, state, input.State)
			require.Equal(t, sha256.Sum256([]byte("answer-once")), f.attemptStore.lastCommand(t).KeyDigest)
			body := response.Body.String()
			require.Contains(t, body, `"state":"`+string(state)+`"`)
			require.Contains(t, body, `"answered_at"`)
			require.Contains(t, body, `"answered_by_user_id":"`+input.Authority.UserID().String()+`"`)
			require.Contains(t, body, `"answered_by":{"id":"`+input.Authority.UserID().String()+`"`)
		})
	}

	f := newAttemptFixture(t)
	httpAPI := f.api(t, f.resource())
	malformed := newJSONRequest(http.MethodPost, f.managerPath("/help-requests/not-an-id/acknowledge"), nil)
	malformed.Header.Set("Authorization", "Bearer credential")
	malformed.Header.Set("Idempotency-Key", "answer-malformed")
	response := httptest.NewRecorder()
	httpAPI.ServeHTTP(response, malformed)
	// The router matches only identifier-shaped segments.
	require.Equal(t, http.StatusNotFound, response.Code, "body=%s", response.Body.String())
	require.Empty(t, f.attemptStore.helpAnswers)
}
