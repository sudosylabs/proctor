// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package pluginhost

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/sudosylabs/proctor/server/plugin"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// changingPluginSettings is saved plugin settings a test changes, counting
// reads so a test can see whether a check listed them.
type changingPluginSettings struct {
	store.PluginSettingsStore
	mu    sync.Mutex
	rows  []*model.PluginSettings
	count int64
	lists int
}

func (s *changingPluginSettings) save(rows ...*model.PluginSettings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = rows
	s.count++
}

func (s *changingPluginSettings) List(context.Context) ([]*model.PluginSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists++
	return s.rows, nil
}

func (s *changingPluginSettings) ChangeCount(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count, nil
}

func newTestLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })
	return logger
}

func activePluginIDs(host *Host) []string {
	var ids []string
	for _, status := range host.Statuses() {
		if status.State == StateActive {
			ids = append(ids, status.ID)
		}
	}
	return ids
}

func TestPluginReconcilerAppliesSavedChangesOnlyWhenTheyChange(t *testing.T) {
	t.Parallel()

	logger := newTestLogger(t)
	saved := &changingPluginSettings{}
	plugins, count, err := ActivateBuiltin(context.Background(), config.Default(), saved, logger, nil, []plugin.Plugin{idPlugin{id: "sample"}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = plugins.Close(context.Background()) })
	require.Equal(t, []string{"export.zip", "sample"}, activePluginIDs(plugins))

	reconciler := NewReconciler(saved, plugins, config.Default(), logger, count)
	reconciler.check(context.Background())
	require.Equal(t, 1, saved.lists, "an unchanged count reads nothing beyond startup")

	saved.save(pluginSettingsRow(t, "sample", false))
	reconciler.check(context.Background())
	require.Equal(t, []string{"export.zip"}, activePluginIDs(plugins), "the saved change applies")
	require.Equal(t, 2, saved.lists)

	reconciler.check(context.Background())
	require.Equal(t, 2, saved.lists, "the same count is not read again")
}

func TestPluginReconcilerRunsUntilClosedAndChecksWhenTriggered(t *testing.T) {
	t.Parallel()

	logger := newTestLogger(t)
	saved := &changingPluginSettings{}
	plugins, count, err := ActivateBuiltin(context.Background(), config.Default(), saved, logger, nil, []plugin.Plugin{idPlugin{id: "sample"}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = plugins.Close(context.Background()) })
	reconciler := NewReconciler(saved, plugins, config.Default(), logger, count)
	reconciler.interval = time.Hour
	require.NoError(t, reconciler.Start(context.Background()))

	saved.save(pluginSettingsRow(t, "sample", false))
	reconciler.Trigger()
	require.Eventually(t, func() bool {
		return len(activePluginIDs(plugins)) == 1
	}, 5*time.Second, 10*time.Millisecond, "a trigger checks at once")

	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, reconciler.Close(stop))
	require.NoError(t, reconciler.Close(stop), "closing twice is harmless")
}

// pluginSettingsRow is a saved row turning plugin id on or off.
func pluginSettingsRow(t *testing.T, id model.PluginID, enabled bool) *model.PluginSettings {
	t.Helper()
	row, err := model.NewPluginSettings(id, model.PluginSettingsChange{Enabled: enabled, Settings: json.RawMessage(`{}`)}, time.Now())
	require.NoError(t, err)
	return row
}
