// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attemptws

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/internal/realtimeadmissiontest"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/websocket"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type testClient struct {
	hub       *websocket.Hub
	conn      *websocket.Conn
	socket    *gorilla.Conn
	principal model.Principal
	id        string
	done      <-chan error
	t         *testing.T
}

type responseFrame struct {
	Status   string          `json:"status"`
	Sequence int64           `json:"sequence"`
	Data     json.RawMessage `json:"data,omitempty"`
	Error    *errorFrame     `json:"error,omitempty"`
	raw      json.RawMessage
}

type errorFrame struct {
	Code              string          `json:"code"`
	Message           string          `json:"message"`
	RetryAfterSeconds int             `json:"retry_after_seconds,omitempty"`
	Details           json.RawMessage `json:"details,omitempty"`
}

func newTestClient(t *testing.T, service *attempt.Service) *testClient {
	t.Helper()
	return newLocalizedTestClient(t, service, nil, "")
}

func newLocalizedTestClient(t *testing.T, service *attempt.Service, localizer *localization.Localizer, locale string) *testClient {
	t.Helper()
	world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{})
	logger, _ := realtimeadmissiontest.Logger(t)
	captured := make(chan *websocket.Conn, 1)
	commands := append(Commands(service.ParticipationService, service.IntegrityService), websocket.Command{
		Name: "test.capture", MaxBytes: 2,
		Handle: func(_ context.Context, c *websocket.Conn, _ websocket.Request) websocket.Reply {
			captured <- c
			return websocket.Reply{}
		},
	})
	hub, err := websocket.NewHub(world.Admission, commands, logger, "https://proctor.example", "node-a", localizer)
	require.NoError(t, err)
	require.NoError(t, hub.Start(t.Context()))
	t.Cleanup(func() { _ = hub.Close(context.Background()) })

	serverEnd, clientEnd := net.Pipe()
	t.Cleanup(func() {
		_ = clientEnd.Close()
		_ = serverEnd.Close()
	})
	done := make(chan error, 1)
	go serveTestClient(hub, world.Principal, serverEnd, done)

	dialer := gorilla.Dialer{
		NetDialContext:   func(context.Context, string, string) (net.Conn, error) { return clientEnd, nil },
		HandshakeTimeout: time.Second,
	}
	socket, response, err := dialer.DialContext(t.Context(), "ws://proctor.example/api/v1/websocket", http.Header{"Accept-Language": []string{locale}})
	if response != nil {
		require.NoError(t, response.Body.Close())
	}
	require.NoError(t, err)
	require.NoError(t, socket.SetReadDeadline(time.Now().Add(5*time.Second)))
	client := &testClient{hub: hub, socket: socket, principal: world.Principal, done: done, t: t}

	var event websocket.Event
	require.NoError(t, socket.ReadJSON(&event))
	require.Equal(t, string(websocket.EventHello), event.Event)
	var hello websocket.Hello
	require.NoError(t, json.Unmarshal(event.Data, &hello))
	client.id = hello.ConnectionID
	client.handleRequest(t.Context(), &websocket.Request{Action: "test.capture", Sequence: 1000})
	require.Equal(t, "ok", nextInboundResponse(t, client).Status)
	client.conn = <-captured
	return client
}

func serveTestClient(hub *websocket.Hub, principal model.Principal, connection net.Conn, done chan<- error) {
	defer close(done)
	defer func() { _ = connection.Close() }()
	reader := bufio.NewReader(connection)
	req, err := http.ReadRequest(reader)
	if err == nil {
		writer := &testUpgrade{conn: connection, buffer: bufio.NewReadWriter(reader, bufio.NewWriter(connection))}
		err = hub.Accept(writer, req, principal, model.RequestMetadata{}, "", 0, true)
	}
	done <- err
}

type testUpgrade struct {
	conn   net.Conn
	buffer *bufio.ReadWriter
}

func (*testUpgrade) Header() http.Header              { return http.Header{} }
func (*testUpgrade) WriteHeader(int)                  {}
func (w *testUpgrade) Write(data []byte) (int, error) { return w.conn.Write(data) }
func (w *testUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, w.buffer, nil
}

func (c *testClient) handleRequest(_ context.Context, request *websocket.Request) {
	c.t.Helper()
	require.NoError(c.t, c.socket.WriteJSON(request))
}

func (c *testClient) disconnect(t *testing.T) {
	t.Helper()
	require.NoError(t, c.socket.Close())
	require.NoError(t, <-c.done)
}

func (c *testClient) requireDelivery(t *testing.T, sub websocket.Subscription) {
	t.Helper()
	id := model.NewID()
	const name = "test_publication"
	c.hub.PublishLocal(t.Context(), realtime.Event{
		ID: id, Name: name, UserID: c.principal.UserID,
		Action: sub.Action, Resource: model.Resource{Type: sub.Resource.Type, ID: sub.Resource.ID},
	})
	var event websocket.Event
	require.NoError(t, c.socket.ReadJSON(&event))
	require.Equal(t, id, event.ID)
	require.Equal(t, name, event.Event)
}

func requestWithData(t *testing.T, sequence int64, action string, value any) *websocket.Request {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return &websocket.Request{Sequence: sequence, Action: action, Data: data}
}

func nextInboundResponse(t *testing.T, client *testClient) *responseFrame {
	t.Helper()
	var raw json.RawMessage
	require.NoError(t, client.socket.ReadJSON(&raw))
	var response responseFrame
	require.NoError(t, json.Unmarshal(raw, &response))
	response.raw = raw
	return &response
}
