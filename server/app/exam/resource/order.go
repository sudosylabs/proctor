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

type ReorderCommand struct {
	ExamID                model.ExamID
	ExpectedDraftRevision int64
	ResourceIDs           []model.ExamResourceID
	IdempotencyKey        string
}

// ReorderExamResources sets the draft's resource order, fenced by
// ExpectedDraftRevision. ResourceIDs must not repeat.
func (s *Service) ReorderExamResources(
	ctx context.Context,
	inv invocation.Invocation,
	c ReorderCommand,
) (_ store.ExamResourceReceipt, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	c.ResourceIDs = append([]model.ExamResourceID(nil), c.ResourceIDs...)
	if !c.ExamID.IsValid() || c.ExpectedDraftRevision < 1 {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "identity")
	}
	if len(c.ResourceIDs) > model.ExamResourceMaximumCount {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "resource_ids")
	}

	input := &store.ExamResourceReorder{ResourceIDs: c.ResourceIDs}
	if err := input.Validate(); err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "resource_ids")
	}

	ids := make([]string, len(c.ResourceIDs))
	for index, id := range c.ResourceIDs {
		ids[index] = id.String()
	}

	commandIdempotency, err := prepareResourceIdempotency(
		inv,
		idempotencyOperationReorderResources,
		c.IdempotencyKey,
		c.ExamID,
		c.ExpectedDraftRevision,
		"",
		"",
		"",
		"",
		0,
		"",
		ids,
	)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}

	authorization, err := s.authorizeExam(ctx, inv, c.ExamID, true)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}

	change, err := s.beginChange(ctx, inv, authorization, c.ExamID, c.ExpectedDraftRevision, "reorder_resources",
		map[string]any{"resource_count": len(c.ResourceIDs)})
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}
	input.ExamDraftContentChange = change
	result, err := s.resources.Reorder(ctx, input, commandIdempotency)
	return s.finishChange(ctx, change, result, err)
}
