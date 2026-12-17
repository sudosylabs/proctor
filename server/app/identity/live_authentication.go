// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package identity owns who a caller is and how they prove it: sign-in,
// sessions, two-step verification, tokens, desktop authorization, account
// recovery and installation bootstrap. The parent app package builds the
// PasswordHasher, AttemptAccounting and CacheInvalidator once and shares them
// with onboarding.
package identity

import (
	"context"
	"crypto/sha256"
	"sync/atomic"
	"time"

	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

// AuthenticationSettings contains the policies new operations use after a successful reload.
type AuthenticationSettings struct {
	Password            PasswordPolicy
	Sessions            SessionPolicy
	LoginRateLimit      LoginRateLimitPolicy
	PersonalAccessToken PersonalAccessTokenPolicy
	Recovery            AccountRecoveryPolicy
	External            ExternalAuthenticationPolicy
	MFA                 MFAPolicy
	Keys                *secretseal.Sealer
	RecentTTL           time.Duration
}

type authenticationSnapshot struct {
	AuthenticationSettings
	bootstrapDigest    [sha256.Size]byte
	bootstrapAvailable bool
	hasher             *PasswordHasher
	mechanics          *mfaMechanics
}

// LiveAuthentication publishes the node’s policy and cryptographic services as a single snapshot.
type LiveAuthentication struct {
	current atomic.Pointer[authenticationSnapshot]
}

// Apply builds the new services and publishes them after validating the keys in use.
func (l *LiveAuthentication) Apply(
	ctx context.Context, settings AuthenticationSettings, bootstrapSecret string,
	credentials store.MFAStore, recorder PasswordWorkRecorder,
) error {
	if credentials != nil {
		if err := validateMFASecretKeys(ctx, credentials, settings.Keys); err != nil {
			return err
		}
	}
	mechanics, err := newMFAMechanics(mfaMechanicsDependencies{Settings: settings.MFA, Sealer: settings.Keys})
	if err != nil {
		return err
	}
	old := l.current.Load()
	var hasher *PasswordHasher
	if old != nil && old.Password == settings.Password {
		hasher = old.hasher
	} else {
		hasher, err = NewPasswordHasher(PasswordHasherDependencies{Settings: settings.Password, Recorder: recorder})
		if err != nil {
			return err
		}
	}
	l.current.Store(&authenticationSnapshot{
		AuthenticationSettings: settings, bootstrapDigest: digestBootstrapSecret(bootstrapSecret),
		bootstrapAvailable: bootstrapSecret != "", hasher: hasher, mechanics: mechanics,
	})
	return nil
}

func (l *LiveAuthentication) snapshot() *authenticationSnapshot {
	if l == nil {
		return nil
	}
	return l.current.Load()
}

// Active returns the published policy, or nil before initial configuration.
func (l *LiveAuthentication) Active() *AuthenticationSettings {
	if p := l.snapshot(); p != nil {
		return &p.AuthenticationSettings
	}
	return nil
}

// Hasher returns the current password hasher for a new operation.
func (l *LiveAuthentication) Hasher(initial *PasswordHasher) *PasswordHasher {
	if p := l.snapshot(); p != nil {
		return p.hasher
	}
	return initial
}

// Recent returns the current recent-authentication window.
func (l *LiveAuthentication) Recent(initial time.Duration) time.Duration {
	if p := l.snapshot(); p != nil {
		return p.RecentTTL
	}
	return initial
}

// MFAEnabled reports whether two-step verification is offered now.
func (l *LiveAuthentication) MFAEnabled(initial bool) bool {
	if p := l.snapshot(); p != nil {
		return p.MFA.Enabled
	}
	return initial
}

// forOperation pins settings through all the work of one use case, including nested calls.
func (s *Service) forOperation() *Service {
	p := s.live.snapshot()
	if p == nil {
		return s
	}
	current := *s
	current.live = nil
	current.hasher, current.mfa = p.hasher, p.mechanics
	current.sessionPolicy, current.loginRateLimit = p.Sessions, p.LoginRateLimit
	current.personalAccessTokenPolicy, current.externalAuthenticationPolicy = p.PersonalAccessToken, p.External
	current.accountRecoveryPolicy, current.recentAuthenticationTTL = p.Recovery, p.RecentTTL
	current.bootstrapRateLimitWindow, current.bootstrapMaximumSourceAttempts = p.LoginRateLimit.Window, p.LoginRateLimit.MaximumSourceAttempts
	current.bootstrapAvailable, current.bootstrapSecretDigest = p.bootstrapAvailable, p.bootstrapDigest
	return &current
}
