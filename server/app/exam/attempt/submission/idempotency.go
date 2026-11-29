// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package submission

import (
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func prepareManagerEndIdempotency(inv invocation.Invocation, command ManagerEndCommand) (*store.CommandIdempotency, error) {
	return idempotency.Require(inv, store.ExamSubmissionManagerEndOperation, command.IdempotencyKey, struct {
		ExamID                  string `json:"exam_id"`
		SittingID               string `json:"exam_sitting_id"`
		AttemptID               string `json:"exam_attempt_id"`
		ExpectedAttemptRevision int64  `json:"expected_attempt_revision"`
		PrivateReason           string `json:"private_reason"`
	}{
		command.ExamID.String(),
		command.SittingID.String(),
		command.AttemptID.String(),
		command.ExpectedAttemptRevision,
		command.PrivateReason,
	})
}

func prepareSubmissionIdempotency(
	inv invocation.Invocation,
	key string,
	attemptID model.ExamAttemptID,
	expectedCurrentRevisionID model.ExamRevisionID,
	expectedWorkspaceCursor, finalFocusLossSequence int64,
) (*store.CommandIdempotency, error) {
	return idempotency.Require(inv, store.ExamSubmissionSealOperation, key, struct {
		AttemptID                 string `json:"exam_attempt_id"`
		ExpectedCurrentRevisionID string `json:"expected_current_revision_id"`
		WorkspaceCursor           int64  `json:"expected_workspace_cursor"`
		FinalFocusLossSequence    int64  `json:"final_focus_loss_sequence"`
	}{attemptID.String(), expectedCurrentRevisionID.String(), expectedWorkspaceCursor, finalFocusLossSequence})
}
