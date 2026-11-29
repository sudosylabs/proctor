// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package onboarding

import (
	"time"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/store"
)

// Module registers invitation maintenance and the enabled import workers.
func (p Ports) Module(catalog store.Catalog, content OnboardingImportFiles, now func() time.Time) job.Module {
	module := job.Module{Jobs: []job.Registration{
		jobs.NewInvitationMaintenance(catalog.Invitation(), catalog.OnboardingImport(), content, catalog.Job(), now),
	}}
	if p.ImportJobs != nil {
		module.Jobs = append(module.Jobs,
			jobs.NewOnboardingImportParse(p.ImportJobs),
			jobs.NewStudentProgressionPreview(p.ImportJobs),
			jobs.NewAcademicAdministrationPreviewResolve(p.ImportJobs),
			jobs.NewOnboardingImportExecute(p.ImportJobs),
		)
	}
	return module
}
