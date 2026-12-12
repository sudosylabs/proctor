// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/platform/externalauth/builtin"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

// dialChecked preserves the HTTP hostname for TLS while connecting only to approved numeric addresses.
func dialChecked(ctx context.Context, network, address string) (net.Conn, error) {
	endpoints, err := Resolve(ctx, address)
	if err != nil {
		return nil, err
	}
	var dial net.Dialer
	for _, endpoint := range endpoints {
		conn, err := dial.DialContext(ctx, network, endpoint)
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("connection failed")
}

// Authentication tests identity providers and compares the MFA key ring
// with current durable usage. Save repeats the key check under the write lock.
func Authentication(inspect func(context.Context) (*store.MFAKeyState, error)) Tester {
	return func(ctx context.Context, cfg config.Config) []Check {
		transport := &http.Transport{DialContext: dialChecked}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		checks := testIdentityProviders(ctx, client, cfg)
		keys, err := secretseal.NewMFASealer(cfg.Authentication.MFA)
		check := Check{Code: "settings.check.mfa_keys"}
		if err == nil && inspect != nil {
			state, inspectErr := inspect(ctx)
			check.Passed = inspectErr == nil && state.CoveredBy(keys.HasKey)
		}
		return append(checks, check)
	}
}

func testIdentityProviders(ctx context.Context, client *http.Client, cfg config.Config) []Check {
	checks := Validation(ctx, cfg)
	for _, p := range cfg.Authentication.External.Providers {
		if !p.Enabled {
			continue
		}
		probe := func(address string, allowRedirect bool) ([]byte, bool) {
			return probeIdentityEndpoint(ctx, client, address, p.MaxResponseBytes, p.Timeout.Duration, allowRedirect)
		}
		for _, result := range builtin.CheckProvider(p, probe) {
			checks = append(checks, Check{Code: result.Code, Passed: result.Passed})
		}
	}
	return checks
}

func probeIdentityEndpoint(ctx context.Context, client *http.Client, address string, limit int64, timeout time.Duration, allowRedirect bool) ([]byte, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, false
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer response.Body.Close()
	if allowRedirect && response.StatusCode >= 300 && response.StatusCode < 400 && response.Header.Get("Location") != "" {
		return nil, true
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	return data, err == nil && int64(len(data)) <= limit
}
