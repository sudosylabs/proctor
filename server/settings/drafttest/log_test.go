// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/config"
)

func TestLogDraftChecksCreateAndAppend(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.log")
	target := config.LogTarget{Type: "file", File: path}
	require.True(t, checkLogTarget(t.Context(), target))
	require.NoFileExists(t, path)
	require.NoError(t, os.WriteFile(path, []byte("existing entries"), 0600))
	require.True(t, checkLogTarget(t.Context(), target))
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "existing entries", string(content))
	target.File = dir
	require.False(t, checkLogTarget(t.Context(), target))
}
