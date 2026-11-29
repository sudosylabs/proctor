// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package participation admits candidates and keeps their connections and
// participation leases current. PostgreSQL decides committed transitions.
package participation

import (
	"context"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// DesktopBuildResolution is the Desktop build resolved for a principal and the
// compatibility policy revision it was resolved under.
type DesktopBuildResolution struct {
	Build                       model.DesktopBuildTuple
	CompatibilityPolicyRevision int64
}

// EnvironmentWaker wakes the owner of an attempt's execution environment,
// wherever it runs. It never blocks.
type EnvironmentWaker interface {
	Wake(attemptID model.ExamAttemptID)
}

// DesktopBuildResolver resolves the registered Desktop's current build.
type DesktopBuildResolver interface {
	ResolveAttemptDesktopBuild(context.Context, model.Principal) (DesktopBuildResolution, error)
}

// Dependencies supplies participation stores, admission helpers and effects.
type Dependencies struct {
	Attempts              store.ExamAttemptParticipationStore
	Supervision           store.ExamAttemptSupervisionStore
	AttemptViews          store.ExamAttemptViewStore
	Sittings              store.ExamSittingStore
	SittingAccess         *sitting.Service
	Auditor               *access.Auditor
	Publisher             examnotify.Publisher
	Security              access.SessionInvalidator
	Bindings              realtime.BindingInvalidator
	DesktopBuilds         DesktopBuildResolver
	EnvironmentWaker      EnvironmentWaker
	Environments          store.AttemptEnvironmentStore
	CandidatePresentation func(context.Context, invocation.Invocation, CandidateAccess) (CorrectionPresentation, error)
	EvidenceHints         *realtime.ThrottledPublisher
	Now                   func() time.Time
	Operational           operational.Recorder
	EnterLiveControl      func(context.Context, invocation.Invocation) (func(), error)
	NewAttempt            func() model.ExamAttemptID
	NewWorkspace          func() model.ExamAttemptWorkspaceID
	NewParticipation      func() model.AttemptParticipationID
	NewConnection         func() model.AttemptConnectionID
	NewEvidence           func() model.IntegrityEvidenceID
	NewFlag               func() model.IntegrityFlagID
	NewSuspension         func() model.AttemptSuspensionID
}

// Service owns admission, renewal, expiry and manager transitions.
type Service struct {
	attempts              store.ExamAttemptParticipationStore
	supervision           store.ExamAttemptSupervisionStore
	attemptViews          store.ExamAttemptViewStore
	sittings              store.ExamSittingStore
	sittingAccess         *sitting.Service
	auditor               access.MutationAuditAdapter
	systemAuditor         access.SystemAuditAdapter
	publisher             examnotify.Publisher
	effects               Effects
	environmentStore      store.AttemptEnvironmentStore
	candidatePresentation func(context.Context, invocation.Invocation, CandidateAccess) (CorrectionPresentation, error)
	desktopBuilds         DesktopBuildResolver
	now                   func() time.Time
	operational           operational.Recorder
	enterLiveControl      func(context.Context, invocation.Invocation) (func(), error)
	newAttemptID          func() model.ExamAttemptID
	newWorkspaceID        func() model.ExamAttemptWorkspaceID
	newParticipationID    func() model.AttemptParticipationID
	newConnectionID       func() model.AttemptConnectionID
	newEvidenceID         func() model.IntegrityEvidenceID
	newFlagID             func() model.IntegrityFlagID
	newSuspensionID       func() model.AttemptSuspensionID
}

// New checks the dependencies before the service receives commands.
func New(deps Dependencies) (*Service, error) {
	if deps.Attempts == nil || deps.Supervision == nil || deps.AttemptViews == nil ||
		deps.Sittings == nil || deps.SittingAccess == nil ||
		deps.Auditor == nil || deps.Publisher == nil || deps.DesktopBuilds == nil ||
		deps.EvidenceHints == nil || deps.Now == nil || deps.EnterLiveControl == nil ||
		deps.NewAttempt == nil || deps.NewWorkspace == nil || deps.NewParticipation == nil ||
		deps.NewConnection == nil || deps.NewEvidence == nil || deps.NewFlag == nil || deps.NewSuspension == nil {
		return nil, errors.New("participation dependencies are required")
	}
	return &Service{
		attempts: deps.Attempts, supervision: deps.Supervision, attemptViews: deps.AttemptViews,
		sittings: deps.Sittings, sittingAccess: deps.SittingAccess,
		auditor: deps.Auditor.MutationAudit(), systemAuditor: deps.Auditor.SystemAudit(), publisher: deps.Publisher,
		environmentStore: deps.Environments, candidatePresentation: deps.CandidatePresentation,
		effects:       NewEffects(deps.Publisher, deps.Security, deps.Bindings, deps.EnvironmentWaker, deps.EvidenceHints),
		desktopBuilds: deps.DesktopBuilds, now: deps.Now, operational: deps.Operational, enterLiveControl: deps.EnterLiveControl,
		newAttemptID: deps.NewAttempt, newWorkspaceID: deps.NewWorkspace, newParticipationID: deps.NewParticipation,
		newConnectionID: deps.NewConnection, newEvidenceID: deps.NewEvidence, newFlagID: deps.NewFlag, newSuspensionID: deps.NewSuspension,
	}, nil
}

func (s *Service) recordOperational(event string, err error) {
	if s.operational != nil {
		operational.Record(s.operational, "exam_attempt", event, err)
	}
}
