// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
)

func TestTelemetryDraftUsesThisNodesListenerAndCollectorTransport(t *testing.T) {
	cfg := config.Default()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	address := srv.Listener.Addr().String()
	cfg.Metrics.ListenAddress = address
	require.False(t, Metrics(nil)(t.Context(), cfg)[0].Passed)
	require.True(t, Metrics(func(addr string) bool { return addr == address })(t.Context(), cfg)[0].Passed)
	cfg.Tracing.EndpointURL = srv.URL
	require.True(t, Tracing(t.Context(), cfg)[0].Passed)
	cfg.Tracing.EndpointURL = "https://" + address
	require.False(t, Tracing(t.Context(), cfg)[0].Passed)
	cfg.Metrics.ListenAddress = net.JoinHostPort("127.0.0.1", "0")
	require.True(t, Metrics(nil)(t.Context(), cfg)[0].Passed)
}
