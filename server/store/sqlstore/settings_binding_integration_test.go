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
