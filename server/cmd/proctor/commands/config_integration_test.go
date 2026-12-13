//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server"
	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
)

func TestConfigurationRecoveryCommandsAndNodeNotification(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dsn, db := freshInspectionDatabase(t, ctx)
	key, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	t.Setenv("PROCTOR_DATABASE", dsn)
	t.Setenv("PROCTOR_SETTINGS_KEY", key)
	run := func(stdin io.Reader, args ...string) string {
		t.Helper()
		code, stdout, stderr := executeForTest(ctx, args, stdin, productionExecutors())
		require.Zero(t, code, stderr)
		require.Empty(t, stderr)
		return stdout
	}
	run(nil, "migrate", "up")
	run(nil, "config", "set", "Server.ListenAddress", "127.0.0.1:0")

	// An initialized Institution gives configuration changes a resource in
	// the ordinary audit log, in addition to the revision author record.
	_, err = db.ExecContext(ctx, `INSERT INTO institutions (id, created_at, updated_at, name, display_name,
		exam_resource_max_count, exam_resource_max_bytes, exam_workspace_max_entries,
		exam_workspace_max_file_bytes, exam_workspace_max_total_bytes)
		VALUES ($1, now(), now(), 'test', 'Test', 8, 1024, 8, 1024, 2048)`, model.NewInstitutionID())
	require.NoError(t, err)

	const secret = "smtp-integration-secret"
	code, stdout, stderr := executeForTest(ctx, []string{"config", "set", "Mail.SMTP.Password", secret}, nil, productionExecutors())
	require.Equal(t, 2, code)
	require.NotContains(t, stdout+stderr, secret)
	run(strings.NewReader(secret+"\n"), "config", "set", "Mail.SMTP.Password")
	require.JSONEq(t, `"********"`, run(nil, "config", "get", "Mail.SMTP.Password"))
	require.NotContains(t, run(nil, "config", "get", "Mail"), secret)
	code, _, stderr = executeForTest(ctx, []string{"config", "set", "Mail.SMTP.Password"}, strings.NewReader(config.SecretMask), productionExecutors())
	require.Equal(t, 1, code, stderr)
	history := run(nil, "config", "history", "Mail")
	require.Contains(t, history, "Mail.SMTP.Password")
	require.Contains(t, history, "os_user")
	require.NotContains(t, history, secret)
	var stored, audit string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value::text FROM category_settings WHERE category = 'Mail'`).Scan(&stored))
	require.NotContains(t, stored, secret)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT parameters::text FROM audit_events WHERE action = 'configuration.change'`).Scan(&audit))
	require.Contains(t, audit, "author_os_user")
	require.NotContains(t, audit, secret)
	run(nil, "config", "rollback", "Mail", "1")
	require.JSONEq(t, `""`, run(nil, "config", "get", "Mail.SMTP.Password"))
	code, stdout, stderr = executeForTest(ctx, []string{"keys", "rotate-mfa", secret}, nil, productionExecutors())
	require.Equal(t, 2, code)
	require.NotContains(t, stdout+stderr, secret)
	require.Empty(t, run(nil, "keys", "rotate-mfa"))
	require.JSONEq(t, `"********"`, run(nil, "config", "get", "Authentication.MFA.EncryptionKey"))
	require.JSONEq(t, `["********"]`, run(nil, "config", "get", "Authentication.MFA.DecryptionKeys"))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT parameters::text FROM audit_events
		WHERE action = 'configuration.change' AND parameters->>'category' = 'Authentication'`).Scan(&audit))
	require.Contains(t, audit, "author_os_user")
	require.Contains(t, audit, "Authentication.MFA.EncryptionKey")
	require.Contains(t, audit, "Authentication.MFA.DecryptionKeys")
	_, err = db.ExecContext(ctx, `DELETE FROM institutions WHERE name = 'test'`)
	require.NoError(t, err)

	t.Chdir(t.TempDir())
	directory := config.Default().Server.WebappDirectory
	require.NoError(t, os.MkdirAll(directory, 0o700))
	build := app.CurrentBuildInfo()
	manifest, err := json.Marshal(map[string]string{"version": build.Version, "commit": build.Commit})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(directory, "webapp-build.json"), manifest, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "index.html"), []byte("<!doctype html><title>Proctor</title>"), 0o600))
	ready := make(chan struct{})
	node, err := server.New(ctx, server.WithReadyNotifier(func(context.Context) error { close(ready); return nil }))
	require.NoError(t, err)
	done := make(chan error, 1)
	runContext, stopNode := context.WithCancel(ctx)
	defer stopNode()
	go func() { done <- node.Run(runContext) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("node stopped before it became ready: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("node did not become ready")
	}
	run(nil, "config", "set", "Log.Targets.0.Level", "debug")
	require.Eventually(t, func() bool {
		var revision string
		err := db.QueryRowContext(ctx, `SELECT applied_revisions ->> 'Log' FROM node_settings`).Scan(&revision)
		return err == nil && revision == "2"
	}, time.Second, 15*time.Millisecond)
	stopNode()
	require.NoError(t, <-done)
}

func TestSettingsRotateRejectsEqualOverlappingAndNoncanonicalKeys(t *testing.T) {
	ctx := t.Context()
	dsn, _ := freshInspectionDatabase(t, ctx)
	key, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	t.Setenv("PROCTOR_DATABASE", dsn)
	t.Setenv("PROCTOR_SETTINGS_KEY", key)

	run := func(stdin io.Reader, args ...string) (int, string) {
		t.Helper()
		code, _, stderr := executeForTest(ctx, args, stdin, productionExecutors())
		return code, stderr
	}
	for _, args := range [][]string{{"migrate", "up"}, {"config", "set", "Log.MaxFieldBytes", "4096"}} {
		code, stderr := run(nil, args...)
		require.Zero(t, code, stderr)
	}

	code, stderr := run(strings.NewReader(strings.Repeat("A", 42)+"B="), "keys", "rotate")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "canonical base64 of 32 bytes")
	code, stderr = run(strings.NewReader(key), "keys", "rotate")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "must differ")
	require.NotContains(t, stderr, key)

	next, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	code, stderr = run(strings.NewReader(next), "keys", "rotate")
	require.Zero(t, code, stderr)
	third, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	code, stderr = run(strings.NewReader(third), "keys", "rotate")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "finish the current settings-key rotation")
	require.NotContains(t, stderr, third)
}
