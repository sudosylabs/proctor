//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestImportJobRecovery(t *testing.T) {
	for name, execution := range map[string]bool{"parse retries": false, "expired execution lease": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openTestStore(t)
			resetTestStore(t, db)
			id := storetest.TestImportJobRecovery(t, db, execution)
			var events int
			require.NoError(t, db.GetMaster().Get(t.Context(), &events,
				`SELECT count(*) FROM domain_events WHERE topic=? AND data->>'import_id'=?`, model.DomainEventTopicOnboardingImportFinished, id.String()))
			require.Equal(t, 1, events)
		})
	}
}
