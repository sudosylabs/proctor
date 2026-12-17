// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStoreLoadsDefaultsAndReturnsClones(t *testing.T) {
	t.Parallel()

	store, err := NewStore(context.Background(), NewMemoryStore(nil))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	got := store.Get()
	require.Equal(t, Default(), got, "Get()")
	got.Log.Targets[0].Level = "error"
	got.Cache.Redis.Addresses[0] = "mutated:6379"
	got.Authentication.MFA.DecryptionKeys = []string{"mutated"}
	require.Equal(t, "info", store.Get().Log.Targets[0].Level, "Get exposed mutable store state")
	require.NotEqual(t, "mutated:6379", store.Get().Cache.Redis.Addresses[0], "Get exposed mutable cache address state")
	require.Empty(t, store.Get().Authentication.MFA.DecryptionKeys, "Get exposed mutable MFA decryption keys")
}

func TestStoreSetPersistsAndNotifies(t *testing.T) {
	t.Parallel()

	backing := NewMemoryStore(nil)
	store, err := NewStore(context.Background(), backing)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var notifiedOld Config
	var notifiedCurrent Config
	listenerID := store.AddListener(func(old, current Config) error {
		notifiedOld = old
		notifiedCurrent = current
		return nil
	})
	candidate := store.Get()
	candidate.Authentication.Bootstrap.DevelopmentMode = false
	candidate.Server.PublicURL = "https://proctor.example.edu"
	old, current, err := store.Set(context.Background(), candidate)
	require.NoError(t, err)

	require.NotEqual(t, current.Server.PublicURL, old.Server.PublicURL, "Set did not return distinct old and current values")
	require.Equal(t, old.Server.PublicURL, notifiedOld.Server.PublicURL, "listener received old")
	require.Equal(t, current.Server.PublicURL, notifiedCurrent.Server.PublicURL, "listener received old")
	store.RemoveListener(listenerID)

	data, err := backing.Load(context.Background())
	require.NoError(t, err)
	require.Contains(t, string(data), "https://proctor.example.edu", "persisted configuration")
}

func TestSetFailuresDoNotPublishPartialState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		candidate func(*Config)
		failSave  bool
	}{
		{
			name:      "candidate validation",
			candidate: func(candidate *Config) { candidate.Server.ReadTimeout.Duration = 0 },
		},
		{
			name:     "backing save",
			failSave: true,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			initialData, err := json.Marshal(Default())
			require.NoError(t, err)
			memory := NewMemoryStore(initialData)
			var backing BackingStore = memory
			if test.failSave {
				backing = failingSaveBacking{BackingStore: memory}
			}
			store, err := NewStore(
				context.Background(),
				backing,
			)
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })

			beforePersisted := store.GetPersisted()
			beforeEffective := store.Get()
			var listenerTransitions [][2]string
			store.AddListener(func(old, current Config) error {
				listenerTransitions = append(listenerTransitions, [2]string{old.Server.PublicURL, current.Server.PublicURL})
				return nil
			})
			candidate := store.Get()
			candidate.Server.PublicURL = "https://should-not-persist.example.edu"
			if test.candidate != nil {
				test.candidate(&candidate)
			}
			_, _, err = store.Set(context.Background(), candidate)
			require.Error(t, err, "Set succeeded")

			require.Equal(t, beforePersisted, store.GetPersisted(), "failed Set changed persisted configuration")
			require.Equal(t, beforeEffective, store.Get(), "failed Set changed effective configuration")
			if test.failSave {
				require.Equal(t, [][2]string{
					{beforeEffective.Server.PublicURL, candidate.Server.PublicURL},
					{candidate.Server.PublicURL, beforeEffective.Server.PublicURL},
				}, listenerTransitions, "failed backing save rolls listeners back")
			} else {
				require.Empty(t, listenerTransitions, "invalid candidates never reach listeners")
			}
			data, err := memory.Load(context.Background())
			require.NoError(t, err)
			require.True(t, reflect.DeepEqual(data, initialData), "failed Set changed backing configuration")
		})
	}
	// Config is a closed concrete JSON shape whose marshalers have no
	// data-dependent error outcome, so encoding has no inducible failure case.
}

func TestRedactedConfigurationHidesInfrastructureCredentials(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Cache.Redis.Password = "cache-secret"
	cfg.Metrics.BearerToken = "metrics-secret-must-be-at-least-32-bytes"
	cfg.Cluster.Memberlist.EncryptionKey = "dGVzdC1tZW1iZXJsaXN0LWtleS0zMmJ5dGVzISE="
	cfg.Cluster.Memberlist.DecryptionKeys = []string{base64.StdEncoding.
		EncodeToString([]byte("cluster-fallback-key-material-32b"))}
	cfg.Mail.SMTP.Password = "mail-secret"
	cfg.VFS.S3.AccessKey = "vfs-access-key"
	cfg.VFS.S3.SecretKey = "vfs-secret-key"
	cfg.VFS.S3.SessionToken = "vfs-session-token"
	cfg.Authentication.MFA.EncryptionKey = base64.StdEncoding.
		EncodeToString([]byte("01234567890123456789012345678901"))
	cfg.Authentication.MFA.DecryptionKeys = []string{base64.StdEncoding.
		EncodeToString([]byte("abcdefghijklmnopqrstuvwxyzABCDEF"))}
	data, err := cfg.RedactedJSON()
	require.NoError(t, err)
	for _, forbidden := range []string{
		"cache-secret",
		"metrics-secret-must-be-at-least-32-bytes",
		"dGVzdC1tZW1iZXJsaXN0LWtleS0zMmJ5dGVzISE=",
		cfg.Cluster.Memberlist.DecryptionKeys[0],
		"mail-secret",
		"db.example",
		"vfs-access-key",
		"vfs-secret-key",
		"vfs-session-token",
		cfg.Authentication.MFA.EncryptionKey,
		cfg.Authentication.MFA.DecryptionKeys[0],
	} {
		require.NotContains(t, string(data), forbidden, "redacted configuration exposed")
	}
}

func TestInfrastructureAndAuthenticationValidationIsAggregated(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Cache.Backend = "redis"
	cfg.Cache.Redis.Addresses = []string{"missing-port"}
	cfg.Mail.Enabled = true
	cfg.Mail.FromAddress = "not-an-address"
	cfg.Mail.SMTP.Authentication = "plain"
	cfg.Mail.SMTP.Security = "none"
	cfg.Mail.SMTP.Username = ""
	cfg.VFS.Backend = "s3"
	cfg.VFS.S3.Endpoint = ""
	cfg.VFS.S3.Bucket = ""
	cfg.Authentication.Password.ArgonMemoryKiB = 1
	cfg.Authentication.MFA.Enabled = true
	cfg.Authentication.MFA.EncryptionKey = "not-base64"
	cfg.Authentication.MFA.RecoveryCodeCount = 2
	cfg.Authentication.Sessions.AccessTTL.Duration = cfg.Authentication.Sessions.IdleTTL.Duration + time.Second
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.EncryptionKey = ""

	err := cfg.Validate()
	var validationError *ValidationError
	require.ErrorAs(t, err, &validationError, "Validate() error")
	require.GreaterOrEqual(t, len(validationError.Fields), 10, "Validate() fields")
}

func TestDatabaseRequiresTwoConnectionsForLockedMigrations(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Database.MaxOpenConnections = 1
	cfg.Database.MaxIdleConnections = 1
	err := cfg.Validate()
	var validationError *ValidationError
	require.ErrorAs(t, err, &validationError, "Validate() error")
	for _, field := range validationError.Fields {
		if field.Field == "database.max_open_connections" {
			return
		}
	}
	require.FailNow(t, fmt.Sprintf("Validate() fields = %#v, want database connection minimum", validationError.Fields))
}

func TestMemberlistClusterRequiresRedisAndSharedVFS(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.EncryptionKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	err := cfg.Validate()
	var validationError *ValidationError
	require.ErrorAs(t, err, &validationError, "Validate() error")
	fields := make(map[string]string, len(validationError.Fields))
	for _, field := range validationError.Fields {
		fields[field.Field] = field.Key
	}
	require.NotEmpty(t, fields["cache.backend"], "cluster cache field = %#v, want Redis requirement", validationError.Fields)
	require.NotEmpty(t, fields["vfs.backend"], "cluster shared-infrastructure fields = %#v", validationError.Fields)
}

func TestRedisClusterBackendIsRejected(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Cluster.Backend = "redis"
	err := cfg.Validate()
	var validationError *ValidationError
	require.ErrorAs(t, err, &validationError, "Validate() error")
	found := false
	for _, field := range validationError.Fields {
		if field.Field == "cluster.backend" {
			found = true
			break
		}
	}
	require.True(t, found, "Validate() fields = %#v, want cluster.backend rejection", validationError.Fields)
}

func TestReloadPublishesExternalBackingChanges(t *testing.T) {
	t.Parallel()

	backing := NewMemoryStore(nil)
	store, err := NewStore(context.Background(), backing)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	changed := make(chan Config, 1)
	store.AddListener(func(_, current Config) error {
		changed <- current
		return nil
	})
	external := Default()
	external.Log.Targets[0].Level = "debug"
	data, err := json.Marshal(external)
	require.NoError(t, err)
	require.NoError(t, backing.Save(context.Background(), data))
	result, err := store.Reload(context.Background())
	require.NoError(t, err)
	require.Empty(t, result.RestartRequired)

	select {
	case current := <-changed:
		require.Equal(t, "debug", current.Log.Targets[0].Level)
	case <-time.After(time.Second):
		require.FailNow(t, "reload listener was not called")
	}
	require.Equal(t, "debug", store.Get().Log.Targets[0].Level)
}

func TestReloadKeepsRestartRequiredSettingsAndNamesThem(t *testing.T) {
	t.Parallel()

	backing := NewMemoryStore(nil)
	store, err := NewStore(context.Background(), backing)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var notifications atomic.Int32
	store.AddListener(func(Config, Config) error {
		notifications.Add(1)
		return nil
	})
	external := Default()
	external.Server.ReadTimeout.Duration = 45 * time.Second
	external.Server.MaxHeaderBytes = 2 << 20
	data, err := json.Marshal(external)
	require.NoError(t, err)
	require.NoError(t, backing.Save(context.Background(), data))

	result, err := store.Reload(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"Server.MaxHeaderBytes", "Server.ReadTimeout"}, result.RestartRequired)
	require.Equal(t, Default().Server, store.Get().Server, "restart-required settings changed in the running configuration")
	require.Equal(t, 45*time.Second, store.GetPersisted().Server.ReadTimeout.Duration, "persisted source")
	require.Equal(t, int32(0), notifications.Load(), "listeners notified of a change that was not applied")
}

// A save validated as a whole can be invalid as the reload applies it:
// restart fields keep their running values while live fields change. The
// live change that conflicts waits for the restart with the rest, and every
// other live change still applies.
func TestReloadDefersALiveChangeThatOnlyFitsTheRestartChanges(t *testing.T) {
	t.Parallel()

	backing := NewMemoryStore(nil)
	store, err := NewStore(context.Background(), backing)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	running := store.Get()

	// The server moves off its address and metrics take it over.
	swapped := running.Clone()
	swapped.Metrics.Enabled = true
	swapped.Metrics.ListenAddress = running.Server.ListenAddress
	swapped.Server.ListenAddress = "127.0.0.1:9000"
	require.NoError(t, swapped.Validate(), "the save is valid as a whole")
	result, err := store.ApplyReload(swapped)
	require.NoError(t, err)
	require.Contains(t, result.RestartRequired, "Server.ListenAddress")
	require.Contains(t, result.RestartRequired, "Metrics.ListenAddress")
	require.Equal(t, running.Metrics, store.Get().Metrics, "metrics wait for the server to leave the address")

	// A later live change of another category applies.
	later := swapped.Clone()
	later.Log.Targets[0].Level = "debug"
	_, err = store.ApplyReload(later)
	require.NoError(t, err)
	require.Equal(t, "debug", store.Get().Log.Targets[0].Level)
	require.Equal(t, running.Metrics, store.Get().Metrics)
}

func TestReloadRollsBackAppliedListenersWhenOneFails(t *testing.T) {
	t.Parallel()

	backing := NewMemoryStore(nil)
	store, err := NewStore(context.Background(), backing)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var applied []string
	store.AddListener(func(old, current Config) error {
		applied = append(applied, old.Log.Targets[0].Level+"->"+current.Log.Targets[0].Level)
		return nil
	})
	consumerErr := errors.New("log target cannot be opened")
	failures := 0
	store.AddListener(func(Config, Config) error {
		failures++
		return consumerErr
	})
	external := Default()
	external.Log.Targets[0].Level = "debug"
	data, err := json.Marshal(external)
	require.NoError(t, err)
	require.NoError(t, backing.Save(context.Background(), data))

	for range 2 {
		_, err = store.Reload(context.Background())
		require.ErrorIs(t, err, consumerErr)
		require.Equal(t, "info", store.Get().Log.Targets[0].Level, "failed reload changed the running configuration")
	}
	require.Equal(t, 2, failures, "a repeated reload of the same source was not attempted again")
	require.Equal(t, []string{"info->debug", "debug->info", "info->debug", "debug->info"}, applied)
}

func TestStoreRejectsUnknownAndInvalidConfiguration(t *testing.T) {
	t.Parallel()

	_, err := NewStore(
		context.Background(),
		NewMemoryStore([]byte(`{"Version":1,"mystery":true}`)),
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), `unknown field "mystery"`)

	store, err := NewStore(context.Background(), NewMemoryStore(nil))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	invalid := store.Get()
	invalid.Server.ReadTimeout.Duration = 0
	invalid.Log.Targets[0].Format = "xml"
	_, _, err = store.Set(context.Background(), invalid)
	var validationError *ValidationError
	require.ErrorAs(t, err, &validationError, "Set() error")
	require.Len(t, validationError.Fields, 2, "Set() error")
}

func TestDiffReportsStableConfigurationPaths(t *testing.T) {
	t.Parallel()

	old := Default()
	current := old.Clone()
	current.Server.PublicURL = "https://proctor.example.edu"
	current.Log.Targets[0].Level = "debug"

	changes := Diff(old, current)
	want := []Change{{Path: "Log.Targets"}, {Path: "Server.PublicURL"}}
	require.Equal(t, want, changes, "Diff()")
}

type failingSaveBacking struct {
	BackingStore
}

func (failingSaveBacking) Save(context.Context, []byte) error {
	return errors.New("save failed")
}

// TestDatabasePoolLimitsPreventChurn pins the limits that keep the pool from
// reopening connections under bursts, and the size of the lease's pool.
func TestDatabasePoolLimitsPreventChurn(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name       string
		open, idle int
		control    int
		field      string
	}{
		{name: "defaults", open: 40, idle: 40, control: 2},
		{name: "idle at half of open", open: 40, idle: 20, control: 2},
		{name: "idle below half of open churns", open: 50, idle: 10, control: 2, field: "database.max_idle_connections"},
		{name: "idle above open", open: 10, idle: 11, control: 2, field: "database.max_idle_connections"},
		{name: "one control connection", open: 40, idle: 40, control: 1, field: "database.control_connections"},
		{name: "too many control connections", open: 40, idle: 40, control: 5, field: "database.control_connections"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			cfg.Database.MaxOpenConnections = test.open
			cfg.Database.MaxIdleConnections = test.idle
			cfg.Database.ControlConnections = test.control
			err := cfg.Validate()
			var fields []string
			var validationError *ValidationError
			if errors.As(err, &validationError) {
				for _, field := range validationError.Fields {
					fields = append(fields, field.Field)
				}
			}
			if test.field == "" {
				require.NotContains(t, fields, "database.max_idle_connections")
				require.NotContains(t, fields, "database.control_connections")
				return
			}
			require.Contains(t, fields, test.field)
		})
	}
}
