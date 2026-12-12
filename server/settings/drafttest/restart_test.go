// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/store"
)

func TestServerDraftBindsAndChecksThePublicHostname(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	identity := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(identity.PrivateKey)
	require.NoError(t, err)
	cfg := config.Default()
	cfg.Server.ListenAddress = server.Listener.Addr().String()
	cfg.Server.TLS.Mode = config.ServerTLSModeStatic
	cfg.Server.TLS.CertificatePEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: identity.Certificate[0]}))
	cfg.Server.TLS.PrivateKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
	cfg.Server.PublicURL = server.URL
	checks := Server(nil)(t.Context(), cfg)
	require.False(t, checks[0].Passed)
	require.True(t, checks[1].Passed)
	require.True(t, checks[2].Passed)
	checks = Server(func() config.Config { return cfg })(t.Context(), cfg)
	require.True(t, checks[0].Passed)
	cfg.Server.PublicURL = "https://different.example.edu"
	require.False(t, Server(nil)(t.Context(), cfg)[2].Passed)
	cfg.Server.TLS.PrivateKeyPEM = "invalid"
	require.False(t, Server(nil)(t.Context(), cfg)[1].Passed)
}

func TestDatabaseDraftReservesRecoveryConnection(t *testing.T) {
	cfg := config.Default()
	cfg.Database.MaxOpenConnections = 47
	cfg.Database.ControlConnections = 4
	reserved := int64(0)
	probe := Database(func(context.Context) (store.DatabaseCapacity, error) {
		return store.DatabaseCapacity{Nodes: 2, Maximum: 100, Reserved: reserved}, nil
	})
	require.False(t, probe(t.Context(), cfg)[0].Passed)
	cfg.Database.MaxOpenConnections = 43
	require.True(t, probe(t.Context(), cfg)[0].Passed)
	reserved = 2
	require.False(t, probe(t.Context(), cfg)[0].Passed)
	reserved = 0
	cfg.Database.MaxOpenConnections = 44
	require.False(t, probe(t.Context(), cfg)[0].Passed)
}

func TestClusterDraftChecksUDPAndKeys(t *testing.T) {
	socket, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer socket.Close()
	cfg := config.Default()
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.BindAddress = socket.LocalAddr().String()
	cfg.Cluster.Memberlist.EncryptionKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	checks := Cluster(nil)(t.Context(), cfg)
	require.True(t, checks[0].Passed)
	require.False(t, checks[1].Passed)
	cfg.Cluster.Memberlist.BindAddress = "127.0.0.1:0"
	cfg.Cluster.Memberlist.EncryptionKey = "bad"
	checks = Cluster(nil)(t.Context(), cfg)
	require.False(t, checks[0].Passed)
	require.True(t, checks[1].Passed)
}

func TestClusterDraftRejectsHostnameEvenOnAnOwnedListener(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.BindAddress = "localhost:7946"
	cfg.Cluster.Memberlist.AllowPublicBind = true
	checks := Cluster(func() config.Config { return cfg })(t.Context(), cfg)
	require.False(t, checks[1].Passed)
}

func TestLocalDraftRemovesOnlyItsProbe(t *testing.T) {
	cfg := config.Default()
	cfg.VFS.Backend = "local"
	cfg.VFS.Local.Root = t.TempDir()
	require.True(t, FileStorage(t.Context(), cfg)[0].Passed)
	files, err := os.ReadDir(cfg.VFS.Local.Root)
	require.NoError(t, err)
	require.Empty(t, files)
	cfg.VFS.Local.Root += "/missing"
	require.False(t, FileStorage(t.Context(), cfg)[0].Passed)
}
