// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package administration

import (
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/store"
)

// ModuleContent supports cleanup of expired audit exports and retained content.
type ModuleContent interface {
	jobs.AuditExportPurger
	jobs.RetentionContentPurger
}

// Module registers audit exports, attempt sweeping and records retention.
func (s *Service) Module(catalog store.Catalog, content ModuleContent, audit *access.Auditor, composer *mail.Composer, now func() time.Time) job.Module {
	records, queue := catalog.Retention(), catalog.Job()
	retention := NewRetentionJobs(audit, records, catalog.User(), composer, now)
	var exports jobs.AuditExportBuilder
	if s != nil {
		exports = s
	}
	module := job.Module{Jobs: []job.Registration{
		jobs.NewAuditAttemptSweep(catalog.Audit(), queue, now),
		jobs.NewAuditExportBuild(exports),
		jobs.NewAuditExportCleanup(catalog.AuditExport(), content, queue, now),
		jobs.NewRetentionExpiry(records, retention.ExpiryAudit, queue, now),
		jobs.NewRetentionReconcile(records, retention.Audit, queue, now),
		jobs.NewRetentionPurge(records, content, queue, now),
		jobs.NewRetentionNotice(records, retention.Notices, queue, now),
	}}
	if s != nil && records != nil {
		module.Tasks = []job.PeriodicTask{s.RetentionHoldReviewTask()}
	}
	return module
}
