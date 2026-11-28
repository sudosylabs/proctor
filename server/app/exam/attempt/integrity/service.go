// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integrity

import (
	"context"
	"io"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AttemptStore carries the exam attempt operations the integrity service owns.
type AttemptStore interface {
	Get(context.Context, model.ExamID, model.ExamAttemptID) (*store.ExamAttemptManagerSnapshot, error)
	ResolveAttemptSitting(context.Context, model.ExamAttemptID) (*store.ExamAttemptSitting, error)
	UpdateSecurity(context.Context, *store.ExamAttemptSecurityUpdate) (model.SecurityControlResult, error)
	RequestScreenClip(context.Context, *store.ExamAttemptScreenClipRequest, *store.CommandIdempotency) (*store.ExamAttemptScreenClipResult, error)
	ListPendingScreenClips(context.Context, store.CandidateAttemptProof) ([]store.ExamAttemptScreenClipView, error)
	DeliverScreenClip(context.Context, *store.ExamAttemptScreenClipDelivery) (*store.ExamAttemptScreenClipView, error)
	BeginScreenClipUpload(context.Context, *store.ExamAttemptScreenClipUploadBegin) (*store.ExamAttemptScreenClipView, error)
	GetScreenClipUpload(context.Context, store.CandidateAttemptProof, model.ScreenClipID) (*store.ExamAttemptScreenClipUploadStatus, error)
	RecordScreenClipChunk(context.Context, *store.ExamAttemptScreenClipChunk) error
	CompleteScreenClipUpload(context.Context, *store.ExamAttemptScreenClipCompletion) (*store.ExamAttemptScreenClipView, error)
	ListAttemptScreenClips(context.Context, store.ExamAttemptClips) ([]store.ExamAttemptManagedScreenClip, error)
	GetAttemptScreenClip(context.Context, store.ExamAttemptClips, model.ScreenClipID) (*store.ExamAttemptScreenClipView, error)
}

// SittingStore resolves the scope used for integrity decisions and audits.
type SittingStore interface {
	Resolve(context.Context, model.ExamSittingID) (*store.ExamSittingSnapshot, error)
}

// BrowserStore writes live browser activity and reads its evidence.
type BrowserStore interface {
	StartBrowserActivity(context.Context, *store.BrowserActivitySourceStart) (*model.BrowserSourceStatus, error)
	AppendBrowserActivity(context.Context, *store.BrowserActivityAppend) (*model.BrowserActivityAcknowledgement, error)
	ListBrowserActivity(context.Context, store.BrowserActivityListOptions) ([]store.BrowserActivityRecord, error)
}

// LiveDeliveryTargets resolves the authority scope of a browser source report.
type LiveDeliveryTargets interface {
	ResolveLiveDeliveryTarget(context.Context, store.CandidateAttemptProof) (*store.DeliveryOwnerTarget, error)
}

// Content writes and opens the bytes of an authorized screen clip.
type Content interface {
	StageScreenClipChunk(context.Context, model.ScreenClipID, int, io.Reader, int64, string) error
	OpenScreenClipChunk(context.Context, model.ScreenClipID, int, int64, int64) (io.ReadCloser, error)
}

// Managers authorizes integrity operations against their sitting or submission.
type Managers interface {
	AuthorizeSittingManage(context.Context, invocation.Invocation, model.ExamSittingID) (access.ManagerAuthorization, error)
	AuthorizeScreenClipView(context.Context, invocation.Invocation, model.ExamSittingID, model.ExamAttemptID) (ScreenClipViewAuthorization, error)
	AuthorizeBrowserActivityView(context.Context, invocation.Invocation, model.ExamSittingID) (access.BrowserActivityAuthorization, error)
}

// ScreenClipViewAuthorization is what allowed a caller to see an attempt's
// clips, and so the audit a playback is recorded under. A sitting decision is
// scoped to the class, which the caller fills in once it resolves the sitting.
type ScreenClipViewAuthorization struct {
	Action    model.Action
	Resource  model.Resource
	ScopeType model.RoleScopeType
	ScopeID   string
}

// Dependencies contains the stores and capabilities integrity uses.
type Dependencies struct {
	Effects                attempteffects.Integrity
	Attempts               AttemptStore
	Sittings               SittingStore
	FocusLoss              store.ExamFocusLossStore
	SecurityPreflight      store.SecurityPreflightStore
	BrowserDelivery        BrowserStore
	DeliveryBudget         LiveDeliveryTargets
	Managers               Managers
	ManagerAudit           *access.Auditor
	Auditor                access.MutationAuditAdapter
	Content                Content
	Publisher              examnotify.Publisher
	Operational            operational.Recorder
	Now                    func() time.Time
	NewEvidence            func() model.IntegrityEvidenceID
	NewFlag                func() model.IntegrityFlagID
	NewSuspension          func() model.AttemptSuspensionID
	NewFocusLossSignal     func() model.FocusLossSignalID
	NewDiscrepancy         func() model.IntegrityDiscrepancyID
	EnterLiveControl       func(context.Context, invocation.Invocation) (func(), error)
	EnterDeliveryControl   func(context.Context, invocation.Invocation) (func(), error)
	ResolveDesktopBuild    func(context.Context, model.Principal) (model.DesktopBuildTuple, int64, error)
	CandidateCapabilities  func(context.Context, invocation.Invocation, attemptaccess.CandidateAccess) (store.CandidateRuntimeCapabilities, error)
	BrowserDeliveryFailure func(context.Context, store.BrowserDeliveryAccess, error) error
}

// Service owns focus loss, browser evidence, preflight and screen clips.
type Service struct {
	effects                attempteffects.Integrity
	attempts               AttemptStore
	sittings               SittingStore
	focusLoss              store.ExamFocusLossStore
	securityPreflight      store.SecurityPreflightStore
	browserDelivery        BrowserStore
	deliveryBudget         LiveDeliveryTargets
	managers               Managers
	managerAudit           *access.Auditor
	auditor                access.MutationAuditAdapter
	content                Content
	publisher              examnotify.Publisher
	operational            operational.Recorder
	now                    func() time.Time
	newEvidenceID          func() model.IntegrityEvidenceID
	newFlagID              func() model.IntegrityFlagID
	newSuspensionID        func() model.AttemptSuspensionID
	newFocusLossSignalID   func() model.FocusLossSignalID
	newDiscrepancyID       func() model.IntegrityDiscrepancyID
	enterLiveControl       func(context.Context, invocation.Invocation) (func(), error)
	enterDeliveryControl   func(context.Context, invocation.Invocation) (func(), error)
	desktopBuild           func(context.Context, model.Principal) (model.DesktopBuildTuple, int64, error)
	candidateCapabilities  func(context.Context, invocation.Invocation, attemptaccess.CandidateAccess) (store.CandidateRuntimeCapabilities, error)
	browserDeliveryFailure func(context.Context, store.BrowserDeliveryAccess, error) error
}

// New builds the integrity service from composed dependencies.
func New(deps Dependencies) *Service {
	return &Service{
		effects: deps.Effects, attempts: deps.Attempts, sittings: deps.Sittings, focusLoss: deps.FocusLoss,
		securityPreflight: deps.SecurityPreflight, browserDelivery: deps.BrowserDelivery, deliveryBudget: deps.DeliveryBudget,
		managers: deps.Managers, managerAudit: deps.ManagerAudit, auditor: deps.Auditor, content: deps.Content,
		publisher: deps.Publisher, operational: deps.Operational, now: deps.Now,
		newEvidenceID: deps.NewEvidence, newFlagID: deps.NewFlag, newSuspensionID: deps.NewSuspension,
		newFocusLossSignalID: deps.NewFocusLossSignal, newDiscrepancyID: deps.NewDiscrepancy,
		enterLiveControl: deps.EnterLiveControl, enterDeliveryControl: deps.EnterDeliveryControl,
		desktopBuild: deps.ResolveDesktopBuild, candidateCapabilities: deps.CandidateCapabilities,
		browserDeliveryFailure: deps.BrowserDeliveryFailure,
	}
}

var securityPreflightStoreErrors = attemptfault.StoreErrors.With(
	apperror.StoreRule{Kind: apperror.StoreSentinel, Sentinel: model.ErrNativeCatalogUnavailable, Code: "exam.security.catalog_missing"},
	apperror.StoreRule{
		Kind:     apperror.StoreSentinel,
		Sentinel: model.ErrNativeCoverageUnsupported,
		Code:     "exam.security.unsupported_capability",
	},
)

func (s *Service) failAudit(ctx context.Context, auditID model.AuditEventID, err error) error {
	return attemptfault.FailAudit(ctx, s.auditor, auditID, err)
}

func (s *Service) recordOperational(event string, err error) {
	if s.operational != nil {
		operational.Record(s.operational, "exam_attempt", event, err)
	}
}

func (s *Service) recordStatusDiscrepancies(count int64) {
	for range count {
		s.recordOperational("native_status_discrepancy", nil)
	}
}
