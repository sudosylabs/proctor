// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestAssistantProposalAttributionStore saves a proposed file with the
// candidate's normal writer and seals immediately afterwards. A fault probe
// can make the proposal lookup fail after the proposal was recorded.
func TestAssistantProposalAttributionStore(t *testing.T, ss store.Store, failLookup func(*testing.T)) {
	t.Helper()
	testAssistantAdmissionStore(t, ss, model.AssistantLevelPair, nil, model.AssistantBudgets{Turns: 10, InputTokens: 100000, OutputTokens: 10000, ToolCalls: 10, CommandTimeoutSeconds: 1},
		func(*testing.T, model.ExamAttemptID, model.AssistantPolicy) {},
		func(t *testing.T, input *store.AssistantMessageStart, seal func()) {
			ctx := t.Context()
			transcript := ss.AssistantTranscript()
			started, err := transcript.Start(ctx, input, examCommand(input.Access.CandidateUserID, store.AssistantMessageOperation, "proposal-turn", "question"))
			require.NoError(t, err)
			access := store.AssistantRunAccess{Editor: input.Access, TurnID: started.TurnID, OwnerToken: input.OwnerToken}
			const path = "proposal.txt"
			content := model.AttemptWorkspaceContent{MediaType: "text/plain", SizeBytes: 4, SHA256: strings.Repeat("a", 64)}
			call := model.AssistantCall{
				ConversationID: started.ConversationID, TurnID: started.TurnID, CallID: model.NewAssistantCallID(),
				Tool: "propose_edit", Phase: "requested", Arguments: json.RawMessage(`{"path":"proposal.txt"}`),
			}
			_, err = transcript.AppendCall(ctx, &store.AssistantCallAppend{Access: access, Call: call})
			require.NoError(t, err)
			fingerprint, err := json.Marshal(map[string]any{
				"path": path, "base_content_version": "", "sha256": content.SHA256, "size_bytes": content.SizeBytes,
			})
			require.NoError(t, err)
			call.Phase, call.Outcome, call.Result, call.Arguments = "completed", "proposed", string(fingerprint), json.RawMessage(`{}`)
			_, err = transcript.CompleteCall(ctx, &store.AssistantCallAppend{Access: access, Call: call})
			require.NoError(t, err)

			if failLookup != nil {
				failLookup(t)
			}
			target, err := ss.ExamAttemptWorkspace().ReserveObjects(ctx, &store.ExamAttemptWorkspaceObjectReservation{Access: input.Access})
			require.NoError(t, err)
			fixture := examAttemptFixture{candidate: &model.User{ID: input.Access.CandidateUserID},
				sitting: &model.ExamSitting{ID: target.SittingID}, class: &model.Class{ID: target.ClassID}}
			object, result := createAttemptWorkspaceTestFile(t, ctx, ss, fixture, input.Access, path, content, "save-proposal")
			require.Len(t, result.Changes, 1)
			require.Equal(t, model.AttemptWorkspaceAuthorCandidate, result.Changes[0].Author.Kind)
			seal()

			page, err := transcript.ListForAttempt(ctx, store.AssistantTranscriptQuery{AttemptID: input.Access.AttemptID, Limit: 200,
				Owner: &store.AssistantTranscriptOwnerAccess{AttemptID: input.Access.AttemptID, CandidateUserID: input.Access.CandidateUserID,
					SessionID: input.Access.SessionID, SealedOnly: true}})
			require.NoError(t, err)
			want := int64(1)
			if failLookup != nil {
				want = 0
			}
			applied := 0
			for _, record := range page.Records {
				if record.Call != nil && record.Call.CallID == call.CallID && record.Call.Phase == "applied" {
					applied++
				}
			}
			require.EqualValues(t, want, applied)
			require.Equal(t, want, model.SummarizeAssistantTranscript(page.Records, page.Inventory.SessionInputs).EditsApplied)
			require.Equal(t, object.ContentVersion, result.Changes[0].ContentVersion)
		})
}
