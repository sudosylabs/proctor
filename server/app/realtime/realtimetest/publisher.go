// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package realtimetest holds a recording realtime.Publisher for area tests.
// No production binary imports it.
package realtimetest

import (
	"context"
	"sync"

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

// Method names the realtime.Publisher method a Call records.
type Method string

// The Publisher methods a Call can record.
const (
	Publish                 Method = "Publish"
	Unbind                  Method = "Unbind"
	SessionsRevoked         Method = "SessionsRevoked"
	InvalidateAuthorization Method = "InvalidateAuthorization"
	// InvalidateSessionAuthorization records UserID and the one SessionID.
	InvalidateSessionAuthorization Method = "InvalidateSessionAuthorization"

	Report Method = "Report"
)

// Call is one recorded Publisher call. Fields of other methods stay zero, so
// a test states a whole expected call with a short literal.
type Call struct {
	Method         Method
	Event          realtime.Event
	BindingKey     string
	BindingID      string
	UserID         model.UserID
	SessionIDs     []model.SessionID
	FencedAttempts []model.SessionFencedAttempt
	Operation      string
	Err            error
}

// Publisher is a realtime.Publisher that records every call in order and
// delivers nothing. The zero value is ready and safe for concurrent use; set
// Observe and Fail before the first call.
type Publisher struct {
	// Observe, when set, sees each call as it is recorded, so a test can
	// interleave them with its other fakes' calls.
	Observe func(Call)
	// Fail, when set, returns the error of a call whose method returns one.
	Fail func(Call) error

	mu    sync.Mutex
	calls []Call
}

var _ realtime.Publisher = (*Publisher)(nil)

// Calls returns every call recorded so far, in order.
func (p *Publisher) Calls() []Call {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Call(nil), p.calls...)
}

func (p *Publisher) record(call Call) error {
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
	if p.Observe != nil {
		p.Observe(call)
	}
	if p.Fail != nil {
		return p.Fail(call)
	}
	return nil
}

// Publish records the event.
func (p *Publisher) Publish(_ context.Context, event realtime.Event) error {
	return p.record(Call{Method: Publish, Event: event})
}

// PublishExamChange records the event. The production throttle owns the
// follow-up counts hint.
func (p *Publisher) PublishExamChange(ctx context.Context, event realtime.Event, _ model.ExamID) error {
	return p.Publish(ctx, event)
}

// Unbind records the binding selector.
func (p *Publisher) Unbind(_ context.Context, key, id string) error {
	return p.record(Call{Method: Unbind, BindingKey: key, BindingID: id})
}

// SessionsRevoked records the user, sessions and fenced attempts.
func (p *Publisher) SessionsRevoked(
	_ context.Context,
	userID model.UserID,
	sessionIDs []model.SessionID,
	fenced ...model.SessionFencedAttempt,
) {
	_ = p.record(Call{Method: SessionsRevoked, UserID: userID, SessionIDs: sessionIDs, FencedAttempts: fenced})
}

// InvalidateAuthorization records the user.
func (p *Publisher) InvalidateAuthorization(_ context.Context, userID model.UserID) {
	_ = p.record(Call{Method: InvalidateAuthorization, UserID: userID})
}

// InvalidateSessionAuthorization records the user and session.
func (p *Publisher) InvalidateSessionAuthorization(_ context.Context, userID model.UserID, sessionID model.SessionID) {
	_ = p.record(Call{Method: InvalidateSessionAuthorization, UserID: userID, SessionIDs: []model.SessionID{sessionID}})
}

// Report records the operation and the error it failed with.
func (p *Publisher) Report(_ context.Context, operation string, err error) {
	_ = p.record(Call{Method: Report, Operation: operation, Err: err})
}
