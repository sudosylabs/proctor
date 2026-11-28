// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package delivery handles native and browser delivery, quotas and recovery.
package delivery

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// NativeDeliveryBuildIdentity is the release and compatibility matrix a
// native delivery source declares for itself.
type NativeDeliveryBuildIdentity struct {
	ReleaseID    string
	MatrixID     string
	MatrixDigest string
	TargetTuple  string
}

// DesktopBuildResolver looks up the native delivery source's compatibility build.
type DesktopBuildResolver interface {
	ResolveNativeDeliveryBuild(context.Context, NativeDeliveryBuildIdentity) (model.DesktopBuildTuple, error)
}

// Dependencies are the delivery stores, audit and shared node mechanics.
type Dependencies struct {
	Native        store.NativeDeliveryStore
	Browser       store.BrowserDeliveryStore
	Budget        store.DeliveryBudgetStore
	Auditor       *access.Auditor
	Publisher     examnotify.Publisher
	Effects       attempteffects.Integrity
	DesktopBuilds DesktopBuildResolver
	Operational   operational.Recorder
	Now           func() time.Time
	EnterControl  func(context.Context, invocation.Invocation) (func(), error)
}

// Service owns receipt, recovery, budget and expired delivery operations.
type Service struct {
	nativeDelivery  store.NativeDeliveryStore
	browserDelivery store.BrowserDeliveryStore
	deliveryBudget  store.DeliveryBudgetStore
	auditor         access.MutationAuditAdapter
	systemAuditor   access.SystemAuditAdapter
	publisher       examnotify.Publisher
	effects         attempteffects.Integrity
	desktopBuilds   DesktopBuildResolver
	operational     operational.Recorder
	now             func() time.Time
	enterControl    func(context.Context, invocation.Invocation) (func(), error)
}

// New composes the delivery operations using the node's existing control lane
// and evidence throttle.
func New(deps Dependencies) *Service {
	return &Service{
		nativeDelivery: deps.Native, browserDelivery: deps.Browser, deliveryBudget: deps.Budget,
		auditor: deps.Auditor.MutationAudit(), systemAuditor: deps.Auditor.SystemAudit(),
		publisher: deps.Publisher, effects: deps.Effects, desktopBuilds: deps.DesktopBuilds,
		operational: deps.Operational, now: deps.Now, enterControl: deps.EnterControl,
	}
}

// recordStatusDiscrepancies measures native statuses that Desktop disagreed
// with. The server's status always decides.
func (s *Service) recordStatusDiscrepancies(count int64) {
	if s.operational != nil {
		for range count {
			operational.Record(s.operational, "exam_attempt", "native_status_discrepancy", nil)
		}
	}
}
