// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCheckReadiness(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	require.NoError(t, checkReadiness(server.URL, time.Second, "", ""))
}

func TestCheckReadinessRejectsRedirects(t *testing.T) {
	t.Parallel()

	destination := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	server := httptest.NewServer(http.RedirectHandler(destination.URL, http.StatusPermanentRedirect))
	defer server.Close()
	err := checkReadiness(server.URL, time.Second, "", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "308")
}

func TestCheckReadinessSupportsPrivateTLSIdentity(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	certificate, err := x509.ParseCertificate(server.Certificate().Raw)
	require.NoError(t, err)
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})
	caFile := filepath.Join(t.TempDir(), "issuer.pem")
	require.NoError(t, os.WriteFile(caFile, certificatePEM, 0o600))
	require.NoError(t, checkReadiness(server.URL, time.Second, "example.com", caFile))
}

func TestComposeTLSHealthcheckReachesReadiness(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("../../../deploy/compose/compose.yaml")
	require.NoError(t, err)
	var command []string
	for line := range strings.SplitSeq(string(source), "\n") {
		example, ok := strings.CutPrefix(strings.TrimSpace(line), "# test: ")
		if ok {
			require.NoError(t, json.Unmarshal([]byte(example), &command))
			break
		}
	}
	require.GreaterOrEqual(t, len(command), 2, "Compose must provide a TLS healthcheck command")
	require.Equal(t, []string{"CMD", "/opt/proctor/proctor-healthcheck"}, command[:2])
	flags := flag.NewFlagSet("compose TLS healthcheck", flag.ContinueOnError)
	probe := flags.String("url", "", "")
	serverName := flags.String("server-name", "", "")
	caFile := flags.String("ca-file", "", "")
	require.NoError(t, flags.Parse(command[2:]))
	require.Equal(t, "https://127.0.0.1:8065/health/ready", *probe)
	require.NotEmpty(t, *serverName)
	require.NotEmpty(t, *caFile)

	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/health/ready" {
			http.NotFound(writer, request)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	issuer := filepath.Join(t.TempDir(), filepath.Base(*caFile))
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	require.NoError(t, os.WriteFile(issuer, certificate, 0o600))
	// The TLS fixture listens on an ephemeral port.
	require.NoError(t, checkReadiness(server.URL+"/health/ready", time.Second, *serverName, issuer))
}

func TestCertificatePoolRejectsInvalidPEM(t *testing.T) {
	t.Parallel()

	caFile := filepath.Join(t.TempDir(), "issuer.pem")
	require.NoError(t, os.WriteFile(caFile, []byte("not a certificate"), 0o600))
	_, err := certificatePool(caFile)
	require.Error(t, err, "expected invalid certificate authority to fail")
}
