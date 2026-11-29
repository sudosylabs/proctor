// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package submission seals attempts and reads retained submissions.
package submission

import (
	"context"
	"errors"
	"io"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AttemptReader supplies the manager's attempt scope before an end by a manager.
type AttemptReader interface {
	Get(context.Context, model.ExamID, model.ExamAttemptID) (*store.ExamAttemptManagerSnapshot, error)
}

// SittingReader supplies the class and exam of the authorized sitting.
type SittingReader interface {
	Resolve(context.Context, model.ExamSittingID) (*store.ExamSittingSnapshot, error)
}

// Content opens the protected files selected from a retained submission.
type Content interface {
	OpenStarterWorkspaceObject(context.Context, model.StarterWorkspaceObjectID) (io.ReadCloser, error)
	OpenAttemptWorkspaceObject(context.Context, model.AttemptWorkspaceObjectID) (io.ReadCloser, error)
}

// EnvironmentSettler harvests the guest's changes into an attempt's workspace
// before its seal. Settle returns once the settle is done or its bounded budget
// is spent; AwaitPendingSettle only waits, within what is left of the budget,
// for a settle a closing sitting already asked for. An incomplete settle is
// recorded as an execution gap, never returned as a refusal, so the seal always
// goes ahead.
type EnvironmentSettler interface {
	Settle(ctx context.Context, attemptID model.ExamAttemptID)
	AwaitPendingSettle(ctx context.Context, attemptID model.ExamAttemptID)
}

// Dependencies are the services that seal or serve a submission.
type Dependencies struct {
	Persistence    store.ExamSubmissionStore
	Attempts       AttemptReader
	Sittings       SittingReader
	Managers       *sitting.Service
	Auditor        *access.Auditor
	Publisher      examnotify.Publisher
	Bindings       realtime.BindingInvalidator
	Content        Content
	Mail           ReceiptMail
	Settler        EnvironmentSettler
	Operational    operational.Recorder
	NewSubmission  func() model.SubmissionID
	NewReceiptCode func() model.SubmissionReceiptCode
	NewDomainEvent func() model.DomainEventID
	NewJob         func() model.JobID
}

// Service owns candidate, manager, and automatic seals, and retained reads.
type Service struct {
	submissions      store.ExamSubmissionStore
	attempts         AttemptReader
	sittings         SittingReader
	managers         *sitting.Service
	views            ViewAuthorizer
	auditor          access.MutationAuditAdapter
	systemAuditor    access.SystemAuditAdapter
	publisher        examnotify.Publisher
	bindings         realtime.BindingInvalidator
	content          Content
	mail             ReceiptMail
	settler          EnvironmentSettler
	operational      operational.Recorder
	newSubmissionID  func() model.SubmissionID
	newReceiptCode   func() model.SubmissionReceiptCode
	newDomainEventID func() model.DomainEventID
	newJobID         func() model.JobID
}

// New checks the collaborators once. The environment and metrics are optional.
func New(deps Dependencies) (*Service, error) {
	if deps.Persistence == nil || deps.Attempts == nil || deps.Sittings == nil || deps.Managers == nil ||
		deps.Auditor == nil || deps.Publisher == nil || deps.Content == nil || deps.Mail.Composer == nil ||
		deps.Mail.Users == nil || deps.Mail.Sittings == nil || deps.Mail.Revisions == nil ||
		deps.NewSubmission == nil || deps.NewReceiptCode == nil || deps.NewDomainEvent == nil || deps.NewJob == nil {
		return nil, errors.New("Exam Submission dependencies are required")
	}
	return &Service{
		submissions:      deps.Persistence,
		attempts:         deps.Attempts,
		sittings:         deps.Sittings,
		managers:         deps.Managers,
		views:            ViewAuthorizer{Sittings: deps.Managers, Submissions: deps.Persistence, Audit: deps.Auditor},
		auditor:          deps.Auditor.MutationAudit(),
		systemAuditor:    deps.Auditor.SystemAudit(),
		publisher:        deps.Publisher,
		bindings:         deps.Bindings,
		content:          deps.Content,
		mail:             deps.Mail,
		settler:          deps.Settler,
		operational:      deps.Operational,
		newSubmissionID:  deps.NewSubmission,
		newReceiptCode:   deps.NewReceiptCode,
		newDomainEventID: deps.NewDomainEvent,
		newJobID:         deps.NewJob,
	}, nil
}

func (s *Service) failAudit(ctx context.Context, auditID model.AuditEventID, err error) error {
	return attemptfault.FailAudit(ctx, s.auditor, auditID, err)
}

func (s *Service) recordOperational(event string, err error) {
	if s.operational != nil {
		operational.Record(s.operational, "exam_attempt", event, err)
	}
}
