// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"crypto/tls"
	"net"
	"net/url"

	"github.com/sudosylabs/proctor/server/config"
)

func canBind(ctx context.Context, address string) bool {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return false
	}
	return listener.Close() == nil
}

// Metrics tests the listener on the answering node, accounting for its own socket.
func Metrics(serving func(string) bool) Tester {
	return func(ctx context.Context, cfg config.Config) []Check {
		addr := cfg.Metrics.ListenAddress
		ok := serving != nil && serving(addr) || canBind(ctx, addr)
		return []Check{{Code: "settings.check.metrics_listener", Passed: ok}}
	}
}

// Tracing connects to the proposed collector without exporting a span or sending headers.
func Tracing(ctx context.Context, cfg config.Config) []Check {
	u, err := url.Parse(cfg.Tracing.EndpointURL)
	ok := err == nil && probeCollector(ctx, u)
	return []Check{{Code: "settings.check.tracing_connection", Passed: ok}}
}

func probeCollector(ctx context.Context, u *url.URL) bool {
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	conn, err := dialChecked(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return false
	}
	defer conn.Close()
	if u.Scheme == "https" {
		return tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}).HandshakeContext(ctx) == nil
	}
	return u.Scheme == "http"
}
