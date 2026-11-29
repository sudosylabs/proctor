// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestActionKeysDetectCatalogDrift(t *testing.T) {
	t.Parallel()

	require.NoError(t, checkActionKeys("catalog", []string{"first", "second"}, []string{"second", "first"}))
	err := checkActionKeys("catalog", []string{"first", "second"}, []string{"first", "first", "old"})
	require.ErrorContains(t, err, "missing: [second]")
	require.ErrorContains(t, err, "unexpected: [old]")
	require.ErrorContains(t, err, "duplicate: [first]")
}
