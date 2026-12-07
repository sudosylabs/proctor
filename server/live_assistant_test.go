// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/config"
)

func TestAssistantReloadPublishesEnabledAndDisabledProviders(t *testing.T) {
	cfg := config.Default()
	runtime, err := config.NewRuntimeStore(cfg)
	require.NoError(t, err)
	defer runtime.Close()
	current := bindAssistantSettings(runtime, assistant.ProviderSettings{})
	require.Nil(t, current().Gateway)
	cfg.Assistant = config.Assistant{Enabled: true, Providers: []config.AssistantProvider{{Name: "campus", Kind: "openai_compatible", BaseURL: "https://first.example.edu/v1", Timeout: config.Duration{Duration: time.Second}, MaxResponseBytes: 2048}}}
	change, err := runtime.ApplyReload(cfg)
	require.NoError(t, err)
	require.Empty(t, change.RestartRequired)
	first := current()
	require.NotNil(t, first.Gateway)
	require.Equal(t, []assistant.Provider{{Name: "campus", DisplayName: "campus", Kind: "openai_compatible"}}, first.Providers,
		"a provider without a display name is shown by its name")
	_, lists := first.Gateway.(assistant.ModelLister)
	require.True(t, lists, "every configured gateway can list its models")
	cfg.Assistant.Enabled = false
	_, err = runtime.ApplyReload(cfg)
	require.NoError(t, err)
	require.Nil(t, current().Gateway)
	require.NotNil(t, first.Gateway)
}
