//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewSeedsMissingConfigurationCategories(t *testing.T) {
	ctx := t.Context()
	environment := startupSettingsEnvironment(t, ctx)
	node, err := New(ctx, WithEnvironment(environment))
	require.NoError(t, err)
	require.NoError(t, node.Close())
	db := openSeededConfigurationDatabase(t, ctx, environment)
	before, err := db.Settings().ListCategories(ctx)
	require.NoError(t, err)
	keys, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	_, err = db.GetMaster().Exec(ctx, "DELETE FROM category_settings WHERE category IN ('Metrics', 'Tracing')")
	require.NoError(t, err)
	// Tracing models a category this database has never seen.
	_, err = db.GetMaster().Exec(ctx, "DELETE FROM revision_settings WHERE category = 'Tracing'")
	require.NoError(t, err)

	node, err = New(ctx, WithEnvironment(environment))
	require.NoError(t, err)
	require.NoError(t, node.Close())
	after, err := db.Settings().ListCategories(ctx)
	require.NoError(t, err)
	require.Len(t, after, len(before))
	for index, old := range before {
		got := after[index]
		require.Equal(t, old.Category, got.Category)
		if got.Category == "Tracing" || got.Category == "Metrics" {
			require.Equal(t, int64(1), got.Revision)
			require.JSONEq(t, string(old.Value), string(got.Value))
			history, historyErr := db.Settings().ListHistory(ctx, got.Category)
			require.NoError(t, historyErr)
			require.Len(t, history, 1)
			require.Equal(t, got.Revision, history[0].Revision)
			continue
		}
		require.Equal(t, old, got)
	}
	afterKeys, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	require.Equal(t, keys, afterKeys)
}
