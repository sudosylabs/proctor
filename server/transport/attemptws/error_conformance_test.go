// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attemptws

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/internal/asyncapitest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestConnectMetadataCapacityDetailsMatchAsyncAPI(t *testing.T) {
	t.Parallel()
	f := newAttemptFixture(t)
	capacity := metadataCapacityFixture(t)
	f.store.connectErr = capacity
	client := newTestClient(t, f.service)
	request := validExamAttemptConnectRequest(t, f.sitting.ID, "connect", model.NewCredentialToken())
	client.handleRequest(t.Context(), requestWithData(t, 1, examAttemptConnectAction, request))
	reply := nextInboundResponse(t, client)
	require.Equal(t, "error", reply.Status)
	require.NotNil(t, reply.Error)
	require.Equal(t, "exam.delivery.metadata_capacity", reply.Error.Code)
	asyncapitest.Load(t).RequireFrame(t, "command_error", reply.raw)
	var got model.DeliveryMetadataCapacity
	require.NoError(t, json.Unmarshal(reply.Error.Details, &got))
	require.Equal(t, *capacity, got)
	require.Nil(t, client.conn.Binding())
}

func TestBrowserStartRefusalDetailsMatchAsyncAPI(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"exam.browser.source_budget_exhausted", "exam.delivery.metadata_capacity"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			f := newAttemptFixture(t)
			capabilities := conformanceRuntimeCapabilities(t, f.sitting.ExamRevisionID, f.at)
			f.store.runtimeCapabilities = &capabilities
			var capacity *model.DeliveryMetadataCapacity
			if code == "exam.delivery.metadata_capacity" {
				capacity = metadataCapacityFixture(t)
			}
			const predecessor = "018f47a0-6e53-4cc4-9d0b-97c9b6d98012"
			f.store.startErr = func(status model.BrowserSourceStatus) error {
				status.SourceSessionID = predecessor
				status.StartTransition = "initial"
				return &store.BrowserSourceRefusal{Code: code, Status: status, Capacity: capacity}
			}

			client := newTestClient(t, f.service)
			binding := f.admit(client, 1)
			request := examAttemptBrowserStartRequest{
				Generation: 1, ContinuityCredential: model.NewCredentialToken(), ParticipationID: binding.participationID.String(),
				SourceSessionID: "018f47a0-6e53-4cc4-9d0b-97c9b6d98011", PolicyRevisionID: f.sitting.ExamRevisionID.String(),
				PolicyDigest: model.SHA256Fingerprint([]byte("browser policy")),
				Transition: model.BrowserStartTransition{
					Kind: "runtime_reset", PredecessorSourceSessionID: predecessor, Reason: model.BrowserSourceResetCoordinatorRestarted,
				},
			}
			client.handleRequest(t.Context(), requestWithData(t, 2, examAttemptBrowserStartAction, request))
			reply := nextInboundResponse(t, client)
			require.Equal(t, "error", reply.Status)
			require.NotNil(t, reply.Error)
			require.Equal(t, code, reply.Error.Code)
			asyncapitest.Load(t).RequireFrame(t, "command_error", reply.raw)

			var details browserSourceRefusalDetails
			require.NoError(t, json.Unmarshal(reply.Error.Details, &details))
			require.Equal(t, model.BrowserSourceSessionID(predecessor), details.BrowserSourceStatus.SourceSessionID)
			require.Equal(t, candidateRuntimeCapabilitiesWire(capabilities), details.CandidateRuntimeCapabilities)
			require.Equal(t, capacity, details.DeliveryMetadataCapacity)

			var objects map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(reply.Error.Details, &objects))
			openapi := loadOpenAPIComponents(t)
			openapi.require(t, "BrowserSourceStatus", objects["browser_source_status"])
			openapi.require(t, "CandidateRuntimeCapabilities", objects["candidate_runtime_capabilities"])
		})
	}
}

func TestAsyncAPIRejectsFlatOrMismatchedErrorDetails(t *testing.T) {
	t.Parallel()
	contract := asyncapitest.Load(t)
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "old flattened metadata",
			body: `{"code":"exam.delivery.metadata_capacity","message":"Refused","control_metadata_bytes":2097120}`,
		},
		{
			name: "old flattened delivery",
			body: `{"code":"exam.delivery.pending_capacity","message":"Refused","delivery":{}}`,
		},
		{
			name: "details on unrelated code",
			body: `{"code":"websocket.request.invalid","message":"Refused","details":{"control_metadata_bytes":2097120,"control_metadata_limit_bytes":2097152,"required_reservation_bytes":64,"remaining_reservable_bytes":32}}`,
		},
		{
			name: "partial metadata",
			body: `{"code":"exam.delivery.metadata_capacity","message":"Refused","details":{"control_metadata_bytes":2097120}}`,
		},
		{
			name: "non-object details",
			body: `{"code":"exam.delivery.pending_capacity","message":"Refused","details":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := json.RawMessage(`{"status":"error","sequence":1,"error":` + tc.body + `}`)
			require.Error(t, contract.ValidateFrame("command_error", frame))
		})
	}
}

func metadataCapacityFixture(t *testing.T) *model.DeliveryMetadataCapacity {
	t.Helper()
	_, err := model.ReserveDeliveryMetadata(model.DeliveryMetadataLimitBytes-32, 64)
	var capacity *model.DeliveryMetadataCapacity
	require.ErrorAs(t, err, &capacity)
	return capacity
}
