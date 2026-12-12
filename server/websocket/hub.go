// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// This file contains substantially modified code adapted from Mattermost's
// public WebSocket connection, hub, replay-queue, and router flow. See
// server/NOTICE for exact provenance.

package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"net/http"
	"runtime"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/internal/weborigin"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/metrics"
	"github.com/sudosylabs/proctor/server/model"
)

const (
	// A frame may span many reads. Reserve a small buffer on each open
	// socket and borrow the write buffer only while sending.
	socketBufferSize    = 4 << 10
	sendQueueSize       = 256
	replayQueueSize     = 128
	writeWait           = 30 * time.Second
	pongWait            = 100 * time.Second
	pingInterval        = 60 * time.Second
	sessionCheck        = 30 * time.Second
	replayRetention     = 2 * time.Minute
	shutdownControlWait = time.Second
	// Close codes are part of the public WebSocket protocol contract.
	CloseServer               = 4000
	CloseSessionRevoked       = 4001
	CloseBackpressure         = 4002
	CloseAuthorizationChanged = 4003
	CloseLimit                = 4004
	CloseRateLimited          = 4005
	maximumPerSession         = 8
	maximumPerUser            = 64
	maximumSubscriptions      = 256
)

type outboundMessage struct {
	event    *Event
	response *Response
}

type hubState uint8

const (
	hubCreated hubState = iota
	hubStarted
	hubStopped
)

// Hub owns only this process's connections; events reach it through
// PublishLocal after the application has published to cluster peers.
// Construction is inert until Start; Close is idempotent.
type Hub struct {
	commands     commandRegistry
	admission    *app.RealtimeAdmission
	logger       *logging.Logger
	localizer    *localization.Localizer
	publicOrigin string
	nodeID       string
	hashSeed     maphash.Seed
	// recorder observes bounded connection, message, publication, replay
	// and subscription facts, never a principal, connection identifier,
	// subscription value, payload or close reason. Nil records nothing.
	recorder *metrics.Module

	writeBuffers sync.Pool
	mu           sync.RWMutex
	state        hubState
	shards       []*shard
	binary       map[*BinarySocket]struct{}
	stop         chan struct{}
	done         chan struct{}
	closeOnce    sync.Once
	closeErr     error
}

// AttachRecorder installs the optional metrics module while the hub is still
// inert.
func (h *Hub) AttachRecorder(recorder *metrics.Module) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state != hubCreated {
		return errors.New("WebSocket recorder must be attached before Start")
	}
	h.recorder = recorder
	return nil
}

type shard struct {
	mu     sync.RWMutex
	conns  map[string]*Conn
	replay replayCatalog
	// budgets outlive their last connection briefly, so reconnecting does not
	// reset a spent budget.
	budgets map[string]*sharedFrameBudget
}

// NewHub returns an inert hub; call Start before Accept.
func NewHub(
	admission *app.RealtimeAdmission,
	commands []Command,
	logger *logging.Logger,
	publicURL string,
	nodeID string,
	localizer *localization.Localizer,
) (*Hub, error) {
	if admission == nil {
		return nil, errors.New("WebSocket application is required")
	}
	if logger == nil {
		return nil, errors.New("WebSocket logger is required")
	}

	publicOrigin, err := weborigin.FromPublicURL(publicURL)
	if err != nil {
		return nil, errors.New("WebSocket public URL is invalid")
	}

	registry, err := newCommandRegistry(commands)
	if err != nil {
		return nil, err
	}

	shardCount := max(runtime.NumCPU(), 1)
	hub := &Hub{
		commands:     registry,
		admission:    admission,
		logger:       logger,
		localizer:    localizer,
		publicOrigin: publicOrigin,
		nodeID:       nodeID,
		hashSeed:     maphash.MakeSeed(),
		state:        hubCreated,
		shards:       make([]*shard, shardCount),
		binary:       make(map[*BinarySocket]struct{}),
	}
	for index := range hub.shards {
		hub.shards[index] = &shard{
			conns:   make(map[string]*Conn),
			replay:  make(replayCatalog),
			budgets: make(map[string]*sharedFrameBudget),
		}
	}

	return hub, nil
}

// Start begins replay-state reaping. It is idempotent while the hub is running
// and fails after Close.
func (h *Hub) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch h.state {
	case hubCreated:
		h.stop = make(chan struct{})
		h.done = make(chan struct{})
		h.state = hubStarted
		go h.reapReplayStates()
		return nil
	case hubStarted:
		return nil
	default:
		return errors.New("websocket hub is closed")
	}
}

// Started reports whether Start has succeeded and Close has not completed.
func (h *Hub) Started() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.state == hubStarted
}

func (h *Hub) OriginAllowed(origin string, allowMissingOrigin bool) bool {
	if origin == "" {
		return allowMissingOrigin
	}
	serialized, ok := weborigin.FromHeader(origin)
	return ok && serialized == h.publicOrigin
}

// upgrader is used only after the credential-aware origin check. Handshake
// refusals leave the response available for HTTP Problem Details.
func (h *Hub) upgrader(refusedStatus *int) websocket.Upgrader {
	return websocket.Upgrader{
		ReadBufferSize:  socketBufferSize,
		WriteBufferSize: socketBufferSize,
		WriteBufferPool: &h.writeBuffers,
		CheckOrigin:     func(*http.Request) bool { return true },
		Error: func(_ http.ResponseWriter, _ *http.Request, status int, _ error) {
			*refusedStatus = status
		},
	}
}

// Accept upgrades a request the caller has already authenticated with a
// session. It refuses until Start has succeeded.
func (h *Hub) Accept(
	writer http.ResponseWriter,
	request *http.Request,
	principal model.Principal,
	metadata model.RequestMetadata,
	connectionID string,
	sequence int64,
	allowMissingOrigin bool,
) error {
	if !h.Started() {
		if h.recorder != nil {
			h.recorder.ConnectionOpened("unavailable")
		}
		return apperror.New("websocket.unavailable")
	}

	if !h.OriginAllowed(request.Header.Get("Origin"), allowMissingOrigin) {
		if h.recorder != nil {
			h.recorder.ConnectionOpened("origin_invalid")
		}
		return apperror.New("websocket.origin.invalid")
	}

	refusedStatus := 0
	upgrader := h.upgrader(&refusedStatus)
	socket, err := upgrader.Upgrade(writer, request, nil)
	if err != nil {
		if h.recorder != nil {
			h.recorder.ConnectionOpened("upgrade_error")
		}

		h.logger.WarnContext(request.Context(), "WebSocket upgrade failed", logging.Err(err))
		switch {
		case refusedStatus >= http.StatusBadRequest && refusedStatus < http.StatusInternalServerError:
			return apperror.New("request.invalid").Wrap(err)
		case refusedStatus != 0:
			return apperror.New("websocket.unavailable").Wrap(err)
		}

		return nil
	}

	locale := ""
	if h.localizer != nil {
		locale = localization.PreferredLocale(request.Header.Get("Accept-Language"), h.localizer.SupportedLocales())
	}

	connection, _ := h.register(
		request.Context(),
		socket,
		principal,
		metadata,
		connectionID,
		sequence,
		locale,
	)
	if connection == nil {
		if h.recorder != nil {
			h.recorder.ConnectionOpened("rejected")
		}

		_ = socket.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(CloseLimit, localizedCloseReason(h.localizer, locale, websocketCloseMessages["connection_limit"])),
			time.Now().Add(writeWait),
		)
		_ = socket.Close()
		return nil
	}

	if h.recorder != nil {
		h.recorder.ConnectionOpened("success")
	}

	connection.run(request.Context())
	h.unregister(connection)
	if h.recorder != nil {
		h.recorder.ConnectionClosed("closed")
	}

	return nil
}

func (h *Hub) register(
	ctx context.Context,
	socket *websocket.Conn,
	principal model.Principal,
	metadata model.RequestMetadata,
	requestedID string,
	requestedSequence int64,
	locale string,
) (*Conn, bool) {
	h.mu.RLock()
	started := h.state == hubStarted
	h.mu.RUnlock()
	if !started {
		return nil, false
	}

	shard := h.shardForUser(principal.UserID.String())
	// Replay states are immutable. Recheck their authority outside the lock,
	// then consume only the exact state that passed that check.
	var approved *replayState
	userID := principal.UserID.String()
	if requestedID != "" {
		shard.mu.RLock()
		state := shard.replay.get(userID, requestedID)
		shard.mu.RUnlock()
		if state != nil && state.sessionID == principal.SessionID.String() &&
			time.Now().Before(state.expiresAt) && requestedSequence <= state.nextSequence &&
			state.authorized(ctx, h.admission, invocation.New(principal, metadata)) {
			approved = state
		}
	}
	shard.mu.Lock()
	defer shard.mu.Unlock()
	h.mu.RLock()
	started = h.state == hubStarted
	h.mu.RUnlock()
	if !started {
		return nil, false
	}
	h.pruneReplayLocked(shard, time.Now())
	if connectionLimitReachedLocked(shard, principal) {
		return nil, false
	}
	resumeID := ""
	if approved != nil && shard.replay.get(userID, requestedID) == approved {
		resumeID = requestedID
	}
	resume := takeReplayResumeLocked(shard, principal, resumeID, requestedSequence)
	connection := newConnectionRuntime(
		h.admission,
		h.logger,
		h.localizer,
		locale,
		h.nodeID,
		socket,
		principal,
		metadata,
		resume.connectionID,
		resume.nextSequence,
		resume.history,
		resume.subscriptions,
		resume.replayEvents,
	)
	connection.commands = h.commands
	connection.recorder = h.recorder
	attachFrameBudgetLocked(shard, connection, principal)
	// Replay is already queued. Add hello and any resync marker before
	// concurrent live publishers can see the new connection.
	connection.enqueueHello(resume.resumed, requestedID != "" && !resume.resumed)
	shard.conns[resume.connectionID] = connection
	if h.recorder != nil {
		if requestedID != "" {
			result := "resync_required"
			if resume.resumed {
				result = "resumed"
			}
			h.recorder.ObserveWebSocketReplay(result, len(resume.replayEvents))
		}
		h.recorder.AddWebSocketSubscriptions(len(resume.subscriptions))
	}
	return connection, resume.resumed
}

type replayResume struct {
	connectionID  string
	nextSequence  int64
	history       []*Event
	subscriptions map[string]Subscription
	replayEvents  []*Event
	resumed       bool
}

func connectionLimitReachedLocked(shard *shard, principal model.Principal) bool {
	var userConnections, sessionConnections int
	for _, connection := range shard.conns {
		if connection.belongsToUser(principal.UserID.String()) {
			userConnections++
		}
		if connection.belongsToSession(principal.SessionID.String()) {
			sessionConnections++
		}
	}
	return userConnections >= maximumPerUser ||
		sessionConnections >= maximumPerSession
}

// takeReplayResumeLocked starts a fresh connection unless the retained replay
// state still covers the requested sequence.
func takeReplayResumeLocked(
	shard *shard,
	principal model.Principal,
	requestedID string,
	requestedSequence int64,
) replayResume {
	resume := replayResume{
		connectionID:  model.NewID(),
		subscriptions: make(map[string]Subscription),
	}
	userID := principal.UserID.String()
	if state := shard.replay.get(userID, requestedID); state != nil &&
		state.sessionID == principal.SessionID.String() &&
		requestedSequence <= state.nextSequence {
		oldest := state.nextSequence
		if len(state.history) != 0 {
			oldest = state.history[0].Sequence - 1
		}
		if requestedSequence >= oldest {
			resume.connectionID = requestedID
			resume.nextSequence = state.nextSequence
			resume.history = cloneEvents(state.history)
			resume.subscriptions = cloneSubscriptions(state.subscriptions)
			for _, event := range state.history {
				if event.Sequence > requestedSequence {
					resume.replayEvents = append(resume.replayEvents, event.Clone())
				}
			}
			resume.resumed = true
			shard.replay.remove(userID, requestedID)
		}
	}
	return resume
}

func attachFrameBudgetLocked(shard *shard, connection *Conn, principal model.Principal) {
	budgetKey := frameBudgetKey(principal)
	budget := shard.budgets[budgetKey]
	if budget == nil {
		budget = &sharedFrameBudget{}
		shard.budgets[budgetKey] = budget
	}
	budget.holders++
	connection.inbound.shared = budget
}

func (h *Hub) unregister(connection *Conn) {
	shard := h.shardForUser(connection.userID())
	shard.mu.Lock()
	defer shard.mu.Unlock()
	connectionID := connection.connectionID()
	current, exists := shard.conns[connectionID]
	if !exists || current != connection {
		return
	}

	delete(shard.conns, connectionID)
	if budget := connection.inbound.shared; budget != nil {
		budget.holders--
		if budget.holders == 0 {
			budget.releasedAt = time.Now()
		}
	}

	snapshot := connection.finalSnapshot()
	if h.recorder != nil {
		h.recorder.AddWebSocketSubscriptions(-len(snapshot.subscriptions))
	}

	h.mu.RLock()
	started := h.state == hubStarted
	h.mu.RUnlock()
	if snapshot.replayable && started {
		shard.replay.park(&replayState{
			connectionID:  snapshot.id,
			userID:        snapshot.principal.UserID.String(),
			sessionID:     snapshot.principal.SessionID.String(),
			nextSequence:  snapshot.nextSequence,
			history:       cloneEvents(snapshot.history),
			subscriptions: cloneSubscriptions(snapshot.subscriptions),
			expiresAt:     time.Now().Add(replayRetention),
		})
	}
}

// PublishLocal implements realtime.Sink using transport-neutral events.
func (h *Hub) PublishLocal(_ context.Context, event realtime.Event) {
	h.publishWire(eventFromRealtime(event))
}

// Unbind clears only the matching binding and its pinned subscriptions.
func (h *Hub) Unbind(key, id string) {
	if key == "" || id == "" {
		return
	}
	var connections []*Conn
	for _, shard := range h.shards {
		shard.mu.RLock()
		for _, connection := range shard.conns {
			if connection.acquire() {
				connections = append(connections, connection)
			}
		}
		shard.mu.RUnlock()
	}
	for _, connection := range connections {
		connection.Unbind(key, id)
		connection.release()
	}
}

// collect appends the live connections that receive event and retains it for
// parked ones. A connection that unregisters after collect has the event in
// its final snapshot, because the snapshot waits for the enqueue; one that
// unregistered before is parked and retains it here. Event IDs deduplicate
// the overlap.
func (s *shard) collect(event *Event, connections []*Conn) []*Conn {
	s.mu.RLock()
	parked := len(s.replay) != 0
	if parked {
		s.mu.RUnlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.replay.retain(event)
	} else {
		defer s.mu.RUnlock()
	}
	for _, connection := range s.conns {
		if (event.UserID != "" && !connection.belongsToUser(event.UserID)) ||
			(event.excludedUserID != "" && connection.belongsToUser(event.excludedUserID)) {
			continue
		}
		if event.SessionID != "" && !connection.belongsToSession(event.SessionID) {
			continue
		}
		if event.Action != "" &&
			!connection.hasSubscription(Subscription{Action: event.Action, Resource: event.Resource}) {
			continue
		}
		if connection.acquire() {
			connections = append(connections, connection)
		}
	}
	return connections
}

func (h *Hub) publishWire(event *Event) {
	if event == nil || event.ValidateForPublish() != nil {
		if h.recorder != nil {
			h.recorder.ObserveWebSocketBroadcast("invalid", "rejected", 0)
		}
		return
	}

	var shards []*shard
	if event.UserID != "" {
		shards = []*shard{h.shardForUser(event.UserID)}
	} else {
		shards = h.shards
	}

	var connections []*Conn
	for _, shard := range shards {
		connections = shard.collect(event, connections)
	}

	for _, connection := range connections {
		if !connection.enqueue(event, true) {
			connection.closeForBackpressure(false)
		}
		connection.release()
	}

	if h.recorder != nil {
		// The server's event names are a closed list that app/realtime declares
		// and asyncapi.json documents, but a peer may forward a name this node
		// does not know, so the metric keeps one series and records only the
		// publication outcome and fan-out depth.
		h.recorder.ObserveWebSocketBroadcast("event", "published", len(connections))
	}
}

// CloseSession implements realtime.Sink.
func (h *Hub) CloseSession(sessionID string, reason realtime.ConnectionCloseReason) {
	code, text := closeCodeForReason(reason)
	h.closeMatching(code, text, func(connection *Conn) bool {
		return connection.belongsToSession(sessionID)
	}, func(state *replayState) bool { return state.sessionID == sessionID })
}

// CloseUser implements realtime.Sink.
func (h *Hub) CloseUser(userID string, reason realtime.ConnectionCloseReason) {
	code, text := closeCodeForReason(reason)
	userView := Subscription{Action: model.ActionUserView, Resource: Resource{Type: model.ResourceUser, ID: userID}}
	h.closeMatching(code, text, func(connection *Conn) bool {
		// A change to the subject's memberships can also remove a viewer's
		// relationship to that User. Reconnect checks the subscription again.
		return connection.belongsToUser(userID) ||
			(reason == realtime.ConnectionCloseAuthorizationChanged && connection.hasSubscription(userView))
	}, func(state *replayState) bool {
		_, subscribed := state.subscriptions[userView.Key()]
		return state.userID == userID || (reason == realtime.ConnectionCloseAuthorizationChanged && subscribed)
	})
}

// CloseAll implements realtime.Sink.
func (h *Hub) CloseAll(reason realtime.ConnectionCloseReason) {
	code, text := closeCodeForReason(reason)
	h.closeMatching(code, text, func(*Conn) bool { return true }, func(*replayState) bool { return true })
}

func eventFromRealtime(event realtime.Event) *Event {
	return &Event{
		ID:             event.ID,
		Event:          event.Name,
		UserID:         event.UserID.String(),
		excludedUserID: event.ExcludedUserID.String(),
		SessionID:      event.SessionID.String(),
		Action:         event.Action,
		Resource:       resourceFromModel(event.Resource),
		Data:           append(json.RawMessage(nil), event.Data...),
	}
}

func closeCodeForReason(reason realtime.ConnectionCloseReason) (int, localizedMessage) {
	switch reason {
	case realtime.ConnectionCloseSessionRevoked:
		return CloseSessionRevoked, websocketCloseMessages["session_revoked"]
	case realtime.ConnectionCloseAuthorizationChanged:
		return CloseAuthorizationChanged, websocketCloseMessages["authorization_changed"]
	default:
		return CloseServer, websocketCloseMessages["connection_closed"]
	}
}

var _ realtime.Sink = (*Hub)(nil)

func (h *Hub) closeMatching(
	code int,
	reason localizedMessage,
	matches func(*Conn) bool,
	matchesReplay func(*replayState) bool,
) {
	var connections []*Conn
	for _, shard := range h.shards {
		shard.mu.Lock()
		shard.replay.removeMatching(matchesReplay)
		for _, connection := range shard.conns {
			if matches(connection) && connection.acquire() {
				connections = append(connections, connection)
			}
		}
		shard.mu.Unlock()
	}
	// A slow peer must not spend another full write budget before the next
	// subscription is invalidated.
	deadline := time.Now().Add(shutdownControlWait)
	for _, connection := range connections {
		connection.closeWithDeadline(code, localizedCloseReason(connection.localizer, connection.locale, reason), false, deadline)
		connection.release()
	}
}

// Close stops admission, closes sockets and waits for connection work,
// including binding finalization. The context bounds graceful draining.
// Binary callbacks must release their dependencies even if that budget
// expires. All callers receive the same shutdown error.
func (h *Hub) Close(ctx context.Context) error {
	h.closeOnce.Do(func() { h.closeErr = h.shutdown(ctx) })
	return h.closeErr
}

func (h *Hub) shutdown(ctx context.Context) (result error) {
	deadline, bounded := ctx.Deadline()
	shutdownError := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A connection's deadline timer can finish its work before this
		// context's timer is scheduled. The shared wall-clock deadline still
		// bounds a successful drain under that scheduling order.
		if bounded && !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}

		return nil
	}
	h.mu.Lock()
	switch h.state {
	case hubCreated:
		h.state = hubStopped
		h.mu.Unlock()
		return nil
	case hubStopped:
		h.mu.Unlock()
		return nil
	case hubStarted:
		h.state = hubStopped
		close(h.stop)
		done := h.done
		// Transfer ownership under the same lock used to admit callbacks.
		binary := h.binary
		h.binary = nil
		h.mu.Unlock()
		for socket := range binary {
			socket.cancel()
			_ = socket.conn.Close() // interrupt a blocked ping, read or write
		}
		defer func() {
			if err := joinBinary(ctx, binary); err != nil {
				result = errors.Join(result, err)
			}
		}()
		var connections []*Conn
		for _, shard := range h.shards {
			shard.mu.Lock()
			for _, connection := range shard.conns {
				if connection.acquire() {
					connections = append(connections, connection)
				}
			}

			clear(shard.replay)
			shard.mu.Unlock()
		}

		for _, connection := range connections {
			connection.beginShutdown(deadline)
		}

		// Every close frame shares the same short deadline. A slow peer cannot
		// spend another full write budget for each connection in the hub.
		controlDeadline := time.Now().Add(shutdownControlWait)
		if bounded {
			controlDeadline = minTime(deadline, controlDeadline)
		}

		for _, connection := range connections {
			connection.closeWithDeadline(
				CloseServer,
				localizedCloseReason(connection.localizer, connection.locale, websocketCloseMessages["server_shutdown"]),
				false,
				controlDeadline,
			)
			connection.closeTransport()
			connection.release()
		}

		abort := func(err error) error {
			for _, connection := range connections {
				connection.cancelFinalization()
				connection.closeTransport()
			}

			return fmt.Errorf("WebSocket shutdown: %w", err)
		}
		if err := shutdownError(); err != nil {
			return abort(err)
		}

		for _, connection := range connections {
			select {
			case <-connection.runDone:
			case <-ctx.Done():
				return abort(ctx.Err())
			}
		}

		select {
		case <-done:
		case <-ctx.Done():
			return abort(ctx.Err())
		}

		if err := shutdownError(); err != nil {
			return abort(err)
		}

		return nil
	default:
		h.mu.Unlock()
		return nil
	}
}

func minTime(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}

func (h *Hub) reapReplayStates() {
	ticker := time.NewTicker(time.Minute)
	defer func() {
		ticker.Stop()
		close(h.done)
	}()
	for {
		select {
		case <-h.stop:
			return
		case now := <-ticker.C:
			for _, shard := range h.shards {
				shard.mu.Lock()
				h.pruneReplayLocked(shard, now)
				shard.mu.Unlock()
			}
		}
	}
}

func (h *Hub) pruneReplayLocked(
	shard *shard,
	now time.Time,
) {
	shard.replay.removeMatching(func(state *replayState) bool { return !state.expiresAt.After(now) })
	for key, budget := range shard.budgets {
		if budget.holders == 0 && now.Sub(budget.releasedAt) >= frameBudgetIdleRetention {
			delete(shard.budgets, key)
		}
	}
}

func (h *Hub) shardForUser(userID string) *shard {
	var hash maphash.Hash
	hash.SetSeed(h.hashSeed)
	_, _ = hash.WriteString(userID)
	return h.shards[int(hash.Sum64()%uint64(len(h.shards)))] //nolint:gosec // G115: the remainder is below len(h.shards), so it fits an int.
}
