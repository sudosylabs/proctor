// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// These tests prove application security recovery when best-effort cluster
// invalidations are lost or duplicated. Authoritative PostgreSQL (store) state
// decide correctness, not cache state or message delivery.

func TestSessionRevocationWithoutClusterFanoutRejectsOnPeer(t *testing.T) {
	t.Parallel()

	// Node A revokes in the store, but the peer never receives the cluster
	// invalidation. Every subsequent authentication must reject the credential.
	storeFake := newAuthenticationStoreFake()
	cacheA := newAuthenticationCacheFake()
	cacheB := newAuthenticationCacheFake()
	serviceA := newTestAuthenticationServiceWithCache(t, storeFake, cacheA)
	serviceB := newTestAuthenticationServiceWithCache(t, storeFake, cacheB)

	user, rawAccess := seedAuthenticatedSession(t, serviceA)
	ctx := context.Background()

	// Both nodes have previously accepted the credential.
	_, err := serviceA.authenticateAccess(ctx, rawAccess)
	require.NoError(t, err)
	_, err = serviceB.authenticateAccess(ctx, rawAccess)
	require.NoError(t, err)

	// Commit revocation on node A only; intentionally skip peer fan-out.
	sessionID := ""
	for id, session := range storeFake.sessions {
		if session.UserID == user.ID {
			sessionID = id
			break
		}
	}
	require.NotEmpty(t, sessionID, "session not found")
	_, err = storeFake.Session().Withdraw(ctx, &store.SessionWithdrawal{ID: model.SessionID(sessionID), UserID: user.ID, RevokedAt: time.Now(), Reason: model.SessionRevocationInactiveUser})
	require.NoError(t, err)

	_, err = serviceB.authenticateAccess(ctx, rawAccess)
	require.True(t, apperror.Is(err, "authentication.token_invalid"), "node B auth after committed revocation without fan-out error = %v", err)
}

func TestSessionExpiryRejectsAfterEarlierAcceptance(t *testing.T) {
	t.Parallel()

	// Even without invalidation, an earlier acceptance cannot outlive the
	// Session's authoritative absolute or idle expiry.
	storeFake := newAuthenticationStoreFake()
	cache := newAuthenticationCacheFake()
	service := newTestAuthenticationServiceWithCache(t, storeFake, cache)
	service.sessionPolicy.AccessTTL = time.Hour
	service.sessionPolicy.IdleTTL = time.Hour
	service.sessionPolicy.AbsoluteTTL = time.Hour

	fixedNow := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return fixedNow }

	_, rawAccess := seedAuthenticatedSession(t, service)
	ctx := context.Background()
	_, err := service.authenticateAccess(ctx, rawAccess)
	require.NoError(t, err)

	// The durable Session expires after it was accepted.
	for _, session := range storeFake.sessions {
		session.ExpiresAt = fixedNow.Add(-time.Minute)
		session.IdleExpiresAt = fixedNow.Add(-time.Minute)
	}
	_, err = service.authenticateAccess(ctx, rawAccess)
	require.True(t, apperror.Is(err, "authentication.token_invalid"), "auth with expired authoritative Session error = %v", err)
}
