// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity

import (
	"time"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

// Module registers maintenance for credentials and sign-in state.
func Module(catalog store.Catalog, keys *secretseal.Sealer, retiredRetention func() time.Duration, now func() time.Time) job.Module {
	return job.Module{
		Jobs: []job.Registration{
			jobs.NewSessionPurge(catalog.Session(), catalog.SessionCredential(), retiredRetention, catalog.Job(), now),
			jobs.NewMFARekey(catalog.MFA(), keys),
		},
		Tasks: MaintenanceTasks(catalog),
	}
}
