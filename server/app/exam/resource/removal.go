// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package resource

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type RemoveCommand struct {
	ExamID                model.ExamID
	ResourceID            model.ExamResourceID
	ExpectedDraftRevision int64
	IdempotencyKey        string
}

// RemoveExamResource is fenced by ExpectedDraftRevision and safe to retry with
// the same idempotency key.
func (s *Service) RemoveExamResource(
	ctx context.Context,
	inv invocation.Invocation,
	c RemoveCommand,
) (_ store.ExamResourceReceipt, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !c.ExamID.IsValid() || !c.ResourceID.IsValid() || c.ExpectedDraftRevision < 1 {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "identity")
	}

	commandIdempotency, err := prepareResourceIdempotency(
		inv,
		idempotencyOperationRemoveResource,
		c.IdempotencyKey,
		c.ExamID,
		c.ExpectedDraftRevision,
		c.ResourceID.String(),
		"",
		"",
		"",
		0,
		"",
		nil,
	)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}

	authorization, err := s.authorizeExam(ctx, inv, c.ExamID, true)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}

	change, err := s.beginChange(ctx, inv, authorization, c.ExamID, c.ExpectedDraftRevision, "remove_resource",
		map[string]any{"exam_resource_id": c.ResourceID.String()})
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}
	result, err := s.resources.Remove(ctx, &store.ExamResourceRemoval{ExamDraftContentChange: change, ResourceID: c.ResourceID}, commandIdempotency)
	return s.finishChange(ctx, change, result, err)
}
