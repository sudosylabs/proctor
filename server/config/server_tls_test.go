// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServerTLSModesValidateCoherentDeploymentShapes(t *testing.T) {
	t.Parallel()

	static := Default()
	static.Authentication.Bootstrap.DevelopmentMode = false
	static.Server.PublicURL = "https://proctor.example.edu"
	static.Server.TLS.Mode = "static"
	static.Server.TLS.CertificateFile = "/etc/proctor/tls/certificate.pem"
	static.Server.TLS.PrivateKeyFile = "/etc/proctor/tls/private-key.pem"
	static.Server.TLS.ForwardHTTPToHTTPS = true
	static.Server.TLS.HTTPListenAddress = ":80"
	require.NoError(t, static.Validate())

	letsEncrypt := Default()
	letsEncrypt.Authentication.Bootstrap.DevelopmentMode = false
	letsEncrypt.Server.PublicURL = "https://proctor.example.edu"
	letsEncrypt.Server.TLS.Mode = "lets_encrypt"
	letsEncrypt.Server.TLS.LetsEncrypt.Email = "operator@example.edu"
	letsEncrypt.Server.TLS.LetsEncrypt.CacheDirectory = "/var/lib/proctor/acme"
	letsEncrypt.Server.TLS.LetsEncrypt.AcceptTermsOfService = true
	letsEncrypt.Server.TLS.ForwardHTTPToHTTPS = true
	letsEncrypt.Server.TLS.HTTPListenAddress = ":80"
	require.NoError(t, letsEncrypt.Validate())
}

func TestServerTLSValidationFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		configure func(*Config)
		fields    []string
	}{
		{
			name: "unknown mode",
			configure: func(cfg *Config) {
				cfg.Server.TLS.Mode = "automatic"
			},
			fields: []string{"server.tls.mode"},
		},
		{
			name: "static files are required",
			configure: func(cfg *Config) {
				cfg.Server.PublicURL = "https://proctor.example.edu"
				cfg.Server.TLS.Mode = "static"
			},
			fields: []string{"server.tls.certificate_file", "server.tls.private_key_file"},
		},
		{
			name: "built-in TLS requires HTTPS public URL",
			configure: func(cfg *Config) {
				cfg.Server.TLS.Mode = "static"
				cfg.Server.TLS.CertificateFile = "certificate.pem"
				cfg.Server.TLS.PrivateKeyFile = "private-key.pem"
			},
			fields: []string{"server.public_url"},
		},
		{
			name: "Let's Encrypt requires DNS and HTTP challenge listener",
			configure: func(cfg *Config) {
				cfg.Server.PublicURL = "https://127.0.0.1"
				cfg.Server.TLS.Mode = "lets_encrypt"
			},
			fields: []string{"server.public_url", "server.tls.forward_http_to_https"},
		},
		{
			name: "Let's Encrypt requires explicit terms acceptance",
			configure: func(cfg *Config) {
				cfg.Server.PublicURL = "https://proctor.example.edu"
				cfg.Server.TLS.Mode = "lets_encrypt"
				cfg.Server.TLS.LetsEncrypt.CacheDirectory = "/var/lib/proctor/acme"
				cfg.Server.TLS.ForwardHTTPToHTTPS = true
				cfg.Server.TLS.HTTPListenAddress = ":80"
			},
			fields: []string{"server.tls.lets_encrypt.accept_terms_of_service"},
		},
		{
			name: "Let's Encrypt is not cluster coordinated",
			configure: func(cfg *Config) {
				cfg.Server.PublicURL = "https://proctor.example.edu"
				cfg.Server.TLS.Mode = "lets_encrypt"
				cfg.Server.TLS.ForwardHTTPToHTTPS = true
				cfg.Cluster.Backend = "memberlist"
				cfg.Cluster.Memberlist.EncryptionKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
				cfg.Cache.Backend = "redis"
				cfg.VFS.Backend = "s3"
				cfg.VFS.S3.Endpoint = "127.0.0.1:9000"
				cfg.VFS.S3.Bucket = "proctor"
			},
			fields: []string{"server.tls.mode"},
		},
		{
			name: "forwarding requires built-in TLS",
			configure: func(cfg *Config) {
				cfg.Server.TLS.ForwardHTTPToHTTPS = true
			},
			fields: []string{"server.tls.forward_http_to_https"},
		},
		{
			name: "forwarding cannot reuse HTTPS listener",
			configure: func(cfg *Config) {
				cfg.Server.PublicURL = "https://localhost:8065"
				cfg.Server.TLS.Mode = "static"
				cfg.Server.TLS.CertificateFile = "certificate.pem"
				cfg.Server.TLS.PrivateKeyFile = "private-key.pem"
				cfg.Server.TLS.ForwardHTTPToHTTPS = true
				cfg.Server.TLS.HTTPListenAddress = cfg.Server.ListenAddress
			},
			fields: []string{"server.tls.http_listen_address"},
		},
		{
			name: "forwarding requires a stable port",
			configure: func(cfg *Config) {
				cfg.Server.PublicURL = "https://localhost:8065"
				cfg.Server.TLS.Mode = ServerTLSModeStatic
				cfg.Server.TLS.CertificateFile = "certificate.pem"
				cfg.Server.TLS.PrivateKeyFile = "private-key.pem"
				cfg.Server.TLS.ForwardHTTPToHTTPS = true
				cfg.Server.TLS.HTTPListenAddress = ":0"
			},
			fields: []string{"server.tls.http_listen_address"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			test.configure(&cfg)
			err := cfg.Validate()
			require.Error(t, err, "Validate() succeeded")
			for _, field := range test.fields {
				require.Contains(t, err.Error(), field+":", "Validate() error = %v, want field %s", err, field)
			}
		})
	}
}

func TestLetsEncryptHostnameValidationAndCanonicalization(t *testing.T) {
	t.Parallel()

	valid := Default().Server
	valid.PublicURL = "https://PROCTOR.Example.EDU.:443"
	require.Equal(t, "proctor.example.edu", valid.LetsEncryptHostname())
	valid.PublicURL = "https://xn--bcher-kva.example"
	require.Equal(t, "xn--bcher-kva.example", valid.LetsEncryptHostname())

	invalidHostnames := []string{
		"localhost",
		"127.0.0.1",
		"single-label",
		"bad..example.edu",
		"-bad.example.edu",
		"bad-.example.edu",
		"bad_name.example.edu",
		strings.Repeat("a", 64) + ".example.edu",
		strings.Repeat("a.", 126) + "example.edu",
		"éxample.edu",
		"xn--a.example.edu",
		"xn--.example.edu",
	}
	for _, hostname := range invalidHostnames {
		hostname := hostname
		t.Run(hostname, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			cfg.Server.PublicURL = "https://" + hostname
			cfg.Server.TLS.Mode = ServerTLSModeLetsEncrypt
			cfg.Server.TLS.ForwardHTTPToHTTPS = true
			err := cfg.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), "server.public_url:")
		})
	}
}

func TestPublicURLRequiresHTTPSOutsideLoopback(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		url   string
		valid bool
	}{
		{"http://proctor.example.edu", false},
		{"http://192.168.10.2:8065", false},
		{"https://proctor.example.edu", true},
		{"http://localhost:8065", true},
		{"http://127.0.0.1:8065", true},
		{"http://[::1]:8065", true},
	} {
		t.Run(tt.url, func(t *testing.T) {
			cfg := Default()
			cfg.Authentication.Bootstrap.DevelopmentMode = false
			cfg.Server.PublicURL = tt.url
			err := cfg.Validate()
			if tt.valid {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "server.public_url")
			}
		})
	}
}
