// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/delivery"
	"github.com/sudosylabs/proctor/server/app/invocation"
)

// DeliveryService is the native and browser delivery owner.
type DeliveryService = delivery.Service

type NativeDeliveryQuery = delivery.NativeDeliveryQuery
type NativeDeliveryGapsCommand = delivery.NativeDeliveryGapsCommand
type NativeDeliveryFinalCommand = delivery.NativeDeliveryFinalCommand
type NativeDeliverySummaryCommand = delivery.NativeDeliverySummaryCommand
type NativeDeliveryAppendCommand = delivery.NativeDeliveryAppendCommand
type BrowserDeliveryGapsCommand = delivery.BrowserDeliveryGapsCommand
type BrowserDeliveryFinalCommand = delivery.BrowserDeliveryFinalCommand
type BrowserDeliverySummaryCommand = delivery.BrowserDeliverySummaryCommand
type BrowserDeliveryAppendCommand = delivery.BrowserDeliveryAppendCommand
type BrowserSourceQuery = delivery.BrowserSourceQuery
type DeliveryBudgetQuery = delivery.DeliveryBudgetQuery
type StopDeliveryDetailsCommand = delivery.StopDeliveryDetailsCommand
type NativeDeliveryBuildIdentity = delivery.NativeDeliveryBuildIdentity

// SupportsDeliveryRecovery reports whether a failure may carry recovery progress.
func SupportsDeliveryRecovery(code string) bool {
	return delivery.SupportsDeliveryRecovery(code)
}

func newDeliveryService(s *Service, deps Dependencies) *DeliveryService {
	lane := &s.deliveryControls
	now := deps.Now
	return delivery.New(delivery.Dependencies{
		Native: deps.NativeDelivery, Browser: deps.BrowserDelivery, Budget: deps.DeliveryBudget,
		Auditor: deps.Auditor, Publisher: deps.Publisher, Effects: s.integrityPublisher(),
		DesktopBuilds: deps.DesktopBuilds, Operational: deps.Operational, Now: now,
		EnterControl: func(ctx context.Context, inv invocation.Invocation) (func(), error) {
			return lane.enter(ctx, inv.Principal().UserID, now())
		},
	})
}
