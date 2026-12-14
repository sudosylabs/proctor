// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package executionhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
)

func seedFiles(body string) []environment.SeedFile {
	sum := sha256.Sum256([]byte(body))
	return []environment.SeedFile{{Path: "src", Directory: true},
		{Path: "src/main.py", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}}
}

func TestSeedDigestRefusesATreeNoArchiveHolds(t *testing.T) {
	hosts, _, _ := memoryHosts(t, true)
	files := seedFiles("print(1)\n")
	digest, err := hosts.SeedDigest(files)
	require.NoError(t, err)
	again, err := hosts.SeedDigest(seedFiles("print(1)\n"))
	require.NoError(t, err)
	require.Equal(t, digest, again)
	other, err := hosts.SeedDigest(seedFiles("print(2)\n"))
	require.NoError(t, err)
	require.NotEqual(t, digest, other)

	for name, tree := range map[string][]environment.SeedFile{
		"a file before its directory": {files[1], files[0]},
		"an escaping path":            {{Path: "../main.py", Size: 1, SHA256: files[1].SHA256}},
		"a malformed digest":          {{Path: "main.py", Size: 1, SHA256: "ABC"}},
	} {
		_, err := hosts.SeedDigest(tree)
		require.Error(t, err, name)
	}
}

func TestPutSeedPlacesSeededMachinesAndReportsAFailedBody(t *testing.T) {
	ctx := context.Background()
	hosts, host, _ := memoryHosts(t, true)
	files := seedFiles("print(1)\n")
	digest, err := hosts.SeedDigest(files)
	require.NoError(t, err)
	spec := testSpec
	spec.NewPlacement, spec.Seed = true, digest
	_, err = hosts.Ensure(ctx, testGrantA, spec)
	require.ErrorIs(t, err, environment.ErrSeedMissing)

	report := hosts.Reports(ctx)[0]
	failed := errors.New("starter object unreadable")
	err = hosts.PutSeed(ctx, report, files, func(context.Context, string) (io.ReadCloser, error) { return nil, failed })
	require.ErrorIs(t, err, failed, "the body that failed is the reason")

	opens := 0
	open := func(context.Context, string) (io.ReadCloser, error) {
		opens++
		return io.NopCloser(strings.NewReader("print(1)\n")), nil
	}
	require.NoError(t, hosts.PutSeed(ctx, report, files, open))
	require.NoError(t, hosts.PutSeed(ctx, report, files, open), "putting it again is harmless")
	require.Equal(t, 1, opens, "a host that holds the seed reads no body")
	digests, err := hosts.Seeds(ctx, report)
	require.NoError(t, err)
	require.Equal(t, []string{digest}, digests)

	_, err = hosts.Ensure(ctx, testGrantA, spec)
	require.NoError(t, err)
	body, err := host.ReadGuest(ctx, "attempt.0", "src/main.py")
	require.NoError(t, err)
	require.Equal(t, "print(1)\n", string(body))

	require.NoError(t, hosts.DeleteSeed(ctx, report, digest))
	digests, err = hosts.Seeds(ctx, report)
	require.NoError(t, err)
	require.Empty(t, digests)
}
