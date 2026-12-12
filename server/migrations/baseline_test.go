// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package migrations

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

// A shipped migration has already run on existing databases. Editing it would
// silently give clean installations a different schema at the same version.
func TestFrozenBaseline(t *testing.T) {
	for name, want := range map[string]string{
		"000001_baseline.up.sql":   "be7ae538ddeea35403a6e9f3c47391c362f52d1775a507e5726caa0ad6a4546d",
		"000001_baseline.down.sql": "6b716b176c4eb1f3bc5dbfdde6c1ec0f69bfb70ba33ebd0627426208e9a96b39",
	} {
		data, err := Assets.ReadFile("postgres/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != want {
			t.Errorf("%s changed, add a new migration instead", name)
		}
	}
}
