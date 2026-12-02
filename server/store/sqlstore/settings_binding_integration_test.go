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

func TestSettingsProviderBindingSurvivesJSONBNumericNormalization(t *testing.T) {
	db := openTestStore(t)
	sealer, _, err := newSettingsSeed(t).WrappingKey.NewDataKey(model.NewID())
	require.NoError(t, err)
	cfg := config.Default()
	cfg.Authentication.External.Providers = []config.ExternalAuthenticationProvider{{
		ID: "campus", Type: "oidc",
		Settings: json.RawMessage(`{"MaxAge":1e3,"Exact":[9007199254740993,1.25e-2]}`),
		Secrets:  json.RawMessage(`{"ClientSecret":"test-secret"}`),
	}}
	raw, err := sealer.SealCategory("Authentication", cfg)
	require.NoError(t, err)
	var stored json.RawMessage
	require.NoError(t, db.GetMaster().Get(t.Context(), &stored, "SELECT ?::jsonb", string(raw)))
	require.Contains(t, string(stored), `"MaxAge": 1000`)
	require.NoError(t, sealer.OpenCategory("Authentication", stored, &cfg))
	require.JSONEq(t, `{"ClientSecret":"test-secret"}`, string(cfg.Authentication.External.Providers[0].Secrets))

	moved := bytes.Replace(stored, []byte("9007199254740993"), []byte("9007199254740992"), 1)
	require.Error(t, sealer.OpenCategory("Authentication", moved, &cfg), "adjacent integers must remain distinct destinations")
}
