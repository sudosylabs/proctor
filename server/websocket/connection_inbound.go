// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// This file contains substantially modified code adapted from Mattermost's
// public WebSocket connection and router flow. See server/NOTICE for exact
// provenance.

package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
)

func (c *Conn) readPump(ctx context.Context) {
	workerCtx, cancelWorker := context.WithCancel(ctx)
	queue := make(chan Request, 1)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		for {
			select {
			case <-workerCtx.Done():
				return
			case request := <-queue:
				if workerCtx.Err() != nil {
					return
				}
				c.runCommand(workerCtx, c.commands[request.Action], request)
			}
		}
	}()
	defer func() {
		cancelWorker()
		<-workerDone
	}()
	c.socket.SetReadLimit(MaxMessageBytes)
	_ = c.socket.SetReadDeadline(time.Now().Add(pongWait))
	c.socket.SetPongHandler(func(string) error {
		return c.socket.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		if ctx.Err() != nil {
			return
		}

		var request Request
		if err := c.socket.ReadJSON(&request); err != nil {
			if c.recorder != nil {
				c.recorder.ObserveWebSocketMessage("inbound", "request", streamResult(err), 0)
			}
			return
		}

		if ctx.Err() != nil {
			return
		}

		// Every frame spends from the connection budget before validation or
		// dispatch, so no action can drive unbounded application work.
		if !c.inbound.allow(time.Now()) {
			if c.recorder != nil {
				c.recorder.ObserveWebSocketMessage("inbound", c.commands.metricAction(request.Action), "rate_limited", len(request.Data))
			}

			if c.inbound.exhausted() {
				c.close(CloseRateLimited, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["rate_limited"]), false)
				return
			}

			c.enqueueError(request.Sequence, "websocket.rate_limited", websocketErrorRateLimited)
			continue
		}

		if err := request.Validate(); err != nil {
			if c.recorder != nil {
				c.recorder.ObserveWebSocketMessage("inbound", c.commands.metricAction(request.Action), "invalid", len(request.Data))
			}

			c.enqueueError(request.Sequence, "websocket.request.invalid", websocketErrorRequestInvalid)
			continue
		}

		if c.recorder != nil {
			c.recorder.ObserveWebSocketMessage("inbound", c.commands.metricAction(request.Action), "accepted", len(request.Data))
		}

		if command, exists := c.commands[request.Action]; exists && command.Execution.serial {
			select {
			case queue <- request:
			default:
				c.enqueueReply(request.Sequence, command.Execution.busy(c))
			}
			continue
		}

		c.handleRequest(ctx, &request)
	}
}

func (c *Conn) sessionPump(ctx context.Context) {
	ticker := time.NewTicker(sessionCheck)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			c.closeTransport()
			return
		case <-ticker.C:
			checkCtx, cancel := context.WithTimeout(ctx, sessionCheck)
			ended := c.recheck(checkCtx)
			cancel()
			if ended {
				return
			}
		}
	}
}

// recheck closes a connection whose session or authority has ended. When they
// cannot be judged the connection closes too, because it may not go on without
// them, but as a server failure that the client can resume from.
func (c *Conn) recheck(ctx context.Context) (ended bool) {
	err := c.admission.ValidateWebSocketPrincipal(ctx, c.principal)
	if err != nil && !apperror.IsServerFailure(err) {
		c.close(CloseSessionRevoked, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["session_revoked"]), false)
		return true
	}
	if err == nil {
		err = c.recheckSubscriptions(ctx)
	}
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrAuthorityEnded):
		c.close(CloseAuthorizationChanged, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["authorization_changed"]), false)
	default:
		c.close(CloseServer, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["connection_closed"]), true)
	}
	return true
}

func (c *Conn) recheckSubscriptions(ctx context.Context) error {
	c.mu.Lock()
	subs := cloneSubscriptions(c.subscriptions)
	binding := c.binding
	if binding != nil {
		for key := range binding.pinned {
			delete(subs, key)
		}
	}
	c.mu.Unlock()

	if binding != nil {
		if err := binding.Recheck(ctx); err != nil {
			return err
		}
	}
	return recheckSubscriptions(ctx, c.admission, invocation.New(c.principal, c.metadata), subs)
}

// recheckSubscriptions returns ErrAuthorityEnded when a subscription would be
// refused now, and another error when one could not be judged.
func recheckSubscriptions(ctx context.Context, admission *app.RealtimeAdmission, inv invocation.Invocation, subs map[string]Subscription) error {
	ctx, cancel := context.WithTimeout(ctx, sessionCheck)
	defer cancel()
	var undecided error
	for _, sub := range subs {
		err := admission.AuthorizeWebSocketSubscription(ctx, inv, sub.Action, sub.Resource.model())
		if err != nil && !apperror.IsServerFailure(err) {
			return ErrAuthorityEnded
		}
		if undecided == nil {
			undecided = err
		}
	}
	return undecided
}

func (c *Conn) handleRequest(ctx context.Context, request *Request) {
	if handler, exists := builtinCommands[request.Action]; exists {
		handler(c, ctx, request)
		return
	}
	if command, exists := c.commands[request.Action]; exists {
		c.runCommand(ctx, command, *request)
		return
	}
	c.enqueueError(request.Sequence, "websocket.action.unknown", websocketErrorActionUnknown)
}

func (c *Conn) handlePing(_ context.Context, request *Request) {
	c.enqueueResponse(request.Sequence, json.RawMessage(`{"pong":true}`))
}

func (c *Conn) handleSubscribe(ctx context.Context, request *Request) {
	var subscription Subscription
	if err := json.Unmarshal(request.Data, &subscription); err != nil ||
		!subscription.IsValid() {
		c.enqueueError(request.Sequence, "websocket.subscription.invalid", websocketErrorSubscriptionInvalid)
		return
	}

	if err := c.admission.AuthorizeWebSocketSubscription(
		ctx,
		c.Invocation(strconv.FormatInt(request.Sequence, 10)),
		subscription.Action,
		subscription.Resource.model(),
	); err != nil {
		code, presentation := subscriptionFailure(err)
		c.enqueueError(request.Sequence, code, presentation)
		return
	}

	c.mu.Lock()
	key := subscription.Key()
	if c.pinnedLocked(key) {
		c.mu.Unlock()
		c.enqueueError(request.Sequence, "websocket.subscription.invalid", websocketErrorSubscriptionInvalid)
		return
	}
	_, existed := c.subscriptions[key]
	if !existed &&
		len(c.subscriptions) >= maximumSubscriptions {
		c.mu.Unlock()
		c.enqueueError(
			request.Sequence,
			"websocket.subscription.limit",
			websocketErrorSubscriptionLimit,
		)
		return
	}

	c.subscriptions[key] = subscription
	c.mu.Unlock()
	if !existed && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(1)
	}

	c.enqueueResponse(request.Sequence, nil)
}

func (c *Conn) handleUnsubscribe(_ context.Context, request *Request) {
	var subscription Subscription
	if err := json.Unmarshal(request.Data, &subscription); err != nil ||
		!subscription.IsValid() {
		c.enqueueError(request.Sequence, "websocket.subscription.invalid", websocketErrorSubscriptionInvalid)
		return
	}

	c.mu.Lock()
	_, existed := c.subscriptions[subscription.Key()]
	if !c.pinnedLocked(subscription.Key()) {
		delete(c.subscriptions, subscription.Key())
	} else {
		existed = false
	}

	c.mu.Unlock()
	if existed && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(-1)
	}

	c.enqueueResponse(request.Sequence, nil)
}

// subscriptionFailure maps a refused subscription to its protocol code and
// prose. An error without an application code is reported as a denial, so an
// unclassified failure never reads as a transient one.
func subscriptionFailure(err error) (apperror.Code, websocketErrorPresentation) {
	code := apperror.Classify(err, "authorization.denied")
	if code != "authorization.denied" {
		return code, websocketErrorSubscriptionFailed
	}
	return code, websocketErrorSubscriptionDenied
}

func streamResult(err error) string {
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, io.EOF):
		return "closed"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "error"
	}
}

func (c *Conn) hasSubscription(
	subscription Subscription,
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, exists := c.subscriptions[subscription.Key()]
	return exists
}
