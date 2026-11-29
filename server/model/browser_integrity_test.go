// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBrowserFlagEvidenceCountBoundary(t *testing.T) {
	t.Parallel()
	require.True(t, ValidBrowserFlagEvidenceCount(BrowserFlagEvidenceLimit))
	require.False(t, ValidBrowserFlagEvidenceCount(BrowserFlagEvidenceLimit+1))
}
