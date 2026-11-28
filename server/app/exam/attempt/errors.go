// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/model"
)

var publicFailures = attemptfault.PublicFailures
var storeErrors = attemptfault.StoreErrors
var deliveryConflictCodes = attemptfault.DeliveryConflictCodes

func storeError(table apperror.StoreTable, err error) error {
	return attemptfault.Store(table, err)
}

func (s *Service) failAudit(ctx context.Context, auditID model.AuditEventID, err error) error {
	return attemptfault.FailAudit(ctx, s.auditor, auditID, err)
}

// recordStatusDiscrepancies only measures native rule statuses on which
// Desktop disagreed; the server's status always decides.
func (s *Service) recordStatusDiscrepancies(count int64) {
	for range count {
		s.recordOperational("native_status_discrepancy", nil)
	}
}

func (s *Service) recordOperational(event string, err error) {
	if s.operational != nil {
		operational.Record(s.operational, "exam_attempt", event, err)
	}
}
