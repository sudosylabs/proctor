// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
)

func TestBrowserRequestPolicyPreservesProviderGETAndConfiguredOrigin(t *testing.T) {
	t.Parallel()
	policy, err := newBrowserRequestPolicy("https://Proctor.example:443/")
	require.NoError(t, err)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://internal-node/api/v1/auth/login", nil)
	request.Header.Set("Origin", "https://proctor.example")
	require.True(t, policy.allows(request), "canonical configured public origin rejected behind an internal proxy address")
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		request := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/auth/providers/campus/callback?code=example", nil)
		request.Header.Set("Origin", "https://identity.example")
		request.Header.Set("Sec-Fetch-Site", "cross-site")
		require.True(t, policy.allows(request), "safe provider/navigation method %s rejected", method)
	}
}

func TestRequireJSONMediaTypeBoundsTheSupportedGrammar(t *testing.T) {
	for _, header := range []string{"application/json", "Application/JSON; charset=UTF-8", `application/json ; Charset = "utf-8"`} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		request.Header.Set("Content-Type", header)
		require.NoError(t, RequireJSONMediaType(request))
	}
	for _, header := range []string{
		"application/json; unexpected=value", "application/json; charset=utf-16",
		"application/json; charset=utf-8; charset=utf-8", strings.Repeat(" ", 128) + "application/json",
		"text/plain",
	} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		request.Header.Set("Content-Type", header)
		require.Error(t, RequireJSONMediaType(request))
	}
}

func TestAuthenticationRateLimitCarriesTheRetryDelay(t *testing.T) {
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/login", nil)
	response := httptest.NewRecorder()
	WriteError(response, request, apperror.New("authentication.rate_limited").WithRetryAfter(1500*time.Millisecond))
	require.Equal(t, http.StatusTooManyRequests, response.Code)
	require.Equal(t, "2", response.Header().Get("Retry-After"))
}
