// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// This file contains substantially modified code adapted from Mattermost's
// public WebSocket connection and replay-queue flow. See server/NOTICE for
// exact provenance.

package websocket

import (
	"context"
	"encoding/json"
	"time"

	gorilla "github.com/gorilla/websocket"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
)

func (c *Conn) writePump(ctx context.Context) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case message := <-c.send:
			_ = c.socket.SetWriteDeadline(time.Now().Add(writeWait))
			var err error
			if message.event != nil {
				err = c.socket.WriteJSON(message.event)
			} else {
				err = c.socket.WriteJSON(message.response)
			}

			if c.recorder != nil {
				kind, bytes := outboundMetric(message)
				c.recorder.ObserveWebSocketMessage("outbound", kind, streamResult(err), bytes)
			}

			if err != nil {
				c.closeTransport()
				return
			}
		case <-ticker.C:
			_ = c.socket.SetWriteDeadline(time.Now().Add(writeWait))
			err := c.socket.WriteMessage(gorilla.PingMessage, nil)
			if c.recorder != nil {
				c.recorder.ObserveWebSocketMessage("outbound", "ping", streamResult(err), 0)
			}

			if err != nil {
				c.closeTransport()
				return
			}
		}
	}
}

func outboundMetric(message outboundMessage) (string, int) {
	if message.event != nil {
		return "event", len(message.event.Data)
	}
	if message.response == nil {
		return "response", 0
	}
	if message.response.Error != nil {
		return "error", len(message.response.Error.Code) + len(message.response.Error.Message)
	}
	return "response", len(message.response.Data)
}

func (c *Conn) enqueueHello(resumed, resyncRequired bool) {
	data, _ := json.Marshal(Hello{
		ConnectionID: c.id,
		NodeID:       c.nodeID,
		Resumed:      resumed,
	})
	c.enqueueEvent(&Event{
		ID:     model.NewID(),
		Event:  string(EventHello),
		UserID: c.principal.UserID.String(),
		Data:   data,
	})
	if resyncRequired {
		c.enqueueEvent(&Event{
			ID:     model.NewID(),
			Event:  string(EventResync),
			UserID: c.principal.UserID.String(),
		})
	}
}

func (c *Conn) enqueueEvent(event *Event) {
	if !c.enqueue(event, false) {
		c.closeForBackpressure(true)
	}
}

// enqueue returns false only when an event could not enter a full queue.
func (c *Conn) enqueue(event *Event, requireSubscription bool) bool {
	c.mu.Lock()
	var binding *bindingSlot
	if event.Action != "" {
		key := (Subscription{Action: event.Action, Resource: event.Resource}).Key()
		if _, subscribed := c.subscriptions[key]; requireSubscription && !subscribed {
			c.mu.Unlock()
			return true
		}
		if c.pinnedLocked(key) {
			binding = c.binding
		}
	}
	for _, sent := range c.history {
		if sent.ID == event.ID {
			c.mu.Unlock()
			return true
		}
	}
	c.nextSequence++
	candidate := event.Clone()
	candidate.Sequence = c.nextSequence
	candidate.binding = binding
	c.history = append(c.history, candidate.Clone())
	if len(c.history) > replayQueueSize {
		c.history = append([]*Event(nil), c.history[len(c.history)-replayQueueSize:]...)
	}
	queued := c.tryEnqueueOutbound(outboundMessage{event: candidate})
	c.mu.Unlock()
	return queued
}

func (c *Conn) enqueueResponse(sequence int64, data json.RawMessage) {
	response := &Response{
		Status:   "ok",
		Sequence: sequence,
		Data:     append(json.RawMessage(nil), data...),
	}
	c.enqueueOutbound(outboundMessage{response: response})
}

func (c *Conn) enqueueError(sequence int64, code apperror.Code, presentation websocketErrorPresentation) {
	c.enqueueReply(sequence, c.errorReply(code, presentation))
}

func (c *Conn) errorReply(code apperror.Code, presentation websocketErrorPresentation) Reply {
	value := &Error{
		Code:    string(code),
		Message: localizedText(c.localizer, c.locale, websocketErrorMessage(presentation)),
	}
	if code == "websocket.rate_limited" {
		value.RetryAfterSeconds = 1
	}
	return Reply{Error: value}
}

func (c *Conn) enqueueReply(sequence int64, reply Reply) {
	if reply.Error == nil {
		c.enqueueResponse(sequence, reply.Data)
		return
	}
	c.enqueueOutbound(outboundMessage{response: &Response{
		Status: "error", Sequence: max(0, sequence), Error: reply.Error,
	}})
}

func (c *Conn) close(code int, reason string, replayable bool) {
	c.closeWithDeadline(code, reason, replayable, time.Now().Add(writeWait))
}

func (c *Conn) closeWithDeadline(code int, reason string, replayable bool, deadline time.Time) {
	if !replayable {
		c.mu.Lock()
		c.replayable = false
		c.mu.Unlock()
	}
	if c.closeStarted.CompareAndSwap(false, true) {
		message := gorilla.FormatCloseMessage(code, reason)
		if time.Now().Before(deadline) {
			_ = c.socket.WriteControl(gorilla.CloseMessage, message, deadline)
		}
		c.closeTransport()
	}
}

func (c *Conn) closeTransport() {
	c.closeStarted.Store(true)
	c.transportCloseOnce.Do(func() {
		_ = c.socket.Close()
	})
}

func (c *Conn) enqueueOutbound(message outboundMessage) {
	if !c.tryEnqueueOutbound(message) {
		c.closeForBackpressure(true)
	}
}

func (c *Conn) closeForBackpressure(sendCloseFrame bool) {
	if c.recorder != nil {
		c.recorder.Backpressure()
	}
	if sendCloseFrame {
		c.close(CloseBackpressure, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["backpressure"]), false)
		return
	}
	// A publisher must never wait for the socket's writer to finish a frame.
	c.mu.Lock()
	c.replayable = false
	c.mu.Unlock()
	c.closeTransport()
}

func (c *Conn) tryEnqueueOutbound(message outboundMessage) bool {
	select {
	case c.send <- message:
		return true
	default:
		return false
	}
}
