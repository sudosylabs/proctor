// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// This file contains substantially modified code adapted from Mattermost's
// public WebSocket replay-queue flow. See server/NOTICE for exact provenance.

package websocket

import (
	"context"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
)

// A User can hold just as many parked snapshots as live connections. Store
// snapshots in parking order so rapid reconnects evict the oldest first.
type replayCatalog map[string][]*replayState

func (r replayCatalog) get(userID, connectionID string) *replayState {
	for _, state := range r[userID] {
		if state.connectionID == connectionID {
			return state
		}
	}
	return nil
}

func (r replayCatalog) park(state *replayState) {
	states := r[state.userID]
	if len(states) >= maximumPerUser {
		states = slices.Delete(states, 0, 1)
	}
	r[state.userID] = append(states, state)
}

func (r replayCatalog) remove(userID, connectionID string) {
	r.removeUserMatching(userID, func(state *replayState) bool { return state.connectionID == connectionID })
}

func (r replayCatalog) removeMatching(matches func(*replayState) bool) {
	for userID := range r {
		r.removeUserMatching(userID, matches)
	}
}

func (r replayCatalog) removeUserMatching(userID string, matches func(*replayState) bool) {
	remaining := slices.DeleteFunc(r[userID], matches)
	if len(remaining) == 0 {
		delete(r, userID)
		return
	}
	r[userID] = remaining
}

// retain keeps an event published while the connection is parked, so a
// resume replays it. A state is never changed once parked: register checks
// its authority without the shard lock, so retain replaces the state.
func (r replayCatalog) retain(event *Event) {
	for userID, states := range r {
		if event.UserID != "" && event.UserID != userID {
			continue
		}
		var replaced []*replayState
		for index, state := range states {
			next := state.withEvent(event)
			if next == state {
				continue
			}
			if replaced == nil {
				replaced = slices.Clone(states)
			}
			replaced[index] = next
		}
		if replaced != nil {
			r[userID] = replaced
		}
	}
}

type replayState struct {
	connectionID  string
	userID        string
	sessionID     string
	nextSequence  int64
	history       []*Event
	subscriptions map[string]Subscription
	expiresAt     time.Time
}

// withEvent returns the state with event appended as the live connection
// would have sent it, or the same state when the connection would not have
// received it. A parked connection holds no binding: closing finalized it and
// removed its pinned subscriptions.
func (s *replayState) withEvent(event *Event) *replayState {
	if event.excludedUserID != "" && event.excludedUserID == s.userID {
		return s
	}
	if event.SessionID != "" && event.SessionID != s.sessionID {
		return s
	}
	if event.Action != "" {
		if _, subscribed := s.subscriptions[(Subscription{Action: event.Action, Resource: event.Resource}).Key()]; !subscribed {
			return s
		}
	}
	for _, sent := range s.history {
		if sent.ID == event.ID {
			return s
		}
	}
	next := *s
	next.nextSequence++
	retained := event.Clone()
	retained.Sequence = next.nextSequence
	retained.binding = nil
	start := max(0, len(s.history)+1-replayQueueSize)
	next.history = append(slices.Clip(s.history[start:]), retained)
	return &next
}

// A retained event can outlive the subscription that originally admitted it.
func (s *replayState) requiredSubscriptions() map[string]Subscription {
	checks := cloneSubscriptions(s.subscriptions)
	for _, event := range s.history {
		if event.Action != "" && event.binding == nil {
			sub := Subscription{Action: event.Action, Resource: event.Resource}
			checks[sub.Key()] = sub
		}
	}
	return checks
}

func (s *replayState) authorized(ctx context.Context, admission *app.RealtimeAdmission, inv invocation.Invocation) bool {
	ctx, cancel := context.WithTimeout(ctx, sessionCheck)
	defer cancel()
	checked := make(map[*bindingSlot]struct{})
	for _, event := range s.history {
		binding := event.binding
		if binding == nil {
			continue
		}
		if _, ok := checked[binding]; !ok {
			if binding.Recheck(ctx) != nil {
				return false
			}
			checked[binding] = struct{}{}
		}
	}
	return recheckSubscriptions(ctx, admission, inv, s.requiredSubscriptions()) == nil
}

// connectionSnapshot is immutable once a stopped connection hands it to the
// hub's replay catalog.
type connectionSnapshot struct {
	id            string
	principal     model.Principal
	nextSequence  int64
	history       []*Event
	subscriptions map[string]Subscription
	replayable    bool
}

func (c *Conn) finalSnapshot() connectionSnapshot {
	c.activityMu.Lock()
	c.finalized = true
	c.activityMu.Unlock()
	c.activities.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	return connectionSnapshot{
		id:            c.id,
		principal:     clonePrincipal(c.principal),
		nextSequence:  c.nextSequence,
		history:       cloneEvents(c.history),
		subscriptions: cloneSubscriptions(c.subscriptions),
		replayable:    c.replayable,
	}
}

func clonePrincipal(principal model.Principal) model.Principal {
	cloned := principal
	cloned.CredentialScopes = append([]string(nil), principal.CredentialScopes...)
	return cloned
}

func cloneEvents(events []*Event) []*Event {
	cloned := make([]*Event, 0, len(events))
	for _, event := range events {
		cloned = append(cloned, event.Clone())
	}
	return cloned
}

func cloneSubscriptions(
	subscriptions map[string]Subscription,
) map[string]Subscription {
	cloned := make(map[string]Subscription, len(subscriptions))
	for key, subscription := range subscriptions {
		cloned[key] = subscription
	}
	return cloned
}
