// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server"
	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/operator"
)

func testExecutors() executors {
	return executors{
		serve: func(context.Context, config.Environment) error { return nil },

		configuration: configurationCommands{get: func(context.Context, config.Environment, config.SettingPath) (json.RawMessage, error) {
			return json.RawMessage(`"default"`), nil
		}},
		migrateUp: func(context.Context, string) (int, error) {
			return 1, nil
		},
		migrateStatus: func(context.Context, string) (operator.MigrationStatus, error) {
			return operator.MigrationStatus{DatabaseVersion: 1, ServerVersion: 1}, nil
		},
		recoverAdministrator: func(context.Context, config.Environment, server.AdministratorRecoveryCommand) (*server.AdministratorRecoveryResult, error) {
			return &server.AdministratorRecoveryResult{}, nil
		},
		currentBuildInfo: func() app.BuildInfo {
			return app.BuildInfo{Version: "dev", Commit: "unknown", BuildTime: "unknown", GoVersion: "go-test"}
		},
		effectiveUID: func() int { return 1000 },
	}
}

func TestRunWarnsButContinuesWhenRunningAsRoot(t *testing.T) {
	t.Parallel()

	execute := testExecutors()
	execute.effectiveUID = func() int { return 0 }
	code, stdout, stderr := executeForTest(context.Background(), []string{"version"}, nil, execute)
	require.Equal(t, 0, code, "code")
	require.Contains(t, stdout, "proctor dev", "stdout")
	require.Equal(t, "warning: running Proctor as root is not recommended; use a dedicated non-root user\n", stderr)
}

func executeForTest(ctx context.Context, args []string, stdin io.Reader, execute executors) (int, string, string) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := run(ctx, args, stdin, &stdout, &stderr, execute)
	return code, stdout.String(), stderr.String()
}

func TestRunLocalizesCommandOwnedPresentation(t *testing.T) {
	t.Parallel()

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := runWithText(
		context.Background(),
		[]string{"config", "get"},
		nil,
		&stdout,
		&stderr,
		testExecutors(),
		commandText{localizer: frenchCommandLocalizer(t), locale: "fr"},
	)
	require.Equal(t, 2, code, "code")
	require.Empty(t, stdout.String(), "stdout")
	require.Contains(t, stderr.String(), "saisissez un chemin")
}

func TestRunHelpDescribesTheExplicitCommandTree(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"help"}, {"--help"}, {"-h"}} {
		code, stdout, stderr := executeForTest(context.Background(), args, nil, testExecutors())
		require.Equal(t, 0, code, "run(%q) code = %d, stderr = %q", args, code, stderr)
		for _, command := range []string{"administrator", "cluster", "completion", "config", "jobs", "migrate", "serve", "version"} {
			require.Contains(t, stdout, command, "run(%q) help does not contain %q:\n", args, command)
		}
		require.Empty(t, stderr, "run(%q) stderr", args)
	}
}

func TestRunGeneratesShellCompletion(t *testing.T) {
	t.Parallel()

	code, stdout, stderr := executeForTest(context.Background(), []string{"completion", "bash"}, nil, testExecutors())
	require.Equal(t, 0, code, "code=%d stdout=%q stderr", code, stdout)
	require.True(t, strings.HasPrefix(stdout, "# bash completion V2 for proctor"), "code=%d stdout=%q stderr", code, stdout)
	require.Empty(t, stderr, "code=%d stdout=%q stderr", code, stdout)
}

func TestRunRequiresAKnownCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing", want: "a command is required"},
		{name: "unknown root", args: []string{"unknown"}, want: "unknown command"},
		{name: "unknown nested", args: []string{"migrate", "sideways"}, want: "unknown command"},
		{name: "missing nested", args: []string{"config"}, want: "config requires get, set, history, or rollback"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := executeForTest(context.Background(), tt.args, nil, testExecutors())
			require.Equal(t, 2, code, "run() code = %d, want 2; stderr = %q", code, stderr)
			require.Empty(t, stdout, "stdout")
			require.Contains(t, stderr, "Usage:", "stderr = %q, want usage and %q", stderr, tt.want)
			require.Contains(t, stderr, "proctor: "+tt.want, "stderr = %q, want usage and %q", stderr, tt.want)
		})
	}
}

func TestSettingsArgumentThatLooksLikeAFlagIsNotEchoed(t *testing.T) {
	t.Parallel()

	const secret = "--synthetic-secret"
	code, stdout, stderr := executeForTest(context.Background(), []string{"config", "set", "Mail.SMTP.Password", secret}, nil, testExecutors())
	require.Equal(t, 2, code)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "invalid flag for config set")
	require.NotContains(t, stderr, secret)
}

func TestRunDistinguishesUsageAndOperationalFailures(t *testing.T) {
	t.Parallel()

	execute := testExecutors()
	execute.configuration.get = func(context.Context, config.Environment, config.SettingPath) (json.RawMessage, error) {
		return nil, errors.New("open database: connection refused")
	}
	code, stdout, stderr := executeForTest(context.Background(), []string{"config", "get", "Log"}, nil, execute)
	require.Equal(t, 1, code, "code")
	require.Empty(t, stdout, "stdout")
	require.Equal(t, "proctor: open database: connection refused\n", stderr)

	code, _, stderr = executeForTest(context.Background(), []string{"serve", "extra"}, nil, testExecutors())
	require.Equal(t, 2, code, "serve usage failure: code")
	require.Contains(t, stderr, "unknown command \"extra\"", "serve usage failure: code")
}

func TestRunWritesConfigurationProblemsAsSentences(t *testing.T) {
	t.Parallel()

	execute := testExecutors()
	execute.configuration.get = func(context.Context, config.Environment, config.SettingPath) (json.RawMessage, error) {
		return nil, fmt.Errorf("load settings: %w", &config.ValidationError{Fields: []config.FieldError{
			{Field: "log.max_bytes", Key: "between", Values: map[string]string{"Minimum": "1", "Maximum": "10"}},
		}})
	}
	code, _, stderr := executeForTest(context.Background(), []string{"config", "get", "Log"}, nil, execute)
	require.Equal(t, 1, code, "code")
	require.Equal(t, "proctor: configuration is invalid\n  log.max_bytes: Must be between 1 and 10.\n", stderr)
}

func TestDatabaseAndSettingsKeyComeOnlyFromTheEnvironment(t *testing.T) {
	t.Setenv("PROCTOR_DATABASE", "postgres://environment.example/proctor")
	t.Setenv("PROCTOR_SETTINGS_KEY", "environment-test-key")

	var received []config.Environment
	execute := testExecutors()
	execute.configuration.get = func(_ context.Context, environment config.Environment, _ config.SettingPath) (json.RawMessage, error) {
		received = append(received, environment)
		return json.RawMessage(`"default"`), nil
	}

	for _, option := range []string{"--database", "--settings-key"} {
		argument := option + "=private-argument"
		for _, args := range [][]string{
			{argument, "config", "get", "Log"},
			{"config", "get", "Log", argument},
		} {
			code, stdout, stderr := executeForTest(t.Context(), args, nil, execute)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
			require.NotContains(t, stderr, "private-argument")
		}
	}
	require.Empty(t, received)

	code, stdout, stderr := executeForTest(t.Context(), []string{"config", "get", "Log"}, nil, execute)
	require.Equal(t, 0, code)
	require.NotEmpty(t, stdout)
	require.Empty(t, stderr)
	require.Len(t, received, 1)
	require.Equal(t, "postgres://environment.example/proctor", received[0].Database)
	require.Equal(t, "environment-test-key", received[0].SettingsKey)
}

func TestRunBuildsAFreshCommandTreeForEveryInvocation(t *testing.T) {
	t.Parallel()

	execute := testExecutors()
	for range 2 {
		code, stdout, stderr := executeForTest(context.Background(), []string{"version", "--json"}, nil, execute)
		require.Equal(t, 0, code, "code")
		require.Contains(t, stdout, `"version": "dev"`, "code")
		require.Empty(t, stderr, "code")
	}
}

// frenchCommandLocalizer is a real localizer whose French catalog translates
// only the configuration validation message, so a French command line shows
// it in French.
func frenchCommandLocalizer(t *testing.T) *localization.Localizer {
	t.Helper()
	localizer, err := localization.New(fstest.MapFS{
		"en.json": {Data: []byte(`[{"id":"cli.config.path.required","translation":"enter one settings path"}]`)},
		"fr.json": {Data: []byte(`[{"id":"cli.config.path.required","translation":"saisissez un chemin"}]`)},
	}, localization.EnglishLocale)
	require.NoError(t, err)
	return localizer
}
