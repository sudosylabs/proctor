//go:build integration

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
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/internal/testdb"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

type stoppableNotifications struct {
	db       *sqlstore.SQLStore
	lifetime context.Context
	finished chan struct{}
}

func (n stoppableNotifications) ListenSettings(parent context.Context, wake func()) error {
	defer close(n.finished)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(n.lifetime, cancel)
	defer stop()
	return n.db.ListenSettings(ctx, wake)
}

func migrateTemplate(dataSource string) error {
	db, err := sqlstore.New(context.Background(), sqlstore.BootstrapSettings(dataSource))
	if err != nil {
		return err
	}
	_, err = db.ApplyPendingMigrations(context.Background())
	return errors.Join(err, db.Close())
}

func TestSettingsWatcherAppliesNotificationsAndKeepsPolling(t *testing.T) {
	ctx := t.Context()
	// The seed fixes the database to one settings key, so each run needs its
	// own database.
	dataSource := testdb.Isolated(t, migrateTemplate)
	open := func() *sqlstore.SQLStore {
		t.Helper()
		db, err := sqlstore.New(ctx, sqlstore.BootstrapSettings(dataSource))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	writer, reader := open(), open()
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	_, err = writer.Settings().Seed(ctx, &store.SettingsSeed{WrappingKey: key, OSUser: "test-operator"})
	require.NoError(t, err)
	sealer, err := OpenDataKey(ctx, reader.Settings(), key)
	require.NoError(t, err)
	snapshot, err := Load(ctx, reader.Settings(), sealer)
	require.NoError(t, err)
	running, err := config.NewRuntimeStore(snapshot.Config)
	require.NoError(t, err)

	id := model.NewID()
	_, err = reader.ServingNodeLease().Upsert(ctx, &store.ServingNodeLeaseClaim{NodeID: id, LeaseID: model.NewID(), Lifetime: time.Minute})
	require.NoError(t, err)
	finished := make(chan struct{})
	listener, stopListener := context.WithCancel(ctx)
	defer stopListener()
	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })
	var output logging.Buffer
	require.NoError(t, logger.Configure(logging.Config{
		MaxFieldBytes: 1024,
		Targets: []logging.Target{{
			Name: "test", Type: "console", Level: "error", Format: "json", Writer: &output,
		}},
	}))
	watcher := NewWatcher(reader.Settings(), sealer, running, stoppableNotifications{reader, listener, finished}, logger,
		store.SettingsNode{NodeID: id, Hostname: "test"}, nil, snapshot)
	require.NoError(t, watcher.Start(ctx))
	t.Cleanup(func() { _ = watcher.Close() })
	applied := func(category string) string {
		var revision string
		if readErr := reader.GetMaster().Get(ctx, &revision, `SELECT applied_revisions ->> ? FROM node_settings WHERE node_id = ?`, category, id); readErr != nil {
			t.Log(readErr)
		}
		return revision
	}
	save := func(category config.Category, expected int64, cfg config.Config) {
		t.Helper()
		value, sealErr := sealer.SealCategory(category, cfg)
		require.NoError(t, sealErr)
		current, loadErr := Load(ctx, writer.Settings(), sealer)
		require.NoError(t, loadErr)
		_, saveErr := writer.Settings().Save(ctx, &store.SettingsSave{Category: string(category), ExpectedRevision: expected, ExpectedRevisions: current.Current,
			Value: value, Author: store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: "test-operator"}})
		require.NoError(t, saveErr)
	}

	candidate := snapshot.Config.Clone()
	candidate.Log.Targets[0].Level = "debug"
	save("Log", 1, candidate)
	require.Eventually(t, func() bool {
		return running.Get().Log.Targets[0].Level == "debug" && applied("Log") == "2"
	}, time.Second, 15*time.Millisecond)

	candidate.Server.ListenAddress = "127.0.0.1:8123"
	save("Server", 1, candidate)
	require.Eventually(t, func() bool {
		var pending bool
		readErr := reader.GetMaster().Get(ctx, &pending, `SELECT 'Server' = ANY(restart_pending) FROM node_settings WHERE node_id = ?`, id)
		return readErr == nil && pending
	}, time.Second, 15*time.Millisecond)
	require.Equal(t, snapshot.Config.Server.ListenAddress, running.Get().Server.ListenAddress)
	require.Equal(t, "1", applied("Server"))

	candidate.Log.MaxFieldBytes = -1
	save("Log", 2, candidate)
	require.Eventually(t, func() bool {
		return strings.Contains(output.String(), "configuration revision failed validation")
	}, 3*time.Second, 15*time.Millisecond)
	require.Contains(t, output.String(), `"category":"Log"`)
	require.Contains(t, output.String(), `"current_revision":3`)
	require.Contains(t, output.String(), `"applied_revision":2`)
	require.Equal(t, snapshot.Config.Log.MaxFieldBytes, running.Get().Log.MaxFieldBytes)
	require.Equal(t, "2", applied("Log"))

	stopListener()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("notification listener did not stop")
	}

	// Start a watcher on a fresh startup snapshot without a listener to prove
	// that a restarted node and the poll backstop also use stored revisions.
	require.NoError(t, watcher.Close())
	restarted, err := Load(ctx, reader.Settings(), sealer)
	require.NoError(t, err)
	running, err = config.NewRuntimeStore(restarted.Config)
	require.NoError(t, err)
	reload := NewWatcher(reader.Settings(), sealer, running, nil, logger, store.SettingsNode{NodeID: id, Hostname: "test"}, nil, restarted)
	reload.pollInterval = 60 * time.Millisecond
	require.NoError(t, reload.Start(ctx))
	t.Cleanup(func() { _ = reload.Close() })
	require.Equal(t, "2", applied("Log"), "polling watcher should start with the newest valid revision")
	candidate.Log = restarted.Config.Clone().Log
	candidate.Log.Targets[0].Level = "warn"
	listenerID := running.AddCategoryListener("Log", func(_, _ config.Config) error { return errors.New("private fixture") })
	save("Log", 3, candidate)
	require.Eventually(t, func() bool {
		nodes, listErr := reader.Settings().ListNodes(ctx)
		return listErr == nil && len(nodes) == 1 && nodes[0].ApplyErrors["Log"] == "settings.apply_failed" && nodes[0].AppliedRevisions["Log"] == 2
	}, 10*time.Second, 15*time.Millisecond)
	running.RemoveListener(listenerID)
	require.Eventually(t, func() bool { return applied("Log") == "4" && running.Get().Log.Targets[0].Level == "warn" },
		10*time.Second, 15*time.Millisecond)
}
