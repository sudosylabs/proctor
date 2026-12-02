//go:build !dev

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServiceEnvironmentBuildDefault(t *testing.T) {
	require.Equal(t, ServiceEnvironmentProduction, defaultServiceEnvironment, "build default")
}
