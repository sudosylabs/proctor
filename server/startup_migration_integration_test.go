//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/operator"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

func TestNewAutomaticallyMigratesAnEmptyDatabase(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	environment := startupSettingsEnvironment(t, ctx)
	before, err := operator.MigrateStatus(ctx, environment.Database)
	require.NoError(t, err)
	require.Zero(t, before.DatabaseVersion)
	require.Positive(t, before.PendingMigrations)

	t.Setenv("PROCTOR_DATABASE", environment.Database)
	t.Setenv("PROCTOR_SETTINGS_KEY", environment.SettingsKey)
	// The supervisor hears that startup is migrating, and stops hearing it
	// once the migration is over.
	var told atomic.Int32
	node, err := New(ctx, WithMigratingNotifier(func(context.Context) error {
		told.Add(1)
		return nil
	}))
	require.NoError(t, err)
	require.Positive(t, told.Load(), "the supervisor was not told of the migration")
	toldDuringStartup := told.Load()
	node.components.settings.listenAddress = "127.0.0.1:0"
	stop := runSettingsNode(t, node)
	database := openSeededConfigurationDatabase(t, ctx, environment)
	firstID := activeSettingsNodeID(t, database)

	second, err := New(ctx)
	require.NoError(t, err)
	blocked := second.Run(ctx)
	require.ErrorContains(t, blocked, "another node holds a live serving lease until")
	require.ErrorContains(t, blocked, "a cluster needs S3")
	stop()
	require.Equal(t, toldDuringStartup, told.Load(), "the supervisor was told of a migration after it ended")

	_, err = database.Settings().Save(ctx, &store.SettingsSave{
		Category: "Log", ExpectedRevision: 1, ExpectedRevisions: initialSettingsRevisions(), Value: json.RawMessage(`{"MaxFieldBytes":-1}`),
		Author: store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: "test-operator"},
	})
	require.NoError(t, err)
	restarted, err := New(ctx)
	require.NoError(t, err)
	restarted.components.settings.listenAddress = "127.0.0.1:0"
	stopRestarted := runSettingsNode(t, restarted)
	require.NotEqual(t, firstID, activeSettingsNodeID(t, database))
	var applied string
	require.NoError(t, database.GetMaster().Get(ctx, &applied, `SELECT applied_revisions ->> 'Log' FROM node_settings`))
	require.Equal(t, "1", applied)
	stopRestarted()

	wrong, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	environment.SettingsKey = wrong
	_, err = New(ctx, WithEnvironment(environment))
	require.ErrorIs(t, err, settings.ErrSettingsKeyMismatch)
	require.NotContains(t, err.Error(), wrong)

	after, err := operator.MigrateStatus(ctx, environment.Database)
	require.NoError(t, err)
	require.Equal(t, after.ServerVersion, after.DatabaseVersion)
	require.Zero(t, after.PendingMigrations)
}

func TestNodeServesStaticTLSFromStoredSettings(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	environment := startupSettingsEnvironment(t, ctx)
	node, err := New(ctx, WithEnvironment(environment))
	require.NoError(t, err)
	require.NoError(t, node.Close())
	database := openSeededConfigurationDatabase(t, ctx, environment)
	key, err := settings.NewSettingsKey(environment.SettingsKey)
	require.NoError(t, err)
	sealer, err := runtime.OpenDataKey(ctx, database.Settings(), key)
	require.NoError(t, err)

	certificate, privateKey := testCertificatePEM(t)
	cfg := config.Default()
	cfg.Server.PublicURL = "https://proctor.example.edu"
	cfg.Server.ListenAddress = "127.0.0.1:0"
	cfg.Server.TLS.Mode = config.ServerTLSModeStatic
	cfg.Server.TLS.CertificatePEM = certificate
	cfg.Server.TLS.PrivateKeyPEM = privateKey
	value, err := sealer.SealCategory("Server", cfg)
	require.NoError(t, err)
	require.NotContains(t, string(value), "BEGIN PRIVATE KEY")
	_, err = database.Settings().Save(ctx, &store.SettingsSave{Category: "Server", ExpectedRevision: 1, ExpectedRevisions: initialSettingsRevisions(), Value: value,
		Author: store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: "test-operator"}})
	require.NoError(t, err)

	tlsNode, err := New(ctx, WithEnvironment(environment))
	require.NoError(t, err)
	var address string
	tlsNode.components.listen = func(network, bind string) (net.Listener, error) {
		listener, listenErr := (&net.ListenConfig{}).Listen(ctx, network, bind)
		if listenErr == nil {
			address = listener.Addr().String()
		}
		return listener, listenErr
	}
	stop := runSettingsNode(t, tlsNode)
	defer stop()
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM([]byte(certificate)))
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "proctor.example.edu", MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/health/ready", nil)
	require.NoError(t, err)
	response, err := client.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
}

func startupSettingsEnvironment(t *testing.T, ctx context.Context) config.Environment {
	t.Helper()
	t.Chdir(t.TempDir())
	createStartupMigrationWebapp(t)
	key, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	return config.Environment{Database: newStartupMigrationDatabase(t, ctx), SettingsKey: key}
}

func openSeededConfigurationDatabase(t *testing.T, ctx context.Context, environment config.Environment) *sqlstore.SQLStore {
	t.Helper()
	db, err := sqlstore.New(ctx, sqlstore.BootstrapSettings(environment.Database))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	rows, err := db.Settings().ListCategories(ctx)
	require.NoError(t, err)
	require.Len(t, rows, len(config.Categories()))
	return db
}

func activeSettingsNodeID(t *testing.T, database *sqlstore.SQLStore) string {
	t.Helper()
	var ids []string
	require.NoError(t, database.GetMaster().Select(t.Context(), &ids, `SELECT node_id FROM node_settings`))
	require.Len(t, ids, 1)
	return ids[0]
}

func runSettingsNode(t *testing.T, node *Server) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	node.readyNotifier = func(context.Context) error { close(ready); return nil }
	result := make(chan error, 1)
	go func() { result <- node.Run(ctx) }()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("node stopped before readiness: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("node did not become ready")
	}
	return func() {
		cancel()
		require.NoError(t, <-result)
	}
}

func createStartupMigrationWebapp(t *testing.T) {
	t.Helper()
	directory := config.Default().Server.WebappDirectory
	require.NoError(t, os.MkdirAll(directory, 0o700))
	build := app.CurrentBuildInfo()
	manifest, err := json.Marshal(struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
	}{Version: build.Version, Commit: build.Commit})
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(directory, "webapp-build.json"), manifest, 0o600)
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(directory, "index.html"), []byte("<!doctype html><title>Proctor</title>"), 0o600)
	require.NoError(t, err)
}

func newStartupMigrationDatabase(t *testing.T, ctx context.Context) string {
	t.Helper()

	dataSource := os.Getenv("PROCTOR_TEST_DATABASE_URL")
	require.NotEmpty(t, dataSource, "PROCTOR_TEST_DATABASE_URL is required for integration tests")
	parsed, err := url.Parse(dataSource)
	require.NoError(t, err)
	name := fmt.Sprintf("proctor_startup_%d", time.Now().UnixNano())
	admin, err := sql.Open("postgres", dataSource)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	require.NoError(t, admin.PingContext(ctx))
	_, err = admin.ExecContext(ctx, "CREATE DATABASE "+pq.QuoteIdentifier(name))
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.ExecContext(
			cleanupCtx,
			"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1",
			name,
		)
		_, err := admin.ExecContext(cleanupCtx, "DROP DATABASE "+pq.QuoteIdentifier(name))
		assert.NoError(t, err)
	})
	parsed.Path = "/" + name
	return parsed.String()
}

func initialSettingsRevisions() map[string]int64 {
	revisions := make(map[string]int64)
	for _, category := range config.Categories() {
		revisions[string(category)] = 1
	}
	return revisions
}
