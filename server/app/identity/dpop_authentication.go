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
	"strings"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// DPoPChallengeNonce returns the replacement nonce from a nonce challenge, and
// false for any other error so nothing else leaks.
func DPoPChallengeNonce(err error) (string, bool) {
	var challenge *dpopChallengeError
	if !errors.As(err, &challenge) {
		return "", false
	}
	return challenge.DPoPNonce(), challenge.DPoPNonce() != ""
}

// AuthenticateDPoP resolves a desktop access token, granting the
// registered_desktop_key assurance only after the proof, nonce, replay,
// session, user and registration all check out.
func (s *Service) AuthenticateDPoP(
	ctx context.Context,
	rawToken string,
	proof string,
	method string,
	path string,
) (_ *model.Principal, resultErr error) {
	s = s.forOperation()
	defer func() { operational.Record(s.operational, "authentication", "dpop", resultErr) }()
	resolved, err := s.resolveDesktopCredential(ctx, rawToken, model.SessionCredentialAccess)
	if err != nil {
		return nil, err
	}
	if _, err = s.verifyDesktopProof(ctx, resolved, rawToken, proof, method, path, true); err != nil {
		return nil, err
	}
	if err = s.updateActivity(ctx, resolved, resolved.checkedAt); err != nil {
		return nil, err
	}
	principal := principalFromDesktopAuthentication(resolved)
	if principal.Validate() != nil {
		return nil, authenticationUnavailable(errors.New("resolved DPoP principal is invalid"))
	}
	return principal, nil
}

func (s *Service) validateDPoPRefresh(
	ctx context.Context,
	rawToken string,
	proof string,
	method string,
	path string,
) error {
	resolved, err := s.resolveDesktopCredential(ctx, rawToken, model.SessionCredentialRefresh)
	if err != nil {
		return err
	}
	_, err = s.verifyDesktopProof(ctx, resolved, "", proof, method, path, false)
	return err
}

func (s *Service) resolveDesktopCredential(
	ctx context.Context,
	rawToken string,
	kind model.SessionCredentialKind,
) (*resolvedAuthentication, error) {
	if s.desktopRegistrations == nil || s.dpop == nil || !validRawCredential(rawToken) {
		return nil, access.InvalidTokenAppError()
	}

	credential, session, err := s.sessionCredentials.GetSessionByTokenHash(
		ctx, model.HashToken(rawToken), kind,
	)
	if err != nil {
		if store.IsNotFound(err) {
			return nil, access.InvalidTokenAppError()
		}
		return nil, authenticationUnavailable(err)
	}

	now, err := s.sessions.DatabaseNow(ctx)
	if err != nil {
		return nil, authenticationUnavailable(err)
	}
	if session.ClientType != model.SessionClientDesktop ||
		credential.IsExpiredAt(now) ||
		!session.DesktopRegistrationID.IsValid() ||
		!model.IsValidDPoPKeyThumbprint(session.DPoPKeyThumbprint) {
		return nil, access.InvalidTokenAppError()
	}

	session, err = s.enforceSessionExpiry(ctx, session, now)
	if err != nil {
		return nil, err
	}

	user, err := s.users.Get(ctx, session.UserID)
	if err != nil || !user.IsActive() {
		if store.IsNotFound(err) || err == nil {
			return nil, access.InvalidTokenAppError()
		}
		return nil, authenticationUnavailable(err)
	}

	return &resolvedAuthentication{Credential: credential, Session: session, User: user, checkedAt: now}, nil
}

func (s *Service) verifyDesktopProof(
	ctx context.Context,
	resolved *resolvedAuthentication,
	accessToken string,
	proof string,
	method string,
	path string,
	accessBound bool,
) (*model.DesktopRegistration, error) {
	if resolved == nil || resolved.Session == nil || s.desktopRegistrations == nil || s.dpop == nil {
		return nil, access.InvalidTokenAppError()
	}

	registration, err := s.desktopRegistrations.Get(ctx, resolved.Session.DesktopRegistrationID)
	if err != nil {
		if store.IsNotFound(err) {
			return nil, access.InvalidTokenAppError()
		}
		return nil, authenticationUnavailable(err)
	}

	if !registration.IsActive() ||
		registration.UserID != resolved.Session.UserID ||
		registration.KeyThumbprint != resolved.Session.DPoPKeyThumbprint {
		return nil, access.InvalidTokenAppError()
	}

	target, err := s.dpopTarget(path)
	if err != nil {
		return nil, apperror.New("authentication.dpop.invalid")
	}
	if !accessBound {
		accessToken = ""
	}

	_, err = s.dpop.Verify(ctx, proof, method, target, accessToken, &registration.PublicJWK, dpopBinding{
		Kind:                  dpopBindingSession,
		SessionID:             resolved.Session.ID,
		DesktopRegistrationID: registration.ID,
		KeyThumbprint:         registration.KeyThumbprint,
		Origin:                s.dpop.deps.Policy.Origin,
	})
	return registration, err
}

func (s *Service) dpopTarget(path string) (string, error) {
	if s.dpop == nil ||
		path == "" ||
		!strings.HasPrefix(path, "/") ||
		strings.HasPrefix(path, "//") ||
		strings.ContainsAny(path, "?#") {
		return "", errors.New("invalid DPoP request path")
	}

	return canonicalDPoPTarget(s.dpop.deps.Policy.Origin + path)
}

func principalFromDesktopAuthentication(resolved *resolvedAuthentication) *model.Principal {
	return &model.Principal{
		UserID:                   resolved.User.ID,
		SessionID:                resolved.Session.ID,
		AuthenticationGeneration: resolved.Session.AuthenticationGeneration,
		MFARecoveryRequired:      resolved.Session.MFARecoveryRequired,
		CredentialID:             model.PrincipalCredentialID(resolved.Credential.ID),
		CredentialType:           model.CredentialSessionAccess,
		AuthenticationMethod:     resolved.Session.AuthenticationMethod,
		AuthenticationProviderID: resolved.Session.AuthenticationProviderID,
		ExternalIdentityID:       resolved.Session.ExternalIdentityID,
		AuthenticationStrength:   resolved.Session.AuthenticationStrength,
		ClientType:               resolved.Session.ClientType,
		DesktopRegistrationID:    resolved.Session.DesktopRegistrationID,
		DPoPKeyThumbprint:        resolved.Session.DPoPKeyThumbprint,
		RegisteredDesktopKey:     true,
		DesktopRelease:           resolved.Session.DesktopRelease,
		DesktopBuildID:           resolved.Session.DesktopBuildID,
		DesktopPlatform:          resolved.Session.DesktopPlatform,
		DesktopArchitecture:      resolved.Session.DesktopArchitecture,
		DesktopRealtimeProtocol:  resolved.Session.DesktopRealtimeProtocol,
		AuthenticatedAt:          resolved.Session.AuthenticatedAt,
		ReauthenticatedAt:        resolved.Session.ReauthenticatedAt,
		MFACompletedAt:           resolved.Session.MFACompletedAt,
	}
}

// DPoPRequestProof carries the HTTP inputs a DPoP proof is verified against;
// nil means the credential was not presented with the DPoP scheme.
type DPoPRequestProof struct {
	Proof  string
	Method string
	Path   string
}
