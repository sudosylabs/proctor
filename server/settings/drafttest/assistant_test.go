// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/config"
)

func TestAssistantDraftChecksEveryProviderWithItsOwnCredential(t *testing.T) {
	var calls int
	client := &http.Client{Transport: draftTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "/v1/models", r.URL.Path)
		status := http.StatusOK
		switch r.URL.Host {
		case "first.test":
			require.Equal(t, "Bearer one", r.Header.Get("Authorization"))
			require.Empty(t, r.Header.Get("x-api-key"))
		case "second.test":
			require.Equal(t, "two", r.Header.Get("x-api-key"))
			require.Empty(t, r.Header.Get("Authorization"))
			status = http.StatusUnauthorized
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
	})}
	p := config.AssistantProvider{Kind: "openai_responses", BaseURL: "https://first.test/v1", APIKey: "one", Timeout: config.Duration{Duration: time.Second}, MaxResponseBytes: 2048}
	q := p
	q.Kind = "anthropic"
	q.APIKey = "two"
	q.BaseURL = "https://second.test/v1"
	result := testAssistant(t.Context(), client, config.Assistant{Providers: []config.AssistantProvider{p, q}})
	require.Equal(t, 2, calls)
	require.Equal(t, []Check{{Code: "settings.check.validation", Passed: true}, {Code: "settings.check.assistant_provider", Passed: true}, {Code: "settings.check.assistant_provider", Passed: false}}, result)
}
