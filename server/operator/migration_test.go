// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package operator_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/operator"
)

func TestMigrateCommandsRequireDatabaseAddress(t *testing.T) {
	t.Parallel()

	missing := ""
	_, err := operator.MigrateUp(context.Background(), missing)
	require.Error(t, err, "MigrateUp() error = nil, want database address failure")
	_, err = operator.MigrateStatus(context.Background(), missing)
	require.Error(t, err, "MigrateStatus() error = nil, want database address failure")
}
