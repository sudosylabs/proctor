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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDevSeedHelpAndArgumentValidation(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, Execute(context.Background(), []string{"dev", "seed", "--help"}, &out, &out))
	for _, name := range []string{"--profile", "--seed", "--state-dir", "--refresh-sittings"} {
		assert.Contains(t, out.String(), name)
	}
	require.Error(t, Execute(context.Background(), []string{"dev", "seed", "extra"}, &out, &out), "accepted positional arguments")
}

func TestDevMFARehearsalHelpAndArgumentValidation(t *testing.T) {
	var out bytes.Buffer
	run := func(args ...string) error {
		return Execute(t.Context(), append([]string{"dev", "rehearse-mfa"}, args...), &out, &out)
	}
	require.NoError(t, run("--help"))
	for _, name := range []string{"--phase", "--server", "--state-dir"} {
		assert.Contains(t, out.String(), name)
	}
	require.Error(t, run("extra"))
	require.ErrorContains(t, run("--phase", "retire"), "expected prepare, rekey or verify")
	require.ErrorContains(t, run("--phase", "rekey", "--server", "https://example.org"), "loopback")
}
