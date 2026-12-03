// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package metrics

import (
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
)

func TestLiveScrapeListenerRetainsWorkingSocketOnRejectedConfig(t *testing.T) {
	cfg := config.Default().Metrics
	cfg.Enabled = false
	cfg.ListenAddress = "127.0.0.1:0"
	m, err := New(cfg, BuildInfo{}, Sources{})
	require.NoError(t, err)
	defer m.Close(t.Context())
	require.NoError(t, m.Start(t.Context()))
	cfg.Enabled = true
	require.NoError(t, m.Apply(t.Context(), cfg))
	addr := m.listener.Addr().String()
	status := func(token string) int {
		req, requestErr := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/metrics", nil)
		require.NoError(t, requestErr)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, sendErr := http.DefaultClient.Do(req)
		require.NoError(t, sendErr)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	require.Equal(t, 200, status(""))
	cfg.BearerToken = "replacement"
	require.NoError(t, m.Apply(t.Context(), cfg))
	require.Equal(t, 401, status(""))
	require.Equal(t, 200, status(cfg.BearerToken))
	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer occupied.Close()
	bad := cfg
	bad.ListenAddress = occupied.Addr().String()
	require.Error(t, m.Apply(t.Context(), bad))
	require.Equal(t, 200, status(cfg.BearerToken))
	cfg.Enabled = false
	require.NoError(t, m.Apply(t.Context(), cfg))
	_, err = (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	require.Error(t, err)
}
