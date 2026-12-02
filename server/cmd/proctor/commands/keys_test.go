// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
)

func TestSettingsKeyCommandOnlyReadsNewKeyFromStandardInput(t *testing.T) {
	t.Parallel()
	input := strings.Repeat("X", 43) + "="
	var got string
	var finished bool
	calls := 0
	execute := executors{
		effectiveUID: func() int { return 1000 },
		rotateSettingsKey: func(_ context.Context, _ config.Environment, material []byte, finish bool) error {
			calls++
			got, finished = string(material), finish
			return nil
		},
	}
	code, _, stderr := executeForTest(t.Context(), []string{"keys", "rotate", input}, nil, execute)
	require.Equal(t, 2, code)
	require.NotContains(t, stderr, input)
	code, _, stderr = executeForTest(t.Context(), []string{"keys", "rotate", "--key=" + input}, nil, execute)
	require.Equal(t, 2, code)
	require.NotContains(t, stderr, input)
	require.Zero(t, calls)

	code, _, stderr = executeForTest(t.Context(), []string{"keys", "rotate"}, strings.NewReader(input+"\r\n"), execute)
	require.Zero(t, code, stderr)
	require.Equal(t, input, got)
	require.False(t, finished)
	code, _, stderr = executeForTest(t.Context(), []string{"keys", "rotate", "--finish"}, strings.NewReader(input), execute)
	require.Zero(t, code, stderr)
	require.Empty(t, got)
	require.True(t, finished)
}

func TestSettingsDataKeyCommandResumesOrFinishes(t *testing.T) {
	t.Parallel()
	var options []bool
	execute := executors{
		effectiveUID: func() int { return 1000 },
		rotateSettingsDataKey: func(_ context.Context, _ config.Environment, finish bool) error {
			options = append(options, finish)
			return nil
		},
	}
	code, _, stderr := executeForTest(t.Context(), []string{"keys", "rotate-data", "unexpected"}, nil, execute)
	require.Equal(t, 2, code, stderr)
	require.Empty(t, options)
	code, _, stderr = executeForTest(t.Context(), []string{"keys", "rotate-data"}, nil, execute)
	require.Zero(t, code, stderr)
	code, _, stderr = executeForTest(t.Context(), []string{"keys", "rotate-data", "--finish"}, nil, execute)
	require.Zero(t, code, stderr)
	require.Equal(t, []bool{false, true}, options)
}
