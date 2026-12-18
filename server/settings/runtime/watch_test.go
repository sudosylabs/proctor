// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package runtime

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type watcherStore struct {
	keys []store.SettingsKeyCopy
	store.SettingsStore
	rows map[string][]store.SettingsCategory
}

func (s watcherStore) ListKeys(context.Context) ([]store.SettingsKeyCopy, error) { return s.keys, nil }

func (s watcherStore) ListCategories(context.Context) ([]store.SettingsCategory, error) {
	out := make([]store.SettingsCategory, 0, len(s.rows))
	for _, revisions := range s.rows {
		out = append(out, revisions[len(revisions)-1])
	}
	return out, nil
}

func (watcherStore) ListHistory(context.Context, string) ([]store.SettingsHistory, error) {
	return nil, errors.New("fallback must not read the entire revision history")
}

func (s watcherStore) PreviousRevision(_ context.Context, category string, before int64) (store.SettingsRevision, error) {
	rows := s.rows[category]
	for index := len(rows) - 1; index >= 0; index-- {
		row := rows[index]
		if row.Revision < before {
			return store.SettingsRevision{
				SettingsHistory: store.SettingsHistory{Category: category, Revision: row.Revision},
				Value:           row.Value,
			}, nil
		}
	}
	return store.SettingsRevision{}, store.NewErrNotFound("settings_revision", "")
}

func (watcherStore) UpsertNode(context.Context, *store.SettingsNode) error { return nil }
func (watcherStore) DeleteForgottenNodes(context.Context) error            { return nil }

func newWatcherFixture(t *testing.T) (*Watcher, func(config.Category, config.Config)) {
	t.Helper()
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	copyID := model.NewID()
	sealer, envelope, err := key.NewDataKey(copyID)
	require.NoError(t, err)
	persistence := watcherStore{rows: make(map[string][]store.SettingsCategory), keys: []store.SettingsKeyCopy{{KeyID: copyID, DataKeyID: sealer.DataKeyID(), SettingsKeyID: key.ID(), Primary: true, Envelope: envelope}}}
	save := func(category config.Category, cfg config.Config) {
		t.Helper()
		value, sealErr := sealer.SealCategory(category, cfg)
		require.NoError(t, sealErr)
		name := string(category)
		revision := int64(len(persistence.rows[name])) + 1
		persistence.rows[name] = append(persistence.rows[name], store.SettingsCategory{Category: name, Revision: revision, Value: value})
	}
	for _, category := range config.Categories() {
		save(category, config.Default())
	}
	initial, err := Load(t.Context(), persistence, sealer)
	require.NoError(t, err)
	running, err := config.NewRuntimeStore(initial.Config)
	require.NoError(t, err)
	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })
	return NewWatcher(persistence, sealer, running, nil, logger, store.SettingsNode{}, nil, initial), save
}

func TestWatcherAppliesValidRevisionBehindRejectedHead(t *testing.T) {
	t.Parallel()
	watcher, save := newWatcherFixture(t)
	cfg := config.Default()
	cfg.Log.Targets[0].Level = "debug"
	save("Log", cfg)
	cfg.Log.MaxFieldBytes = -1
	save("Log", cfg)

	require.NoError(t, watcher.refresh(t.Context()))
	require.Equal(t, "debug", watcher.configuration.Get().Log.Targets[0].Level)
	require.Equal(t, int64(2), watcher.node.AppliedRevisions["Log"])
}

func TestWatcherRechecksRevisionWhenItsDependencyChanges(t *testing.T) {
	t.Parallel()
	watcher, save := newWatcherFixture(t)
	cfg := config.Default()
	cfg.Metrics.Enabled = true
	cfg.Metrics.ListenAddress = cfg.Server.ListenAddress
	save("Metrics", cfg)
	require.NoError(t, watcher.refresh(t.Context()))
	require.False(t, watcher.configuration.GetPersisted().Metrics.Enabled)

	// Metrics can take the address only once a restart moves the server off
	// it, so they wait for that restart too, and nothing failed.
	cfg.Server.ListenAddress = "127.0.0.1:8123"
	save("Server", cfg)
	require.NoError(t, watcher.refresh(t.Context()))
	require.False(t, watcher.configuration.Get().Metrics.Enabled)
	require.Equal(t, []string{"Server", "Metrics"}, watcher.node.RestartPending)
	require.Empty(t, watcher.node.ApplyErrors)
	require.Equal(t, int64(1), watcher.node.AppliedRevisions["Metrics"])

	// A live change of another category still applies on this node.
	cfg.Log.Targets[0].Level = "debug"
	save("Log", cfg)
	require.NoError(t, watcher.refresh(t.Context()))
	require.Equal(t, "debug", watcher.configuration.Get().Log.Targets[0].Level)
	require.Empty(t, watcher.node.ApplyErrors)

	// Once the restart frees the old server listener, both revisions work together.
	fresh, err := Load(t.Context(), watcher.persistence, watcher.sealer)
	require.NoError(t, err)
	require.True(t, fresh.Config.Metrics.Enabled)
	require.Equal(t, cfg.Server.ListenAddress, fresh.Config.Server.ListenAddress)
	require.Empty(t, fresh.Fallbacks)
}

func TestWatcherReportsAndRetriesFailedApply(t *testing.T) {
	watcher, save := newWatcherFixture(t)
	cfg := config.Default()
	cfg.Log.Targets[0].Level = "debug"
	save("Log", cfg)
	cfg.Authentication.RecentAuthenticationTTL.Duration = 3 * time.Minute
	save("Authentication", cfg)
	reject := true
	watcher.configuration.AddCategoryListener("Log", func(_, _ config.Config) error {
		if reject {
			return errors.New("private listener detail")
		}
		return nil
	})
	require.NoError(t, watcher.refresh(t.Context()))
	require.Equal(t, 3*time.Minute, watcher.configuration.Get().Authentication.RecentAuthenticationTTL.Duration)
	require.Equal(t, int64(2), watcher.node.AppliedRevisions["Authentication"])
	require.NotEqual(t, "debug", watcher.configuration.Get().Log.Targets[0].Level)
	require.Equal(t, int64(1), watcher.node.AppliedRevisions["Log"])
	require.Equal(t, map[string]string{"Log": "settings.apply_failed"}, watcher.node.ApplyErrors)
	reject = false
	require.NoError(t, watcher.refresh(t.Context()))
	require.Equal(t, "debug", watcher.configuration.Get().Log.Targets[0].Level)
	require.Equal(t, int64(2), watcher.node.AppliedRevisions["Log"])
	require.Empty(t, watcher.node.ApplyErrors)
}

type duplicateHostnameStore struct {
	store.SettingsStore
}

func (duplicateHostnameStore) UpsertNode(_ context.Context, node *store.SettingsNode) error {
	return fmt.Errorf("another running node uses hostname %q: %w", node.Hostname,
		store.NewErrConflict("node_settings", "node_settings_hostname", nil))
}

func TestWatcherStartReturnsDuplicateHostnameError(t *testing.T) {
	t.Parallel()
	watcher, _ := newWatcherFixture(t)
	watcher.persistence = duplicateHostnameStore{watcher.persistence}
	watcher.node.Hostname = "server-a"

	err := watcher.Start(t.Context())
	require.ErrorContains(t, err, `another running node uses hostname "server-a"`)
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "node_settings_hostname", conflict.Constraint)
}
