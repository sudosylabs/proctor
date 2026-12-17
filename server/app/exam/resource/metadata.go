// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package resource

import (
	"context"
	"strings"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type EditMetadataCommand struct {
	ExamID                model.ExamID
	ResourceID            model.ExamResourceID
	ExpectedDraftRevision int64
	DisplayName           *string
	DescriptionMarkdown   *string
	IdempotencyKey        string
}

// EditExamResourceMetadata leaves a nil field unchanged; at least one must be
// set. It is fenced by ExpectedDraftRevision.
func (s *Service) EditExamResourceMetadata(
	ctx context.Context,
	inv invocation.Invocation,
	command EditMetadataCommand,
) (_ store.ExamResourceReceipt, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !command.ExamID.IsValid() ||
		!command.ResourceID.IsValid() ||
		command.ExpectedDraftRevision < 1 ||
		command.DisplayName == nil && command.DescriptionMarkdown == nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "identity")
	}

	command.DisplayName = cloneStringPointer(command.DisplayName)
	if command.DisplayName != nil {
		*command.DisplayName = strings.TrimSpace(*command.DisplayName)
	}

	command.DescriptionMarkdown = cloneStringPointer(command.DescriptionMarkdown)
	commandIdempotency, err := prepareMetadataIdempotency(inv, command)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}

	authorization, err := s.authorizeExam(ctx, inv, command.ExamID, true)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}
	change, err := s.beginChange(ctx, inv, authorization, command.ExamID, command.ExpectedDraftRevision, "edit_resource_metadata",
		map[string]any{"exam_resource_id": command.ResourceID.String()})
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}
	result, err := s.resources.UpdateMetadata(ctx, &store.ExamResourceMetadataUpdate{
		ExamDraftContentChange: change,
		ResourceID:             command.ResourceID,
		DisplayName:            command.DisplayName,
		DescriptionMarkdown:    command.DescriptionMarkdown,
	}, commandIdempotency)
	return s.finishChange(ctx, change, result, err)
}

func cloneStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
