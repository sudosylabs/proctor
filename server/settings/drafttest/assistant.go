// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/sudosylabs/proctor/server/config"
)

// Assistant makes a single model-list request per provider without starting inference.
func Assistant(ctx context.Context, cfg config.Config) []Check {
	transport := &http.Transport{DialContext: dialChecked}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return testAssistant(ctx, client, cfg.Assistant)
}

func testAssistant(ctx context.Context, client *http.Client, settings config.Assistant) []Check {
	checks := []Check{{Code: "settings.check.validation", Passed: true}}
	for _, provider := range settings.Providers {
		checks = append(checks, Check{Code: "settings.check.assistant_provider", Passed: probeAssistantProvider(ctx, client, provider)})
	}
	return checks
}

func probeAssistantProvider(ctx context.Context, client *http.Client, provider config.AssistantProvider) bool {
	ctx, cancel := context.WithTimeout(ctx, provider.Timeout.Duration)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(provider.BaseURL, "/")+"/models", nil)
	if err != nil {
		return false
	}
	if provider.Kind == "anthropic" {
		req.Header.Set("anthropic-version", "2023-06-01")
		if provider.APIKey != "" {
			req.Header.Set("x-api-key", provider.APIKey)
		}
	} else if provider.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+provider.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, provider.MaxResponseBytes+1))
	var list struct{ Data []json.RawMessage }
	return err == nil && int64(len(body)) <= provider.MaxResponseBytes && json.Unmarshal(body, &list) == nil && list.Data != nil
}
