// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestExternalAuthenticationProviderCountIsBounded(t *testing.T) {
	cfg := Default()
	for index := range 64 {
		cfg.Authentication.External.Providers = append(
			cfg.Authentication.External.Providers,
			validTestProvider(fmt.Sprintf("provider-%02d", index)),
		)
	}
	require.NoError(t, cfg.Validate())

	tooMany := cfg.Clone()
	tooMany.Authentication.External.Providers = append(
		tooMany.Authentication.External.Providers,
		validTestProvider("provider-64"),
	)
	require.Len(t, cfg.Authentication.External.Providers, 64, "Clone() exposed the provider list")
	err := tooMany.Validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "authentication.external.providers: at_most_items map[Maximum:64]")
}

func validTestProvider(id string) ExternalAuthenticationProvider {
	return ExternalAuthenticationProvider{
		ID: id, Type: "cas", DisplayName: id, Enabled: true,
		BaseURL: "http://127.0.0.1:8080/cas", ValidationPath: "/validate", Timeout: Duration{Duration: time.Second}, MaxResponseBytes: 2048, Claims: ClaimMapping{Subject: "user"},
	}
}

func TestExternalAuthenticationTypedConfiguration(t *testing.T) {
	cfg := Default()
	provider := validTestProvider("campus-oidc")
	provider.Type = "oidc"
	provider.Issuer = "https://issuer.example.edu"
	provider.ClientSecret = "sensitive-secret"
	provider.Scopes = []string{"openid"}
	cfg.Authentication.External.Providers = []ExternalAuthenticationProvider{provider}
	cloned := cfg.Clone()
	cloned.Authentication.External.Providers[0].Scopes[0] = "changed"
	require.Equal(t, "openid", cfg.Authentication.External.Providers[0].Scopes[0])
	require.Equal(t, "[redacted]", cfg.Redacted().Authentication.External.Providers[0].ClientSecret)
	require.Equal(t, "sensitive-secret", cfg.Authentication.External.Providers[0].ClientSecret)
	for name, test := range map[string]struct {
		change func(*ExternalAuthenticationProvider)
		field  string
	}{
		"type":         {func(p *ExternalAuthenticationProvider) { p.Type = "Not A Plugin" }, "providers[0].type"},
		"display name": {func(p *ExternalAuthenticationProvider) { p.DisplayName = "" }, "providers[0].display_name"},
		"id":           {func(p *ExternalAuthenticationProvider) { p.ID = "Campus" }, "providers[0].id"},
	} {
		t.Run(name, func(t *testing.T) {
			broken := cfg.Clone()
			test.change(&broken.Authentication.External.Providers[0])
			err := broken.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), "authentication.external."+test.field)
		})
	}
}

func TestExternalProtocolValidationAndSettingChoicesAgree(t *testing.T) {
	t.Parallel()
	require.Equal(t, ExternalProtocolNames(), settingDefinitions["Authentication.External.Providers[].Type"].Limits.AllowedValues)
	provider := validTestProvider("campus")
	require.NoError(t, provider.ValidateProtocol(ExternalProtocolCAS))
	require.Error(t, provider.ValidateProtocol(ExternalProtocolOIDC))
	provider.ClientSecret = "synthetic"
	require.Error(t, provider.ValidateProtocol(ExternalProtocolCAS))
	provider.Enabled = false
	cfg := Default()
	cfg.Authentication.External.Providers = []ExternalAuthenticationProvider{provider}
	require.ErrorContains(t, cfg.Validate(), "providers[0].client_secret")
	cfg.Authentication.External.Providers[0].Type = "unknown"
	require.ErrorContains(t, cfg.Validate(), "providers[0].type")
	cfg.Authentication.External.Providers[0].Type = ExternalProtocolOIDC
	require.NoError(t, cfg.Validate(), "disabled adapters can retain an incomplete draft")
}
