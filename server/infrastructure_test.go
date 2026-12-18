// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/vfs"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/httpapi"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/platform"
	"github.com/sudosylabs/proctor/server/plugin"
	"github.com/sudosylabs/proctor/server/pluginhost"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

type releaseStore struct {
	store.Store
	events *[]string
}

func TestStartupInfrastructureLogsMigration(t *testing.T) {
	t.Parallel()

	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })
	var output logging.Buffer
	require.NoError(t, logger.Configure(logging.Config{
		MaxFieldBytes: 1024,
		Targets: []logging.Target{{
			Name: "test", Type: "console", Level: "info", Format: "json", Writer: &output,
		}},
	}))
	logStartupInfrastructure(config.Default(), logger, &sqlstore.MigrationResult{
		Applied:       2,
		SchemaVersion: 7,
	})
	for _, value := range []string{
		"database migrations complete",
		`"applied":2`,
		`"schema_version":7`,
	} {
		require.Contains(t, output.String(), value, "startup infrastructure log is missing")
	}
}

func (s releaseStore) Close() error {
	if s.events != nil {
		*s.events = append(*s.events, "store")
	}
	return nil
}

type releaseCache struct {
	platform.Cache
	events *[]string
}

func (c releaseCache) Close() error {
	if c.events != nil {
		*c.events = append(*c.events, "cache")
	}
	return nil
}

type releaseMailer struct {
	platform.Mailer
	events *[]string
}

func (m releaseMailer) Close() error {
	if m.events != nil {
		*m.events = append(*m.events, "mailer")
	}
	return nil
}

type releaseCluster struct {
	platform.Cluster
	events *[]string
}

func (c releaseCluster) NodeID() string                                       { return "release-node" }
func (c releaseCluster) RegisterHandler(cluster.Event, cluster.Handler) error { return nil }
func (c releaseCluster) Broadcast(context.Context, *cluster.Message) error    { return nil }

func (c releaseCluster) Stop(context.Context) error {
	if c.events != nil {
		*c.events = append(*c.events, "cluster")
	}
	return nil
}

type releaseVFS struct {
	vfs.FileSystem
	events *[]string
}

func (f releaseVFS) Close() error {
	if f.events != nil {
		*f.events = append(*f.events, "vfs")
	}
	return nil
}

func TestOwnedInfrastructureReleasesInReverseDependencyOrder(t *testing.T) {
	t.Parallel()

	events := []string{}
	owned := ownedInfrastructure{resources: platform.OwnedResources{
		Persistence: releaseStore{events: &events},
		Cache:       releaseCache{events: &events},
		Mailer:      releaseMailer{events: &events},
		VFS:         releaseVFS{events: &events},
		Cluster:     releaseCluster{events: &events},
	}}
	require.NoError(t, owned.release())
	want := []string{"cluster", "vfs", "mailer", "cache", "store"}
	require.Len(t, events, len(want), "release order")
	for index := range want {
		require.Equal(t, want[index], events[index], "release order = %v, want %v", events, want)
	}
}

func TestRootSelectsLocalDevelopmentInfrastructure(t *testing.T) {
	t.Parallel()

	settings := config.Default()
	settings.VFS.Local.Root = t.TempDir()
	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })

	cache, err := newCache(settings.Cache)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.Close() })
	require.NoError(t, cache.Ping(context.Background()))

	mailer, err := newMailer(settings.Mail)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mailer.Close() })
	require.False(t, mailer.Enabled(), "disabled mail configuration selected an enabled mailer")

	filesystem, err := newVFS(settings.VFS)
	require.NoError(t, err)
	_, err = filesystem.List(context.Background(), vfs.ListOptions{Limit: 1})
	require.NoError(t, err)

	cluster, err := newCluster(settings.Cluster, "test-node", "", false, logger, nil, "test", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cluster.Stop(context.Background()) })
	require.Equal(t, "test-node", cluster.NodeID(), "cluster node ID")

	plugins, _, err := pluginhost.ActivateBuiltin(context.Background(), settings, nil, logger, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = plugins.Close(context.Background()) })
	providers, err := newIdentityProviderRegistry()
	require.NoError(t, err)
	require.NoError(t, providers.Configure(settings.Authentication.External))
}

func TestRootSelectsConfiguredSMTPVFSAndIdentityAdapters(t *testing.T) {
	t.Parallel()

	settings := config.Default()

	settings.Mail.Enabled = true
	settings.Mail.Backend = "smtp"
	mailer, err := newMailer(settings.Mail)
	require.NoError(t, err)
	require.True(t, mailer.Enabled(), "enabled SMTP configuration selected a disabled mailer")

	settings.VFS.Backend = "s3"
	settings.VFS.S3.Endpoint = "s3.example.test"
	settings.VFS.S3.Bucket = "proctor"
	_, err = newVFS(settings.VFS)
	require.NoError(t, err)

	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })
	plugins, _, err := pluginhost.ActivateBuiltin(context.Background(), settings, nil, logger, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = plugins.Close(context.Background()) })
	providers, err := newIdentityProviderRegistry()
	require.NoError(t, err)
	external := settings.Authentication.External
	external.Providers = []config.ExternalAuthenticationProvider{
		{
			ID: "campus-cas", Type: "cas",
			DisplayName: "Campus CAS", Enabled: true,
			BaseURL: "https://cas.example.test/cas", ValidationPath: "/p3/serviceValidate", Timeout: config.Duration{Duration: 5 * time.Second}, MaxResponseBytes: 65536, Claims: config.ClaimMapping{Subject: "user"},
		},
		{
			ID: "campus-oidc", Type: "oidc",
			DisplayName: "Campus OIDC", Enabled: true,
			Issuer: "https://oidc.example.test", ClientID: "proctor", Scopes: []string{"openid"}, Timeout: config.Duration{Duration: 5 * time.Second}, MaxResponseBytes: 65536, Claims: config.ClaimMapping{Subject: "sub"},
			ClientSecret: "proctor-secret",
		},
	}
	require.NoError(t, providers.Configure(external))
	require.Len(t, providers.Descriptors(), 2)
}

func TestActivePluginSummariesListOnlyActivePlugins(t *testing.T) {
	t.Parallel()

	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })
	saved := savedPluginSettings{rows: []*model.PluginSettings{pluginSettingsRow(t, "archive", false)}}
	plugins, _, err := pluginhost.ActivateBuiltin(context.Background(), config.Default(), saved, logger, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = plugins.Close(context.Background()) })

	require.Equal(t, []httpapi.PluginSummary{
		{ID: "export.zip", Name: "Zip export"},
	}, pluginDirectory{host: plugins}.Active(), "sign-in protocols are core capabilities")
	require.False(t, pluginDirectory{host: plugins}.Degraded(), "a disabled plugin does not degrade readiness")
}

// failingPlugin fails to activate.
type failingPlugin struct{ id string }

func (p failingPlugin) Manifest() plugin.Manifest {
	return plugin.Manifest{ID: p.id, Name: "Failing " + p.id, EnabledByDefault: true}
}

func (failingPlugin) Activate(context.Context, plugin.Host) error { return errors.New("unreachable") }

func (failingPlugin) Deactivate(context.Context) error { return nil }

func TestAFailedPluginDegradesReadiness(t *testing.T) {
	t.Parallel()

	logger, err := logging.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = logger.Shutdown() })
	plugins, _, err := pluginhost.ActivateBuiltin(context.Background(), config.Default(), nil, logger, nil, []plugin.Plugin{
		failingPlugin{id: "broken"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = plugins.Close(context.Background()) })
	require.True(t, pluginDirectory{host: plugins}.Degraded(), "a failed plugin degrades readiness")
}

// pluginSettingsRow is a saved row turning plugin id on or off.
func pluginSettingsRow(t *testing.T, id model.PluginID, enabled bool) *model.PluginSettings {
	t.Helper()
	row, err := model.NewPluginSettings(id, model.PluginSettingsChange{Enabled: enabled, Settings: json.RawMessage(`{}`)}, time.Now())
	require.NoError(t, err)
	return row
}

// savedPluginSettings is a fixed list of saved plugin settings.
type savedPluginSettings struct {
	store.PluginSettingsStore
	rows []*model.PluginSettings
}

func (s savedPluginSettings) List(context.Context) ([]*model.PluginSettings, error) {
	return s.rows, nil
}
func (s savedPluginSettings) ChangeCount(context.Context) (int64, error) {
	return int64(len(s.rows)), nil
}

type listeningStore struct{ store.Store }

func (listeningStore) ListenJobs(context.Context, func(...model.JobType)) error { return nil }

// TestProvidedStoreThatListensWakesTheJobEngine pins that a provided store,
// not only one the node opens itself, carries job notifications; without
// them the engine waits for its backstop.
func TestProvidedStoreThatListensWakesTheJobEngine(t *testing.T) {
	t.Parallel()

	listening := &ownedInfrastructure{resources: platform.OwnedResources{Persistence: listeningStore{}}}
	require.NoError(t, listening.acquirePersistence(context.Background(), config.Config{}, ""))
	require.Equal(t, listeningStore{}, listening.jobNotifications)

	plain := &ownedInfrastructure{resources: platform.OwnedResources{Persistence: releaseStore{}}}
	require.NoError(t, plain.acquirePersistence(context.Background(), config.Config{}, ""))
	require.Nil(t, plain.jobNotifications)
}
