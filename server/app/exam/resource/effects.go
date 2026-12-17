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
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// beginChange records the attempt to change an exam's resources, in an audit
// that survives a failed change, and returns what the Store needs to make it.
func (s *Service) beginChange(
	ctx context.Context,
	inv invocation.Invocation,
	authorization authorizationDecision,
	examID model.ExamID,
	expectedDraftRevision int64,
	operation string,
	details map[string]any,
) (store.ExamDraftContentChange, error) {
	details["exam_id"] = examID.String()
	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     authorization.action,
		Resource:   model.Resource{Type: model.ResourceExam, ID: examID.String()},
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    authorization.academicUnitID.String(),
		Operation:  operation,
		Value:      details,
	})
	if err != nil {
		return store.ExamDraftContentChange{}, err
	}
	return store.ExamDraftContentChange{
		ExamID:                examID,
		Authority:             store.ExamAuthority{Principal: inv.Principal(), Action: authorization.action},
		ExpectedDraftRevision: expectedDraftRevision,
		AuditEventID:          auditID,
	}, nil
}

// finishChange presents what the Store did with a change to one resource, and
// tells other editors when the draft moved.
func (s *Service) finishChange(
	ctx context.Context,
	change store.ExamDraftContentChange,
	result *store.ExamResourceCommandResult,
	err error,
) (store.ExamResourceRecord, error) {
	if err != nil {
		return store.ExamResourceRecord{}, s.failAudit(ctx, change.AuditEventID, err)
	}
	if result == nil || result.Value == nil {
		return store.ExamResourceRecord{}, apperror.New("exam.resource.unavailable").Wrap(errors.New("exam store returned no resource"))
	}
	if result.Changed && !result.Replayed {
		s.publishDraftUpdated(ctx, change.ExamID, result.Value.DraftRevision)
	}
	return *result.Value, nil
}

// publishDraftUpdated announces a committed change. The change stands if the
// announcement fails.
func (s *Service) publishDraftUpdated(ctx context.Context, examID model.ExamID, draftRevision int64) {
	event, err := realtime.NewExamDraftUpdatedEvent(examID, draftRevision)
	if err == nil {
		err = s.publisher.Publish(ctx, event)
	}
	if err != nil {
		s.publisher.Report(ctx, "exam_resource_changed", err)
	}
}
