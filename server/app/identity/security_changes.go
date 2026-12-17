// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

// SecurityChangeObserver receives view hints after committed security changes.
type SecurityChangeObserver interface {
	ObserveRevokedSessions(context.Context, model.SessionsRevoked)
	ObserveAuthorizationChange(context.Context, model.AuthorizationChanged) error
}

// SecurityChanges invalidates the affected connections before notifying views.
type SecurityChanges struct {
	invalidator access.SecurityInvalidator
	publisher   realtime.Publisher
	observer    SecurityChangeObserver
}

// NewSecurityChanges wires post-commit user view hints to immediate invalidation.
func NewSecurityChanges(
	invalidator access.SecurityInvalidator,
	publisher realtime.Publisher,
	observer SecurityChangeObserver,
) *SecurityChanges {
	return &SecurityChanges{invalidator: invalidator, publisher: publisher, observer: observer}
}

// SessionsRevoked closes the revoked sockets before it tells the user's
// remaining connections and the view observer about the changes.
func (s *SecurityChanges) SessionsRevoked(
	ctx context.Context,
	userID model.UserID,
	sessionIDs []model.SessionID,
	fenced ...model.SessionFencedAttempt,
) {
	s.invalidator.SessionsRevoked(ctx, userID, sessionIDs)
	if len(sessionIDs) == 0 {
		return
	}

	userID, err := model.ParseUserID(userID.String())
	if err != nil {
		s.publisher.Report(ctx, "session_revocation.attempt_invalidations", err)
		return
	}
	event, err := realtime.NewCurrentUserSessionsChangedEvent(userID)
	if err == nil {
		err = s.publisher.Publish(ctx, event)
	}
	if err != nil {
		s.publisher.Report(ctx, "session_revocation.sessions_changed", err)
	}

	parsedSessionIDs := make([]model.SessionID, len(sessionIDs))
	for index, sessionID := range sessionIDs {
		parsedSessionIDs[index], err = model.ParseSessionID(sessionID.String())
		if err != nil {
			s.publisher.Report(ctx, "session_revocation.attempt_invalidations", err)
			return
		}
	}
	s.observer.ObserveRevokedSessions(ctx, model.SessionsRevoked{UserID: userID, SessionIDs: parsedSessionIDs, FencedAttempts: fenced})
}

// InvalidateAuthorization applies the invalidation before refreshing the
// affected user's views. A global invalidation has no user view to address.
func (s *SecurityChanges) InvalidateAuthorization(ctx context.Context, userID model.UserID) {
	s.invalidator.InvalidateAuthorization(ctx, userID)
	if userID == "" {
		return
	}
	s.authorizationChanged(ctx, userID)
}

// InvalidateSessionAuthorization reconnects one Session's connections before
// refreshing its user's views, which show that Session's assurance.
func (s *SecurityChanges) InvalidateSessionAuthorization(ctx context.Context, userID model.UserID, sessionID model.SessionID) {
	s.invalidator.InvalidateSessionAuthorization(ctx, userID, sessionID)
	s.authorizationChanged(ctx, userID)
}

func (s *SecurityChanges) authorizationChanged(ctx context.Context, userID model.UserID) {
	userID, err := model.ParseUserID(userID.String())
	if err == nil {
		err = errors.Join(realtime.PublishCurrentUserContextChanged(ctx, s.publisher, userID),
			s.observer.ObserveAuthorizationChange(ctx, model.AuthorizationChanged{UserID: userID}))
	}
	if err != nil {
		s.publisher.Report(ctx, "authorization.current_user_context_invalidation", err)
	}
}
