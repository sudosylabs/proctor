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
	goruntime "runtime"
	"testing"
	"time"

	"github.com/sudosylabs/proctor/server/internal/realtimeadmissiontest"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

func TestConnectionRuntimeFinalSnapshotIsDeeplyImmutable(t *testing.T) {
	t.Parallel()

	subscription := validInboundSubscription()
	runtime := &Conn{
		id: model.NewID(),
		principal: model.Principal{
			UserID:           model.NewUserID(),
			SessionID:        model.NewSessionID(),
			CredentialID:     model.PrincipalCredentialID(model.NewID()),
			CredentialScopes: []string{"class.view"},
		},
		nextSequence: 12,
		history: []*Event{{
			ID:       model.NewID(),
			Event:    "class.updated",
			Sequence: 12,
			UserID:   model.NewID(),
			Data:     json.RawMessage(`{"revision":2}`),
		}},
		subscriptions: map[string]Subscription{subscription.Key(): subscription},
		replayable:    true,
	}

	snapshot := runtime.finalSnapshot()
	runtime.principal.CredentialScopes[0] = "changed"
	runtime.history[0].Data[0] = '['
	delete(runtime.subscriptions, subscription.Key())

	require.Equal(t, runtime.id, snapshot.id)
	require.Equal(t, runtime.principal.UserID, snapshot.principal.UserID)
	require.Equal(t, runtime.principal.SessionID, snapshot.principal.SessionID)
	require.Equal(t, int64(12), snapshot.nextSequence)
	require.True(t, snapshot.replayable)
	require.Equal(t, "class.view", snapshot.principal.CredentialScopes[0], "snapshot credential scope")
	require.Equal(t, `{"revision":2}`, string(snapshot.history[0].Data), "snapshot event data")
	_, exists := snapshot.subscriptions[subscription.Key()]
	require.True(t, exists, "runtime mutation removed the final snapshot subscription")

	snapshot.principal.CredentialScopes[0] = "snapshot-change"
	snapshot.history[0].Data[0] = '{'
	delete(snapshot.subscriptions, subscription.Key())
	require.Equal(t, "changed", runtime.principal.CredentialScopes[0], "snapshot mutation changed stopped runtime state")
	require.Equal(t, byte('['), runtime.history[0].Data[0], "snapshot mutation changed stopped runtime state")
}

func TestConnectionRuntimeClonesTheAcceptedPrincipal(t *testing.T) {
	t.Parallel()

	principal := model.Principal{
		UserID:           model.NewUserID(),
		SessionID:        model.NewSessionID(),
		CredentialScopes: []string{"class.view"},
	}
	logger, _ := realtimeadmissiontest.Logger(t)
	socket, _ := newSocketPair(t)
	runtime := newConnectionRuntime(
		realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}).Admission,
		logger,
		nil,
		"",
		"node-a",
		socket,
		principal,
		model.RequestMetadata{},
		model.NewID(),
		0,
		nil,
		map[string]Subscription{},
		nil,
	)

	principal.CredentialScopes[0] = "changed-by-caller"
	require.Equal(t, "class.view", runtime.principal.CredentialScopes[0], "connection principal scope")
}

func TestConnectionRuntimeFinalSnapshotWaitsForSelectedPublication(t *testing.T) {
	t.Parallel()

	runtime, _ := newOutboundTestRuntime(t, 1)
	require.True(t, runtime.acquire(), "active runtime rejected Hub publication")
	snapshotReady := make(chan connectionSnapshot, 1)
	go func() {
		snapshotReady <- runtime.finalSnapshot()
	}()
	finalizationDeadline := time.After(time.Second)
	for {
		runtime.activityMu.Lock()
		finalized := runtime.finalized
		runtime.activityMu.Unlock()
		if finalized {
			break
		}
		select {
		case <-finalizationDeadline:
			require.FailNow(t, "final snapshot did not begin finalization")
		default:
			goruntime.Gosched()
		}
	}

	event := &Event{ID: model.NewID(), Event: "class.updated", UserID: model.NewID()}
	runtime.enqueueEvent(event)
	select {
	case <-snapshotReady:
		require.FailNow(t, "final snapshot completed before selected publication")
	default:
	}
	runtime.release()

	var snapshot connectionSnapshot
	select {
	case snapshot = <-snapshotReady:
	case <-time.After(time.Second):
		require.FailNow(t, "final snapshot did not complete after selected publication")
	}
	require.Len(t, snapshot.history, 1, "final snapshot history")
	require.Equal(t, event.ID, snapshot.history[0].ID, "final snapshot history")
	require.Equal(t, int64(1), snapshot.history[0].Sequence, "final snapshot history")
	if runtime.acquire() {
		runtime.release()
		require.FailNow(t, "finalized runtime accepted a later Hub publication")
	}
}

func TestHubRetainsOnlyTheRuntimeFinalSnapshot(t *testing.T) {
	t.Parallel()

	hub := newInternalTestHub(t)
	require.NoError(t, hub.Start(t.Context()))
	t.Cleanup(func() { _ = hub.Close(context.Background()) })
	principal := model.Principal{
		UserID:    model.NewUserID(),
		SessionID: model.NewSessionID(),
	}
	subscription := validInboundSubscription()
	connectionID := model.NewID()
	runtime := &Conn{
		principal:     principal,
		id:            connectionID,
		nextSequence:  7,
		history:       []*Event{{ID: model.NewID(), Event: "class.updated", Sequence: 7, Data: json.RawMessage(`{"ok":true}`)}},
		subscriptions: map[string]Subscription{subscription.Key(): subscription},
		replayable:    true,
	}
	shard := hub.shardForUser(principal.UserID.String())
	shard.mu.Lock()
	shard.conns[runtime.id] = runtime
	shard.mu.Unlock()

	hub.unregister(runtime)

	// Mutating the stopped runtime after unregister must not alter retained replay.
	runtime.id = model.NewID()
	runtime.history[0].Data[0] = '['
	delete(runtime.subscriptions, subscription.Key())
	shard.mu.RLock()
	retained := shard.replay.get(principal.UserID.String(), connectionID)
	shard.mu.RUnlock()
	require.NotNil(t, retained, "Hub did not retain the stopped runtime snapshot")
	require.Equal(t, int64(7), retained.nextSequence)
	require.Equal(t, `{"ok":true}`, string(retained.history[0].Data))
	_, exists := retained.subscriptions[subscription.Key()]
	require.True(t, exists, "snapshot mutation changed retained subscriptions")
	require.False(t, retained.expiresAt.Before(time.Now()))
}

func TestHubBoundsRetainedReconnectsPerUser(t *testing.T) {
	t.Parallel()
	hub := newInternalTestHub(t)
	require.NoError(t, hub.Start(t.Context()))
	t.Cleanup(func() { _ = hub.Close(context.Background()) })
	principal := model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}
	shard := hub.shardForUser(principal.UserID.String())
	var oldest, newest string
	for index := range maximumPerUser + 1 {
		runtime := &Conn{principal: principal, id: model.NewID(), replayable: true}
		shard.mu.Lock()
		shard.conns[runtime.id] = runtime
		shard.mu.Unlock()
		hub.unregister(runtime)
		if index == 0 {
			oldest = runtime.id
		}
		newest = runtime.id
	}

	oldSocket, _ := newSocketPair(t)
	oldConn, oldResumed := hub.register(t.Context(), oldSocket, principal, model.RequestMetadata{}, oldest, 0, "")
	require.NotNil(t, oldConn)
	defer hub.unregister(oldConn)
	require.False(t, oldResumed)
	newSocket, _ := newSocketPair(t)
	newConn, newResumed := hub.register(t.Context(), newSocket, principal, model.RequestMetadata{}, newest, 0, "")
	require.NotNil(t, newConn)
	defer hub.unregister(newConn)
	require.True(t, newResumed)
}

func newInternalTestHub(t *testing.T) *Hub {
	t.Helper()
	logger, _ := realtimeadmissiontest.Logger(t)
	hub, err := NewHub(
		realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}).Admission,
		nil,
		logger,
		"https://proctor.example",
		"node-a",
		nil,
	)
	require.NoError(t, err)
	return hub
}

func TestResumeRequiresCurrentResourceAuthority(t *testing.T) {
	for _, tc := range []struct {
		name                                              string
		granted, retainedSubscription, invalidate, resume bool
	}{
		{name: "authorized subscription and history", granted: true, retainedSubscription: true, resume: true},
		{name: "revoked subscription", retainedSubscription: true},
		{name: "revoked history after unsubscribe"},
		{name: "invalidated retained session", granted: true, retainedSubscription: true, invalidate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newInternalTestHub(t)
			world := realtimeadmissiontest.New(t, realtimeadmissiontest.Options{WithoutClassView: !tc.granted})
			hub.admission = world.Admission
			require.NoError(t, hub.Start(t.Context()))
			t.Cleanup(func() { _ = hub.Close(context.Background()) })
			sub := validInboundSubscription()
			id := model.NewID()
			shard := hub.shardForUser(world.Principal.UserID.String())
			state := &replayState{
				connectionID: id,
				userID:       world.Principal.UserID.String(), sessionID: world.Principal.SessionID.String(),
				expiresAt: time.Now().Add(time.Minute), nextSequence: 1,
				history: []*Event{{Action: sub.Action, Resource: sub.Resource, Sequence: 1}},
			}
			if tc.retainedSubscription {
				state.subscriptions = map[string]Subscription{sub.Key(): sub}
			}
			shard.mu.Lock()
			shard.replay.park(state)
			shard.mu.Unlock()
			if tc.invalidate {
				hub.CloseSession(state.sessionID, realtime.ConnectionCloseSessionRevoked)
			}
			socket, _ := newSocketPair(t)
			conn, resumed := hub.register(t.Context(), socket, world.Principal, model.RequestMetadata{}, id, 0, "")
			require.NotNil(t, conn)
			defer hub.unregister(conn)
			require.Equal(t, tc.resume, resumed)
			if tc.resume {
				require.Equal(t, state.subscriptions, conn.subscriptions)
				require.Len(t, conn.history, 2)
				require.Equal(t, state.history, conn.history[:1])
				require.Equal(t, string(EventHello), conn.history[1].Event)
			} else {
				require.Len(t, conn.history, 2)
				require.Equal(t, string(EventHello), conn.history[0].Event)
				require.Equal(t, string(EventResync), conn.history[1].Event)
				require.Empty(t, conn.subscriptions)
			}
		})
	}
}
