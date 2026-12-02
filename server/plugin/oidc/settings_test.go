// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package oidc

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettingsAndSecretsAreThePluginsToCheck(t *testing.T) {
	t.Parallel()

	valid := testSettings("https://sso.example.edu/cas/oidc")
	_, err := valid.build()
	require.NoError(t, err)

	for name, test := range map[string]struct {
		change func(*testProvider)
		want   []string
	}{
		"subject other than sub and no openid scope": {func(p *testProvider) {
			p.Settings.Claims.Subject = "uid"
			p.Settings.Scopes = []string{"profile"}
		}, []string{"Settings.Claims.Subject: must be sub for an oidc provider", "Settings.Scopes: must include openid"}},
		"issuer with a trailing slash":  {func(p *testProvider) { p.Settings.Issuer = "https://sso.example.edu/" }, []string{"Settings.Issuer: must not contain a query, fragment, or trailing slash"}},
		"public HTTP issuer":            {func(p *testProvider) { p.Settings.Issuer = "http://sso.example.edu" }, []string{"Settings.Issuer: must be an HTTPS URL"}},
		"no client":                     {func(p *testProvider) { p.Settings.ClientID = "" }, []string{"Settings.ClientID"}},
		"no client secret":              {func(p *testProvider) { p.Secrets.ClientSecret = "" }, []string{"Secrets.ClientSecret"}},
		"repeated scope":                {func(p *testProvider) { p.Settings.Scopes = []string{"openid", "openid"} }, []string{"Settings.Scopes[1]: must be unique"}},
		"no username to provision from": {func(p *testProvider) { p.Settings.Claims.Username = "" }, []string{"Settings.Claims.Username: is required when AutoProvision is enabled"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider := valid
			provider.Settings.Scopes = append([]string(nil), valid.Settings.Scopes...)
			test.change(&provider)
			_, buildErr := provider.build()
			require.Error(t, buildErr)
			for _, want := range test.want {
				require.Contains(t, buildErr.Error(), want)
			}
			require.NotContains(t, err.Error(), valid.Secrets.ClientSecret, "a settings error exposed the client secret")
		})
	}

	definition := valid.definition()
	definition.Secrets = json.RawMessage(`{"ClientSecret":"proctor-secret","Extra":"proctor-secret"}`)
	_, err = New(definition)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "proctor-secret", "a secrets decoding error exposed the secret")

	definition = valid.definition()
	definition.Settings = json.RawMessage(`{"Issuer":"https://sso.example.edu","ClientSecret":"x"}`)
	_, err = New(definition)
	require.ErrorContains(t, err, `unknown field "ClientSecret"`, "the client secret belongs in Secrets")
}
