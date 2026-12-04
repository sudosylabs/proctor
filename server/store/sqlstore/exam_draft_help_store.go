// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (s SQLExamAuthoringStore) UpdateDraftHelp(
	ctx context.Context,
	input *store.ExamDraftHelpUpdate,
	command *store.CommandIdempotency,
) (*store.ExamAuthoringCommandResult, error) {
	if input == nil ||
		!input.ExamID.IsValid() ||
		!input.ActorUserID.IsValid() ||
		input.ExpectedRevision < 1 ||
		input.UpdatedAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("exam_draft", "help_update", nil)
	}
	if command == nil {
		return nil, store.NewErrInvalidInput("exam_draft", "idempotency", nil)
	}
	prepared := *input

	result, err := runIdempotentMutation(ctx, s.SQLStore, "exam Draft help update", idempotentMutation[*store.ExamAuthoringSnapshot]{
		command:      command,
		auditEventID: prepared.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamAuthoringSnapshot, error) {
			return updateExamDraftHelp(ctx, tx, &prepared)
		},
		encode: encodeExamAuthoringOutcome,
		decode: func(data []byte) (*store.ExamAuthoringSnapshot, error) {
			var outcome examAuthoringOutcome
			if decodeErr := decodeOutcome(data, &outcome); decodeErr != nil {
				return nil, decodeErr
			}
			return outcome.model()
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, snapshot *store.ExamAuthoringSnapshot, originalAuditID string) error {
			encoded, encodeErr := model.EncodeAuditData(map[string]any{
				"exam_id":                 snapshot.Exam.ID.String(),
				"draft_revision":          snapshot.Draft.Revision,
				"idempotency_replayed":    true,
				"original_audit_event_id": originalAuditID,
			})
			if encodeErr != nil {
				return encodeErr
			}
			_, completeErr := completeAuditEvent(ctx, tx, prepared.AuditEventID, model.AuditStatusSuccess, "", encoded, prepared.AuditAt)
			return completeErr
		},
	})
	if err != nil {
		return nil, err
	}
	return &store.ExamAuthoringCommandResult{Value: result.Value, Replayed: result.Replayed}, nil
}

func updateExamDraftHelp(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamDraftHelpUpdate,
) (*store.ExamAuthoringSnapshot, error) {
	var row examAuthoringRow
	query := examAuthoringSelect + ` AND e.id = ? FOR UPDATE OF e, d`
	if err := tx.Get(ctx, &row, query, input.ActorUserID.String(), input.ExamID.String()); err != nil {
		return nil, translateError("exam", input.ExamID.String(), err)
	}
	snapshot, err := row.model()
	if err != nil {
		return nil, err
	}
	if !snapshot.ActorIsManager && !input.ManagerOverride {
		return nil, store.NewErrNotFound("exam_manager", input.ActorUserID.String())
	}
	if snapshot.Exam.IsArchived() {
		return nil, store.NewErrConflict("exam", "exam_archived", nil)
	}
	if snapshot.Draft.Revision != input.ExpectedRevision {
		return nil, store.NewErrConflict("exam_draft", "exam_draft_revision", nil)
	}

	candidate := *snapshot.Draft
	changed, err := candidate.ApplyHelpPolicy(input.Help, model.TimeUTC(input.UpdatedAt))
	if err != nil {
		return nil, store.NewErrInvalidInput("exam_draft", "help", nil).Wrap(err)
	}
	if !changed {
		return nil, store.NewErrConflict("exam_draft", "exam_draft_no_changes", nil)
	}
	policy, err := model.EncodeExamPolicySet(candidate.Policy)
	if err != nil {
		return nil, err
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE exam_drafts
		SET policy = ?::jsonb, updated_at = ?, updated_by_user_id = ?, revision = ?
		WHERE exam_id = ?
			AND revision = ?`,
		string(policy),
		candidate.UpdatedAt,
		input.ActorUserID.String(),
		candidate.Revision,
		input.ExamID.String(),
		input.ExpectedRevision,
	)
	if err != nil {
		return nil, fmt.Errorf("update exam Draft help: %w", translateError("exam_draft", input.ExamID.String(), err))
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil {
		return nil, fmt.Errorf("inspect exam Draft help update: %w", rowsErr)
	} else if affected != 1 {
		return nil, store.NewErrConflict("exam_draft", "exam_draft_revision", nil)
	}

	row.Policy = jsonValue(policy)
	row.DraftUpdatedAt = candidate.UpdatedAt
	row.DraftUpdatedBy = input.ActorUserID.String()
	row.DraftRevision = candidate.Revision
	auditData, err := model.EncodeAuditData(map[string]any{
		"exam_id": input.ExamID.String(), "draft_revision": candidate.Revision,
		"help_enabled": input.Help.Enabled, "help_requests": input.Help.Requests,
	})
	if err != nil {
		return nil, err
	}
	if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", auditData, input.AuditAt); err != nil {
		return nil, fmt.Errorf("complete exam Draft help audit: %w", err)
	}
	return row.model()
}
