// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
)

func TestMFAKeyRotationRequiresAHostOperator(t *testing.T) {
	t.Parallel()
	_, err := (&Service{}).RotateMFAKey(t.Context(), invocation.Invocation{}, "")
	require.ErrorContains(t, err, "host operator")
}

func TestMFAKeyRotationPreservesOtherFallbacks(t *testing.T) {
	t.Parallel()
	primary, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	existing, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	mfa := config.MFA{EncryptionKey: primary, DecryptionKeys: []string{existing}}
	before, err := secretseal.NewMFASealer(mfa)
	require.NoError(t, err)

	require.NoError(t, rotateMFAKey(&mfa, ""))
	next, err := secretseal.NewMFASealer(mfa)
	require.NoError(t, err)
	require.NotEqual(t, before.PrimaryKeyID(), next.PrimaryKeyID())
	require.True(t, next.HasKey(before.PrimaryKeyID()))
	require.Error(t, rotateMFAKey(&mfa, next.PrimaryKeyID()))
	require.NoError(t, rotateMFAKey(&mfa, before.PrimaryKeyID()))
	require.Len(t, mfa.DecryptionKeys, 1)
	fallback, err := secretseal.NewMFASealer(config.MFA{EncryptionKey: existing})
	require.NoError(t, err)
	retired, err := secretseal.NewMFASealer(mfa)
	require.NoError(t, err)
	require.True(t, retired.HasKey(fallback.PrimaryKeyID()))
	require.False(t, retired.HasKey(before.PrimaryKeyID()))
}
