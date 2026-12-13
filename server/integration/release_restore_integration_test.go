// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

//go:build integration

package integration_test

import (
	"bytes"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/internal/testdb"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

// TestReleaseExamRestore runs alone in the package rehearsal. Both databases
// are private clones of the empty test database. Only the test composition
// root admits the synthetic Desktop, never the distributed binary.
func TestReleaseExamRestore(t *testing.T) {
	binary := os.Getenv("PROCTOR_REHEARSAL_BINARY")
	if binary == "" {
		t.Skip("run with make package-rehearse")
	}
	empty := func(string) error { return nil }
	original := testdb.Isolated(t, empty)
	restored := testdb.Isolated(t, empty)
	migrate := func(dsn string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, "migrate", "up") //nolint:gosec // G204: the rehearsal selects the verified local executable.
		cmd.Dir = filepath.Dir(binary)
		cmd.Env = append(os.Environ(), "PROCTOR_DATABASE="+dsn)
		require.NoError(t, cmd.Run(), "packaged migration failed")
	}
	migrate(original)
	expected := runDesktopExamAttempt(t, original)
	// Run both PostgreSQL clients from the test service image. A newer
	// workstation's pg_dump can emit settings the server cannot restore.
	var dump bytes.Buffer
	dumpCmd := releasePostgres(t, original, "pg_dump", "--format=custom")
	dumpCmd.Stdout = &dump
	require.NoError(t, dumpCmd.Run(), "dump the exam database")
	require.NotEmpty(t, dump.Bytes())
	restoreCmd := releasePostgres(t, restored, "pg_restore", "--exit-on-error")
	restoreCmd.Stdin = &dump
	require.NoError(t, restoreCmd.Run(), "restore the exam database")
	migrate(restored)
	db, err := sqlstore.New(t.Context(), sqlstore.SettingsFromConfig(restored, config.Default().Database))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	actual, err := db.ExamSubmission().Get(t.Context(), expected.ID)
	require.NoError(t, err)
	require.Equal(t, expected, actual, "restored submission, manifest and receipt must match")
}

// Only use the two clones created by testdb, over the container's own
// socket. The package script supplies the disposable service's container ID.
func releasePostgres(t *testing.T, dsn, program, option string) *exec.Cmd {
	t.Helper()
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", u.Hostname())
	name := strings.TrimPrefix(u.Path, "/")
	require.Regexp(t, "^[a-z0-9_]+$", name)
	id := os.Getenv("PROCTOR_REHEARSAL_POSTGRES_ID")
	require.Regexp(t, "^[a-f0-9]{64}$", id)
	return exec.CommandContext(t.Context(), "docker", "exec", "-i", id, program, "-U", "proctor", "--dbname="+name, option) //nolint:gosec // G204: restricted to the test container and fixed clients.
}
