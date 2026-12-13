// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/store"
)

type draftTestTransport func(*http.Request) (*http.Response, error)

func (fn draftTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestIdentityDraftReadsBothProtocolEndpoints(t *testing.T) {
	cfg := config.Default()
	cas := config.ExternalAuthenticationProvider{Type: "cas", Enabled: true, BaseURL: "https://campus.test/cas", ValidationPath: "/validate", Timeout: config.Duration{Duration: time.Second}, MaxResponseBytes: 2048, Claims: config.ClaimMapping{Subject: "user"}}
	oidc := config.ExternalAuthenticationProvider{Type: "oidc", Enabled: true, Issuer: "https://sso.test", ClientID: "proctor", ClientSecret: "private-client-secret", Scopes: []string{"openid"}, Timeout: cas.Timeout, MaxResponseBytes: cas.MaxResponseBytes, Claims: config.ClaimMapping{Subject: "sub"}}
	cfg.Authentication.External.Providers = []config.ExternalAuthenticationProvider{cas, oidc}
	for _, valid := range []bool{true, false} {
		var seen []string
		client := &http.Client{Transport: draftTestTransport(func(r *http.Request) (*http.Response, error) {
			require.Empty(t, r.Header.Get("Authorization"))
			seen = append(seen, r.URL.Path)
			var body string
			switch r.URL.Path {
			case "/.well-known/openid-configuration":
				body = `{"issuer":"https://sso.test","jwks_uri":"https://keys.test/jwks"}`
			case "/jwks":
				body = `{"keys":[{"kty":"RSA"}]}`
				if !valid {
					body = `{"keys":[]}`
				}
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		})}
		checks := testIdentityProviders(t.Context(), client, cfg)
		require.Equal(t, []string{"/cas/login", "/cas/validate", "/.well-known/openid-configuration", "/jwks"}, seen)
		require.Equal(t, []Check{{Code: "settings.check.validation", Passed: true}, {Code: "settings.check.cas_login", Passed: true}, {Code: "settings.check.cas_validation", Passed: true}, {Code: "settings.check.oidc_discovery", Passed: true}, {Code: "settings.check.oidc_jwks", Passed: valid}}, checks)
	}
}

func TestAuthenticationDraftDecodesMFAKeys(t *testing.T) {
	cfg := config.Default()
	state := &store.MFAKeyState{}
	test := Authentication(func(context.Context) (*store.MFAKeyState, error) { return state, nil })
	cfg.Authentication.MFA.EncryptionKey = "invalid"
	require.Contains(t, test(t.Context(), cfg), Check{Code: "settings.check.mfa_keys"})
	cfg.Authentication.MFA.EncryptionKey = ""
	require.Contains(t, test(t.Context(), cfg), Check{Code: "settings.check.mfa_keys", Passed: true})
	state.Active = []store.MFASecretKeyUsage{{KeyID: strings.Repeat("a", 32), Credentials: 1}}
	require.Contains(t, test(t.Context(), cfg), Check{Code: "settings.check.mfa_keys"})
	state.Active = nil
	state.RequiredPrimaryKeyID = strings.Repeat("b", 32)
	require.Contains(t, test(t.Context(), cfg), Check{Code: "settings.check.mfa_keys"})
}
