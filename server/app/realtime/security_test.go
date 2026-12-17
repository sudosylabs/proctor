// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
)

func TestSessionRevocationAppliesAllLocalEffectsBeforeStablePeerFanout(t *testing.T) {
	t.Parallel()

	order := &orderedCalls{}
	invalidator := &recordingInvalidator{order: order}
	sink := &securityRecordingSink{order: order}
	fanout := &recordingFanout{broadcast: func(string, []byte) error {
		order.add("broadcast")
		return nil
	}}
	service := mustNewDelivery(t, invalidator, newDiscardLogger(t))
	require.NoError(t, service.SetSink(sink))
	require.NoError(t, service.SetClusterFanout(fanout))

	const userID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	const sessionID = "cccccccccccccccccccccccccc"
	service.SessionsRevoked(context.Background(), userID, []model.SessionID{sessionID})

	require.Equal(t, []string{"close-session", "invalidate-activity", "broadcast"}, order.snapshot())
	require.Len(t, fanout.broadcasts, 1)
	require.Equal(t, clusterEventSessionRevoked, fanout.broadcasts[0].event)
	wantPayload := `{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb","session_ids":["cccccccccccccccccccccccccc"]}`
	got := string(fanout.broadcasts[0].data)
	require.Equal(t, wantPayload, got, "session revocation wire payload\n got")

	handler := fanout.handler(clusterEventSessionRevoked)
	require.NotNil(t, handler, "session revocation handler was not registered")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	invalidator.onActivity = func(ctx context.Context) {
		close(entered)
		<-ctx.Done()
	}
	done := make(chan error, 1)
	go func() { done <- handler(ctx, fanout.broadcasts[0].data) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("peer revocation did not reach cache cleanup")
	}
	require.Equal(t, 2, sink.sessionCloseCount(), "peer sockets close before cache cleanup finishes")
	require.NoError(t, fanout.handler(clusterEventAuthorizationInvalidated)(ctx, []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb"}`)))
	cancel()
	require.NoError(t, <-done)
	require.Len(t, fanout.broadcasts, 1, "peer session revocation rebroadcast")
	require.Equal(t, 2, invalidator.activityCalls(), "peer effects: activity")
	require.Equal(t, 2, sink.sessionCloseCount(), "peer effects: session closes")
}

func TestAuthenticationAndAuthorizationInvalidationPreserveWireFixtures(t *testing.T) {
	t.Parallel()

	const userID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	invalidator := &recordingInvalidator{}
	service := mustNewDelivery(t, invalidator, newDiscardLogger(t))
	sink := &securityRecordingSink{}
	fanout := &recordingFanout{}
	require.NoError(t, service.SetSink(sink))
	require.NoError(t, service.SetClusterFanout(fanout))

	sessionID := model.SessionID("cccccccccccccccccccccccccc")
	service.SessionsRevoked(context.Background(), userID, nil)
	service.SessionsRevoked(context.Background(), userID, []model.SessionID{sessionID})
	service.InvalidateAuthorization(context.Background(), userID)
	service.InvalidateAuthorization(context.Background(), "")

	want := []peerBroadcast{
		{event: clusterEventSessionRevoked, data: []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb","session_ids":["cccccccccccccccccccccccccc"]}`)},
		{event: clusterEventAuthorizationInvalidated, data: []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb"}`)},
		{event: clusterEventAuthorizationInvalidated, data: []byte(`{}`)},
	}
	got := fanout.broadcasts
	require.Equal(t, want, got, "security wire fixtures\n got")
	require.Equal(t, 1, invalidator.activityCalls(), "session revocation local effects: activity")
	require.Equal(t, 1, sink.sessionCloseCount(), "session revocation local closes: session")
	require.Equal(t, 1, sink.userCloseCount(), "an empty revocation closes nothing; authorization closes the user")
	require.Equal(t, 1, sink.allCloseCount(), "authorization local closes: all")

	for _, broadcast := range append([]peerBroadcast(nil), fanout.broadcasts...) {
		handler := fanout.handler(broadcast.event)
		require.NotNil(t, handler, "handler %q was not registered", broadcast.event)
		require.NoError(t, handler(context.Background(), broadcast.data), "peer handler %q", broadcast.event)
	}
	require.Len(t, fanout.broadcasts, 3, "peer security handlers rebroadcast")
}

func TestSecurityPropagationRejectsInvalidPeerAndLocalInputWithoutLeaks(t *testing.T) {
	t.Parallel()

	diagnostics, logs := newTestLogger(t)
	invalidator := &recordingInvalidator{}
	sink := &securityRecordingSink{}
	fanout := &recordingFanout{}
	service := mustNewDelivery(t, invalidator, diagnostics)
	require.NoError(t, service.SetSink(sink))
	require.NoError(t, service.SetClusterFanout(fanout))

	const sensitive = "raw-session-or-user-value"
	service.SessionsRevoked(context.Background(), sensitive, []model.SessionID{sensitive})
	service.SessionsRevoked(context.Background(), "bbbbbbbbbbbbbbbbbbbbbbbbbb", []model.SessionID{sensitive})
	service.InvalidateAuthorization(context.Background(), sensitive)
	require.Empty(t, fanout.broadcasts, "invalid local input produced effects: broadcasts")
	require.Equal(t, 0, invalidator.activityCalls(), "invalid local input produced effects: activity")
	require.Equal(t, 0, sink.totalCloses(), "invalid local input produced effects: closes")
	require.Equal(t, 3, logCount(logs), "diagnostics count/text")
	require.NotContains(t, logs.String(), sensitive, "diagnostics count/text")

	require.Error(t, fanout.handler(clusterEventSessionRevoked)(context.Background(), []byte(`{"user_id":"invalid","session_ids":[]}`)), "invalid peer session revocation was accepted")
	require.Error(t, fanout.handler(clusterEventSessionRevoked)(context.Background(), []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb"}`)), "a peer revocation naming nothing was accepted")
	require.Error(t, fanout.handler(clusterEventSessionRevoked)(context.Background(), []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb","session_ids":["cccccccccccccccccccccccccc"],"all_sessions":true}`)), "a peer revocation naming sessions and all sessions was accepted")
	require.Error(t, fanout.handler(clusterEventAuthorizationInvalidated)(context.Background(), []byte(`{"user_id":"invalid"}`)), "invalid peer authorization invalidation was accepted")
	require.Empty(t, fanout.broadcasts, "invalid peer input produced effects")
	require.Equal(t, 0, invalidator.activityCalls(), "invalid peer input produced effects")
	require.Equal(t, 0, sink.totalCloses(), "invalid peer input produced effects")
}

func TestSecurityPropagationMissingAndFailingFanoutIsDiagnosticOnly(t *testing.T) {
	t.Parallel()

	const userID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	const sessionID = "cccccccccccccccccccccccccc"
	invalidator := &recordingInvalidator{}
	sink := &securityRecordingSink{}
	diagnostics, logs := newTestLogger(t)
	service := mustNewDelivery(t, invalidator, diagnostics)
	require.NoError(t, service.SetSink(sink))
	service.SessionsRevoked(context.Background(), userID, []model.SessionID{sessionID})
	require.Equal(t, 1, invalidator.activityCalls(), "missing fanout effects: activity")
	require.Equal(t, 1, sink.sessionCloseCount(), "missing fanout effects: session closes")
	require.Equal(t, 1, logCount(logs), "missing fanout effects: diagnostics")
	missingDiagnostics := logs.String()
	require.Contains(t, missingDiagnostics, securityOperationSessionRevocation)
	require.Contains(t, missingDiagnostics, "realtime cluster fan-out is not attached")

	failureDiagnostics, failureLogs := newTestLogger(t)
	serviceWithFailure := mustNewDelivery(t, &recordingInvalidator{}, failureDiagnostics)
	secretFailure := "transport accidentally included credential-secret"
	fanout := &recordingFanout{broadcast: func(string, []byte) error { return errors.New(secretFailure) }}
	require.NoError(t, serviceWithFailure.SetClusterFanout(fanout))
	serviceWithFailure.InvalidateAuthorization(context.Background(), userID)
	failureText := failureLogs.String()
	require.Equal(t, 1, logCount(failureLogs))
	require.Contains(t, failureText, securityOperationAuthorization)
	require.Contains(t, failureText, "realtime cluster fan-out failed")
	require.NotContains(t, failureText, secretFailure)
}

func TestSecurityPropagationWithoutSinkStillInvalidatesAndFansOut(t *testing.T) {
	t.Parallel()

	const userID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	const sessionID = "cccccccccccccccccccccccccc"
	invalidator := &recordingInvalidator{}
	fanout := &recordingFanout{}
	service := mustNewDelivery(t, invalidator, newDiscardLogger(t))
	require.NoError(t, service.SetClusterFanout(fanout))

	service.SessionsRevoked(context.Background(), userID, []model.SessionID{sessionID})
	service.InvalidateAuthorization(context.Background(), userID)
	require.Equal(t, 1, invalidator.activityCalls(), "authentication effects: activity")
	require.Len(t, fanout.broadcasts, 2, "broadcasts")
}

// A revocation naming more sessions than one cluster message may carry still
// closes them: locally and on peers, every connection of the user closes.
func TestSessionRevocationBeyondMessageBoundClosesEveryUserConnection(t *testing.T) {
	t.Parallel()

	invalidator := &recordingInvalidator{}
	sink := &securityRecordingSink{}
	fanout := &recordingFanout{}
	service := mustNewDelivery(t, invalidator, newDiscardLogger(t))
	require.NoError(t, service.SetSink(sink))
	require.NoError(t, service.SetClusterFanout(fanout))

	const userID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	revoked := make([]model.SessionID, maximumRevokedSessionIDs+1)
	for index := range revoked {
		revoked[index] = model.NewSessionID()
	}
	service.SessionsRevoked(context.Background(), userID, revoked)

	require.Equal(t, []string{userID}, sink.closedUsers(), "local user close")
	require.Equal(t, []ConnectionCloseReason{ConnectionCloseSessionRevoked}, sink.userCloseReasons(), "local user close reason")
	require.Zero(t, sink.sessionCloseCount(), "local session closes")
	require.Equal(t, [][]model.SessionID{revoked}, invalidator.activitySnapshot(), "local activity invalidation")
	want := []peerBroadcast{{event: clusterEventSessionRevoked, data: []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb","all_sessions":true}`)}}
	require.Equal(t, want, fanout.broadcasts, "peer revocation")

	peer := &securityRecordingSink{}
	peerService := mustNewDelivery(t, &recordingInvalidator{}, newDiscardLogger(t))
	peerFanout := &recordingFanout{}
	require.NoError(t, peerService.SetSink(peer))
	require.NoError(t, peerService.SetClusterFanout(peerFanout))
	require.NoError(t, peerFanout.handler(clusterEventSessionRevoked)(context.Background(), fanout.broadcasts[0].data))
	require.Equal(t, []string{userID}, peer.closedUsers(), "peer user close")
}

// A step-up reconnects only the stepped-up Session's connections, here and on
// peers; the user's other Sessions and viewers of the user stay connected.
func TestSessionAuthorizationInvalidationClosesOnlyThatSession(t *testing.T) {
	t.Parallel()

	const userID, sessionID = "bbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccc"
	sink := &securityRecordingSink{}
	fanout := &recordingFanout{}
	service := mustNewDelivery(t, &recordingInvalidator{}, newDiscardLogger(t))
	require.NoError(t, service.SetSink(sink))
	require.NoError(t, service.SetClusterFanout(fanout))

	service.InvalidateSessionAuthorization(context.Background(), userID, sessionID)
	service.InvalidateSessionAuthorization(context.Background(), userID, "")
	require.Equal(t, []string{sessionID}, sink.sessions, "local session close")
	require.Equal(t, []ConnectionCloseReason{ConnectionCloseAuthorizationChanged}, sink.sessionWhy, "local session close reason")
	require.Zero(t, sink.userCloseCount(), "the user's other connections were closed")
	require.Zero(t, sink.allCloseCount(), "every connection was closed")
	want := []peerBroadcast{{event: clusterEventAuthorizationInvalidated, data: []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb","session_id":"cccccccccccccccccccccccccc"}`)}}
	require.Equal(t, want, fanout.broadcasts, "peer invalidation")

	peer := &securityRecordingSink{}
	peerService := mustNewDelivery(t, &recordingInvalidator{}, newDiscardLogger(t))
	peerFanout := &recordingFanout{}
	require.NoError(t, peerService.SetSink(peer))
	require.NoError(t, peerService.SetClusterFanout(peerFanout))
	handler := peerFanout.handler(clusterEventAuthorizationInvalidated)
	require.NoError(t, handler(context.Background(), fanout.broadcasts[0].data))
	require.Equal(t, []string{sessionID}, peer.sessions, "peer session close")
	require.Zero(t, peer.userCloseCount(), "peer closed the user's other connections")
	require.Error(t, handler(context.Background(), []byte(`{"session_id":"cccccccccccccccccccccccccc"}`)), "a session without its user was accepted")
	require.Error(t, handler(context.Background(), []byte(`{"user_id":"bbbbbbbbbbbbbbbbbbbbbbbbbb","session_id":"invalid"}`)), "an invalid session was accepted")
	require.Len(t, peer.sessions, 1, "an invalid peer message closed a session")
}

func TestCompleteHandlerRegistrationFailureIsTerminal(t *testing.T) {
	t.Parallel()

	service := newOrdinaryTestDelivery(t)
	registered := []string{}
	fanout := &recordingFanout{register: func(event string) error {
		registered = append(registered, event)
		if event == clusterEventAuthorizationInvalidated {
			return errors.New("registration failed")
		}
		return nil
	}}
	err := service.SetClusterFanout(fanout)
	require.Error(t, err)
	require.Contains(t, err.Error(), "register authorization.invalidated cluster handler")
	wantRegistered := []string{clusterEventPublication, clusterEventUnbind,
		clusterEventSessionRevoked, clusterEventAuthorizationInvalidated}
	require.Equal(t, wantRegistered, registered, "registration order")
	err = service.SetClusterFanout(&recordingFanout{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "already attached")
}

func TestConcurrentSecurityPropagation(t *testing.T) {
	t.Parallel()

	invalidator := &recordingInvalidator{}
	service := mustNewDelivery(t, invalidator, newDiscardLogger(t))
	sink := &securityRecordingSink{}
	fanout := &recordingFanout{}
	require.NoError(t, service.SetSink(sink))
	require.NoError(t, service.SetClusterFanout(fanout))

	const userID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	const sessionID = "cccccccccccccccccccccccccc"
	var group sync.WaitGroup
	for index := 0; index < 64; index++ {
		group.Add(1)
		go func() {
			defer group.Done()
			service.SessionsRevoked(context.Background(), userID, []model.SessionID{sessionID})
		}()
	}
	group.Wait()
	require.Equal(t, 64, invalidator.activityCalls(), "concurrent local effects: activity")
	require.Equal(t, 64, sink.sessionCloseCount(), "concurrent local effects: session closes")
	require.Len(t, fanout.broadcasts, 64, "concurrent broadcasts")
}

func TestSecurityCollaboratorsAreRequiredAtConstruction(t *testing.T) {
	t.Parallel()

	_, err := NewDelivery(DeliveryDependencies{AuthenticationInvalidator: nil, Diagnostics: newDiscardLogger(t)})
	require.Error(t, err, "nil invalidator was accepted")
	_, err = NewDelivery(DeliveryDependencies{AuthenticationInvalidator: &recordingInvalidator{}, Diagnostics: nil})
	require.Error(t, err, "nil diagnostics were accepted")
}

func mustNewDelivery(
	t *testing.T,
	invalidator AuthenticationInvalidator,
	diagnostics *logging.Logger,
) *Delivery {
	t.Helper()
	service, err := NewDelivery(DeliveryDependencies{AuthenticationInvalidator: invalidator, Diagnostics: diagnostics})
	require.NoError(t, err)
	return service
}

type recordingInvalidator struct {
	onActivity func(context.Context)
	mu         sync.Mutex
	activity   [][]model.SessionID
	order      *orderedCalls
}

func (i *recordingInvalidator) InvalidateSessionActivity(ctx context.Context, values []model.SessionID) {
	if i.onActivity != nil {
		i.onActivity(ctx)
	}
	i.mu.Lock()
	i.activity = append(i.activity, append([]model.SessionID(nil), values...))
	i.mu.Unlock()
	if i.order != nil {
		i.order.add("invalidate-activity")
	}
}

func (i *recordingInvalidator) activityCalls() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.activity)
}

func (i *recordingInvalidator) activitySnapshot() [][]model.SessionID {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([][]model.SessionID(nil), i.activity...)
}

type securityRecordingSink struct {
	mu          sync.Mutex
	sessions    []string
	sessionWhy  []ConnectionCloseReason
	users       []string
	userReasons []ConnectionCloseReason
	all         int
	order       *orderedCalls
}

func (*securityRecordingSink) PublishLocal(context.Context, Event) {}
func (*securityRecordingSink) Unbind(string, string)               {}

func (s *securityRecordingSink) CloseSession(value string, reason ConnectionCloseReason) {
	s.mu.Lock()
	s.sessions = append(s.sessions, value)
	s.sessionWhy = append(s.sessionWhy, reason)
	s.mu.Unlock()
	if s.order != nil {
		s.order.add("close-session")
	}
}

func (s *securityRecordingSink) CloseUser(value string, reason ConnectionCloseReason) {
	s.mu.Lock()
	s.users = append(s.users, value)
	s.userReasons = append(s.userReasons, reason)
	s.mu.Unlock()
}

func (s *securityRecordingSink) CloseAll(ConnectionCloseReason) {
	s.mu.Lock()
	s.all++
	s.mu.Unlock()
}

func (s *securityRecordingSink) sessionCloseCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *securityRecordingSink) userCloseCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.users)
}

func (s *securityRecordingSink) closedUsers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.users...)
}

func (s *securityRecordingSink) userCloseReasons() []ConnectionCloseReason {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ConnectionCloseReason(nil), s.userReasons...)
}

func (s *securityRecordingSink) allCloseCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all
}

func (s *securityRecordingSink) totalCloses() int {
	return s.sessionCloseCount() + s.userCloseCount() + s.allCloseCount()
}

// newTestLogger returns a real logger writing JSON records, one per line, to a
// buffer the test may read.
func newTestLogger(tb testing.TB) (*logging.Logger, *logging.Buffer) {
	tb.Helper()
	var logs logging.Buffer
	logger, err := logging.New()
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = logger.Shutdown() })
	require.NoError(tb, logger.Configure(logging.Config{
		MaxFieldBytes: 1024,
		Targets: []logging.Target{{
			Name: "test", Type: "console", Level: "debug", Format: "json", Writer: &logs,
		}},
	}))
	return logger, &logs
}

// newDiscardLogger returns a real logger whose records the test never reads.
func newDiscardLogger(tb testing.TB) *logging.Logger {
	tb.Helper()
	logger, _ := newTestLogger(tb)
	return logger
}

// logCount reports how many records the buffer holds.
func logCount(logs *logging.Buffer) int {
	return strings.Count(logs.String(), "\n")
}

var _ AuthenticationInvalidator = (*recordingInvalidator)(nil)
var _ Sink = (*securityRecordingSink)(nil)
