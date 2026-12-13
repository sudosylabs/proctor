// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package builtin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/platform/externalauth"
)

func TestDefinitionsCoverEveryConfiguredProtocol(t *testing.T) {
	t.Parallel()
	factories := Factories()
	_, err := externalauth.NewRegistry(factories...)
	require.NoError(t, err)
	var names []string
	for _, factory := range factories {
		names = append(names, factory.Name)
		settings := config.ExternalAuthenticationProvider{Type: factory.Name}
		_, err = factory.Build(settings)
		require.Error(t, err)
		checks := CheckProvider(settings, func(string, bool) ([]byte, bool) {
			t.Fatal("invalid provider reached the network")
			return nil, false
		})
		require.NotEmpty(t, checks)
		for _, check := range checks {
			require.False(t, check.Passed)
		}
	}
	require.Equal(t, config.ExternalProtocolNames(), names)
}

func TestDiscoveryNeverFollowsUntrustedOrMismatchedMetadata(t *testing.T) {
	t.Parallel()
	p := config.ExternalAuthenticationProvider{
		Type: config.ExternalProtocolOIDC, Issuer: "https://issuer.example.test", ClientID: "proctor",
		ClientSecret: "private", Scopes: []string{"openid"}, Timeout: config.Duration{Duration: time.Second},
		MaxResponseBytes: 2048, Claims: config.ClaimMapping{Subject: "sub"},
	}
	for _, document := range []string{
		`{"issuer":"https://other.example.test","jwks_uri":"https://keys.example.test/jwks"}`,
		`{"issuer":"https://issuer.example.test","jwks_uri":"http://keys.example.test/jwks"}`,
		`{"issuer":"https://issuer.example.test","jwks_uri":"https://user@keys.example.test/jwks"}`,
	} {
		calls := 0
		checks := CheckProvider(p, func(address string, redirect bool) ([]byte, bool) {
			calls++
			require.Equal(t, p.Issuer+"/.well-known/openid-configuration", address)
			require.False(t, redirect)
			return []byte(document), true
		})
		require.Equal(t, 1, calls)
		require.Equal(t, []Check{{Code: "settings.check.oidc_discovery"}, {Code: "settings.check.oidc_jwks"}}, checks)
	}
}
