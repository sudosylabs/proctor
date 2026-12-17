// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// EditDraftCommand changes one part of a draft the caller last saw at
// ExpectedDraftRevision.
type EditDraftCommand struct {
	ExamID                model.ExamID
	ExpectedDraftRevision int64
	Change                model.ExamDraftChange
	IdempotencyKey        string
}

// EditedDraft is where an accepted edit left the draft. Changed is false when
// the draft already said what was submitted.
type EditedDraft struct {
	ExamID    model.ExamID
	Revision  int64
	UpdatedAt time.Time
	Changed   bool
}

// EditDraft changes one part of an exam's draft. Published revisions, and the
// sittings that follow them, are not affected.
//
// Submitting what the draft already says succeeds and is audited, but neither
// advances the revision nor tells anyone the draft changed. Submitting a
// command again under its key returns what the first submission did.
func (a *Authoring) EditDraft(ctx context.Context, inv invocation.Invocation, command EditDraftCommand) (_ EditedDraft, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	principal := inv.Principal()
	if principal.Validate() != nil || !command.ExamID.IsValid() || command.ExpectedDraftRevision < 1 {
		return EditedDraft{}, apperror.Invalid("exam.invalid", "draft_revision")
	}
	edit, err := a.describeDraftEdit(command.Change)
	if err != nil {
		return EditedDraft{}, err
	}
	key, err := idempotency.Require(inv, edit.idempotencyOperation, command.IdempotencyKey, struct {
		ExamID                string `json:"exam_id"`
		ExpectedDraftRevision int64  `json:"expected_draft_revision"`
		Change                any    `json:"change"`
	}{command.ExamID.String(), command.ExpectedDraftRevision, edit.content})
	if err != nil {
		return EditedDraft{}, err
	}

	examAccess, err := a.exams.Access(ctx, command.ExamID, principal.UserID)
	if err != nil {
		return EditedDraft{}, examStoreErrors.Translate(err)
	}
	action, err := a.actionForAccess(ctx, principal.UserID, examAccess, model.TimeUTC(a.now()), model.ActionExamManage, model.ActionExamManageOverride)
	if err != nil {
		return EditedDraft{}, err
	}
	resource := model.Resource{Type: model.ResourceExam, ID: command.ExamID.String()}
	if err = a.authorizer.Authorize(ctx, inv, action, resource); err != nil {
		return EditedDraft{}, err
	}

	details := map[string]any{
		"exam_id":                 command.ExamID.String(),
		"expected_draft_revision": command.ExpectedDraftRevision,
	}
	maps.Copy(details, edit.auditDetails)
	auditID, err := a.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     action,
		Resource:   resource,
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    examAccess.Exam.AcademicUnitID.String(),
		Operation:  edit.auditOperation,
		Value:      details,
	})
	if err != nil {
		return EditedDraft{}, err
	}

	receipt, err := a.exams.EditDraft(ctx, &store.ExamDraftEdit{
		ExamID:           command.ExamID,
		Principal:        principal,
		Action:           action,
		ExpectedRevision: command.ExpectedDraftRevision,
		Change:           command.Change,
		AuditEventID:     auditID,
	}, key)
	if err != nil {
		failures := examDraftEditStoreErrors
		failures.InvalidField = edit.part
		failure := failures.Translate(err)
		return EditedDraft{}, errors.Join(failure, a.auditor.Fail(ctx, auditID, apperror.CodeOf(failure, "exam.unavailable")))
	}

	if receipt.Changed && !receipt.Replayed {
		if effectErr := a.publishDraftUpdated(ctx, command.ExamID, receipt.Revision); effectErr != nil {
			a.publisher.Report(ctx, "exam_draft_updated", effectErr)
		}
	}
	return EditedDraft{
		ExamID:    command.ExamID,
		Revision:  receipt.Revision,
		UpdatedAt: receipt.UpdatedAt,
		Changed:   receipt.Changed,
	}, nil
}

// draftEditDescription is how one kind of change is named and recorded.
type draftEditDescription struct {
	// part names the change to a caller whose input is refused.
	part                 string
	idempotencyOperation string
	auditOperation       string
	// auditDetails says only whether something was turned on or how often it
	// may be used. Authored text and profile names stay out of the audit.
	auditDetails map[string]any
	// content is the change in the stable spelling that tells a repeated
	// request from a different one under the same key.
	content any
}

// describeDraftEdit checks a change by itself and describes it. A new kind of
// change needs a case here.
func (a *Authoring) describeDraftEdit(change model.ExamDraftChange) (draftEditDescription, error) {
	var edit draftEditDescription
	switch change := change.(type) {
	case model.ExamDraftText:
		edit = draftEditDescription{
			part:                 "draft",
			idempotencyOperation: "exam.draft.text.edit",
			auditOperation:       "edit_draft_text",
			content: struct {
				Title                *string `json:"title"`
				InstructionsMarkdown *string `json:"instructions_markdown"`
			}{change.Title, change.InstructionsMarkdown},
		}
	case model.FocusLossPolicy:
		edit = draftEditDescription{
			part:                 "focus_loss",
			idempotencyOperation: "exam.draft.focus_loss.configure",
			auditOperation:       "configure_draft_focus_loss",
			content: struct {
				Enabled                     bool   `json:"enabled"`
				MinimumDurationMilliseconds int64  `json:"minimum_duration_milliseconds"`
				IncidentCount               int    `json:"incident_count"`
				WindowMilliseconds          int64  `json:"window_milliseconds"`
				Outcome                     string `json:"outcome"`
			}{change.Enabled, change.MinimumDuration.Milliseconds(), change.IncidentCount, change.Window.Milliseconds(), string(change.Outcome)},
		}
	case model.HelpPolicy:
		edit = draftEditDescription{
			part:                 "help",
			idempotencyOperation: "exam.draft.help.configure",
			auditOperation:       "configure_draft_help",
			auditDetails:         map[string]any{"help_enabled": change.Enabled, "help_requests": change.Requests},
			content: struct {
				Enabled  bool `json:"enabled"`
				Requests int  `json:"requests"`
			}{change.Enabled, change.Requests},
		}
	case model.ExecutionPolicy:
		edit = draftEditDescription{
			part:                 "execution",
			idempotencyOperation: "exam.draft.execution.configure",
			auditOperation:       "configure_draft_execution",
			auditDetails:         map[string]any{"execution_enabled": change.Enabled},
			content: struct {
				Enabled     bool                `json:"enabled"`
				ProfileID   string              `json:"profile_id"`
				RecordInput bool                `json:"record_input"`
				Terminals   int                 `json:"terminals"`
				Preview     model.PreviewPolicy `json:"preview"`
			}{change.Enabled, change.Profile.String(), change.RecordInput, change.Terminals, change.Preview.Clone()},
		}
	case model.AssistantPolicy:
		content, err := model.EncodeAssistantPolicy(change)
		if err != nil {
			return draftEditDescription{}, apperror.Invalid("exam.invalid", "assistant").Wrap(err)
		}
		edit = draftEditDescription{
			part:                 "assistant",
			idempotencyOperation: "exam.draft.assistant.configure",
			auditOperation:       "configure_draft_assistant",
			auditDetails:         map[string]any{"assistant_enabled": change.Enabled},
			content:              json.RawMessage(content),
		}
	case model.NativeSecurityPolicy:
		edit = draftEditDescription{
			part:                 "native_policy",
			idempotencyOperation: "exam.draft.native_policy.configure",
			auditOperation:       "configure_draft_native_policy",
			content:              change,
		}
	case model.BrowserPolicy:
		if err := change.ValidateInstitutionOrigin(a.institutionOrigin); err != nil {
			return draftEditDescription{}, apperror.Invalid("exam.invalid", "browser_policy").Wrap(err)
		}
		content, err := model.EncodeBrowserPolicy(change)
		if err != nil {
			return draftEditDescription{}, apperror.Invalid("exam.invalid", "browser_policy").Wrap(err)
		}
		edit = draftEditDescription{
			part:                 "browser_policy",
			idempotencyOperation: "exam.draft.browser_policy.configure",
			auditOperation:       "configure_draft_browser_policy",
			auditDetails:         map[string]any{"browser_policy_enabled": change.Enabled},
			content:              json.RawMessage(content),
		}
	default:
		// Reached only if a route sends a kind that has no case here.
		return draftEditDescription{}, apperror.New("exam.unavailable").Wrap(fmt.Errorf("describe exam draft edit: unknown change %T", change))
	}
	if err := change.Validate(); err != nil {
		return draftEditDescription{}, apperror.Invalid("exam.invalid", edit.part).Wrap(err)
	}
	return edit, nil
}
