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

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
)

// CacheInvalidatorDependencies configures NewCacheInvalidator; Cache is required.
type CacheInvalidatorDependencies struct {
	Cache       AuthenticationCache
	Diagnostics *logging.Logger
}

// CacheInvalidator deletes the debounced activity of revoked sessions.
type CacheInvalidator struct {
	deps CacheInvalidatorDependencies
}

// NewCacheInvalidator fails without a cache.
func NewCacheInvalidator(deps CacheInvalidatorDependencies) (*CacheInvalidator, error) {
	if deps.Cache == nil {
		return nil, errors.New("authentication cache is required")
	}
	if deps.Diagnostics == nil {
		return nil, errors.New("authentication diagnostics are required")
	}
	return &CacheInvalidator{deps: deps}, nil
}

// InvalidateSessionActivity deletes the debounced activity of each session; a
// failed delete is reported, not returned.
func (i *CacheInvalidator) InvalidateSessionActivity(
	ctx context.Context,
	sessionIDs []model.SessionID,
) {
	for _, sessionID := range sessionIDs {
		if err := i.deps.Cache.Delete(ctx, activityCachePrefix+sessionID.String()); err != nil {
			i.deps.Diagnostics.WarnContext(
				ctx,
				"session activity cache delete failed",
				logging.Err(errors.New("cache operation failed")),
			)
		}
	}
}

var _ realtime.AuthenticationInvalidator = (*CacheInvalidator)(nil)

func (s *Service) sessionsRevoked(
	ctx context.Context,
	userID model.UserID,
	sessionIDs []model.SessionID,
	fenced ...model.SessionFencedAttempt,
) {
	s.security.SessionsRevoked(ctx, userID, sessionIDs, fenced...)
}

// DesktopSetupObserver receives a post-commit view hint.
type DesktopSetupObserver interface {
	DesktopSetupChanged(context.Context, model.DesktopSetupChanged)
}

// publishDesktopSetupChanged notifies the sitting area after commit.
func (s *Service) publishDesktopSetupChanged(ctx context.Context, userID model.UserID) {
	if s.desktopSetupObserver != nil {
		s.desktopSetupObserver.DesktopSetupChanged(ctx, model.DesktopSetupChanged{UserID: userID})
	}
}

// publishSessionsChanged is for changes that end no session, such as a rename.
// A revocation announces itself through SessionsRevoked. It is best effort, and
// operation names what failed in the log.
func (s *Service) publishSessionsChanged(ctx context.Context, userID model.UserID, operation string) {
	event, err := realtime.NewCurrentUserSessionsChangedEvent(userID)
	if err == nil {
		err = s.publisher.Publish(ctx, event)
	}
	if err != nil {
		s.publisher.Report(ctx, operation, err)
	}
}

// publishUserChanged tells the User's viewers to refetch them after their
// account state or two-step state committed; a failure is reported, never
// returned.
func (s *Service) publishUserChanged(ctx context.Context, userID model.UserID) {
	if err := realtime.PublishUsersChanged(ctx, s.publisher, userID); err != nil {
		s.publisher.Report(ctx, "user.changed", err)
	}
}
