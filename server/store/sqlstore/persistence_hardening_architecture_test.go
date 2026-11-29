// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDirectorySearchIndexesCoverEverySearchableCatalog(t *testing.T) {
	t.Parallel()

	baseline, err := os.ReadFile("../../migrations/postgres/000001_baseline.up.sql")
	require.NoError(t, err)
	source := string(baseline)
	for _, required := range []string{
		"CREATE EXTENSION IF NOT EXISTS pg_trgm;",
		"academic_units_directory_search_idx",
		"programmes_directory_search_idx",
		"programme_levels_directory_search_idx",
		"academic_periods_directory_search_idx",
		"classes_directory_search_idx",
		"users_directory_search_idx",
		"exam_drafts_title_search_idx",
	} {
		assert.Contains(t, source, required)
	}
}
