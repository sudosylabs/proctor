// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// This file contains substantially modified code adapted from Mattermost's
// public WebSocket connection flow. See server/NOTICE for exact provenance.

package websocket

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	gorilla "github.com/gorilla/websocket"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/metrics"
	"github.com/sudosylabs/proctor/server/model"
)

// Conn is the authenticated connection available to command handlers.
type Conn struct {
	commands  commandRegistry
	admission *app.RealtimeAdmission
	logger    *logging.Logger
	localizer *localization.Localizer
	locale    string
	nodeID    string
	socket    *gorilla.Conn
	principal model.Principal
	metadata  model.RequestMetadata
	id        string
	recorder  *metrics.Module

	mu                 sync.Mutex
	nextSequence       int64
	history            []*Event
	subscriptions      map[string]Subscription
	replayable         bool
	send               chan outboundMessage
	closeStarted       atomic.Bool
	transportCloseOnce sync.Once
	bindingClose       sync.Once
	binding            *bindingSlot
	// inbound is owned by the read pump; its shared budget is assigned at
	// registration.
	inbound inboundFrameGate

	activityMu sync.Mutex
	activities sync.WaitGroup
	finalized  bool

	lifecycleMu      sync.Mutex
	runStarted       bool
	stopping         bool
	runDone          chan struct{}
	runCancel        context.CancelFunc
	finalizeCancel   context.CancelFunc
	shutdownDeadline time.Time
}

func newConnectionRuntime(
	admission *app.RealtimeAdmission,
	logger *logging.Logger,
	localizer *localization.Localizer,
	locale string,
	nodeID string,
	socket *gorilla.Conn,
	principal model.Principal,
	metadata model.RequestMetadata,
	id string,
	nextSequence int64,
	history []*Event,
	subscriptions map[string]Subscription,
	replayEvents []*Event,
) *Conn {
	runtime := &Conn{
		admission:     admission,
		logger:        logger,
		localizer:     localizer,
		locale:        locale,
		nodeID:        nodeID,
		socket:        socket,
		principal:     clonePrincipal(principal),
		metadata:      metadata,
		id:            id,
		nextSequence:  nextSequence,
		history:       history,
		subscriptions: subscriptions,
		replayable:    true,
		send:          make(chan outboundMessage, sendQueueSize),
		runDone:       make(chan struct{}),
	}
	for _, event := range replayEvents {
		runtime.send <- outboundMessage{event: event}
	}
	return runtime
}

func (c *Conn) run(ctx context.Context) {
	c.lifecycleMu.Lock()
	if c.stopping || c.runStarted {
		c.lifecycleMu.Unlock()
		return
	}
	if c.runDone == nil {
		c.runDone = make(chan struct{})
	}
	pumpCtx, cancel := context.WithCancel(ctx)
	c.runStarted, c.runCancel = true, cancel
	c.lifecycleMu.Unlock()
	defer close(c.runDone)
	defer cancel()
	var pumps sync.WaitGroup
	pumps.Add(2)
	go func() {
		defer pumps.Done()
		c.writePump(pumpCtx)
	}()
	go func() {
		defer pumps.Done()
		c.sessionPump(pumpCtx)
	}()
	c.readPump(pumpCtx)
	cancel()
	c.closeTransport()
	pumps.Wait()
	c.finalizeBinding(ctx)
}

// beginShutdown stops new connection work while retaining the shared deadline
// for durable finalization. A registered socket whose pumps have not begun can
// be disposed immediately and can never start afterward.
func (c *Conn) beginShutdown(deadline time.Time) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	if c.runDone == nil {
		c.runDone = make(chan struct{})
	}
	if !c.stopping {
		c.stopping = true
		if !c.runStarted {
			close(c.runDone)
		}
	}
	c.shutdownDeadline = deadline
	if c.runCancel != nil {
		c.runCancel()
	}
}

func (c *Conn) finalizationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	if !c.shutdownDeadline.IsZero() {
		deadline = minTime(deadline, c.shutdownDeadline)
	}
	finalizeCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	c.finalizeCancel = cancel
	return finalizeCtx, cancel
}

func (c *Conn) cancelFinalization() {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	if c.finalizeCancel != nil {
		c.finalizeCancel()
	}
}

// acquire is called under the shard read lock, so unregister cannot detach
// and finalize the runtime between selection and retention.
func (c *Conn) acquire() bool {
	c.activityMu.Lock()
	defer c.activityMu.Unlock()
	if c.finalized {
		return false
	}
	c.activities.Add(1)
	return true
}

func (c *Conn) release() {
	c.activities.Done()
}

func (c *Conn) belongsToUser(userID string) bool {
	return c.principal.UserID.String() == userID
}

func (c *Conn) belongsToSession(sessionID string) bool {
	return c.principal.SessionID.String() == sessionID
}

func (c *Conn) userID() string {
	return c.principal.UserID.String()
}

func (c *Conn) connectionID() string {
	return c.id
}

// Invocation attaches a command or lifecycle identifier to the authenticated principal.
func (c *Conn) Invocation(suffix string) invocation.Invocation {
	metadata := c.metadata
	metadata.RequestID = c.id + ":" + suffix
	return invocation.New(c.principal, metadata)
}

// Localize presents a registered message using the connection's locale.
func (c *Conn) Localize(id, fallback string) string {
	return localizedText(c.localizer, c.locale, localizedMessage{id: id, fallback: fallback})
}

// Logger returns the socket's logger for command and binding diagnostics.
func (c *Conn) Logger() *logging.Logger { return c.logger }
