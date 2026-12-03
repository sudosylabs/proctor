//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
)

func TestSettingsProviderBindingSurvivesJSONBAndRequiresSameIssuer(t *testing.T) {
	db := openTestStore(t)
	sealer, _, err := newSettingsSeed(t).WrappingKey.NewDataKey(model.NewID())
	require.NoError(t, err)
	cfg := config.Default()
	cfg.Authentication.External.Providers = []config.ExternalAuthenticationProvider{{
		ID: "campus", Type: "oidc",
		Issuer: "https://first.example.edu", ClientSecret: "test-secret",
	}}
	raw, err := sealer.SealCategory("Authentication", cfg)
	require.NoError(t, err)
	var stored json.RawMessage
	require.NoError(t, db.GetMaster().Get(t.Context(), &stored, "SELECT ?::jsonb", string(raw)))
	require.NoError(t, sealer.OpenCategory("Authentication", stored, &cfg))
	require.Equal(t, "test-secret", cfg.Authentication.External.Providers[0].ClientSecret)

	moved := bytes.Replace(stored, []byte("first.example.edu"), []byte("second.example.edu"), 1)
	require.Error(t, sealer.OpenCategory("Authentication", moved, &cfg), "a changed issuer must require a new secret")
}

func TestDatabaseDraftReadsPostgresCapacity(t *testing.T) {
	db := openTestStore(t)
	capacity, err := db.Settings().DatabaseCapacity(t.Context())
	require.NoError(t, err)
	var expected int64
	require.NoError(t, db.GetMaster().Get(t.Context(), &expected, `SELECT current_setting('max_connections')::bigint`))
	require.Equal(t, expected, capacity.Maximum)
	var reserved int64
	require.NoError(t, db.GetMaster().Get(t.Context(), &reserved, `SELECT sum(setting::bigint) FROM pg_settings WHERE name IN ('superuser_reserved_connections','reserved_connections')`))
	require.Equal(t, reserved, capacity.Reserved)
	require.Equal(t, int64(1), capacity.Nodes, "the answering node needs a connection pool")
}
