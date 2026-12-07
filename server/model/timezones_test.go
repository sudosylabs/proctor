// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"slices"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/require"
)

func TestEveryTimezoneLoads(t *testing.T) {
	t.Parallel()
	zones := Timezones()
	require.Equal(t, "UTC", zones[0])
	require.True(t, slices.IsSorted(zones[1:]))
	for _, name := range zones {
		_, err := time.LoadLocation(name)
		require.NoError(t, err, name)
		require.True(t, IsTimezone(name), name)
	}
}

func TestIsTimezoneRefusesAliasesAndUnknownNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "Local", "Not/AZone", "Asia/Calcutta", "US/Eastern", "utc", "Etc/GMT+5"} {
		require.False(t, IsTimezone(name), name)
	}
	require.True(t, IsTimezone(DefaultTimezone))
}

func TestUserTimezoneMustBeSupported(t *testing.T) {
	t.Parallel()
	at := time.UnixMilli(1_700_000_000_000).UTC()
	for name, want := range map[string]bool{"Africa/Lagos": true, "Not/AZone": false, "Asia/Calcutta": false} {
		user := &User{Username: "alex.morgan", Email: "alex.morgan@example.edu", Timezone: name}
		user.PrepareCreate(NewUserID(), at)
		if want {
			require.NoError(t, user.Validate(), name)
		} else {
			require.ErrorContains(t, user.Validate(), "timezone", name)
		}
	}
}
