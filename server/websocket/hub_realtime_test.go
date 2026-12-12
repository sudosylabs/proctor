// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/metrics"
	"github.com/sudosylabs/proctor/server/model"
)

// newServedMetrics is an enabled metrics module serving on a free loopback
// port, and a function that returns one scrape of its /metrics page.
func newServedMetrics(t *testing.T) (*metrics.Module, func() string) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	settings := config.Default().Metrics
	settings.Enabled, settings.ListenAddress, settings.BearerToken = true, address, ""
	module, err := metrics.New(settings, metrics.BuildInfo{Version: "test"}, metrics.Sources{})
	require.NoError(t, err)
	require.NoError(t, module.Start(t.Context()))
	t.Cleanup(func() { _ = module.Close(context.Background()) })
	return module, func() string {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+"/metrics", nil)
		require.NoError(t, err)
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, response.StatusCode, "scrape: %s", body)
		return string(body)
	}
}

func TestEventFromRealtimePreservesWireFieldsAndClonesData(t *testing.T) {
	t.Parallel()

	data := json.RawMessage(`{"status":"ready"}`)
	source := realtime.Event{
		ID:     model.NewID(),
		Name:   "academic_unit.updated",
		UserID: model.UserID(model.NewID()),
		Action: model.ActionAcademicUnitView,
		Resource: model.Resource{
			Type: model.ResourceAcademicUnit,
			ID:   model.NewID(),
		},
		Data: data,
	}

	event := eventFromRealtime(source)
	require.Equal(t, source.ID, event.ID, "wire event fields = %#v, source = %#v", event, source)
	require.Equal(t, source.Name, event.Event, "wire event fields = %#v, source = %#v", event, source)
	require.Equal(t, source.UserID.String(), event.UserID, "wire event fields = %#v, source = %#v", event, source)
	require.Equal(t, source.Action, event.Action, "wire event fields = %#v, source = %#v", event, source)
	require.Equal(t, resourceFromModel(source.Resource), event.Resource, "wire resource")
	require.True(t, bytes.Equal(event.Data, source.Data), "wire data = %s, want %s", event.Data, source.Data)

	event.Data[0] = '['
	require.False(t, bytes.Equal(event.Data, source.Data), "wire event data aliases the realtime event data")
}

func TestHubMetricsObserveBroadcastFanoutAndResumeOutcome(t *testing.T) {
	t.Parallel()

	hub := newInternalTestHub(t)
	recorder, scrape := newServedMetrics(t)
	require.NoError(t, hub.AttachRecorder(recorder))
	require.NoError(t, hub.Start(context.Background()))
	defer func() { _ = hub.Close(context.Background()) }()
	principal := model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}
	socket, _ := newSocketPair(t)
	connection, _ := hub.register(t.Context(), socket, principal, model.RequestMetadata{}, "missing-resume", 0, "")
	require.NotNil(t, connection, "register returned nil")
	event := realtime.Event{ID: model.NewID(), Name: "academic_unit.updated", UserID: principal.UserID, Data: json.RawMessage(`{"updated":true}`)}
	hub.PublishLocal(context.Background(), event)
	observed := scrape()
	require.Contains(t, observed, `proctor_websocket_broadcasts_total{event="event",outcome="published"} 1`, "broadcast metrics")
	require.Contains(t, observed, "proctor_websocket_broadcast_recipients_sum 1\n", "broadcast metrics")
	require.Contains(t, observed, "proctor_websocket_broadcast_recipients_count 1\n", "broadcast metrics")
	require.Contains(t, observed, `proctor_websocket_replays_total{outcome="resync_required"} 1`)
	require.NotContains(t, observed, `proctor_websocket_replays_total{outcome="resumed"}`, "one replay outcome")
}

func TestManagerFlagIsExcludedFromTheCandidatesLiveAndParkedConnections(t *testing.T) {
	t.Parallel()
	candidate, manager := model.NewUserID(), model.NewUserID()
	fact, err := realtime.NewExamAttemptIntegrityFlaggedEvent(model.NewExamID(), model.NewExamSittingID(), model.NewExamAttemptID(),
		candidate, model.NewIntegrityFlagID(), model.IntegrityPolicyKind("native.display_topology"), model.IntegrityOutcomeFlag, 1, 0, time.Now())
	require.NoError(t, err)
	fact.ID = model.NewID()
	event := eventFromRealtime(fact)
	subscription := Subscription{Action: event.Action, Resource: event.Resource}
	subs := map[string]Subscription{subscription.Key(): subscription}
	connection := func(user model.UserID) *Conn {
		return &Conn{principal: model.Principal{UserID: user}, subscriptions: subs}
	}
	parked := func(user model.UserID) *replayState {
		return &replayState{userID: user.String(), subscriptions: subs}
	}
	candidateConn, managerConn := connection(candidate), connection(manager)
	audience := shard{
		conns:  map[string]*Conn{"candidate": candidateConn, "manager": managerConn},
		replay: replayCatalog{candidate.String(): {parked(candidate)}, manager.String(): {parked(manager)}},
	}
	recipients := audience.collect(event, nil)
	for _, conn := range recipients {
		conn.release()
	}
	require.Equal(t, []*Conn{managerConn}, recipients)
	require.Empty(t, audience.replay[candidate.String()][0].history)
	require.Len(t, audience.replay[manager.String()][0].history, 1)

	fact.ExcludedUserID = ""
	require.Error(t, fact.ValidateForPublish(), "an old cluster message must not reopen the manager feed to its subject")
}

func TestHubReplaysEventsPublishedWhileDisconnected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hub := newInternalTestHub(t)
		require.NoError(t, hub.Start(t.Context()))
		defer func() { _ = hub.Close(context.Background()) }()
		principal := model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}
		socket, _ := newSocketPair(t)
		connection, _ := hub.register(t.Context(), socket, principal, model.RequestMetadata{}, "", 0, "")
		require.NotNil(t, connection)
		first := realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: principal.UserID}
		hub.PublishLocal(t.Context(), first)
		hello := (<-connection.send).event
		require.Equal(t, string(EventHello), hello.Event)
		require.Equal(t, int64(1), hello.Sequence)
		received := (<-connection.send).event
		require.Equal(t, first.ID, received.ID)
		hub.unregister(connection)

		missed := realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: principal.UserID}
		hub.PublishLocal(t.Context(), missed)
		hub.PublishLocal(t.Context(), missed) // a peer's redelivery
		// Neither another User's event nor another Session's event is retained.
		hub.PublishLocal(t.Context(), realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: model.NewUserID()})
		hub.PublishLocal(t.Context(), realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: principal.UserID,
			SessionID: model.NewSessionID()})
		// Nor a resource event the parked connection had not subscribed to.
		hub.PublishLocal(t.Context(), realtime.Event{ID: model.NewID(), Name: "exam.updated",
			Action: model.ActionUserView, Resource: model.Resource{Type: model.ResourceUser, ID: model.NewUserID().String()}})
		later := realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: principal.UserID,
			SessionID: principal.SessionID}
		hub.PublishLocal(t.Context(), later)

		resumeSocket, _ := newSocketPair(t)
		reconnected, resumed := hub.register(t.Context(), resumeSocket, principal, model.RequestMetadata{}, connection.id, received.Sequence, "")
		require.NotNil(t, reconnected)
		defer hub.unregister(reconnected)
		require.True(t, resumed)
		// A live publication can race with the end of the handshake.
		hub.PublishLocal(t.Context(), realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: principal.UserID})
		replayed := []*Event{(<-reconnected.send).event, (<-reconnected.send).event}
		require.Equal(t, missed.ID, replayed[0].ID)
		require.Equal(t, received.Sequence+1, replayed[0].Sequence)
		require.Equal(t, later.ID, replayed[1].ID)
		require.Equal(t, received.Sequence+2, replayed[1].Sequence)
		resumeHello := (<-reconnected.send).event
		require.Equal(t, string(EventHello), resumeHello.Event)
		require.Equal(t, received.Sequence+3, resumeHello.Sequence)
		var data Hello
		require.NoError(t, json.Unmarshal(resumeHello.Data, &data))
		require.True(t, data.Resumed)
		require.Equal(t, connection.id, data.ConnectionID)
		require.Equal(t, received.Sequence+4, (<-reconnected.send).event.Sequence)
		require.Empty(t, reconnected.send)
	})
}

func TestHubResynchronizesWhenMissedEventsOverflowTheReplayQueue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hub := newInternalTestHub(t)
		require.NoError(t, hub.Start(t.Context()))
		defer func() { _ = hub.Close(context.Background()) }()
		principal := model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}
		socket, _ := newSocketPair(t)
		connection, _ := hub.register(t.Context(), socket, principal, model.RequestMetadata{}, "", 0, "")
		require.NotNil(t, connection)
		hub.unregister(connection)

		for range replayQueueSize + 1 {
			hub.PublishLocal(t.Context(), realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: principal.UserID})
		}

		resumeSocket, _ := newSocketPair(t)
		reconnected, resumed := hub.register(t.Context(), resumeSocket, principal, model.RequestMetadata{}, connection.id, 0, "")
		require.NotNil(t, reconnected)
		defer hub.unregister(reconnected)
		require.False(t, resumed)
		require.Equal(t, string(EventHello), (<-reconnected.send).event.Event)
		require.Equal(t, string(EventResync), (<-reconnected.send).event.Event)
	})
}

func TestHubPublishReturnsPromptlyWhenSocketWriterIsBlocked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hub := newInternalTestHub(t)
		require.NoError(t, hub.Start(t.Context()))
		defer func() { _ = hub.Close(context.Background()) }()
		principal := model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}
		socket, peer := newSocketPair(t)
		connection, _ := hub.register(t.Context(), socket, principal, model.RequestMetadata{}, "", 0, "")
		require.NotNil(t, connection)
		defer hub.unregister(connection)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go connection.writePump(ctx)
		synctest.Wait() // The peer is idle, so the pump holds the Gorilla write lock.
		for range cap(connection.send) {
			connection.send <- outboundMessage{response: &Response{Status: "ok"}}
		}

		at := time.Now()
		hub.PublishLocal(ctx, realtime.Event{ID: model.NewID(), Name: "exam.updated", UserID: principal.UserID})

		require.LessOrEqual(t, time.Since(at), 100*time.Millisecond)
		peer.listen()
		synctest.Wait()
		require.True(t, peer.ended())
		require.False(t, connection.finalSnapshot().replayable)
	})
}

func TestHubUnbindClearsOnlyExactBindingAndKeepsSocketOpen(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hub := newInternalTestHub(t)
		require.NoError(t, hub.Start(context.Background()))
		defer func() { _ = hub.Close(context.Background()) }()
		principal := model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}
		exactSocket, exactPeer := newSocketPair(t)
		otherSocket, otherPeer := newSocketPair(t)
		exactPeer.listen()
		otherPeer.listen()
		exact, _ := hub.register(t.Context(), exactSocket, principal, model.RequestMetadata{}, "", 0, "")
		other, _ := hub.register(t.Context(), otherSocket, principal, model.RequestMetadata{}, "", 0, "")
		require.NotNil(t, exact, "Hub did not register test connections")
		require.NotNil(t, other, "Hub did not register test connections")
		exactID, otherID := model.NewID(), model.NewID()
		exactSubscription := bindRuntimeForUnbindTest(t, exact, exactID)
		bindRuntimeForUnbindTest(t, other, otherID)

		hub.Unbind("other", exactID)
		require.NotNil(t, exact.Binding(), "different binding key")
		hub.Unbind("example", exactID)

		exact.mu.Lock()
		exactBinding := exact.binding
		_, exactSubscribed := exact.subscriptions[exactSubscription.Key()]
		exact.mu.Unlock()
		other.mu.Lock()
		otherBinding := other.binding
		otherSubscribed := len(other.subscriptions) == 1
		other.mu.Unlock()
		require.Nil(t, exactBinding, "exact binding")
		require.False(t, exactSubscribed, "exact binding")
		require.NotNil(t, otherBinding, "exact binding")
		require.Equal(t, otherID, otherBinding.id, "exact binding")
		require.True(t, otherSubscribed, "exact binding")
		synctest.Wait()
		require.False(t, exactPeer.ended(), "exact generic WebSocket was closed")
		require.False(t, otherPeer.ended(), "unrelated generic WebSocket was closed")
	})
}

func bindRuntimeForUnbindTest(t *testing.T, runtime *Conn, id string) Subscription {
	t.Helper()
	sub := validInboundSubscription()
	binding := &testBinding{key: "example", pins: []Subscription{sub}}
	require.True(t, runtime.Bind(id, binding))
	return sub
}

func TestCloseCodeForRealtimeReason(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		reason     realtime.ConnectionCloseReason
		wantCode   int
		wantReason string
	}{
		{
			name:       "session revoked",
			reason:     realtime.ConnectionCloseSessionRevoked,
			wantCode:   CloseSessionRevoked,
			wantReason: "session no longer valid",
		},
		{
			name:       "authorization changed",
			reason:     realtime.ConnectionCloseAuthorizationChanged,
			wantCode:   CloseAuthorizationChanged,
			wantReason: "authorization changed",
		},
		{
			name:       "unspecified",
			wantCode:   CloseServer,
			wantReason: "connection closed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			code, reason := closeCodeForReason(test.reason)
			require.Equal(t, test.wantCode, code, "close = (%d, %q), want (%d, %q)", code, reason, test.wantCode, test.wantReason)
			require.Equal(t, test.wantReason, reason.fallback, "close = (%d, %q), want (%d, %q)", code, reason, test.wantCode, test.wantReason)
		})
	}
}

// An onboarding import event addressed to one Academic Unit reaches the
// connection subscribed to onboarding_batch.view there and no connection
// subscribed at another unit.
func TestHubDeliversAScopedEventOnlyToItsScopeSubscribers(t *testing.T) {
	t.Parallel()

	hub := newInternalTestHub(t)
	require.NoError(t, hub.Start(context.Background()))
	defer func() { _ = hub.Close(context.Background()) }()
	inScopeSocket, _ := newSocketPair(t)
	outOfScopeSocket, _ := newSocketPair(t)
	inScope, _ := hub.register(t.Context(), inScopeSocket,
		model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}, model.RequestMetadata{}, "", 0, "")
	outOfScope, _ := hub.register(t.Context(), outOfScopeSocket,
		model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}, model.RequestMetadata{}, "", 0, "")
	require.NotNil(t, inScope)
	require.NotNil(t, outOfScope)
	unit := model.Resource{Type: model.ResourceAcademicUnit, ID: model.NewAcademicUnitID().String()}
	subscribeForScopeTest(t, inScope, model.ActionOnboardingBatchView, unit)
	subscribeForScopeTest(t, outOfScope, model.ActionOnboardingBatchView, model.Resource{Type: model.ResourceAcademicUnit, ID: model.NewAcademicUnitID().String()})

	event, err := realtime.NewOnboardingImportChangedEvent(model.NewOnboardingImportID(), model.OnboardingImportParsing, unit)
	require.NoError(t, err)
	event.ID = model.NewID()
	hub.PublishLocal(context.Background(), event)

	require.Equal(t, []string{event.ID}, deliveredEventIDs(inScope))
	require.Empty(t, deliveredEventIDs(outOfScope))
}

func TestHubDeliversEachScopedEventToItsActionSubscribers(t *testing.T) {
	t.Parallel()
	hub := newInternalTestHub(t)
	require.NoError(t, hub.Start(t.Context()))
	t.Cleanup(func() { require.NoError(t, hub.Close(context.Background())) })
	examID, sittingID := model.NewExamID(), model.NewExamSittingID()
	sitting := model.Resource{Type: model.ResourceExamSitting, ID: sittingID.String()}
	register := func(action model.Action, resource model.Resource) *Conn {
		socket, _ := newSocketPair(t)
		runtime, _ := hub.register(t.Context(), socket,
			model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}, model.RequestMetadata{}, "", 0, "")
		require.NotNil(t, runtime)
		subscribeForScopeTest(t, runtime, action, resource)
		return runtime
	}
	viewer := register(model.ActionExamSittingView, sitting)
	submissionViewer := register(model.ActionSubmissionView, sitting)
	evidenceViewer := register(model.ActionExamSittingManage, sitting)
	events := []struct {
		build func() (realtime.Event, error)
		want  *Conn
	}{
		{build: func() (realtime.Event, error) {
			return realtime.NewSittingSubmissionsChangedEvent(examID, sittingID)
		}, want: submissionViewer},
		{build: func() (realtime.Event, error) {
			return realtime.Event{Name: "manager_event", Resource: sitting, Action: model.ActionExamSittingManage}, nil
		}, want: evidenceViewer},
		{build: func() (realtime.Event, error) {
			return realtime.NewManagerSittingBoardChangedEvent(examID, sittingID)
		}, want: viewer},
	}
	for _, test := range events {
		event, err := test.build()
		require.NoError(t, err)
		event.ID = model.NewID()
		hub.PublishLocal(t.Context(), event)
		for _, runtime := range []*Conn{viewer, submissionViewer, evidenceViewer} {
			if runtime == test.want {
				require.Contains(t, deliveredEventIDs(runtime), event.ID)
			} else {
				require.NotContains(t, deliveredEventIDs(runtime), event.ID)
			}
		}
	}
}

func TestAuthorizationInvalidationClosesTheUserAndExactUserViewWatchers(t *testing.T) {
	t.Parallel()
	hub := newInternalTestHub(t)
	require.NoError(t, hub.Start(t.Context()))
	t.Cleanup(func() { require.NoError(t, hub.Close(context.Background())) })
	subjectID := model.NewUserID()
	resource := model.Resource{Type: model.ResourceUser, ID: subjectID.String()}
	register := func(userID model.UserID) *Conn {
		socket, peer := newSocketPair(t)
		peer.listen()
		connection, _ := hub.register(t.Context(), socket, model.Principal{UserID: userID, SessionID: model.NewSessionID()},
			model.RequestMetadata{}, "", 0, "")
		require.NotNil(t, connection)
		return connection
	}

	subject := register(subjectID)
	observer := register(model.NewUserID())
	unrelated := register(model.NewUserID())
	subscribeForScopeTest(t, observer, model.ActionUserView, resource)
	subscribeForScopeTest(t, unrelated, model.ActionUserView,
		model.Resource{Type: model.ResourceUser, ID: model.NewUserID().String()})

	hub.CloseUser(subjectID.String(), realtime.ConnectionCloseSessionRevoked)
	require.True(t, subject.closeStarted.Load())
	require.False(t, observer.closeStarted.Load(), "the subject's ordinary session revocation does not revoke an observer")

	subject = register(subjectID)
	hub.CloseUser(subjectID.String(), realtime.ConnectionCloseAuthorizationChanged)
	require.True(t, subject.closeStarted.Load())
	require.True(t, observer.closeStarted.Load(), "the observer must reauthorize its User subscription")
	require.False(t, unrelated.closeStarted.Load(), "unrelated observers keep their sockets")
}

func subscribeForScopeTest(t *testing.T, runtime *Conn, action model.Action, scope model.Resource) {
	t.Helper()
	subscription := Subscription{Action: action, Resource: resourceFromModel(scope)}
	require.True(t, subscription.IsValid())
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.subscriptions[subscription.Key()] = subscription
}

func deliveredEventIDs(runtime *Conn) []string {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	var ids []string
	for _, event := range runtime.history {
		if event.Event != string(EventHello) {
			ids = append(ids, event.ID)
		}
	}
	return ids
}

func TestHubSessionEventsStayWithinTheOriginatingSession(t *testing.T) {
	hub := newInternalTestHub(t)
	recorder, scrape := newServedMetrics(t)
	require.NoError(t, hub.AttachRecorder(recorder))
	require.NoError(t, hub.Start(t.Context()))
	defer func() { _ = hub.Close(context.Background()) }()
	user := model.NewUserID()
	origin := model.Principal{UserID: user, SessionID: model.NewSessionID()}
	other := model.Principal{UserID: user, SessionID: model.NewSessionID()}
	for _, principal := range []model.Principal{origin, other} {
		socket, _ := newSocketPair(t)
		connection, _ := hub.register(t.Context(), socket, principal, model.RequestMetadata{}, "", 0, "")
		require.NotNil(t, connection)
	}
	event := realtime.Event{ID: model.NewID(), Name: "session_event", UserID: user, SessionID: origin.SessionID}
	hub.PublishLocal(t.Context(), event)
	require.Contains(t, scrape(), "proctor_websocket_broadcast_recipients_sum 1\n")
	encoded, err := json.Marshal(eventFromRealtime(event))
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "session_id")
}

// TestHubDeliversDesktopPolicyChangesOnlyToThePolicyManagers pins that a
// connection watching another Institution-wide action, such as reading the
// access policy, never receives desktop_compatibility_policy.changed.
func TestHubDeliversDesktopPolicyChangesOnlyToThePolicyManagers(t *testing.T) {
	t.Parallel()

	hub := newInternalTestHub(t)
	require.NoError(t, hub.Start(context.Background()))
	defer func() { _ = hub.Close(context.Background()) }()
	managerSocket, _ := newSocketPair(t)
	readerSocket, _ := newSocketPair(t)
	manager, _ := hub.register(t.Context(), managerSocket,
		model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}, model.RequestMetadata{}, "", 0, "")
	reader, _ := hub.register(t.Context(), readerSocket,
		model.Principal{UserID: model.NewUserID(), SessionID: model.NewSessionID()}, model.RequestMetadata{}, "", 0, "")
	institutionID := model.NewInstitutionID()
	institution := model.Resource{Type: model.ResourceInstitution, ID: institutionID.String()}
	subscribe := func(runtime *Conn, action model.Action) {
		t.Helper()
		subscription := Subscription{Action: action, Resource: resourceFromModel(institution)}
		require.True(t, subscription.IsValid(), "%s accepts the Institution", action)
		runtime.mu.Lock()
		defer runtime.mu.Unlock()
		runtime.subscriptions[subscription.Key()] = subscription
	}
	subscribe(manager, model.ActionDesktopCompatibilityPolicyManage)
	subscribe(reader, model.ActionAccessPolicyView)

	event, err := realtime.NewDesktopCompatibilityPolicyChangedEvent(institutionID)
	require.NoError(t, err)
	event.ID = model.NewID()
	hub.PublishLocal(context.Background(), event)

	require.Equal(t, []string{event.ID}, deliveredEventIDs(manager))
	require.Empty(t, deliveredEventIDs(reader), "an access policy reader received the Desktop policy change")
}
