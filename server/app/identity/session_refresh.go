// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/app/session.go and
// server/channels/app/platform/session.go. Proctor retains application-owned
// session listing and revocation, while adapting cache invalidation to split,
// hashed access/refresh credentials and enforcing self-service ownership at
// the use-case boundary.

package identity

import (
	"context"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// desktopRefreshRetryGrace is how long a Desktop client may present a
// refresh token again after its rotation, when it never received the reply,
// and get a fresh pair instead of having its session revoked as a token
// thief would. A Desktop token is bound to the device's key and every refresh
// proves that key, so the retry comes from the same holder; a web session's
// Bearer token has no such proof and gets no grace. A minute covers a
// dropped connection and the client's retry, while a copy of the device that
// keeps refreshing is still caught as soon as both use their tokens.
const desktopRefreshRetryGrace = time.Minute

// RefreshSessionCommand rotates access/refresh credentials for a valid refresh token.
type RefreshSessionCommand struct {
	RefreshToken string
	DPoP         *DPoPRequestProof
}

// RefreshSession rotates a session's credentials and verifies the DPoP proof
// of a desktop session.
func (s *Service) RefreshSession(
	ctx context.Context,
	_ invocation.Invocation,
	command RefreshSessionCommand,
) (_ *model.Session, _ *model.AuthenticationTokens, resultErr error) {
	s = s.forOperation()
	defer func() { operational.Record(s.operational, "authentication", "refresh", resultErr) }()
	rawRefreshToken := command.RefreshToken
	if !validRawCredential(rawRefreshToken) {
		return nil, nil, access.InvalidTokenAppError()
	}

	_, session, err := s.sessionCredentials.GetSessionByTokenHash(
		ctx,
		model.HashToken(rawRefreshToken),
		model.SessionCredentialRefresh,
	)
	if err != nil {
		if store.IsNotFound(err) {
			return nil, nil, access.InvalidTokenAppError()
		}
		return nil, nil, authenticationUnavailable(err)
	}

	if session.ClientType == model.SessionClientDesktop {
		if command.DPoP == nil {
			return nil, nil, access.InvalidTokenAppError()
		}
		if err = s.validateDPoPRefresh(ctx, rawRefreshToken, command.DPoP.Proof, command.DPoP.Method, command.DPoP.Path); err != nil {
			return nil, nil, err
		}
	} else if command.DPoP != nil {
		return nil, nil, access.InvalidTokenAppError()
	}

	mfaRequired := false
	if session.AuthenticationStrength != model.AuthenticationMultiFactor {
		// A user who became a role holder mid-session, or whose session predates
		// the policy, is restricted here; a desktop session is refused instead.
		mfaRequired, err = s.accessPolicy.RequiresMFA(ctx, session.UserID)
		if err != nil {
			return nil, nil, authenticationUnavailable(err)
		}
		if mfaRequired && session.ClientType != model.SessionClientWeb {
			return nil, nil, mfaEnrollmentRequiredAppError()
		}
	}

	settings := s.sessionPolicy
	lifetimes, err := s.issuedSessionLifetimes(ctx, session)
	if err != nil {
		return nil, nil, err
	}

	var retryGrace time.Duration
	if session.ClientType == model.SessionClientDesktop {
		retryGrace = desktopRefreshRetryGrace
	}

	accessToken := s.newCredential()
	refreshToken := s.newCredential()
	rotation, err := s.sessionCredentials.RotateRefresh(
		ctx,
		&store.SessionRefreshRotation{
			TokenHash: model.HashToken(rawRefreshToken),
			Access:    &model.SessionCredential{TokenHash: model.HashToken(accessToken)},
			Refresh:   &model.SessionCredential{TokenHash: model.HashToken(refreshToken)},
			AccessTTL: settings.AccessTTL, RefreshTTL: settings.RefreshTTL, IdleTTL: lifetimes.Idle,
			MFARequiredByPolicy: mfaRequired,
			RetryGrace:          retryGrace,
		},
	)
	if err != nil {
		if errors.Is(err, store.ErrMFAEnrollmentRequired) {
			return nil, nil, mfaEnrollmentRequiredAppError()
		}

		var conflict *store.ErrConflict
		if store.IsNotFound(err) ||
			errors.As(err, &conflict) ||
			errors.Is(err, store.ErrAuthenticationGenerationChanged) ||
			errors.Is(err, store.ErrMFAReenrollmentRequired) {
			return nil, nil, access.InvalidTokenAppError()
		}

		return nil, nil, authenticationUnavailable(err)
	}

	if rotation.ReplayDetected || rotation.Expired || rotation.InactiveUser {
		s.sessionsRevoked(
			ctx,
			rotation.Session.UserID,
			[]model.SessionID{rotation.Session.ID},
			rotation.RevokedAccessHashes,
			rotation.FencedAttempts...,
		)
		return nil, nil, access.InvalidTokenAppError()
	}
	s.authenticationCacheInvalidated(ctx, rotation.Session.UserID.String(), rotation.RevokedAccessHashes)

	return rotation.Session, &model.AuthenticationTokens{
		TokenType:        tokenTypeForSession(rotation.Session),
		AccessToken:      accessToken,
		RefreshToken:     refreshToken,
		AccessExpiresAt:  rotation.AccessCredential.ExpiresAt,
		RefreshExpiresAt: rotation.RefreshCredential.ExpiresAt,
	}, nil
}

func tokenTypeForSession(session *model.Session) string {
	if session != nil && session.ClientType == model.SessionClientDesktop {
		return "DPoP"
	}
	return "Bearer"
}
