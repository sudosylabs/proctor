// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
package delivery

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ExpiryScanResult counts examined, completed and previously committed expiry work.
type ExpiryScanResult struct {
	Due       int
	Completed int
	Replayed  int
}

// ScanExpiredDeliveries expires up to limit (1 to 200) overdue delivery
// sources under system audit. The result may be partial when an error is
// returned.
func (s *Service) ScanExpiredDeliveries(ctx context.Context, system invocation.System, limit int) (ExpiryScanResult, error) {
	if !system.Valid() || limit < 1 || limit > 200 {
		return ExpiryScanResult{}, apperror.Invalid("exam.attempt.invalid", "delivery_expiry_limit")
	}

	due, err := s.deliveryBudget.ListExpiredDeliveries(ctx, limit)
	if err != nil {
		return ExpiryScanResult{}, attemptfault.Store(attemptfault.StoreErrors, err)
	}

	result := ExpiryScanResult{Due: len(due)}
	if len(due) > limit {
		return result, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
	}

	for _, d := range due {
		if !d.Valid() {
			return result, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
		}

		audit, err := s.systemAuditor.Begin(
			ctx,
			model.ActionExamSittingManage,
			model.Resource{Type: model.ResourceExamSitting, ID: d.SittingID.String()},
			model.RoleScopeClass,
			d.ClassID.String(),
			store.DeliveryExpireOperation,
			map[string]any{"family": d.Family, "source_id": d.SourceID},
		)
		if err != nil {
			return result, err
		}

		changed, err := s.deliveryBudget.ExpireDelivery(ctx, &store.DeliveryExpiry{Due: d, AuditEventID: audit, AuditAt: s.now()})
		if err != nil {
			if auditErr := s.systemAuditor.Fail(ctx, audit, "exam.attempt.unavailable"); auditErr != nil {
				return result, errors.Join(attemptfault.Store(attemptfault.StoreErrors, err), auditErr)
			}
			return result, attemptfault.Store(attemptfault.StoreErrors, err)
		}

		result.Completed++
		if !changed {
			result.Replayed++
		}
	}

	return result, nil
}
