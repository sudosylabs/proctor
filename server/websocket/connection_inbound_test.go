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
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sudosylabs/proctor/server/internal/realtimeadmissiontest"

	gorilla "github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
)

// newInboundRuntime is the connection of world's principal on a real socket before its pumps start.
func newInboundRuntime(t testing.TB, world *realtimeadmissiontest.World) (*Conn, *testPeer) {
	t.Helper()
	socket, peer := newSocketPair(t)
	return &Conn{
		admission:     world.Admission,
		socket:        socket,
		principal:     world.Principal,
		metadata:      model.RequestMetadata{RequestID: "upgrade-request"},
		id:            model.NewID(),
		subscriptions: make(map[string]Subscription),
		replayable:    true,
		send:          make(chan outboundMessage, maximumSubscriptions+8),
	}, peer
}

func validInboundSubscription() Subscription {
	return classSubscription(model.NewClassID())
}

func classSubscription(id model.ClassID) Subscription {
	return Subscription{
		Action: model.ActionClassView,
		Resource: Resource{
			Type: model.ResourceClass,
			ID:   id.String(),
		},
	}
}

func requestWithData(t *testing.T, sequence int64, action string, value any) *Request {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return &Request{Sequence: sequence, Action: action, Data: data}
}

func nextInboundResponse(t *testing.T, runtime *Conn) *Response {
	t.Helper()
	select {
	case message := <-runtime.send:
		require.NotNil(t, message.response, "runtime enqueued an event, want response")
		return message.response
	case <-time.After(time.Second):
		require.FailNow(t, "runtime did not enqueue a response")
		return nil
	}
}

// pingRequestOfSize is a valid ping exactly size bytes long.
func pingRequestOfSize(sequence int64, size int) []byte {
	request := fmt.Sprintf(`{"sequence":%d,"action":"ping"}`, sequence)
	return []byte(request + strings.Repeat(" ", size-len(request)))
}

func TestConnectionRuntimeReadPumpRejectsInvalidRequestAndContinues(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runtime, peer := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
		done := make(chan struct{})
		go func() {
			runtime.readPump(context.Background())
			close(done)
		}()
		require.NoError(t, peer.send(Request{Action: "ping"}))
		require.NoError(t, peer.send(Request{Sequence: 2, Action: "ping"}))
		peer.hangUp()
		synctest.Wait()
		select {
		case <-done:
		default:
			require.FailNow(t, "read pump outlived its connection")
		}

		invalid := nextInboundResponse(t, runtime)
		require.Equal(t, "error", invalid.Status)
		require.Equal(t, int64(0), invalid.Sequence)
		require.NotNil(t, invalid.Error)
		require.Equal(t, "websocket.request.invalid", invalid.Error.Code)
		require.Equal(t, "Invalid WebSocket request.", invalid.Error.Message)
		pong := nextInboundResponse(t, runtime)
		require.Equal(t, "ok", pong.Status)
		require.Equal(t, int64(2), pong.Sequence)
		require.Equal(t, `{"pong":true}`, string(pong.Data))
	})
}

func TestConnectionRuntimeParentCancellationStopsBlockedRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runtime, _ := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			runtime.run(ctx)
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			require.FailNow(t, "runtime stopped before its parent was canceled")
		default:
		}

		cancel()
		// No time passes in the bubble, so the blocked read ends at once.
		synctest.Wait()
		select {
		case <-done:
		default:
			require.FailNow(t, "runtime did not stop a blocked read after parent cancellation")
		}
	})
}

// TestConnectionRuntimePongExtendsReadDeadline lets a peer answer one ping
// 17 seconds in: the read deadline moves to pongWait after the pong instead
// of pongWait after the start. A frame over MaxMessageBytes closes the
// connection as too big, while one of exactly that size is read.
func TestConnectionRuntimePongExtendsReadDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runtime, peer := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
		peer.listen()
		done := make(chan struct{})
		go func() {
			runtime.readPump(context.Background())
			close(done)
		}()
		const pongAfter = 17 * time.Second
		time.Sleep(pongAfter)
		require.NoError(t, peer.write(gorilla.PongMessage, []byte("client payload")))
		time.Sleep(pongWait - pongAfter)
		synctest.Wait()
		select {
		case <-done:
			require.FailNow(t, "the pong did not extend the initial read deadline")
		default:
		}
		time.Sleep(pongAfter - time.Nanosecond)
		synctest.Wait()
		select {
		case <-done:
			require.FailNow(t, "read deadline ended before pongWait after the pong")
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case <-done:
		default:
			require.FailNow(t, "read deadline did not end pongWait after the pong")
		}
	})

	synctest.Test(t, func(t *testing.T) {
		runtime, peer := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
		peer.listen()
		done := make(chan struct{})
		go func() {
			runtime.readPump(context.Background())
			close(done)
		}()
		require.NoError(t, peer.write(gorilla.TextMessage, pingRequestOfSize(1, MaxMessageBytes)))
		pong := nextInboundResponse(t, runtime)
		require.Equal(t, "ok", pong.Status, "a frame of MaxMessageBytes is read")
		go func() { _ = peer.write(gorilla.TextMessage, pingRequestOfSize(2, MaxMessageBytes+1)) }()
		synctest.Wait()
		select {
		case <-done:
		default:
			require.FailNow(t, "read responsibility did not stop after an oversized frame")
		}
		require.Equal(t, []peerClose{{code: gorilla.CloseMessageTooBig}}, peer.closeFrames(), "oversized frame close")
	})
}

func TestConnectionRuntimeOwnsAuthorizedSubscriptionSet(t *testing.T) {
	t.Parallel()

	world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{})
	runtime, _ := newInboundRuntime(t, world)
	runtime.metadata = model.RequestMetadata{
		RequestID: "upgrade-request",
		IPAddress: "192.0.2.10",
		UserAgent: "proctor-test",
	}
	subscription := validInboundSubscription()

	runtime.handleRequest(context.Background(), requestWithData(t, 7, "subscribe", subscription))
	response := nextInboundResponse(t, runtime)
	require.Equal(t, "ok", response.Status)
	require.Equal(t, int64(7), response.Sequence)
	require.Nil(t, response.Error)
	require.True(t, runtime.hasSubscription(subscription), "authorized subscription is not visible to publication")

	runtime.handleRequest(context.Background(), requestWithData(t, 8, "subscribe", subscription))
	response = nextInboundResponse(t, runtime)
	require.Equal(t, "ok", response.Status)
	require.Equal(t, int64(8), response.Sequence)
	runtime.mu.Lock()
	if got := len(runtime.subscriptions); got != 1 {
		runtime.mu.Unlock()
		require.FailNow(t, fmt.Sprintf("subscription count after duplicate = %d, want 1", got))
	}
	for len(runtime.subscriptions) < maximumSubscriptions {
		candidate := validInboundSubscription()
		runtime.subscriptions[candidate.Key()] = candidate
	}
	runtime.mu.Unlock()

	overLimit := validInboundSubscription()
	runtime.handleRequest(context.Background(), requestWithData(t, 9, "subscribe", overLimit))
	response = nextInboundResponse(t, runtime)
	require.Equal(t, "error", response.Status)
	require.Equal(t, int64(9), response.Sequence)
	require.NotNil(t, response.Error)
	require.Equal(t, "websocket.subscription.limit", response.Error.Code)
	require.Equal(t, "WebSocket subscription limit reached.", response.Error.Message)
	require.False(t, runtime.hasSubscription(overLimit), "over-limit subscription was retained")

	runtime.handleRequest(context.Background(), requestWithData(t, 10, "subscribe", subscription))
	response = nextInboundResponse(t, runtime)
	require.Equal(t, "ok", response.Status)
	require.Equal(t, int64(10), response.Sequence)

	runtime.handleRequest(context.Background(), requestWithData(t, 11, "unsubscribe", subscription))
	response = nextInboundResponse(t, runtime)
	require.Equal(t, "ok", response.Status, "unsubscribe response = %#v, still subscribed", response)
	require.Equal(t, int64(11), response.Sequence, "unsubscribe response = %#v, still subscribed", response)
	require.False(t, runtime.hasSubscription(subscription), "unsubscribe response = %#v, still subscribed", response)

	// Every subscribe, the over-limit one included, took a recorded decision
	// for the connection's principal and the upgrade request's client, under
	// a request ID naming the connection and the command's sequence.
	decisions := world.Access.Audits.Decisions()
	require.Len(t, decisions, 4, "authorization decisions")
	first := decisions[0]
	require.Equal(t, runtime.principal.UserID, first.ActorID)
	require.Equal(t, runtime.id+":7", first.RequestID)
	require.Equal(t, runtime.metadata.IPAddress, first.IPAddress)
	require.Equal(t, runtime.metadata.UserAgent, first.UserAgent)
	require.Equal(t, string(subscription.Action), first.Action)
	require.Equal(t, subscription.Resource.model(), first.Resource)
	require.Equal(t, model.AuditStatusSuccess, first.Status)
}

func TestConnectionRuntimePreservesInboundErrorContract(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		request     func(*testing.T, *realtimeadmissiontest.World) *Request
		options     realtimeadmissiontest.Options
		wantCode    string
		wantMessage string
	}{
		{
			name: "invalid subscription",
			request: func(t *testing.T, _ *realtimeadmissiontest.World) *Request {
				return requestWithData(t, 21, "subscribe", Subscription{})
			},
			wantCode:    "websocket.subscription.invalid",
			wantMessage: "Invalid subscription.",
		},
		{
			name: "invalid unsubscribe",
			request: func(t *testing.T, _ *realtimeadmissiontest.World) *Request {
				return requestWithData(t, 22, "unsubscribe", Subscription{})
			},
			wantCode:    "websocket.subscription.invalid",
			wantMessage: "Invalid subscription.",
		},
		{
			name: "authorization denial",
			request: func(t *testing.T, _ *realtimeadmissiontest.World) *Request {
				return requestWithData(t, 23, "subscribe", validInboundSubscription())
			},
			options:     realtimeadmissiontest.Options{WithoutClassView: true},
			wantCode:    "authorization.denied",
			wantMessage: "WebSocket subscription denied.",
		},
		{
			name: "authorization failure",
			request: func(t *testing.T, world *realtimeadmissiontest.World) *Request {
				return requestWithData(t, 25, "subscribe", classSubscription(world.UnreadableClass()))
			},
			wantCode:    "authorization.unavailable",
			wantMessage: "WebSocket subscription failed.",
		},
		{
			name: "missing class subscription",
			request: func(t *testing.T, world *realtimeadmissiontest.World) *Request {
				return requestWithData(t, 27, "subscribe", classSubscription(world.MissingClass()))
			},
			wantCode:    "resource.not_found",
			wantMessage: "WebSocket subscription failed.",
		},
		{
			name: "unknown action",
			request: func(*testing.T, *realtimeadmissiontest.World) *Request {
				return &Request{Sequence: 26, Action: "future-command"}
			},
			wantCode:    "websocket.action.unknown",
			wantMessage: "Unknown WebSocket action.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			world := realtimeadmissiontest.New(t, test.options)
			runtime, _ := newInboundRuntime(t, world)
			request := test.request(t, world)

			runtime.handleRequest(context.Background(), request)

			response := nextInboundResponse(t, runtime)
			require.Equal(t, "error", response.Status, "response = %#v, want code %q and message", response, test.wantCode)
			require.Equal(t, request.Sequence, response.Sequence, "response = %#v, want code %q and message", response, test.wantCode)
			require.NotNil(t, response.Error, "response = %#v, want code %q and message", response, test.wantCode)
			require.Equal(t, test.wantCode, response.Error.Code, "response = %#v, want code %q and message", response, test.wantCode)
			require.Equal(t, test.wantMessage, response.Error.Message, "response = %#v, want code %q and message", response, test.wantCode)
			runtime.mu.Lock()
			count := len(runtime.subscriptions)
			runtime.mu.Unlock()
			require.Equal(t, 0, count, "failed command retained")
		})
	}
	// Real admission returns only application errors, so no row above
	// reaches the fallback for an untyped one; the mapping is tested directly.
	t.Run("untyped authorization error", func(t *testing.T) {
		t.Parallel()
		code, presentation := subscriptionFailure(errors.New("policy lookup denied"))
		require.Equal(t, apperror.Code("authorization.denied"), code)
		require.Equal(t, "WebSocket subscription denied.", websocketErrorMessage(presentation).fallback)
	})
}

func TestConnectionRuntimeRevokesInvalidPrincipal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{Disabled: true})
		runtime, peer := newInboundRuntime(t, world)
		peer.listen()
		done := make(chan struct{})
		go func() {
			runtime.sessionPump(context.Background())
			close(done)
		}()

		time.Sleep(sessionCheck)
		synctest.Wait()
		select {
		case <-done:
		default:
			require.FailNow(t, "principal-validation responsibility did not stop")
		}
		require.Equal(t, []peerClose{{code: CloseSessionRevoked, reason: "session no longer valid"}}, peer.closeFrames(), "close")
		require.True(t, peer.ended(), "invalid principal did not close the connection")
		runtime.mu.Lock()
		replayable := runtime.replayable
		runtime.mu.Unlock()
		require.False(t, replayable, "session-revoked connection remained replayable")
		// One revalidation read the principal's Session and found its User
		// disabled.
		sessions := world.SessionReads()
		require.Len(t, sessions, 1)
		require.Equal(t, runtime.principal.SessionID, sessions[0].ID)
		require.Equal(t, []model.UserID{runtime.principal.UserID}, world.UserReads())
	})
}

func TestConnectionRuntimeSubscriptionMembershipIsConcurrentSafe(t *testing.T) {
	t.Parallel()

	runtime, _ := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
	runtime.send = make(chan outboundMessage, 2048)
	subscription := validInboundSubscription()
	subscribe := requestWithData(t, 31, "subscribe", subscription)
	unsubscribe := requestWithData(t, 32, "unsubscribe", subscription)

	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for range 1000 {
				_ = runtime.hasSubscription(subscription)
			}
		}()
	}
	for range 500 {
		runtime.handleRequest(context.Background(), subscribe)
		runtime.handleRequest(context.Background(), unsubscribe)
	}
	readers.Wait()
	runtime.handleRequest(context.Background(), subscribe)

	require.True(t, runtime.hasSubscription(subscription), "final authorized subscription is not visible to publication")
}

func TestConnectionRuntimeJoinsSimultaneousInboundTermination(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for iteration := range 20 {
			runtime, peer := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{Disabled: true}))
			peer.listen()
			done := make(chan struct{})
			go func() {
				runtime.run(context.Background())
				close(done)
			}()
			// The peer hangs up at the instant the revalidation fails.
			time.AfterFunc(sessionCheck, peer.hangUp)
			time.Sleep(sessionCheck)
			synctest.Wait()
			select {
			case <-done:
			default:
				require.FailNow(t, fmt.Sprintf("iteration %d: simultaneous termination leaked a responsibility", iteration))
			}
		}
	})
}

func TestPeriodicValidationClosesUnauthorizedSubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{WithoutClassView: true})
		runtime, peer := newInboundRuntime(t, world)
		peer.listen()
		sub := validInboundSubscription()
		runtime.subscriptions[sub.Key()] = sub
		go runtime.sessionPump(t.Context())
		time.Sleep(sessionCheck)
		synctest.Wait()
		frames := peer.closeFrames()
		require.Len(t, frames, 1)
		require.Equal(t, CloseAuthorizationChanged, frames[0].code)
	})
}

// A check that could not be made says nothing about the session or what it may
// see, so the client is told of a server failure, after which it resumes,
// rather than to sign in again.
func TestPeriodicValidationFailureClosesAResumableConnection(t *testing.T) {
	t.Parallel()
	for name, arrange := range map[string]func(*realtimeadmissiontest.Options, *Conn, *realtimeadmissiontest.World){
		"session": func(options *realtimeadmissiontest.Options, _ *Conn, _ *realtimeadmissiontest.World) {
			options.SessionUnreadable = true
		},
		"subscription": func(_ *realtimeadmissiontest.Options, runtime *Conn, world *realtimeadmissiontest.World) {
			if runtime != nil {
				sub := validInboundSubscription()
				sub.Resource.ID = world.UnreadableClass().String()
				runtime.subscriptions[sub.Key()] = sub
			}
		},
		"binding": func(_ *realtimeadmissiontest.Options, runtime *Conn, _ *realtimeadmissiontest.World) {
			if runtime != nil {
				runtime.Bind("one", &testBinding{key: "example", recheck: func(context.Context) error { return errors.New("unavailable") }})
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var options realtimeadmissiontest.Options
				arrange(&options, nil, nil)
				world := realtimeadmissiontest.New(t, options)
				runtime, peer := newInboundRuntime(t, world)
				arrange(&options, runtime, world)
				runtime.replayable = true
				peer.listen()
				go runtime.sessionPump(t.Context())
				time.Sleep(sessionCheck)
				synctest.Wait()
				require.Equal(t, []peerClose{{code: CloseServer, reason: "connection closed"}}, peer.closeFrames())
				runtime.mu.Lock()
				defer runtime.mu.Unlock()
				require.True(t, runtime.replayable)
			})
		})
	}
}

// One subscription known to be refused outweighs another that cannot be judged.
func TestPeriodicValidationPrefersARefusalToAFailure(t *testing.T) {
	t.Parallel()
	world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{})
	runtime, _ := newInboundRuntime(t, world)
	for _, id := range []model.ClassID{world.UnreadableClass(), world.MissingClass()} {
		sub := validInboundSubscription()
		sub.Resource.ID = id.String()
		runtime.subscriptions[sub.Key()] = sub
	}
	require.ErrorIs(t, runtime.recheckSubscriptions(t.Context()), ErrAuthorityEnded)
}
