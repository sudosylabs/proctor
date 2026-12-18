// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package workspace

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

var publicFailures = apperror.Concealment{
	Unavailable: "exam.attempt.unavailable",
	Concealed:   []apperror.Code{"exam.attempt.not_found", "exam.attempt.continuity_invalid"},
}

var storeErrors = apperror.StoreTable{
	Constraints: map[string]apperror.Code{
		"exam_attempt_membership":                  "exam.attempt.not_found",
		"exam_sitting_state":                       "exam.attempt.sitting_not_open",
		"exam_sitting_deadline_reached":            "exam.attempt.sitting_not_open",
		"exam_attempt_state":                       "exam.attempt.state_conflict",
		"exam_correction_acknowledgement_required": "exam.attempt.correction_conflict",
		"attempt_suspension_active":                "exam.attempt.suspension_conflict",
		"attempt_participation_credential":         "exam.attempt.continuity_invalid",
		"attempt_participation_generation":         "exam.attempt.connection_closed",
		"attempt_participation_expired":            "exam.attempt.connection_lost",
		"attempt_connection_closed":                "exam.attempt.connection_closed",
		"attempt_workspace_path":                   "exam.attempt.workspace.path_conflict",
		"attempt_workspace_entry":                  "exam.attempt.workspace.entry_conflict",
		"attempt_workspace_content_version":        "exam.attempt.workspace.content_conflict",
		"attempt_workspace_not_empty":              "exam.attempt.workspace.directory_not_empty",
		"attempt_workspace_entry_limit":            "exam.attempt.workspace.entry_limit",
		"attempt_workspace_size_limit":             "exam.attempt.workspace.size_limit",
		"attempt_workspace_object_state":           "exam.attempt.workspace.object_conflict",
		"attempt_workspace_cursor":                 "exam.attempt.workspace.cursor_conflict",
		"attempt_environment_owner":                "exam.attempt.connection_closed",
		"attempt_environment_incarnation":          "exam.attempt.environment_changed",
		"attempt_environment_ended":                "exam.attempt.environment_ended",
	},
	AuthorityLost: "exam.attempt.not_found",
	NotFound:      "exam.attempt.not_found",
	Conflict:      "exam.attempt.conflict",
	Invalid:       "exam.attempt.invalid",
	InvalidField:  "value",
	Unavailable:   "exam.attempt.unavailable",
}

func storeError(err error) error {
	if errors.Is(err, store.ErrInvalidState) {
		return apperror.New("exam.attempt.unavailable").Wrap(err)
	}
	var capacity *model.DeliveryMetadataCapacity
	if errors.As(err, &capacity) {
		return attemptfault.DeliveryMetadataCapacity(capacity, err)
	}
	return storeErrors.Translate(err)
}

func (s *Service) failAudit(ctx context.Context, auditID model.AuditEventID, failure error) error {
	code := "exam.attempt.unavailable"
	if fault, ok := apperror.As(failure); ok {
		code = fault.Code()
	}
	if err := s.auditor.Fail(ctx, auditID, code); err != nil {
		return errors.Join(failure, err)
	}
	return failure
}
