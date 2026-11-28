// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server"
	"github.com/sudosylabs/proctor/server/internal/asyncapitest"
)

func TestEveryRegisteredWebSocketCommandIsDeclaredInAsyncAPI(t *testing.T) {
	t.Parallel()
	overrides, _, _, _ := newHookOverrides(t)
	node, err := server.NewForTesting(t.Context(), overrides)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, node.Server.Close()) })

	contract := asyncapitest.Load(t)
	const messagePrefix = "#/channels/websocket/messages/"
	var documented []string
	for _, raw := range contract.Document["operations"].(map[string]any) {
		operation := raw.(map[string]any)
		if operation["action"] != "receive" || operation["channel"].(map[string]any)["$ref"] != "#/channels/websocket" {
			continue
		}
		for _, rawMessage := range operation["messages"].([]any) {
			ref := rawMessage.(map[string]any)["$ref"].(string)
			name, found := strings.CutPrefix(ref, messagePrefix)
			require.True(t, found, "unexpected command message reference %q", ref)
			require.Contains(t, contract.Messages(), name)
			documented = append(documented, name)
		}
	}
	require.ElementsMatch(t, node.Server.WebSocketCommandNames(), documented)
}
