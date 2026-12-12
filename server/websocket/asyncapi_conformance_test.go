// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sudosylabs/proctor/server/internal/realtimeadmissiontest"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/internal/asyncapitest"
	"github.com/sudosylabs/proctor/server/model"
)

var protocolMessages = []string{
	"command_error", "hello", "ping", "pong", "resync_required", "subscribe", "subscription_reply", "unsubscribe",
}

func TestProtocolFramesMatchAsyncAPI(t *testing.T) {
	t.Parallel()

	contract := asyncapitest.Load(t)
	for _, key := range protocolMessages {
		require.Contains(t, contract.Messages(), key)
	}

	// The caller may view one Sitting and no Class, so subscribing to the
	// Sitting succeeds and subscribing to a Class is denied.
	world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{Sitting: true, WithoutClassView: true})
	connection, _ := newInboundRuntime(t, world)
	connection.nodeID = "node-a"

	connection.enqueueHello(false, true)
	contract.RequireFrame(t, "hello", (<-connection.send).event)
	contract.RequireFrame(t, "resync_required", (<-connection.send).event)

	subscription := Subscription{
		Action:   model.ActionExamSittingView,
		Resource: Resource{Type: model.ResourceExamSitting, ID: world.Sitting.ID.String()},
	}
	ping := &Request{Sequence: 1, Action: "ping"}
	contract.RequireFrame(t, "ping", ping)
	connection.handleRequest(context.Background(), ping)
	contract.RequireFrame(t, "pong", nextInboundResponse(t, connection))

	subscribe := requestWithData(t, 2, "subscribe", subscription)
	contract.RequireFrame(t, "subscribe", subscribe)
	connection.handleRequest(context.Background(), subscribe)
	contract.RequireFrame(t, "subscription_reply", nextInboundResponse(t, connection))

	unsubscribe := requestWithData(t, 3, "unsubscribe", subscription)
	contract.RequireFrame(t, "unsubscribe", unsubscribe)
	connection.handleRequest(context.Background(), unsubscribe)
	contract.RequireFrame(t, "subscription_reply", nextInboundResponse(t, connection))

	connection.handleRequest(context.Background(), requestWithData(t, 4, "subscribe", Subscription{}))
	contract.RequireFrame(t, "command_error", nextInboundResponse(t, connection))
	connection.handleRequest(context.Background(), &Request{Sequence: 5, Action: "teleport"})
	contract.RequireFrame(t, "command_error", nextInboundResponse(t, connection))
	for _, failure := range []struct {
		code         apperror.Code
		presentation websocketErrorPresentation
	}{
		{"websocket.rate_limited", websocketErrorRateLimited},
		{"websocket.request.invalid", websocketErrorRequestInvalid},
	} {
		connection.enqueueError(-1, failure.code, failure.presentation)
		refusal := nextInboundResponse(t, connection)
		require.Zero(t, refusal.Sequence)
		contract.RequireFrame(t, "command_error", refusal)
	}
	connection.handleRequest(context.Background(), requestWithData(t, 7, "subscribe", validInboundSubscription()))
	contract.RequireFrame(t, "command_error", nextInboundResponse(t, connection))
}

// TestApplicationEventFramesMatchAsyncAPI sends application events through
// the same path the Hub uses, for one subscription event and one event
// addressed to a User; app/realtime checks every event's data.
func TestApplicationEventFramesMatchAsyncAPI(t *testing.T) {
	t.Parallel()

	contract := asyncapitest.Load(t)
	connection, _ := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))

	archived, err := realtime.NewExamArchivedEvent(model.NewExamID(), 3, time.Now())
	require.NoError(t, err)
	archived.ID = model.NewID()
	connection.enqueueEvent(eventFromRealtime(archived))
	contract.RequireFrame(t, "exam_archived", (<-connection.send).event)

	userContext, err := realtime.NewCurrentUserContextChangedEvent(connection.principal.UserID)
	require.NoError(t, err)
	userContext.ID = model.NewID()
	connection.enqueueEvent(eventFromRealtime(userContext))
	contract.RequireFrame(t, "current_user.context.changed", (<-connection.send).event)
}

func TestReconnectClientConsumesPublishedAsyncAPIFrames(t *testing.T) {
	t.Parallel()
	contract := asyncapitest.Load(t)
	synctest.Test(t, func(t *testing.T) {
		hub := newInternalTestHub(t)
		require.NoError(t, hub.Start(t.Context()))
		defer func() { _ = hub.Close(context.Background()) }()
		principal := model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}
		// Build the next cursor from validated frames, independently
		// of the server's internal resume decision.
		var greeting Hello
		var sequence int64
		connect := func(resume bool, frames ...string) {
			t.Helper()
			socket, _ := newSocketPair(t)
			conn, _ := hub.register(t.Context(), socket, principal, model.RequestMetadata{}, greeting.ConnectionID, sequence, "")
			require.NotNil(t, conn)
			defer hub.unregister(conn)
			previous := greeting.ConnectionID
			if !resume {
				sequence = 0
			}
			require.Len(t, conn.send, len(frames))
			for _, name := range frames {
				frame := (<-conn.send).event
				contract.RequireFrame(t, name, frame)
				sequence++
				require.Equal(t, sequence, frame.Sequence)
				if name == "hello" {
					require.NoError(t, json.Unmarshal(frame.Data, &greeting))
					require.Equal(t, resume, greeting.Resumed)
					if resume {
						require.Equal(t, previous, greeting.ConnectionID)
					} else {
						require.NotEqual(t, previous, greeting.ConnectionID)
					}
				}
			}
		}
		publish := func() {
			t.Helper()
			event, err := realtime.NewCurrentUserContextChangedEvent(principal.UserID)
			require.NoError(t, err)
			event.ID = model.NewID()
			hub.PublishLocal(t.Context(), event)
		}

		connect(false, "hello")
		publish()
		connect(true, "current_user.context.changed", "hello")
		for range replayQueueSize + 1 {
			publish()
		}
		connect(false, "hello", "resync_required")
		<-time.After(replayRetention + time.Second)
		connect(false, "hello", "resync_required")
	})
}

func TestCloseCodesMatchAsyncAPI(t *testing.T) {
	t.Parallel()

	contract := asyncapitest.Load(t)
	channel := contract.Document["channels"].(map[string]any)["websocket"].(map[string]any)
	documented := map[string]int{}
	for _, raw := range channel["x-proctor-close-codes"].([]any) {
		entry := raw.(map[string]any)
		documented[entry["name"].(string)] = int(entry["code"].(float64))
	}
	require.Equal(t, map[string]int{
		"server":                CloseServer,
		"session_revoked":       CloseSessionRevoked,
		"backpressure":          CloseBackpressure,
		"authorization_changed": CloseAuthorizationChanged,
		"connection_limit":      CloseLimit,
		"rate_limited":          CloseRateLimited,
	}, documented)
}
