// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/platform/externalauth"
)

// identityProviders exposes the core protocol registry to the identity service.
func identityProviders(registry *externalauth.Registry) identity.ExternalProviderSource {
	return identityProviderSource{registry: registry}
}

type identityProviderSource struct {
	registry *externalauth.Registry
}

func (a identityProviderSource) Descriptors() []model.ExternalAuthenticationProvider {
	return a.registry.Descriptors()
}

func (a identityProviderSource) Provider(
	id string,
) (identity.ExternalIdentityProvider, bool) {
	provider, ok := a.registry.Provider(id)
	if !ok {
		return nil, false
	}
	return identityProvider{provider: provider}, true
}

// identityProvider adapts a configured provider to identity and maps protocol
// failures to identity's sentinels.
type identityProvider struct {
	provider *externalauth.Provider
}

func (a identityProvider) Descriptor() model.ExternalAuthenticationProvider {
	return a.provider.Descriptor
}

func (a identityProvider) AutoProvision() bool {
	return a.provider.AutoProvision
}

func (a identityProvider) Begin(
	ctx context.Context,
	request identity.ExternalProviderBeginRequest,
) (*identity.ExternalProviderBeginResponse, error) {
	response, err := a.provider.Protocol.Begin(ctx, externalauth.BeginRequest{
		CallbackURL:         request.CallbackURL,
		State:               request.State,
		Proof:               request.Proof,
		FreshAuthentication: request.FreshAuthentication,
	})
	if err != nil {
		return nil, mapExternalProviderError(err)
	}
	return &identity.ExternalProviderBeginResponse{RedirectURL: response.RedirectURL}, nil
}

func (a identityProvider) State(
	callback model.ExternalAuthenticationCallback,
) (string, error) {
	state, err := a.provider.Protocol.State(externalauth.Callback{Values: callback.Values})
	if err != nil {
		return "", mapExternalProviderError(err)
	}
	return state, nil
}

func (a identityProvider) Complete(
	ctx context.Context,
	request identity.ExternalProviderCompleteRequest,
) (*model.ExternalAuthenticationAssertion, error) {
	assertion, err := a.provider.Protocol.Complete(ctx, externalauth.CompleteRequest{
		CallbackURL:             request.CallbackURL,
		State:                   request.State,
		Proof:                   request.Proof,
		Callback:                externalauth.Callback{Values: request.Callback.Values},
		AuthenticationStartedAt: request.AuthenticationStartedAt,
	})
	if err != nil {
		return nil, mapExternalProviderError(err)
	}
	return a.provider.Assertion(assertion), nil
}

// mapExternalProviderError classifies a provider failure with identity's
// sentinel; an unclassified failure passes through unchanged.
func mapExternalProviderError(err error) error {
	switch {
	case errors.Is(err, externalauth.ErrAuthorizationDenied):
		return identity.ErrExternalAuthorizationDenied
	case errors.Is(err, externalauth.ErrAuthenticationRejected):
		return identity.ErrExternalAuthenticationRejected
	case errors.Is(err, externalauth.ErrInvalidResponse):
		return identity.ErrExternalAuthenticationInvalid
	case errors.Is(err, externalauth.ErrProviderUnavailable):
		return identity.ErrExternalAuthenticationUnavailable
	default:
		return err
	}
}
