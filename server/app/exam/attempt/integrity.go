// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// IntegrityService exposes the attempt's integrity entry points.
type IntegrityService = integrity.Service

type FocusLossCommand = integrity.FocusLossCommand
type FocusLossEvaluation = integrity.FocusLossEvaluation
type PrepareSecurityPreflightCommand = integrity.PrepareSecurityPreflightCommand
type ReportSecurityPreflightCommand = integrity.ReportSecurityPreflightCommand
type UpdateExamSecurityCommand = integrity.UpdateExamSecurityCommand
type RequestScreenClipCommand = integrity.RequestScreenClipCommand
type RequestScreenClipResult = integrity.RequestScreenClipResult
type UploadScreenClipChunkCommand = integrity.UploadScreenClipChunkCommand
type BeginScreenClipUploadCommand = integrity.BeginScreenClipUploadCommand
type CompleteScreenClipUploadCommand = integrity.CompleteScreenClipUploadCommand
type ScreenClipQuery = integrity.ScreenClipQuery
type PlayScreenClipResult = integrity.PlayScreenClipResult
type StartBrowserActivityCommand = integrity.StartBrowserActivityCommand
type AppendBrowserActivityCommand = integrity.AppendBrowserActivityCommand
type BrowserActivityPageQuery = integrity.BrowserActivityPageQuery
type BrowserActivityPage = integrity.BrowserActivityPage

const ScreenClipPlaybackOperation = integrity.ScreenClipPlaybackOperation

func newIntegrityService(s *Service, deps Dependencies) *IntegrityService {
	return integrity.New(integrity.Dependencies{
		Effects:  s.integrityPublisher(),
		Attempts: deps.Persistence, Sittings: deps.Sittings, FocusLoss: deps.FocusLoss,
		SecurityPreflight: deps.SecurityPreflight, BrowserDelivery: deps.BrowserDelivery, DeliveryBudget: deps.DeliveryBudget,
		Managers: deps.Managers, ManagerAudit: deps.Managers.Audit, Auditor: deps.Auditor.MutationAudit(),
		Content: deps.Content, Publisher: deps.Publisher, Operational: deps.Operational, Now: deps.Now,
		NewEvidence: deps.NewEvidence, NewFlag: deps.NewFlag, NewSuspension: deps.NewSuspension,
		NewFocusLossSignal: deps.NewFocusLossSignal, NewDiscrepancy: deps.NewDiscrepancy,
		EnterLiveControl: func(ctx context.Context, inv invocation.Invocation) (func(), error) {
			return s.enterControl(ctx, inv, true)
		},
		EnterDeliveryControl: func(ctx context.Context, inv invocation.Invocation) (func(), error) {
			return s.enterControl(ctx, inv, false)
		},
		ResolveDesktopBuild: func(ctx context.Context, principal model.Principal) (model.DesktopBuildTuple, int64, error) {
			build, err := deps.DesktopBuilds.ResolveAttemptDesktopBuild(ctx, principal)
			return build.Build, build.CompatibilityPolicyRevision, err
		},
		CandidateCapabilities: func(ctx context.Context, inv invocation.Invocation, proof CandidateAccess) (store.CandidateRuntimeCapabilities, error) {
			presentation, err := s.GetCandidateExamPresentation(ctx, inv, proof)
			return presentation.RuntimeCapabilities, err
		},
		BrowserDeliveryFailure: s.DeliveryService.BrowserDeliveryFailure,
	})
}
