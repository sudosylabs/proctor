// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ConfigureDraftHelpCommand is the input of ConfigureExamDraftHelp.
type ConfigureDraftHelpCommand struct {
	ExamID                model.ExamID
	ExpectedDraftRevision int64
	Help                  model.HelpPolicy
	IdempotencyKey        string
}

// ConfigureExamDraftHelp replaces only the draft's help policy: whether
// candidates may ask for help, and how many times in one Attempt.
func (a *Authoring) ConfigureExamDraftHelp(
	ctx context.Context,
	inv invocation.Invocation,
	command ConfigureDraftHelpCommand,
) (_ View, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	principal := inv.Principal()
	if principal.Validate() != nil || !command.ExamID.IsValid() || command.ExpectedDraftRevision < 1 {
		return View{}, apperror.Invalid("exam.invalid", "draft_revision")
	}
	input := &store.ExamDraftHelpUpdate{Help: command.Help}
	if err := input.Validate(); err != nil {
		return View{}, apperror.Invalid("exam.invalid", "help").Wrap(err)
	}
	commandIdempotency, err := idempotency.Require(inv, idempotencyOperationConfigureDraftHelp, command.IdempotencyKey, struct {
		ExamID                string `json:"exam_id"`
		ExpectedDraftRevision int64  `json:"expected_draft_revision"`
		Enabled               bool   `json:"enabled"`
		Requests              int    `json:"requests"`
	}{command.ExamID.String(), command.ExpectedDraftRevision, command.Help.Enabled, command.Help.Requests})
	if err != nil {
		return View{}, err
	}

	at := model.TimeUTC(a.now())
	examAccess, err := a.exams.Access(ctx, command.ExamID, principal.UserID)
	if err != nil {
		return View{}, examStoreErrors.Translate(err)
	}
	action, err := a.actionForAccess(ctx, principal.UserID, examAccess, at, model.ActionExamManage, model.ActionExamManageOverride)
	if err != nil {
		return View{}, err
	}
	resource := model.Resource{Type: model.ResourceExam, ID: command.ExamID.String()}
	if err = a.authorizer.Authorize(ctx, inv, action, resource); err != nil {
		return View{}, err
	}

	snapshot, err := a.exams.Get(ctx, command.ExamID, principal.UserID)
	if err != nil {
		return View{}, examStoreErrors.Translate(err)
	}
	candidate := *snapshot.Draft
	changed, err := candidate.ApplyHelpPolicy(command.Help, at)
	if err != nil {
		return View{}, apperror.Invalid("exam.invalid", "help").Wrap(err)
	}
	if !changed && snapshot.Draft.Revision == command.ExpectedDraftRevision && !snapshot.Exam.IsArchived() {
		return View{}, apperror.New("exam.draft.no_changes")
	}

	auditID, err := a.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     action,
		Resource:   resource,
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    examAccess.Exam.AcademicUnitID.String(),
		Operation:  "configure_draft_help",
		Value: map[string]any{
			"exam_id":                 command.ExamID.String(),
			"expected_draft_revision": command.ExpectedDraftRevision,
			"draft_revision":          command.ExpectedDraftRevision + 1,
			"help_enabled":            command.Help.Enabled,
			"help_requests":           command.Help.Requests,
		},
	})
	if err != nil {
		return View{}, err
	}

	input.ExamID = command.ExamID
	input.ActorUserID = principal.UserID
	input.ManagerOverride = action == model.ActionExamManageOverride
	input.ExpectedRevision = command.ExpectedDraftRevision
	input.UpdatedAt = candidate.UpdatedAt
	input.AuditEventID = auditID
	input.AuditAt = at
	result, err := a.exams.UpdateDraftHelp(ctx, input, commandIdempotency)
	if err != nil {
		mapped := examStoreErrors.Translate(err)
		if auditErr := a.auditor.Fail(ctx, auditID, apperror.CodeOf(mapped, "exam.unavailable")); auditErr != nil {
			return View{}, errors.Join(mapped, auditErr)
		}
		return View{}, mapped
	}
	if !result.Replayed {
		if effectErr := a.publishDraftUpdated(ctx, result.Value.Exam.ID, result.Value.Draft.Revision); effectErr != nil {
			a.publisher.Report(ctx, "exam_draft_updated", effectErr)
		}
	}
	return projectView(result.Value), nil
}
