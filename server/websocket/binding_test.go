// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sudosylabs/proctor/server/internal/realtimeadmissiontest"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
)

type testBinding struct {
	key     string
	pins    []Subscription
	recheck func(context.Context) error
	close   func(context.Context)
}

func (b *testBinding) Key() string                       { return b.key }
func (b *testBinding) Pinned() []Subscription            { return b.pins }
func (b *testBinding) Recheck(ctx context.Context) error { return b.recheck(ctx) }
func (b *testBinding) Close(ctx context.Context)         { b.close(ctx) }

func TestBindingOwnsPinnedSubscriptionsAndRechecksCurrentAuthority(t *testing.T) {
	t.Parallel()
	runtime, _ := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
	sub := validInboundSubscription()
	var authority error
	binding := &testBinding{
		key: "example", pins: []Subscription{sub},
		recheck: func(context.Context) error { return authority },
	}
	require.True(t, runtime.Bind("one", binding))
	require.False(t, runtime.Bind("two", binding))
	require.NoError(t, runtime.recheckSubscriptions(t.Context()))

	runtime.handleRequest(t.Context(), requestWithData(t, 1, "subscribe", sub))
	refused := nextInboundResponse(t, runtime)
	require.Equal(t, "error", refused.Status)
	require.NotNil(t, refused.Error)
	require.Equal(t, "websocket.subscription.invalid", refused.Error.Code)
	runtime.handleRequest(t.Context(), requestWithData(t, 2, "unsubscribe", sub))
	require.Equal(t, "ok", nextInboundResponse(t, runtime).Status)
	require.True(t, runtime.hasSubscription(sub))

	authority = ErrAuthorityEnded
	require.ErrorIs(t, runtime.recheckSubscriptions(t.Context()), ErrAuthorityEnded)
	require.False(t, runtime.Unbind("other", "one"))
	require.True(t, runtime.Unbind("example", "one"))
	require.False(t, runtime.hasSubscription(sub))
	require.NoError(t, runtime.recheckSubscriptions(t.Context()))
}

func TestResumeRechecksAuthorityOfPinnedHistory(t *testing.T) {
	for name, authority := range map[string]error{
		"allowed": nil, "refused": ErrAuthorityEnded, "not judged": errors.New("unavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{WithoutClassView: true})
			hub := newInternalTestHub(t)
			hub.admission = world.Admission
			require.NoError(t, hub.Start(t.Context()))
			t.Cleanup(func() { _ = hub.Close(context.Background()) })
			socket, _ := newSocketPair(t)
			conn, _ := hub.register(t.Context(), socket, world.Principal, model.RequestMetadata{}, "", 0, "")
			require.NotNil(t, conn)

			sub := validInboundSubscription()
			rechecks := 0
			require.True(t, conn.Bind("one", &testBinding{
				key: "example", pins: []Subscription{sub},
				recheck: func(context.Context) error {
					rechecks++
					return authority
				},
				close: func(context.Context) {},
			}))
			conn.enqueue(&Event{ID: model.NewID(), Action: sub.Action, Resource: sub.Resource}, true)
			conn.finalizeBinding(t.Context())
			hub.unregister(conn)

			resumeSocket, _ := newSocketPair(t)
			resumedConn, resumed := hub.register(t.Context(), resumeSocket, world.Principal, model.RequestMetadata{}, conn.id, 0, "")
			require.NotNil(t, resumedConn)
			defer hub.unregister(resumedConn)
			require.Equal(t, authority == nil, resumed)
			require.Equal(t, 1, rechecks)
			require.False(t, resumedConn.hasSubscription(sub))
		})
	}
}

func TestBindingCloseIsAwaitedAndIndependentOfSocketCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, _ := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
		entered := make(chan context.Context, 1)
		release, done := make(chan struct{}), make(chan struct{})
		require.True(t, conn.Bind("one", &testBinding{
			key: "example",
			close: func(ctx context.Context) {
				entered <- ctx
				<-release
			},
		}))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		go func() {
			conn.finalizeBinding(ctx)
			close(done)
		}()
		closeCtx := <-entered
		require.NoError(t, closeCtx.Err())
		deadline, ok := closeCtx.Deadline()
		require.True(t, ok)
		require.Equal(t, 5*time.Second, time.Until(deadline))
		select {
		case <-done:
			require.FailNow(t, "finalization returned before Close")
		default:
		}
		close(release)
		<-done
		conn.finalizeBinding(ctx)
		require.Empty(t, entered, "Close was called a second time")
	})
}
