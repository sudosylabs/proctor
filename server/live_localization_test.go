// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/settings/drafttest"
)

func TestLocalizationReloadChangesNewFallbackAndPreservesLastWorkingLocale(t *testing.T) {
	catalogs := fstest.MapFS{
		"en.json": {Data: []byte(`[{"id":"notice","translation":"Ready"}]`)},
		"fr.json": {Data: []byte(`[{"id":"notice","translation":"Prêt"}]`)},
	}
	cfg := config.Default()
	localizer, err := localization.New(catalogs, cfg.Localization.DefaultLocale)
	require.NoError(t, err)
	runtime, err := config.NewRuntimeStore(cfg)
	require.NoError(t, err)
	defer runtime.Close()
	bindLocalizationSettings(runtime, localizer)
	prior, err := localizer.Resolve("", "notice", nil)
	require.NoError(t, err)
	cfg.Localization.DefaultLocale = "fr-CA"
	probe := drafttest.Localization(localizer.SupportsLocale)
	require.True(t, probe(t.Context(), cfg)[0].Passed)
	change, err := runtime.ApplyReload(cfg)
	require.NoError(t, err)
	require.Empty(t, change.RestartRequired)
	current, err := localizer.Resolve("", "notice", nil)
	require.NoError(t, err)
	require.Equal(t, "Prêt", current.Text)
	require.Equal(t, "Ready", prior.Text)
	cfg.Localization.DefaultLocale = "de"
	require.False(t, probe(t.Context(), cfg)[0].Passed)
	_, err = runtime.ApplyReload(cfg)
	require.Error(t, err)
	require.Equal(t, "fr-ca", localizer.DefaultLocale())
}
