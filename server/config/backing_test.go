// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config_test

import (
	"testing"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/config/configtest"
)

func TestMemoryStoreConformance(t *testing.T) {
	t.Parallel()
	configtest.Run(t, func(testing.TB) config.BackingStore {
		return config.NewMemoryStore(nil)
	})
}
