// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package externalauth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
)

func fakeFactory(name string) Factory {
	return Factory{Name: name, Build: func(config.ExternalAuthenticationProvider) (IdentityProvider, error) { return fakeProvider{}, nil }}
}

func TestRegistryKeepsLastCompleteConfiguration(t *testing.T) {
	registry, err := NewRegistry(fakeFactory("cas"))
	require.NoError(t, err)
	original := config.ExternalAuthentication{Providers: []config.ExternalAuthenticationProvider{{ID: "first", Type: "cas", Enabled: true}}}
	require.NoError(t, registry.Configure(original))
	updated := original
	updated.Providers = append(updated.Providers, config.ExternalAuthenticationProvider{ID: "second", Type: "unknown", Enabled: true})
	require.Error(t, registry.Configure(updated))
	_, ok := registry.Provider("first")
	require.True(t, ok)
	require.Len(t, registry.Descriptors(), 1)
}

type fakeProvider struct{}

func (fakeProvider) State(Callback) (string, error) {
	return model.NewCredentialToken(), nil
}

func (fakeProvider) Begin(
	context.Context,
	BeginRequest,
) (BeginResponse, error) {
	return BeginResponse{RedirectURL: "https://example.test"}, nil
}

func (fakeProvider) Complete(
	context.Context,
	CompleteRequest,
) (Assertion, error) {
	return Assertion{}, ErrAuthenticationRejected
}
