// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package runtime

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/internal/autocert"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type emptyCertificateStore struct {
	store.SettingsStore
	writeErr error
}

func (s emptyCertificateStore) GetCertificate(context.Context, string) ([]byte, error) {
	return nil, store.NewErrNotFound("certificate_settings", "")
}

func (s emptyCertificateStore) PutCertificate(context.Context, *store.SettingsCertificate) error {
	return s.writeErr
}

func TestCertificateCacheMissStartsIssuance(t *testing.T) {
	t.Parallel()
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	// Stop at the first account-key write, before the manager contacts a CA.
	writeErr := errors.New("stop at the generated account key")
	manager := &autocert.Manager{Prompt: autocert.AcceptTOS, Cache: NewCertificateCache(emptyCertificateStore{writeErr: writeErr}, sealer)}
	t.Cleanup(func() { _ = manager.Close() })
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	clientDone := make(chan error, 1)
	go func() {
		clientDone <- tls.Client(client, &tls.Config{ServerName: "proctor.example.org", MinVersion: tls.VersionTLS13}).HandshakeContext(ctx)
	}()
	serverErr := tls.Server(server, manager.TLSConfig()).HandshakeContext(ctx)
	require.Error(t, <-clientDone)
	require.ErrorIs(t, serverErr, writeErr)
}
