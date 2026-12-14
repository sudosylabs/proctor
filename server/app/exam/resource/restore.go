// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package resource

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

const idempotencyOperationRestoreResourceContent = "exam.resource.content.restore"

type RestoreContentCommand struct {
	ExamID                model.ExamID
	ResourceID            model.ExamResourceID
	FromRevisionID        model.ExamRevisionID
	ExpectedDraftRevision int64
	IdempotencyKey        string
}

// RestoreExamResourceContent makes an active resource show the file a
// published revision froze for it again. Name, description and position stay
// as they are. It is fenced by ExpectedDraftRevision.
func (s *Service) RestoreExamResourceContent(
	ctx context.Context,
	inv invocation.Invocation,
	command RestoreContentCommand,
) (_ store.ExamResourceRecord, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !command.ExamID.IsValid() || !command.ResourceID.IsValid() || !command.FromRevisionID.IsValid() || command.ExpectedDraftRevision < 1 {
		return store.ExamResourceRecord{}, apperror.Invalid("exam.resource.invalid", "identity")
	}

	commandIdempotency, err := idempotency.Require(inv, idempotencyOperationRestoreResourceContent, command.IdempotencyKey, struct {
		ExamID                string `json:"exam_id"`
		ExpectedDraftRevision int64  `json:"expected_draft_revision"`
		ResourceID            string `json:"resource_id"`
		FromRevisionID        string `json:"from_revision_id"`
	}{command.ExamID.String(), command.ExpectedDraftRevision, command.ResourceID.String(), command.FromRevisionID.String()})
	if err != nil {
		return store.ExamResourceRecord{}, err
	}

	authorization, err := s.authorizeExam(ctx, inv, command.ExamID, true)
	if err != nil {
		return store.ExamResourceRecord{}, err
	}

	action := model.ActionExamManage
	if authorization.override {
		action = model.ActionExamManageOverride
	}
	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     action,
		Resource:   model.Resource{Type: model.ResourceExam, ID: command.ExamID.String()},
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    authorization.academicUnitID.String(),
		Operation:  "restore_resource_content",
		Value: map[string]any{"exam_id": command.ExamID.String(), "exam_resource_id": command.ResourceID.String(),
			"from_revision_id": command.FromRevisionID.String()},
	})
	if err != nil {
		return store.ExamResourceRecord{}, err
	}

	at := model.TimeUTC(s.now())
	result, err := s.resources.RestoreContent(ctx, &store.ExamResourceContentRestore{
		ExamID:                command.ExamID,
		ActorUserID:           inv.Principal().UserID,
		ManagerOverride:       authorization.override,
		ExpectedDraftRevision: command.ExpectedDraftRevision,
		ResourceID:            command.ResourceID,
		FromRevisionID:        command.FromRevisionID,
		ChangedAt:             at,
		AuditEventID:          auditID,
		AuditAt:               at,
	}, commandIdempotency)
	if err != nil {
		return store.ExamResourceRecord{}, s.failAudit(ctx, auditID, err)
	}
	if result == nil || result.Value == nil {
		return store.ExamResourceRecord{}, apperror.New("exam.resource.unavailable").Wrap(errors.New("missing restore outcome"))
	}

	s.publishChanged(ctx, result)
	return *result.Value, nil
}
