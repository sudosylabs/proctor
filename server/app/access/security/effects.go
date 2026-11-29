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

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

// Effects applies security invalidations after the authoritative write.
type Effects struct {
	delivery *realtime.Delivery
}

// NewEffects constructs post-commit security effects for one node.
func NewEffects(delivery *realtime.Delivery) *Effects {
	return &Effects{delivery: delivery}
}

// SessionsRevoked closes revoked sockets and clears cached authentication.
func (s *Effects) SessionsRevoked(
	ctx context.Context,
	userID model.UserID,
	sessionIDs []model.SessionID,
	accessTokenHashes []string,
	_ ...model.SessionFencedAttempt,
) {
	s.delivery.SessionsRevoked(ctx, userID, sessionIDs, accessTokenHashes)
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

// InvalidateAuthorization invalidates the affected connections' authority.
func (s *Effects) InvalidateAuthorization(ctx context.Context, userID model.UserID) {
	s.delivery.InvalidateAuthorization(ctx, userID)
}
