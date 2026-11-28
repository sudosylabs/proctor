// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package security applies committed access invalidations.
package security

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Effects applies invalidations after the authoritative write and
// tells the affected views to reread their state.
type Effects struct {
	delivery  *realtime.Delivery
	attempts  store.ExamAttemptStore
	publisher examnotify.Publisher
}

// NewEffects constructs post-commit security effects for one node.
func NewEffects(delivery *realtime.Delivery, attempts store.ExamAttemptStore, publisher examnotify.Publisher) *Effects {
	return &Effects{delivery: delivery, attempts: attempts, publisher: publisher}
}

// SessionsRevoked also tells the user's remaining connections and the
// affected attempts' candidate and sitting board. Publication failures are
// reported, not returned.
func (s *Effects) SessionsRevoked(
	ctx context.Context,
	userID model.UserID,
	sessionIDs []model.SessionID,
	accessTokenHashes []string,
) {
	s.delivery.SessionsRevoked(ctx, userID, sessionIDs, accessTokenHashes)
	if len(sessionIDs) == 0 {
		return
	}

	candidateID, err := model.ParseUserID(userID.String())
	if err != nil {
		s.publisher.Report(ctx, "session_revocation.attempt_invalidations", err)
		return
	}

	// The revoked sessions' connections are already closed, so only the
	// user's other connections hear this.
	sessionsEvent, err := realtime.NewCurrentUserSessionsChangedEvent(userID)
	if err == nil {
		err = s.publisher.Publish(ctx, sessionsEvent)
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

	targets, err := s.attempts.ListSessionRevocationInvalidationTargets(ctx, candidateID, parsedSessionIDs)
	if err != nil {
		s.publisher.Report(ctx, "session_revocation.attempt_invalidations", err)
		return
	}

	for _, target := range targets {
		candidateEvent, candidateErr := realtime.NewCandidateExamActivityChangedEvent(target.CandidateUserID)
		managerEvent, managerErr := realtime.NewManagerSittingBoardChangedEvent(target.ExamID, target.SittingID)
		publishErr := errors.Join(candidateErr, managerErr)
		if candidateErr == nil {
			publishErr = errors.Join(publishErr, s.publisher.Publish(ctx, candidateEvent))
		}
		if managerErr == nil {
			publishErr = errors.Join(publishErr, s.publisher.PublishExamChange(ctx, managerEvent, target.ExamID))
		}

		publishErr = errors.Join(publishErr, realtime.PublishCurrentUserContextChanged(ctx, s.publisher, target.CandidateUserID))
		if publishErr != nil {
			s.publisher.Report(ctx, "session_revocation.attempt_invalidations", publishErr)
		}
	}
}

// AuthenticationCacheInvalidated clears cached authentications locally and
// then on peers, without closing sockets.
func (s *Effects) AuthenticationCacheInvalidated(
	ctx context.Context,
	userID model.UserID,
	accessTokenHashes []string,
) {
	s.delivery.AuthenticationCacheInvalidated(ctx, userID, accessTokenHashes)
}

// InvalidateAuthorization also tells the user's clients to refresh their
// activity and current-user context. Publication failures are reported, not
// returned.
func (s *Effects) InvalidateAuthorization(ctx context.Context, userID model.UserID) {
	s.delivery.InvalidateAuthorization(ctx, userID)
	if userID == "" {
		return
	}
	parsed, err := model.ParseUserID(userID.String())
	if err == nil {
		candidateEvent, candidateErr := realtime.NewCandidateExamActivityChangedEvent(parsed)
		err = errors.Join(candidateErr, realtime.PublishCurrentUserContextChanged(ctx, s.publisher, parsed))
		if candidateErr == nil {
			err = errors.Join(err, s.publisher.Publish(ctx, candidateEvent))
		}
	}
	if err != nil {
		s.publisher.Report(ctx, "authorization.current_user_context_invalidation", err)
	}
}
