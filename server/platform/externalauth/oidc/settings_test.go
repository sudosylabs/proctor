// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package oidc

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettingsAndSecretsValidation(t *testing.T) {
	t.Parallel()

	valid := testSettings("https://sso.example.edu/cas/oidc")
	_, err := valid.build()
	require.NoError(t, err)

	for name, test := range map[string]struct {
		change func(*testProvider)
		want   []string
	}{
		"subject other than sub and no openid scope": {func(p *testProvider) {
			p.Claims.Subject = "uid"
			p.Scopes = []string{"profile"}
		}, []string{"Claims.Subject: must be sub for an oidc provider", "Scopes: must include openid"}},
		"issuer with a trailing slash":  {func(p *testProvider) { p.Issuer = "https://sso.example.edu/" }, []string{"Issuer: must not contain a query, fragment, or trailing slash"}},
		"public HTTP issuer":            {func(p *testProvider) { p.Issuer = "http://sso.example.edu" }, []string{"Issuer: must be an HTTPS URL"}},
		"no client":                     {func(p *testProvider) { p.ClientID = "" }, []string{"ClientID"}},
		"no client secret":              {func(p *testProvider) { p.ClientSecret = "" }, []string{"ClientSecret"}},
		"repeated scope":                {func(p *testProvider) { p.Scopes = []string{"openid", "openid"} }, []string{"Scopes[1]: must be unique"}},
		"no username to provision from": {func(p *testProvider) { p.Claims.Username = "" }, []string{"Claims.Username: is required when AutoProvision is enabled"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider := valid
			provider.Scopes = append([]string(nil), valid.Scopes...)
			test.change(&provider)
			_, buildErr := provider.build()
			require.Error(t, buildErr)
			for _, want := range test.want {
				require.Contains(t, buildErr.Error(), want)
			}
			require.NotContains(t, buildErr.Error(), valid.ClientSecret, "a settings error exposed the client secret")
		})
	}

}
