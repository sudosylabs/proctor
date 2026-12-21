// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/websocket"
)

// echoBinary serves a binary socket that answers each message with itself
// and reports how serve ended.
func echoBinary(t *testing.T, hub *websocket.Hub, outcome websocket.BinarySocketOutcome, ended chan<- error) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		err := hub.ServeBinary(writer, request, true, 1024, func(ctx context.Context, socket *websocket.BinarySocket) websocket.BinarySocketOutcome {
			for {
				message, readErr := socket.Read(ctx)
				if readErr != nil {
					ended <- readErr
					return outcome
				}
				if writeErr := socket.Write(ctx, message); writeErr != nil {
					ended <- writeErr
					return outcome
				}
			}
		})
		if err != nil {
			http.Error(writer, apperror.CodeOf(err, ""), http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func dialBinary(t *testing.T, server *httptest.Server) *gorilla.Conn {
	t.Helper()
	conn, response, err := gorilla.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	_ = response.Body.Close()
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestServeBinaryEchoesBinaryMessagesAndRefusesText(t *testing.T) {
	t.Parallel()

	hub := newTestHub(t)
	require.NoError(t, hub.Start(context.Background()))
	t.Cleanup(func() { _ = hub.Close(context.Background()) })
	ended := make(chan error, 1)
	conn := dialBinary(t, echoBinary(t, hub, websocket.BinarySocketAccessEnded, ended))

	require.NoError(t, conn.WriteMessage(gorilla.BinaryMessage, []byte{0x1b, '[', 'A'}))
	kind, echoed, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, gorilla.BinaryMessage, kind)
	require.Equal(t, []byte{0x1b, '[', 'A'}, echoed)

	require.NoError(t, conn.WriteMessage(gorilla.TextMessage, []byte("text")))
	require.ErrorIs(t, <-ended, websocket.ErrBinarySocketText)
	_, _, err = conn.ReadMessage()
	var closed *gorilla.CloseError
	require.ErrorAs(t, err, &closed, "read after refusal")
	require.Equal(t, websocket.CloseBinaryAccessEnded, closed.Code, "serve's outcome chooses the close code")
}

func TestServeBinaryBoundsMessagesAndClosesWithTheHub(t *testing.T) {
	t.Parallel()

	hub := newTestHub(t)
	require.NoError(t, hub.Start(context.Background()))
	ended := make(chan error, 1)
	server := echoBinary(t, hub, websocket.BinarySocketDone, ended)

	oversized := dialBinary(t, server)
	require.NoError(t, oversized.WriteMessage(gorilla.BinaryMessage, make([]byte, 2048)))
	require.Error(t, <-ended, "a message over the bound ends the socket")

	open := dialBinary(t, server)
	require.NoError(t, open.WriteMessage(gorilla.BinaryMessage, []byte("ping")))
	_, _, err := open.ReadMessage()
	require.NoError(t, err)
	require.NoError(t, hub.Close(context.Background()))
	select {
	case err := <-ended:
		require.Error(t, err, "closing the hub ends the read")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "a binary socket outlived its hub")
	}
}

func TestServeBinaryRefusesBeforeTheUpgrade(t *testing.T) {
	t.Parallel()

	stopped := newTestHub(t)
	recorder := httptest.NewRecorder()
	err := stopped.ServeBinary(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), true, 1024,
		func(context.Context, *websocket.BinarySocket) websocket.BinarySocketOutcome {
			return websocket.BinarySocketDone
		})
	require.True(t, apperror.Is(err, "websocket.unavailable"), "a hub that is not started refuses: %v", err)

	hub := newTestHub(t)
	require.NoError(t, hub.Start(context.Background()))
	t.Cleanup(func() { _ = hub.Close(context.Background()) })
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	request.Header.Set("Origin", "https://elsewhere.example")
	err = hub.ServeBinary(httptest.NewRecorder(), request, false, 1024,
		func(context.Context, *websocket.BinarySocket) websocket.BinarySocketOutcome {
			return websocket.BinarySocketDone
		})
	require.True(t, apperror.Is(err, "websocket.origin.invalid"), "a foreign origin is refused: %v", err)

	err = hub.ServeBinary(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), true, 1024,
		func(context.Context, *websocket.BinarySocket) websocket.BinarySocketOutcome {
			return websocket.BinarySocketDone
		})
	require.True(t, apperror.Is(err, "request.invalid"), "a request that is not an upgrade is refused: %v", err)
}

func TestHubJoinsBinaryCallbacksBeforeReleasingDependencies(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "graceful"
		if expired {
			name = "spent budget"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := newTestHub(t)
			require.NoError(t, hub.Start(t.Context()))
			started, finalizing, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				_ = hub.ServeBinary(writer, request, true, 1024, func(ctx context.Context, _ *websocket.BinarySocket) websocket.BinarySocketOutcome {
					close(started)
					<-ctx.Done()
					close(finalizing)
					<-release
					close(finished)
					return websocket.BinarySocketDone
				})
			}))
			t.Cleanup(server.Close)
			t.Cleanup(func() { _ = hub.Close(context.Background()) })
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			dialBinary(t, server)
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("binary handler did not start")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if expired {
				cancel()
			}
			closed := make(chan error, 1)
			go func() { closed <- hub.Close(ctx) }()
			select {
			case <-finalizing:
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown did not cancel binary handler")
			}
			select {
			case err := <-closed:
				t.Fatalf("shutdown returned %v while finalization still used dependencies", err)
			case <-time.After(20 * time.Millisecond):
			}
			close(release)
			select {
			case err := <-closed:
				if expired {
					require.ErrorIs(t, err, context.Canceled)
					require.ErrorContains(t, err, "binary WebSocket")
				} else {
					require.NoError(t, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown did not finish")
			}
			select {
			case <-finished:
			default:
				t.Fatal("callback outlived shutdown")
			}
		})
	}
}
