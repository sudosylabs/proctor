// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/delivery"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ResourceContent opens the exact resource selected by the attempt Store.
type ResourceContent interface {
	OpenExamResource(context.Context, model.FileRevisionID, model.FileRenditionID) (io.ReadCloser, error)
}

// Content supplies byte storage to the parts when the attempt area is composed.
type Content interface {
	ResourceContent
	integrity.Content
	submission.Content
}

// DesktopBuildResolver maps a principal, or the build identity a native
// delivery source declares, to a known Desktop build.
type DesktopBuildResolver interface {
	ResolveNativeDeliveryBuild(context.Context, delivery.NativeDeliveryBuildIdentity) (model.DesktopBuildTuple, error)
	ResolveAttemptDesktopBuild(context.Context, model.Principal) (DesktopBuildResolution, error)
	// AssessDesktopBuilds reports whether each build would be admitted now.
	AssessDesktopBuilds(context.Context, []model.DesktopBuildTuple) ([]bool, error)
}

// Dependencies are the collaborators New validates once.
type Dependencies struct {
	Persistence        store.ExamAttemptStore
	FocusLoss          store.ExamFocusLossStore
	SecurityPreflight  store.SecurityPreflightStore
	NativeDelivery     store.NativeDeliveryStore
	BrowserDelivery    store.BrowserDeliveryStore
	DeliveryBudget     store.DeliveryBudgetStore
	Submissions        store.ExamSubmissionStore
	Sittings           store.ExamSittingStore
	Managers           SittingManagerAuthorizer
	Auditor            *access.Auditor
	Publisher          examnotify.Publisher
	Security           access.SessionInvalidator
	Bindings           realtime.BindingInvalidator
	Content            Content
	Mail               submission.ReceiptMail
	DesktopBuilds      DesktopBuildResolver
	Now                func() time.Time
	NewAttemptID       func() model.ExamAttemptID
	NewWorkspaceID     func() model.ExamAttemptWorkspaceID
	NewParticipation   func() model.AttemptParticipationID
	NewConnection      func() model.AttemptConnectionID
	NewEvidence        func() model.IntegrityEvidenceID
	NewFlag            func() model.IntegrityFlagID
	NewSuspension      func() model.AttemptSuspensionID
	NewFocusLossSignal func() model.FocusLossSignalID
	NewDiscrepancy     func() model.IntegrityDiscrepancyID
	NewSubmission      func() model.SubmissionID
	NewReceiptCode     func() model.SubmissionReceiptCode
	// NewDomainEvent and NewJob propose the exam.attempt.submitted outbox row
	// and its dispatch job, committed with every fresh seal.
	NewDomainEvent func() model.DomainEventID
	NewJob         func() model.JobID
	Operational    operational.Recorder
	// EnvironmentWaker is optional: without one, the environment owner's
	// backstop finds a candidate's workspace change.
	EnvironmentWaker EnvironmentWaker
	// EnvironmentSettler is optional for deployments without execution hosts.
	EnvironmentSettler submission.EnvironmentSettler
	Environments       store.AttemptEnvironmentStore
}

// Service composes the attempt parts and serves the remaining presentation
// and manager views. The parts share one live and one delivery lane per node.
type Service struct {
	*ParticipationService
	*IntegrityService
	*DeliveryService
	*SubmissionService

	attempts store.ExamAttemptStore

	sittings  store.ExamSittingStore
	managers  *sitting.Service
	auditor   access.MutationAuditAdapter
	publisher examnotify.Publisher
	bindings  realtime.BindingInvalidator
	// evidenceHints sends exam_attempt.evidence.changed at most once per
	// attempt per evidenceHintWindow.
	evidenceHints *realtime.ThrottledPublisher
	content       ResourceContent
	desktopBuilds DesktopBuildResolver
	now           func() time.Time

	environments EnvironmentWaker
	// environmentStore is nil when no attempt has an environment.
	environmentStore store.AttemptEnvironmentStore

	liveControls     controlAdmission
	deliveryControls controlAdmission
}

// New fails when a required collaborator is missing. Operational and the
// three environment collaborators are optional.
func New(deps Dependencies) (*Service, error) {
	if deps.Persistence == nil ||
		deps.FocusLoss == nil ||
		deps.SecurityPreflight == nil ||
		deps.NativeDelivery == nil ||
		deps.BrowserDelivery == nil ||
		deps.DeliveryBudget == nil ||
		deps.Submissions == nil ||
		deps.Sittings == nil ||
		deps.Managers.Sittings == nil ||
		deps.Auditor == nil ||
		deps.Publisher == nil ||
		deps.Content == nil ||
		deps.Mail.Composer == nil ||
		deps.Mail.Users == nil ||
		deps.Mail.Sittings == nil ||
		deps.Mail.Revisions == nil ||
		deps.DesktopBuilds == nil ||
		deps.Now == nil ||
		deps.NewAttemptID == nil ||
		deps.NewWorkspaceID == nil ||
		deps.NewParticipation == nil ||
		deps.NewConnection == nil ||
		deps.NewEvidence == nil ||
		deps.NewFlag == nil ||
		deps.NewSuspension == nil ||
		deps.NewFocusLossSignal == nil ||
		deps.NewDiscrepancy == nil ||
		deps.NewSubmission == nil ||
		deps.NewReceiptCode == nil ||
		deps.NewDomainEvent == nil ||
		deps.NewJob == nil {
		return nil, errors.New("Exam Attempt dependencies are required")
	}
	evidenceHints, err := realtime.NewThrottledPublisher(deps.Publisher, evidenceHintWindow, nil, nil)
	if err != nil {
		return nil, err
	}

	service := &Service{
		evidenceHints:    evidenceHints,
		attempts:         deps.Persistence,
		sittings:         deps.Sittings,
		managers:         deps.Managers.Sittings,
		auditor:          deps.Auditor.MutationAudit(),
		publisher:        deps.Publisher,
		bindings:         deps.Bindings,
		content:          deps.Content,
		desktopBuilds:    deps.DesktopBuilds,
		now:              deps.Now,
		environments:     deps.EnvironmentWaker,
		environmentStore: deps.Environments,
		liveControls:     controlAdmission{lane: liveControlLane},
		deliveryControls: controlAdmission{lane: deliveryControlLane},
	}
	live := &service.liveControls
	now := deps.Now
	service.ParticipationService, err = participation.New(participation.Dependencies{
		Attempts: deps.Persistence, Sittings: deps.Sittings, SittingAccess: deps.Managers.Sittings,
		Auditor: deps.Auditor, Publisher: deps.Publisher, Security: deps.Security,
		Bindings: deps.Bindings, EnvironmentWaker: deps.EnvironmentWaker, EvidenceHints: evidenceHints,
		DesktopBuilds: deps.DesktopBuilds, Now: now, Operational: deps.Operational,
		EnterLiveControl: func(ctx context.Context, inv invocation.Invocation) (func(), error) {
			return live.enter(ctx, inv.Principal().UserID, now())
		},
		NewAttempt: deps.NewAttemptID, NewWorkspace: deps.NewWorkspaceID,
		NewParticipation: deps.NewParticipation, NewConnection: deps.NewConnection,
		NewEvidence: deps.NewEvidence, NewFlag: deps.NewFlag, NewSuspension: deps.NewSuspension,
	})
	if err != nil {
		return nil, err
	}
	service.SubmissionService, err = newSubmissionService(deps)
	if err != nil {
		return nil, err
	}
	service.DeliveryService = newDeliveryService(service, deps)
	service.IntegrityService = newIntegrityService(service, deps)
	return service, nil
}
