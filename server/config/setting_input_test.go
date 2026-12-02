// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettingPathRejectsInvalidUTF8InSecretInput(t *testing.T) {
	t.Parallel()
	path, err := ParseSettingPath("Mail.SMTP.Password")
	require.NoError(t, err)
	cfg := Default()
	cfg.Mail.SMTP.Password = "unchanged"
	require.ErrorContains(t, path.Replace(&cfg, []byte{0xff, 'a'}), "invalid UTF-8")
	require.Equal(t, "unchanged", cfg.Mail.SMTP.Password)
}
