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
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ReauthenticatePasswordCommand deliberately has no user or login field: it
// can only prove the current session's user.
type ReauthenticatePasswordCommand struct {
	Password string
	Source   string
}

// ReauthenticatePassword records recent authentication on the current session.
func (s *Service) ReauthenticatePassword(
	ctx context.Context,
	inv invocation.Invocation,
	command ReauthenticatePasswordCommand,
) (*model.Session, error) {
	s = s.forOperation()
	principal := inv.Principal()
	if principal.ValidateMFARecovery() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return nil, access.InvalidTokenAppError()
	}
	// A session keeps its original method and provider: a password must not
	// stand in for an external identity's proof.
	if principal.AuthenticationMethod != "password" || principal.AuthenticationProviderID != "" {
		return nil, apperror.New("authentication.reauthentication_method_required")
	}

	receipt, err := s.limitReauthentication(ctx, principal.UserID, command.Source)
	if err != nil {
		return nil, err
	}

	var proof *reauthenticationProof
	result, err := access.RunAudited(ctx, s.auditor, access.Mutation{
		Invocation: inv,
		Action:     model.ActionAuthenticationReauthenticate,
		Resource:   model.Resource{Type: model.ResourceUser, ID: principal.UserID.String()},
		Operation:  "password",
		Value:      map[string]any{"session_id": principal.SessionID.String()},
		At:         s.now(),
	}, func(ctx context.Context, reference access.MutationReference) (*store.SessionReauthenticationResult, error) {
		credentialID, parseErr := model.ParseSessionCredentialID(principal.CredentialID.String())
		if parseErr != nil {
			return nil, parseErr
		}
		var proveErr error
		if proof, proveErr = s.proveReauthenticationPassword(ctx, principal.UserID, command.Password); proveErr != nil {
			return nil, proveErr
		}

		return s.sessions.ReauthenticatePassword(ctx, &store.SessionPasswordReauthentication{
			SessionID:     principal.SessionID,
			UserID:        principal.UserID,
			CredentialID:  credentialID,
			PasswordProof: proof.password,
			AuditEventID:  reference.ID,
		})
	}, reauthenticationStoreErrors.Translate)
	if err != nil {
		return nil, err
	}
	if result == nil || result.Session == nil {
		return nil, authenticationUnavailable(errors.New("reauthentication returned no Session"))
	}

	s.security.AuthenticationCacheInvalidated(ctx, principal.UserID, result.AccessTokenHashes)
	s.resetReauthenticationAttempts(ctx, receipt, proof)
	return result.Session, nil
}

// limitReauthentication counts one password reauthentication attempt per
// account and source, and per source. A refusal here is not audited, as a
// sign-in's is not, so a flood cannot grow the audit table.
func (s *Service) limitReauthentication(
	ctx context.Context,
	userID model.UserID,
	source string,
) (authenticationAttemptReceipt, error) {
	receipt, limited, err := s.attempts.account(ctx, authenticationAttemptIntent{
		purpose: authenticationAttemptPurposeReauthentication,
		window:  s.loginRateLimit.Window,
		limits: []AttemptLimit{
			{
				dimension: authenticationAttemptDimensionIdentitySource,
				maximum:   s.loginRateLimit.MaximumAttempts,
				identity:  userID.String(),
				source:    source,
			},
			{dimension: authenticationAttemptDimensionSource, maximum: s.loginRateLimit.MaximumSourceAttempts, source: source},
		},
	})
	if err != nil {
		return receipt, RateLimitUnavailableAppError(err)
	}
	if limited {
		return receipt, RateLimitedAppError(s.loginRateLimit.Window)
	}
	return receipt, nil
}

// reauthenticationProof is a signed-in user's checked password.
type reauthenticationProof struct {
	password store.PasswordCredentialProof
	failures authenticationFailureSubject
}

// proveReauthenticationPassword checks the password of a user who is
// already signed in, for the web or Desktop reauthentication. A wrong
// password counts as a failed sign-in of the account: the two share the
// account's failure delay, so alternating them gains no guesses. The
// caller audits a refusal.
func (s *Service) proveReauthenticationPassword(
	ctx context.Context,
	userID model.UserID,
	password string,
) (*reauthenticationProof, error) {
	allowed, err := s.accessPolicy.AllowsLocalLogin(ctx)
	if err != nil {
		return nil, authenticationUnavailable(err)
	}
	if !allowed || password == "" || len(password) > model.PasswordMaximumBytes {
		return nil, invalidCredentialsAppError()
	}

	user, err := s.users.Get(ctx, userID)
	if err != nil {
		return nil, reauthenticationStoreErrors.Translate(err)
	}
	if user == nil || !user.IsActive() {
		return nil, invalidCredentialsAppError()
	}

	failures, err := s.delayAfterLoginFailures(ctx, "", user)
	if err != nil {
		return nil, err
	}

	credential, err := s.passwords.GetByUser(ctx, userID)
	if err != nil {
		return nil, reauthenticationStoreErrors.Translate(err)
	}

	if err = s.hasher.Verify(ctx, credential.PasswordHash, password); err != nil {
		if errors.Is(err, ErrPasswordMismatch) {
			return nil, s.recordLoginFailure(ctx, failures)
		}
		return nil, passwordWorkError(err, "authentication.internal")
	}

	return &reauthenticationProof{
		password: store.PasswordCredentialProof{ID: credential.ID, Revision: credential.Revision},
		failures: failures,
	}, nil
}

// resetReauthenticationAttempts forgets the account's attempts from this
// source and its failed sign-ins once the password was proved.
func (s *Service) resetReauthenticationAttempts(
	ctx context.Context,
	receipt authenticationAttemptReceipt,
	proof *reauthenticationProof,
) {
	if err := errors.Join(
		s.attempts.reset(ctx, receipt, authenticationAttemptDimensionIdentitySource),
		s.attempts.clearFailures(ctx, proof.failures),
	); err != nil {
		s.warn(ctx, "reauthentication rate-limit reset failed", err)
	}
}

var reauthenticationStoreErrors = apperror.StoreTable{
	Rules: []apperror.StoreRule{
		{Kind: apperror.StoreSentinel, Sentinel: store.ErrPasswordCredentialChanged, Code: "authentication.credentials_invalid"},
		{Kind: apperror.StoreSentinel, Sentinel: store.ErrAuthenticationMethodDisabled, Code: "authentication.credentials_invalid"},
		{Kind: apperror.StoreSentinel, Sentinel: store.ErrAuthenticationGenerationChanged, Code: "authentication.credentials_invalid"},
		{Kind: apperror.StoreSentinel, Sentinel: store.ErrMFAReenrollmentRequired, Code: "authentication.credentials_invalid"},
	},
	NotFound:    "authentication.credentials_invalid",
	Conflict:    "authentication.credentials_invalid",
	Unavailable: "authentication.internal",
}
