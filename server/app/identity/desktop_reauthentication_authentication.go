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
	"net/url"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AuthenticateDesktopReauthenticationPasswordCommand deliberately has no login
// identifier: the account is always the desktop session's own.
type AuthenticateDesktopReauthenticationPasswordCommand struct {
	Binding  string
	Password string
	Source   string
}

// AuthenticateDesktopReauthenticationPassword checks the desktop session
// user's password. A single-factor Session can also require the user's
// enrolled Proctor factor before its proof is recorded.
func (s *Service) AuthenticateDesktopReauthenticationPassword(
	ctx context.Context,
	inv invocation.Invocation,
	command AuthenticateDesktopReauthenticationPasswordCommand,
) (*DesktopReauthenticationBrowserContext, error) {
	s = s.forOperation()
	current, err := s.boundDesktopReauthentication(ctx, command.Binding)
	if err != nil {
		return nil, err
	}
	if current.State != model.BrowserAuthenticationStateBound {
		return nil, apperror.New("authentication.desktop_reauthentication.invalid")
	}
	if current.ExpectedAuthenticationMethod != "password" || current.ExpectedProviderID != "" {
		return nil, apperror.New("authentication.reauthentication_method_required")
	}

	receipt, err := s.limitReauthentication(ctx, current.UserID, command.Source)
	if err != nil {
		return nil, err
	}

	checked, err := s.proveReauthenticationPassword(ctx, current.UserID, command.Password)
	if err != nil {
		return nil, s.refuseDesktopReauthenticationPassword(ctx, inv, current.UserID, err)
	}

	proof := &store.DesktopReauthenticationAuthentication{
		BindingHash: model.HashToken(command.Binding), UserID: current.UserID, AuthenticationMethod: "password",
		PasswordProof:   checked.password,
		AuthenticatedAt: model.TimeUTC(s.now()),
	}
	paused, err := s.pauseDesktopReauthenticationIfRequired(ctx, current, proof, "/reauthenticate/desktop")
	if err != nil {
		return nil, err
	}
	if !paused {
		if _, err = s.recordDesktopReauthenticationProof(ctx, inv, proof); err != nil {
			return nil, err
		}
	}

	s.resetReauthenticationAttempts(ctx, receipt, checked)
	return s.DesktopReauthenticationContext(ctx, inv, command.Binding)
}

// refuseDesktopReauthenticationPassword audits a password the Desktop
// reauthentication refused past its rate limit, as the web one is audited.
func (s *Service) refuseDesktopReauthenticationPassword(
	ctx context.Context,
	inv invocation.Invocation,
	userID model.UserID,
	refusal error,
) error {
	institution, err := s.institutions.GetSingleton(ctx)
	if err != nil || institution == nil || !institution.ID.IsValid() {
		return apperror.New("audit.unavailable").Wrap(errors.Join(refusal, err))
	}
	if auditErr := s.recordRejectedDesktopReauthentication(ctx, inv, desktopReauthenticationRejection{
		actor: userID, target: userID, institutionID: institution.ID,
		operation: desktopReauthenticationOperation("password"), errorCode: appErrorCode(refusal),
	}); auditErr != nil {
		return apperror.New("audit.unavailable").Wrap(errors.Join(refusal, auditErr))
	}
	return refusal
}

// recordDesktopReauthenticationProof audits a refusal when the proof was for
// a different account than the desktop session's.
func (s *Service) recordDesktopReauthenticationProof(
	ctx context.Context,
	inv invocation.Invocation,
	input *store.DesktopReauthenticationAuthentication,
) (*store.DesktopReauthenticationAuthenticationResult, error) {
	result, err := s.browserAuthentications.AuthenticateDesktopReauthentication(ctx, input)
	if err != nil {
		return nil, desktopReauthenticationStoreErrors.Translate(err)
	}
	if result == nil {
		return nil, authenticationUnavailable(errors.New("desktop reauthentication returned no result"))
	}
	if !result.Denied {
		return result, nil
	}

	failure := apperror.New("authentication.desktop_reauthentication.denied")
	institution, err := s.institutions.GetSingleton(ctx)
	if err != nil || institution == nil || !institution.ID.IsValid() {
		return nil, apperror.New("audit.unavailable").Wrap(err)
	}

	if auditErr := s.recordRejectedDesktopReauthentication(ctx, inv, desktopReauthenticationRejection{
		actor:         input.UserID,
		target:        result.UserID,
		institutionID: institution.ID,
		operation:     desktopReauthenticationOperation(input.AuthenticationMethod),
		errorCode:     failure.Code(),
	}); auditErr != nil {
		return nil, apperror.New("audit.unavailable").Wrap(auditErr)
	}

	return nil, failure
}

// resolveExternalReauthentication only continues with the desktop session's
// own provider.
func (s *Service) resolveExternalReauthentication(
	ctx context.Context,
	binding, state, providerID string,
) (desktopExternalAuthenticationTarget, error) {
	if !model.IsValidCredentialToken(state) {
		return desktopExternalAuthenticationTarget{}, apperror.New("authentication.desktop_reauthentication.invalid")
	}

	current, err := s.boundDesktopReauthentication(ctx, binding)
	if err != nil {
		return desktopExternalAuthenticationTarget{}, err
	}
	if current.State != model.BrowserAuthenticationStateBound {
		return desktopExternalAuthenticationTarget{}, apperror.New("authentication.desktop_reauthentication.invalid")
	}
	if current.ExpectedProviderID == "" || current.ExpectedProviderID != strings.ToLower(strings.TrimSpace(providerID)) {
		return desktopExternalAuthenticationTarget{}, apperror.New("authentication.reauthentication_method_required")
	}

	return desktopExternalAuthenticationTarget{transactionID: current.ID,
		returnTo: "/reauthenticate/desktop?state=" + url.QueryEscape(state)}, nil
}

func (s *Service) authenticateExternalReauthentication(
	ctx context.Context,
	inv invocation.Invocation,
	transactionID model.BrowserAuthenticationTransactionID,
	identity *model.ExternalIdentity,
	method string,
	assertion *model.ExternalAuthenticationAssertion,
	returnTo string,
) error {
	if !transactionID.IsValid() ||
		identity == nil ||
		!identity.UserID.IsValid() ||
		!identity.ID.IsValid() ||
		assertion == nil ||
		assertion.ProviderID != identity.Provider ||
		method == "" ||
		method == "password" {
		return apperror.New("authentication.desktop_reauthentication.invalid")
	}

	current, err := s.browserAuthentications.GetDesktopReauthenticationContextByID(ctx, transactionID)
	if err != nil || current == nil {
		return desktopReauthenticationStoreErrors.Translate(err)
	}
	if current.State != model.BrowserAuthenticationStateBound {
		return apperror.New("authentication.desktop_reauthentication.invalid")
	}
	proof := &store.DesktopReauthenticationAuthentication{
		TransactionID:        transactionID,
		UserID:               identity.UserID,
		AuthenticationMethod: method,
		ProviderID:           identity.Provider,
		ExternalIdentityID:   identity.ID,
		AuthenticatedAt:      model.TimeFromMillis(assertion.AuthenticatedAt),
	}
	// The existing proof operation audits and denies a different identity.
	if current.UserID == identity.UserID && current.ExternalIdentityID == identity.ID {
		paused, pauseErr := s.pauseDesktopReauthenticationIfRequired(ctx, current, proof, returnTo)
		if pauseErr != nil || paused {
			return pauseErr
		}
	}
	_, err = s.recordDesktopReauthenticationProof(ctx, inv, proof)
	return err
}

// completeDesktopReauthentication accepts only an already linked external
// identity. It never provisions a user, links an identity or issues a session.
func (s *Service) completeDesktopReauthentication(
	ctx context.Context,
	attempt externalCompletionAttempt,
	assertion *model.ExternalAuthenticationAssertion,
) (*model.ExternalAuthenticationCompletion, error) {
	state := attempt.state
	if !state.BrowserAuthenticationTransactionID.IsValid() ||
		assertion.AuthenticatedAt < state.CreatedAt.Truncate(time.Second).UnixMilli() ||
		assertion.AuthenticatedAt > s.now().UnixMilli() {
		return nil, invalidExternalAuthenticationError()
	}

	identity, err := s.externalIdentities.GetByProviderSubject(ctx, attempt.providerID, assertion.Subject)
	if err != nil || identity == nil || identity.UserID.IsZero() {
		if err != nil && !store.IsNotFound(err) {
			return nil, authenticationUnavailable(err)
		}
		if auditErr := s.recordExternalCompletionFailure(ctx, attempt, "authentication.external.account_not_linked"); auditErr != nil {
			return nil, auditErr
		}

		return nil, apperror.New("authentication.external.account_not_linked")
	}

	if appErr := s.authenticateExternalReauthentication(
		ctx,
		invocation.New(model.Principal{}, attempt.metadata),
		state.BrowserAuthenticationTransactionID,
		identity,
		attempt.method,
		assertion,
		state.ReturnTo,
	); appErr != nil {
		return nil, appErr
	}

	return &model.ExternalAuthenticationCompletion{ReturnTo: state.ReturnTo}, nil
}
