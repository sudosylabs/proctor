// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"net/url"
	"time"
)

type Server struct {
	ListenAddress string `json:"ListenAddress"`
	PublicURL     string `json:"PublicURL"`
	// DocumentationURL is the documentation site's origin; problem details link
	// to <DocumentationURL>/problems/<code>. Empty sends type "about:blank".
	DocumentationURL  string    `json:"DocumentationURL"`
	WebappDirectory   string    `json:"WebappDirectory"`
	TLS               ServerTLS `json:"TLS"`
	ReadHeaderTimeout Duration  `json:"ReadHeaderTimeout" help:"-"`
	ReadTimeout       Duration  `json:"ReadTimeout"`
	WriteTimeout      Duration  `json:"WriteTimeout"`
	IdleTimeout       Duration  `json:"IdleTimeout" help:"-"`
	ShutdownTimeout   Duration  `json:"ShutdownTimeout"`
	MaxHeaderBytes    int       `json:"MaxHeaderBytes"`
	MaxBodyBytes      int64     `json:"MaxBodyBytes"`
	// TrustedProxies are the IPs or CIDR prefixes whose X-Forwarded-For and
	// X-Request-ID headers are believed. Empty trusts no proxy.
	TrustedProxies []string `json:"TrustedProxies"`
}

func defaultServer() Server {
	return Server{
		ListenAddress:   "127.0.0.1:8065",
		PublicURL:       "http://localhost:8065",
		WebappDirectory: "./webapp/dist",
		TLS: ServerTLS{
			Mode:                          ServerTLSModeDisabled,
			HTTPListenAddress:             "127.0.0.1:8080",
			StrictTransportSecurityMaxAge: Duration{Duration: 365 * 24 * time.Hour},
			LetsEncrypt:                   ServerLetsEncrypt{},
		},
		ReadHeaderTimeout: Duration{Duration: 10 * time.Second},
		ReadTimeout:       Duration{Duration: 30 * time.Second},
		WriteTimeout:      Duration{Duration: 30 * time.Second},
		IdleTimeout:       Duration{Duration: 2 * time.Minute},
		ShutdownTimeout:   Duration{Duration: 15 * time.Second},
		MaxHeaderBytes:    1 << 20,
		MaxBodyBytes:      1 << 20,
		TrustedProxies:    []string{},
	}
}

func validateDocumentationURL(raw string, add func(string, message)) {
	if raw == "" {
		return
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		add("server.documentation_url", problem("optional_absolute_url"))
		return
	}
	if parsed.User != nil {
		add("server.documentation_url", problem("url_credentials"))
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		add("server.documentation_url", problem("url_query"))
	}
}

func validatePublicURL(raw string, add func(string, message)) {
	parsed, err := url.Parse(raw)
	if err != nil {
		add("server.public_url", problem("absolute_url"))
		return
	}
	if parsed.Scheme != "https" && (parsed.Scheme != "http" || !isLoopbackPublicURL(raw)) {
		add("server.public_url", problem("url_https_outside_loopback"))
	}
	if parsed.Host == "" {
		add("server.public_url", problem("url_host_required"))
	}
	if parsed.User != nil {
		add("server.public_url", problem("url_credentials"))
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		add("server.public_url", problem("url_query"))
	}
	if parsed.Path != "" && parsed.Path != "/" {
		add("server.public_url", problem("url_path"))
	}
}

func validateServerLimits(server Server, add func(string, message)) {
	durations := []struct {
		field string
		value time.Duration
	}{
		{"server.read_header_timeout", server.ReadHeaderTimeout.Duration},
		{"server.read_timeout", server.ReadTimeout.Duration},
		{"server.write_timeout", server.WriteTimeout.Duration},
		{"server.idle_timeout", server.IdleTimeout.Duration},
		{"server.shutdown_timeout", server.ShutdownTimeout.Duration},
	}
	for _, item := range durations {
		if item.value <= 0 {
			add(item.field, problem("positive"))
		}
	}
	if server.MaxHeaderBytes < 1024 || server.MaxHeaderBytes > 16<<20 {
		add("server.max_header_bytes", between("1024", "16777216"))
	}
	if server.MaxBodyBytes < 1024 || server.MaxBodyBytes > 100<<20 {
		add("server.max_body_bytes", between("1024", "104857600"))
	}
	if _, err := ParseTrustedProxies(server.TrustedProxies); err != nil {
		add("server.trusted_proxies", problem("trusted_proxies"))
	}
}
