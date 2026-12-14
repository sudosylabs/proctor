// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLExamStarterWorkspaceStore is the PostgreSQL adapter for one exam draft's
// bounded logical starter workspace.
type SQLExamStarterWorkspaceStore struct{ *SQLStore }

// NewSQLExamStarterWorkspaceStore constructs the adapter for registration by
// the root SQL Store. It performs no I/O and owns no lifecycle.
func NewSQLExamStarterWorkspaceStore(sqlStore *SQLStore) store.ExamStarterWorkspaceStore {
	return &SQLExamStarterWorkspaceStore{SQLStore: sqlStore}
}

type starterWorkspaceRow struct {
	EntryID         string         `db:"entry_id" json:"entry_id"`
	ExamID          string         `db:"exam_id" json:"exam_id"`
	Kind            string         `db:"kind" json:"kind"`
	Path            string         `db:"path" json:"path"`
	CurrentObjectID sql.NullString `db:"current_object_id" json:"current_object_id"`
	EntryCreatedAt  time.Time      `db:"entry_created_at" json:"entry_created_at"`
	EntryUpdatedAt  time.Time      `db:"entry_updated_at" json:"entry_updated_at"`
	EntryUpdatedBy  string         `db:"entry_updated_by_user_id" json:"entry_updated_by_user_id"`
	EntryArchivedAt sql.NullTime   `db:"entry_archived_at" json:"entry_archived_at"`
	ObjectID        sql.NullString `db:"object_id" json:"object_id"`
	CreatedByUserID sql.NullString `db:"created_by_user_id" json:"created_by_user_id"`
	ObjectCreatedAt sql.NullTime   `db:"object_created_at" json:"object_created_at"`
	ObjectUpdatedAt sql.NullTime   `db:"object_updated_at" json:"object_updated_at"`
	ExpiresAt       sql.NullTime   `db:"expires_at" json:"expires_at"`
	State           sql.NullString `db:"state" json:"state"`
	ContentVersion  sql.NullString `db:"content_version" json:"content_version"`
	MediaType       sql.NullString `db:"media_type" json:"media_type"`
	SizeBytes       sql.NullInt64  `db:"size_bytes" json:"size_bytes"`
	SHA256          sql.NullString `db:"sha256" json:"sha256"`
	ReclaimAfter    sql.NullTime   `db:"reclaim_after" json:"reclaim_after"`
	ClaimToken      sql.NullString `db:"claim_token" json:"claim_token"`
	ClaimedAt       sql.NullTime   `db:"claimed_at" json:"claimed_at"`
}

type starterWorkspaceObjectRow struct {
	ID              string         `db:"id"`
	ExamID          string         `db:"exam_id"`
	CreatedByUserID string         `db:"created_by_user_id"`
	CreatedAt       time.Time      `db:"created_at"`
	UpdatedAt       time.Time      `db:"updated_at"`
	ExpiresAt       time.Time      `db:"expires_at"`
	State           string         `db:"state"`
	ContentVersion  sql.NullString `db:"content_version"`
	MediaType       sql.NullString `db:"media_type"`
	SizeBytes       sql.NullInt64  `db:"size_bytes"`
	SHA256          sql.NullString `db:"sha256"`
	ReclaimAfter    sql.NullTime   `db:"reclaim_after"`
	ClaimToken      sql.NullString `db:"claim_token"`
	ClaimedAt       sql.NullTime   `db:"claimed_at"`
}

func (row starterWorkspaceObjectRow) model() (*model.StarterWorkspaceObject, error) {
	object := &model.StarterWorkspaceObject{
		ID:              model.StarterWorkspaceObjectID(row.ID),
		ExamID:          model.ExamID(row.ExamID),
		CreatedByUserID: model.UserID(row.CreatedByUserID),
		CreatedAt:       model.TimeUTC(row.CreatedAt),
		UpdatedAt:       model.TimeUTC(row.UpdatedAt),
		ExpiresAt:       model.TimeUTC(row.ExpiresAt),
		State:           model.StarterWorkspaceObjectState(row.State),
		ContentVersion:  model.WorkspaceContentVersion(row.ContentVersion.String),
		MediaType:       row.MediaType.String,
		SizeBytes:       row.SizeBytes.Int64,
		SHA256:          row.SHA256.String,
		ReclaimAfter:    optionalTime(row.ReclaimAfter),
		ClaimToken:      row.ClaimToken.String,
		ClaimedAt:       optionalTime(row.ClaimedAt),
	}
	if err := object.Validate(); err != nil {
		return nil, fmt.Errorf("rehydrate Starter Workspace cleanup object: %w", err)
	}

	return object, nil
}

const starterWorkspaceSelect = `SELECT e.id AS entry_id, e.exam_id, e.kind, e.path,
		e.current_object_id, e.created_at AS entry_created_at, e.updated_at AS entry_updated_at,
		e.updated_by_user_id AS entry_updated_by_user_id, e.archived_at AS entry_archived_at, o.id AS object_id, o.created_by_user_id,
		o.created_at AS object_created_at, o.updated_at AS object_updated_at, o.expires_at, o.state,
		o.content_version, o.media_type, o.size_bytes, o.sha256, o.reclaim_after, o.claim_token,
		o.claimed_at
	FROM exam_starter_workspace_entries e
	LEFT JOIN exam_starter_workspace_objects o ON o.exam_id = e.exam_id
		AND o.id = e.current_object_id`

func (s SQLExamStarterWorkspaceStore) List(ctx context.Context, examID model.ExamID) ([]store.ExamStarterWorkspaceItem, error) {
	rows, err := list[starterWorkspaceRow](ctx, s.GetMaster(), "exam_starter_workspace", "", starterWorkspaceSelect+`
		WHERE e.exam_id = ?
			AND e.archived_at IS NULL
		ORDER BY e.path
		LIMIT ?`, examID.String(), lookaheadLimit(model.StarterWorkspaceMaximumEntries))
	if err != nil {
		return nil, fmt.Errorf("list Starter Workspace: %w", err)
	}

	if len(rows) > model.StarterWorkspaceMaximumEntries {
		return nil, fmt.Errorf("Starter Workspace exceeds bounded entry limit")
	}

	items := make([]store.ExamStarterWorkspaceItem, 0, len(rows))
	for _, row := range rows {
		item, err := row.item()
		if err != nil {
			return nil, err
		}

		items = append(items, *item)
	}

	return items, nil
}

func (s SQLExamStarterWorkspaceStore) GetFile(
	ctx context.Context,
	examID model.ExamID,
	entryID model.StarterWorkspaceEntryID,
) (*store.ExamStarterWorkspaceItem, error) {
	row, err := getOne[starterWorkspaceRow](ctx, s.GetMaster(), "exam_starter_workspace_entry", entryID.String(), starterWorkspaceSelect+`
		WHERE e.exam_id = ?
			AND e.id = ?
			AND e.kind = 'file'
			AND e.archived_at IS NULL`, examID.String(), entryID.String())
	if err != nil {
		return nil, err
	}

	return row.item()
}

func (s SQLExamStarterWorkspaceStore) ReserveObject(
	ctx context.Context,
	input *store.ExamStarterWorkspaceReservation,
) (*model.StarterWorkspaceObject, error) {
	if err := validateStarterWorkspaceReservation(input); err != nil {
		return nil, err
	}

	object := *input.Object
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "reserve starter workspace object", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if guardErr := guardStorageUpload(ctx, tx); guardErr != nil {
			return struct{}{}, guardErr
		}
		_, insertErr := tx.Exec(
			ctx,
			`INSERT INTO exam_starter_workspace_objects (
			id, exam_id, created_by_user_id, created_at, updated_at, expires_at, state
		)
		VALUES (?, ?, ?, ?, ?, ?, 'staged')`,
			object.ID.String(),
			object.ExamID.String(),
			object.CreatedByUserID.String(),
			object.CreatedAt,
			object.UpdatedAt,
			object.ExpiresAt,
		)
		return struct{}{}, insertErr
	})
	if err != nil {
		return nil, fmt.Errorf("reserve Starter Workspace object: %w", translateError("exam_starter_workspace_object", object.ID.String(), err))
	}

	return &object, nil
}

func (s SQLExamStarterWorkspaceStore) CreateDirectory(
	ctx context.Context,
	input *store.ExamStarterWorkspaceMutation,
	command *store.CommandIdempotency,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	return s.runMutation(ctx, "create Starter Workspace directory", input, command, createStarterWorkspaceDirectory)
}

func (s SQLExamStarterWorkspaceStore) CreateFile(
	ctx context.Context,
	input *store.ExamStarterWorkspaceMutation,
	command *store.CommandIdempotency,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	return s.runMutation(ctx, "create Starter Workspace file", input, command, createStarterWorkspaceFile)
}

func (s SQLExamStarterWorkspaceStore) MoveEntry(
	ctx context.Context,
	input *store.ExamStarterWorkspaceMutation,
	command *store.CommandIdempotency,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	return s.runMutation(ctx, "move Starter Workspace entry", input, command, moveStarterWorkspaceEntry)
}

func (s SQLExamStarterWorkspaceStore) MoveEntries(
	ctx context.Context,
	input *store.ExamStarterWorkspaceMoves,
	command *store.CommandIdempotency,
) (*store.ExamStarterWorkspaceMovesResult, error) {
	if input == nil ||
		!input.ExamID.IsValid() ||
		!input.ActorUserID.IsValid() ||
		input.ExpectedDraftRevision < 1 ||
		len(input.Moves) == 0 ||
		len(input.Moves) > model.StarterWorkspaceMaximumEntries ||
		input.ChangedAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("exam_starter_workspace", "moves", nil)
	}
	for _, move := range input.Moves {
		if !move.EntryID.IsValid() {
			return nil, store.NewErrInvalidInput("exam_starter_workspace", "moves", nil)
		}
	}
	if command == nil {
		return nil, store.NewErrInvalidInput("exam_starter_workspace", "idempotency", nil)
	}

	prepared := *input
	prepared.ChangedAt = model.TimeUTC(prepared.ChangedAt)
	result, err := runIdempotentMutation(ctx, s.SQLStore, "move Starter Workspace entries", idempotentMutation[*store.ExamStarterWorkspaceMovesResult]{
		command:      command,
		auditEventID: prepared.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamStarterWorkspaceMovesResult, error) {
			return moveStarterWorkspaceEntries(ctx, tx, &prepared)
		},
		encode: func(value *store.ExamStarterWorkspaceMovesResult) ([]byte, error) {
			return encodeOutcome(starterWorkspaceMovesOutcome{DraftRevision: value.DraftRevision})
		},
		decode: func(data []byte) (*store.ExamStarterWorkspaceMovesResult, error) {
			var outcome starterWorkspaceMovesOutcome
			if decodeErr := decodeOutcome(data, &outcome); decodeErr != nil {
				return nil, decodeErr
			}
			if outcome.DraftRevision < 1 {
				return nil, fmt.Errorf("invalid Starter Workspace moves outcome")
			}
			return &store.ExamStarterWorkspaceMovesResult{DraftRevision: outcome.DraftRevision}, nil
		},
		completeReplay: func(
			ctx context.Context,
			tx *sqlxTxWrapper,
			value *store.ExamStarterWorkspaceMovesResult,
			originalAuditID string,
		) error {
			encoded, encodeErr := model.EncodeAuditData(map[string]any{
				"exam_id":                 prepared.ExamID.String(),
				"draft_revision":          value.DraftRevision,
				"idempotency_replayed":    true,
				"original_audit_event_id": originalAuditID,
			})
			if encodeErr != nil {
				return encodeErr
			}

			_, encodeErr = completeAuditEvent(ctx, tx, prepared.AuditEventID, model.AuditStatusSuccess, "", encoded, prepared.AuditAt)
			return encodeErr
		},
	})
	if err != nil {
		return nil, err
	}

	result.Value.Replayed = result.Replayed
	return result.Value, nil
}

func (s SQLExamStarterWorkspaceStore) ReplaceFile(
	ctx context.Context,
	input *store.ExamStarterWorkspaceMutation,
	command *store.CommandIdempotency,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	return s.runMutation(ctx, "replace Starter Workspace file", input, command, replaceStarterWorkspaceFile)
}

func (s SQLExamStarterWorkspaceStore) RestoreFile(
	ctx context.Context,
	input *store.ExamStarterWorkspaceMutation,
	command *store.CommandIdempotency,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	if input == nil || !input.FromRevisionID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_starter_workspace", "from_revision_id", nil)
	}
	return s.runMutation(ctx, "restore Starter Workspace file", input, command, restoreStarterWorkspaceFile)
}

func (s SQLExamStarterWorkspaceStore) RemoveEntry(
	ctx context.Context,
	input *store.ExamStarterWorkspaceMutation,
	command *store.CommandIdempotency,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	return s.runMutation(ctx, "remove Starter Workspace entry", input, command, removeStarterWorkspaceEntry)
}

type starterWorkspaceMutationFunc func(
	context.Context,
	*sqlxTxWrapper,
	*store.ExamStarterWorkspaceMutation,
) (*store.ExamStarterWorkspaceMutationResult, error)

func (s SQLExamStarterWorkspaceStore) runMutation(
	ctx context.Context,
	label string,
	input *store.ExamStarterWorkspaceMutation,
	command *store.CommandIdempotency,
	execute starterWorkspaceMutationFunc,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	prepared, err := prepareStarterWorkspaceMutation(input)
	if err != nil {
		return nil, err
	}
	if command == nil {
		return nil, store.NewErrInvalidInput("exam_starter_workspace", "idempotency", nil)
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, label, idempotentMutation[*store.ExamStarterWorkspaceMutationResult]{
		command:      command,
		auditEventID: prepared.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamStarterWorkspaceMutationResult, error) {
			return execute(ctx, tx, prepared)
		},
		encode: func(value *store.ExamStarterWorkspaceMutationResult) ([]byte, error) {
			return encodeOutcome(newStarterWorkspaceMutationOutcome(value))
		},
		decode: func(data []byte) (*store.ExamStarterWorkspaceMutationResult, error) {
			var outcome starterWorkspaceMutationOutcome
			if decodeErr := decodeOutcome(data, &outcome); decodeErr != nil {
				return nil, decodeErr
			}

			value := outcome.result()
			if value.DraftRevision < 1 ||
				value.Entry == nil ||
				value.Entry.Validate() != nil ||
				value.Object != nil && value.Object.Validate() != nil {
				return nil, fmt.Errorf("invalid Starter Workspace command outcome")
			}

			return value, nil
		},
		completeReplay: func(
			ctx context.Context,
			tx *sqlxTxWrapper,
			value *store.ExamStarterWorkspaceMutationResult,
			originalAuditID string,
		) error {
			encoded, encodeErr := model.EncodeAuditData(map[string]any{
				"exam_id":                 value.Entry.ExamID.String(),
				"entry_id":                value.Entry.ID.String(),
				"draft_revision":          value.DraftRevision,
				"idempotency_replayed":    true,
				"original_audit_event_id": originalAuditID,
			})
			if encodeErr != nil {
				return encodeErr
			}

			_, encodeErr = completeAuditEvent(ctx, tx, prepared.AuditEventID, model.AuditStatusSuccess, "", encoded, prepared.AuditAt)
			return encodeErr
		},
	})
	if err != nil {
		return nil, err
	}

	result.Value.Replayed = result.Replayed
	return result.Value, nil
}

// MarkObjectReclaimable marks an unreferenced starter workspace object reclaimable from the input instant.
func (s SQLExamStarterWorkspaceStore) MarkObjectReclaimable(ctx context.Context, input *store.StarterWorkspaceObjectReclaim) error {
	objectID := input.ObjectID
	at := input.At
	if !objectID.IsValid() || at.IsZero() {
		return store.NewErrInvalidInput("exam_starter_workspace_object", "reclaim", nil)
	}
	at = model.TimeUTC(at)
	result, err := s.GetMaster().Exec(ctx, `UPDATE exam_starter_workspace_objects
		SET state = 'reclaimable', updated_at = ?, reclaim_after = ?
		WHERE id = ?
			AND state = 'staged'`, at, at.Add(model.StarterWorkspaceReclaimSafetyWindow), objectID.String())
	if err != nil {
		return fmt.Errorf("mark Starter Workspace object reclaimable: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("inspect Starter Workspace object reclamation: %w", err)
	} else if affected == 0 {
		return store.NewErrConflict("exam_starter_workspace_object", "workspace_object_state", nil)
	}
	return nil
}

// ClaimObjectsForCleanup claims up to the input limit of reclaimable starter workspace objects for physical cleanup under the input claim token.
func (s SQLExamStarterWorkspaceStore) ClaimObjectsForCleanup(
	ctx context.Context,
	input *store.StarterWorkspaceCleanupClaim,
) ([]model.StarterWorkspaceObject, error) {
	limit := input.Limit
	claimToken := input.ClaimToken
	if limit < 1 || limit > 100 || strings.TrimSpace(claimToken) == "" || len(claimToken) > 128 {
		return nil, store.NewErrInvalidInput("exam_starter_workspace_object", "cleanup_claim", nil)
	}

	var rows []starterWorkspaceObjectRow
	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	err = s.GetMaster().Select(
		ctx,
		&rows,
		`WITH candidates AS (
			SELECT objects.id
			FROM exam_starter_workspace_objects objects
			WHERE (
				(
					state = 'staged'
					AND expires_at <= ?
				)
				OR (state = 'reclaimable' AND reclaim_after <= ?)
				OR (
					state = 'claimed'
					AND claimed_at <= ?
				)
			)
				AND NOT EXISTS (
					SELECT 1
					FROM exam_revision_starter_workspace_entries pinned
					WHERE pinned.object_id = objects.id
				)
				AND NOT EXISTS (
					SELECT 1
					FROM exam_attempt_workspace_objects pinned
					WHERE pinned.starter_object_id = objects.id
				)
				AND NOT EXISTS (
					SELECT 1
					FROM command_outcomes outcomes
					WHERE outcomes.original_audit_event_id = objects.retired_by_audit_event_id
				)
			ORDER BY COALESCE(reclaim_after, expires_at), id
			FOR UPDATE SKIP LOCKED
			LIMIT ?
		)
		UPDATE exam_starter_workspace_objects AS objects
		SET state = 'claimed', updated_at = GREATEST(objects.updated_at, ?),
			reclaim_after = COALESCE(objects.reclaim_after, ?), claim_token = ?,
			claimed_at = ?
		FROM candidates
		WHERE objects.id = candidates.id
		RETURNING objects.id, objects.exam_id, objects.created_by_user_id, objects.created_at,
			objects.updated_at, objects.expires_at, objects.state, objects.content_version,
			objects.media_type, objects.size_bytes, objects.sha256, objects.reclaim_after,
			objects.claim_token, objects.claimed_at`,
		at.Add(-model.StarterWorkspaceReclaimSafetyWindow), at, at.Add(-model.StarterWorkspaceCleanupClaimLease), limit,
		at, at, claimToken, at,
	)
	if err != nil {
		return nil, fmt.Errorf("claim Starter Workspace objects for cleanup: %w", err)
	}

	objects := make([]model.StarterWorkspaceObject, 0, len(rows))
	for _, row := range rows {
		object, err := row.model()
		if err != nil {
			return nil, err
		}

		objects = append(objects, *object)
	}

	return objects, nil
}

// CompleteObjectCleanup records that the claimed starter workspace object was removed from storage; repeating it with the same claim token is a no-op.
func (s SQLExamStarterWorkspaceStore) CompleteObjectCleanup(ctx context.Context, input *store.StarterWorkspaceCleanupCompletion) error {
	objectID := input.ObjectID
	claimToken := input.ClaimToken
	if !objectID.IsValid() || strings.TrimSpace(claimToken) == "" || len(claimToken) > 128 {
		return store.NewErrInvalidInput("exam_starter_workspace_object", "cleanup_completion", nil)
	}

	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "complete Starter Workspace object cleanup", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (struct{}, error) {
		if _, err := tx.Exec(ctx, `UPDATE exam_starter_workspace_entries
			SET current_object_id = NULL
			WHERE current_object_id = ?
				AND archived_at IS NOT NULL`, objectID.String()); err != nil {
			return struct{}{}, fmt.Errorf("clear archived Starter Workspace object reference: %w", err)
		}

		result, err := tx.Exec(ctx, `DELETE FROM exam_starter_workspace_objects objects
			WHERE id = ?
				AND state = 'claimed'
				AND claim_token = ?
				AND NOT EXISTS (
					SELECT 1
					FROM exam_revision_starter_workspace_entries pinned
					WHERE pinned.object_id = objects.id
				)
				AND NOT EXISTS (
					SELECT 1
					FROM exam_attempt_workspace_objects pinned
					WHERE pinned.starter_object_id = objects.id
				)
				AND NOT EXISTS (
					SELECT 1
					FROM command_outcomes outcomes
					WHERE outcomes.original_audit_event_id = objects.retired_by_audit_event_id
				)`, objectID.String(), claimToken)
		if err != nil {
			return struct{}{}, fmt.Errorf(
				"complete Starter Workspace object cleanup: %w",
				translateError("exam_starter_workspace_object", objectID.String(), err),
			)
		}

		affected, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, fmt.Errorf("inspect Starter Workspace object cleanup: %w", err)
		}

		if affected != 1 {
			var exists bool
			if err = tx.Get(
				ctx,
				&exists,
				`SELECT EXISTS (SELECT 1 FROM exam_starter_workspace_objects WHERE id = ?)`,
				objectID.String(),
			); err != nil {
				return struct{}{}, fmt.Errorf("inspect completed Starter Workspace object cleanup: %w", err)
			}

			if exists {
				return struct{}{}, store.NewErrConflict("exam_starter_workspace_object", "workspace_cleanup_claim", nil)
			}
		}

		return struct{}{}, nil
	})
	return err
}

// ReleaseObjectCleanup returns a claimed starter workspace object to the cleanup queue without removing it.
func (s SQLExamStarterWorkspaceStore) ReleaseObjectCleanup(ctx context.Context, input *store.StarterWorkspaceCleanupRelease) error {
	objectID := input.ObjectID
	claimToken := input.ClaimToken
	if !objectID.IsValid() || strings.TrimSpace(claimToken) == "" || len(claimToken) > 128 {
		return store.NewErrInvalidInput("exam_starter_workspace_object", "cleanup_release", nil)
	}
	// The claim token fences the release. The clock records its modification.
	result, err := s.GetMaster().Exec(ctx, `UPDATE exam_starter_workspace_objects
		SET state = 'reclaimable', updated_at = GREATEST(updated_at, `+sqlClockNow+`),
			claim_token = NULL, claimed_at = NULL
		WHERE id = ?
			AND state = 'claimed'
			AND claim_token = ?`, s.GetMaster().clock().offsetMicroseconds(), objectID.String(), claimToken)
	if err != nil {
		return fmt.Errorf("release Starter Workspace object cleanup: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("inspect Starter Workspace cleanup release: %w", err)
	} else if affected != 1 {
		return store.NewErrConflict("exam_starter_workspace_object", "workspace_cleanup_claim", nil)
	}
	return nil
}

func createStarterWorkspaceDirectory(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	if _, err := lockStarterWorkspaceDraft(
		ctx,
		tx,
		input.ExamID,
		input.ActorUserID,
		input.ManagerOverride,
		input.ExpectedDraftRevision,
	); err != nil {
		return nil, err
	}

	if err := ensureStarterWorkspaceCapacity(ctx, tx, input.ExamID, 1, 0, 0); err != nil {
		return nil, err
	}
	if err := ensureStarterWorkspaceParent(ctx, tx, input.ExamID, input.Path); err != nil {
		return nil, err
	}

	entry, err := model.NewStarterWorkspaceDirectory(input.EntryID, input.ExamID, input.Path, input.ChangedAt)
	if err != nil {
		return nil, store.NewErrInvalidInput("exam_starter_workspace_entry", "value", nil).Wrap(err)
	}
	if err := insertStarterWorkspaceEntry(ctx, tx, entry, input.ActorUserID); err != nil {
		return nil, err
	}

	return completeStarterWorkspaceMutation(ctx, tx, input, entry, nil, "directory_created", "")
}

func createStarterWorkspaceFile(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	if _, err := lockStarterWorkspaceDraft(
		ctx,
		tx,
		input.ExamID,
		input.ActorUserID,
		input.ManagerOverride,
		input.ExpectedDraftRevision,
	); err != nil {
		return nil, err
	}

	if err := ensureStarterWorkspaceCapacity(ctx, tx, input.ExamID, 1, input.SizeBytes, input.SizeBytes); err != nil {
		return nil, err
	}
	if err := ensureStarterWorkspaceParent(ctx, tx, input.ExamID, input.Path); err != nil {
		return nil, err
	}

	object, err := consumeStarterWorkspaceObject(ctx, tx, input)
	if err != nil {
		return nil, err
	}

	entry, err := model.NewStarterWorkspaceFile(input.EntryID, input.ExamID, input.Path, input.ObjectID, input.ChangedAt)
	if err != nil {
		return nil, store.NewErrInvalidInput("exam_starter_workspace_entry", "value", nil).Wrap(err)
	}
	if err := insertStarterWorkspaceEntry(ctx, tx, entry, input.ActorUserID); err != nil {
		return nil, err
	}

	return completeStarterWorkspaceMutation(ctx, tx, input, entry, object, "file_created", "")
}

func moveStarterWorkspaceEntry(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	if _, err := lockStarterWorkspaceDraft(
		ctx,
		tx,
		input.ExamID,
		input.ActorUserID,
		input.ManagerOverride,
		input.ExpectedDraftRevision,
	); err != nil {
		return nil, err
	}

	entries, err := loadActiveStarterWorkspaceEntries(ctx, tx, input.ExamID, true)
	if err != nil {
		return nil, err
	}

	before := starterWorkspacePaths(entries)
	index, err := planStarterWorkspaceMove(entries, input.EntryID, input.Path)
	if err != nil {
		return nil, err
	}
	if err = writeStarterWorkspacePaths(ctx, tx, input.ExamID, input.ActorUserID, input.ChangedAt, before, entries); err != nil {
		return nil, err
	}

	entry := entries[index]
	var object *model.StarterWorkspaceObject
	if entry.Kind == model.StarterWorkspaceEntryFile {
		item, getErr := getStarterWorkspaceItem(ctx, tx, input.ExamID, entry.ID)
		if getErr != nil {
			return nil, getErr
		}

		object = item.Object
	}

	return completeStarterWorkspaceMutation(ctx, tx, input, &entry, object, "entry_moved", "")
}

func moveStarterWorkspaceEntries(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMoves,
) (*store.ExamStarterWorkspaceMovesResult, error) {
	if _, err := lockStarterWorkspaceDraft(
		ctx,
		tx,
		input.ExamID,
		input.ActorUserID,
		input.ManagerOverride,
		input.ExpectedDraftRevision,
	); err != nil {
		return nil, err
	}

	entries, err := loadActiveStarterWorkspaceEntries(ctx, tx, input.ExamID, true)
	if err != nil {
		return nil, err
	}

	before := starterWorkspacePaths(entries)
	for i, move := range input.Moves {
		if _, err = planStarterWorkspaceMove(entries, move.EntryID, move.Path); err != nil {
			return nil, &store.ErrExamStarterWorkspaceMove{Index: i, Err: err}
		}
	}
	if err = writeStarterWorkspacePaths(ctx, tx, input.ExamID, input.ActorUserID, input.ChangedAt, before, entries); err != nil {
		return nil, err
	}

	revision, err := advanceStarterWorkspaceDraft(ctx, tx, input.ExamID, input.ActorUserID, input.ChangedAt)
	if err != nil {
		return nil, err
	}
	encoded, err := model.EncodeAuditData(map[string]any{
		"exam_id":        input.ExamID.String(),
		"operation":      "entries_moved",
		"moves":          len(input.Moves),
		"draft_revision": revision,
	})
	if err != nil {
		return nil, err
	}
	if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt); err != nil {
		return nil, err
	}

	return &store.ExamStarterWorkspaceMovesResult{DraftRevision: revision}, nil
}

// planStarterWorkspaceMove moves one entry, and everything under a
// directory, to path within entries, and returns the moved entry's index.
// It writes nothing, so a batch can apply its moves in order against the tree
// the earlier moves left.
func planStarterWorkspaceMove(
	entries []model.StarterWorkspaceEntry,
	entryID model.StarterWorkspaceEntryID,
	path string,
) (int, error) {
	index := -1
	for i := range entries {
		if entries[i].ID == entryID {
			index = i
			break
		}
	}
	if index < 0 {
		return -1, store.NewErrNotFound("exam_starter_workspace_entry", entryID.String())
	}

	entry := entries[index]
	if entry.Path == path {
		return -1, store.NewErrConflict("exam_starter_workspace_entry", "workspace_no_changes", nil)
	}
	if entry.Kind == model.StarterWorkspaceEntryDirectory && strings.HasPrefix(path, entry.Path+"/") {
		return -1, store.NewErrConflict("exam_starter_workspace_entry", "workspace_descendant_move", nil)
	}
	if err := ensureStarterWorkspaceParentFromEntries(entries, path, entry.Path); err != nil {
		return -1, err
	}

	occupied := make(map[string]model.StarterWorkspaceEntryID, len(entries))
	for _, candidate := range entries {
		occupied[candidate.Path] = candidate.ID
	}

	targets := make(map[int]string)
	for i, candidate := range entries {
		if candidate.ID != entry.ID && !strings.HasPrefix(candidate.Path, entry.Path+"/") {
			continue
		}

		target := path + strings.TrimPrefix(candidate.Path, entry.Path)
		if _, err := model.NormalizeStarterWorkspacePath(target); err != nil {
			return -1, store.NewErrConflict("exam_starter_workspace_entry", "workspace_path_limit", err)
		}
		// Nothing moving can land on its own subtree, so any occupant of a
		// target is an entry that stays.
		if _, taken := occupied[target]; taken {
			return -1, store.NewErrConflict("exam_starter_workspace_entry", "workspace_path_collision", nil)
		}

		targets[i] = target
	}

	for i, target := range targets {
		entries[i].Path = target
	}
	return index, nil
}

func starterWorkspacePaths(entries []model.StarterWorkspaceEntry) []string {
	paths := make([]string, len(entries))
	for i := range entries {
		paths[i] = entries[i].Path
	}
	return paths
}

// writeStarterWorkspacePaths saves every entry whose path differs from
// before and stamps it as changed. The unique path index is checked per row,
// so the moving rows first step aside to paths no real entry can have (a
// leading "//" never survives normalization); a batch that swaps two paths
// then lands without a false collision.
func writeStarterWorkspacePaths(
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	actorUserID model.UserID,
	at time.Time,
	before []string,
	entries []model.StarterWorkspaceEntry,
) error {
	var ids, paths []string
	for i := range entries {
		if entries[i].Path == before[i] {
			continue
		}

		entries[i].UpdatedAt = at
		entries[i].UpdatedByUserID = actorUserID
		ids = append(ids, entries[i].ID.String())
		paths = append(paths, entries[i].Path)
	}
	if len(ids) == 0 {
		return nil
	}

	if _, err := tx.Exec(
		ctx,
		`UPDATE exam_starter_workspace_entries
		SET path = '//moving/' || id
		WHERE exam_id = ?
			AND id = ANY(?::text[])
			AND archived_at IS NULL`,
		examID.String(),
		ids,
	); err != nil {
		return translateStarterWorkspaceWriteError("move Starter Workspace entries aside", err)
	}

	if _, err := tx.Exec(
		ctx,
		`UPDATE exam_starter_workspace_entries AS entry
		SET path = moved.path, updated_at = ?, updated_by_user_id = ?
		FROM unnest(?::text[], ?::text[]) AS moved(id, path)
		WHERE entry.exam_id = ?
			AND entry.id = moved.id
			AND entry.archived_at IS NULL`,
		at,
		actorUserID.String(),
		ids,
		paths,
		examID.String(),
	); err != nil {
		return translateStarterWorkspaceWriteError("move Starter Workspace entries", err)
	}

	return nil
}

func replaceStarterWorkspaceFile(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	if _, err := lockStarterWorkspaceDraft(
		ctx,
		tx,
		input.ExamID,
		input.ActorUserID,
		input.ManagerOverride,
		input.ExpectedDraftRevision,
	); err != nil {
		return nil, err
	}

	item, err := getStarterWorkspaceItemForUpdate(ctx, tx, input.ExamID, input.EntryID)
	if err != nil {
		return nil, err
	}
	if item.Entry.Kind != model.StarterWorkspaceEntryFile || item.Object == nil {
		return nil, store.NewErrConflict("exam_starter_workspace_entry", "workspace_entry_kind", nil)
	}
	if !input.ExpectedContentVersion.IsValid() || input.ExpectedContentVersion != item.Object.ContentVersion {
		return nil, store.NewErrConflict("exam_starter_workspace_entry", "workspace_content_version", nil)
	}
	if ensureErr := ensureStarterWorkspaceCapacity(ctx, tx, input.ExamID, 0, input.SizeBytes-item.Object.SizeBytes, input.SizeBytes); ensureErr != nil {
		return nil, ensureErr
	}

	object, err := consumeStarterWorkspaceObject(ctx, tx, input)
	if err != nil {
		return nil, err
	}

	at := input.ChangedAt
	reclaimAt := at.Add(model.StarterWorkspaceReclaimSafetyWindow)
	if _, err = tx.Exec(
		ctx,
		`UPDATE exam_starter_workspace_objects
		SET state = 'reclaimable', updated_at = ?, reclaim_after = ?
		WHERE id = ?
			AND state = 'current'`,
		at,
		reclaimAt,
		item.Object.ID.String(),
	); err != nil {
		return nil, fmt.Errorf("retire prior Starter Workspace object: %w", err)
	}

	if _, err = tx.Exec(
		ctx,
		`UPDATE exam_starter_workspace_entries
		SET current_object_id = ?, updated_at = ?, updated_by_user_id = ?
		WHERE exam_id = ?
			AND id = ?
			AND archived_at IS NULL`,
		object.ID.String(),
		at,
		input.ActorUserID.String(),
		input.ExamID.String(),
		input.EntryID.String(),
	); err != nil {
		return nil, translateStarterWorkspaceWriteError("replace Starter Workspace file", err)
	}

	item.Entry.CurrentObjectID = object.ID
	item.Entry.UpdatedAt = at
	item.Entry.UpdatedByUserID = input.ActorUserID
	return completeStarterWorkspaceMutation(ctx, tx, input, &item.Entry, object, "file_replaced", item.Object.ID)
}

// restoreStarterWorkspaceFile makes the object a revision froze for the entry
// current again. The revision row is read FOR SHARE, so it can't be purged
// mid-restore, and while it pins the object, cleanup can't have claimed it.
func restoreStarterWorkspaceFile(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	if _, err := lockStarterWorkspaceDraft(
		ctx,
		tx,
		input.ExamID,
		input.ActorUserID,
		input.ManagerOverride,
		input.ExpectedDraftRevision,
	); err != nil {
		return nil, err
	}

	item, err := getStarterWorkspaceItemForUpdate(ctx, tx, input.ExamID, input.EntryID)
	if err != nil {
		return nil, err
	}
	if item.Entry.Kind != model.StarterWorkspaceEntryFile || item.Object == nil {
		return nil, store.NewErrConflict("exam_starter_workspace_entry", "workspace_entry_kind", nil)
	}

	var frozen struct {
		Kind     string         `db:"kind"`
		ObjectID sql.NullString `db:"object_id"`
	}
	if err = tx.Get(ctx, &frozen, `SELECT kind, object_id
		FROM exam_revision_starter_workspace_entries
		WHERE exam_id = ?
			AND exam_revision_id = ?
			AND entry_id = ?
		FOR SHARE`,
		input.ExamID.String(), input.FromRevisionID.String(), input.EntryID.String(),
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.NewErrConflict("exam_starter_workspace_entry", "workspace_not_in_revision", nil)
		}
		return nil, fmt.Errorf("read the revision's Starter Workspace entry: %w", err)
	}
	if model.StarterWorkspaceEntryKind(frozen.Kind) != model.StarterWorkspaceEntryFile || !frozen.ObjectID.Valid {
		return nil, store.NewErrConflict("exam_starter_workspace_entry", "workspace_entry_kind", nil)
	}
	if frozen.ObjectID.String == item.Object.ID.String() {
		return nil, store.NewErrConflict("exam_starter_workspace_entry", "workspace_no_changes", nil)
	}

	var row starterWorkspaceObjectRow
	if err = tx.Get(ctx, &row, `SELECT id, exam_id, created_by_user_id, created_at, updated_at, expires_at, state,
			content_version, media_type, size_bytes, sha256, reclaim_after, claim_token, claimed_at
		FROM exam_starter_workspace_objects
		WHERE exam_id = ?
			AND id = ?
		FOR UPDATE`,
		input.ExamID.String(), frozen.ObjectID.String,
	); err != nil {
		return nil, translateError("exam_starter_workspace_object", frozen.ObjectID.String, err)
	}
	if row.State != string(model.StarterWorkspaceObjectCurrent) && row.State != string(model.StarterWorkspaceObjectReclaimable) {
		return nil, store.NewErrConflict("exam_starter_workspace_object", "workspace_object_state", nil)
	}
	if err = ensureStarterWorkspaceCapacity(ctx, tx, input.ExamID, 0, row.SizeBytes.Int64-item.Object.SizeBytes, row.SizeBytes.Int64); err != nil {
		return nil, err
	}

	at := input.ChangedAt
	if err = tx.Get(ctx, &row, `UPDATE exam_starter_workspace_objects
		SET state = 'current', updated_at = GREATEST(updated_at, ?), reclaim_after = NULL,
			retired_by_audit_event_id = NULL
		WHERE id = ?
		RETURNING id, exam_id, created_by_user_id, created_at, updated_at, expires_at, state,
			content_version, media_type, size_bytes, sha256, reclaim_after, claim_token, claimed_at`,
		at, frozen.ObjectID.String,
	); err != nil {
		return nil, fmt.Errorf("restore Starter Workspace object: %w", err)
	}
	object, err := row.model()
	if err != nil {
		return nil, err
	}

	if _, err = tx.Exec(
		ctx,
		`UPDATE exam_starter_workspace_objects
		SET state = 'reclaimable', updated_at = ?, reclaim_after = ?
		WHERE id = ?
			AND state = 'current'`,
		at,
		at.Add(model.StarterWorkspaceReclaimSafetyWindow),
		item.Object.ID.String(),
	); err != nil {
		return nil, fmt.Errorf("retire prior Starter Workspace object: %w", err)
	}

	if _, err = tx.Exec(
		ctx,
		`UPDATE exam_starter_workspace_entries
		SET current_object_id = ?, updated_at = ?, updated_by_user_id = ?
		WHERE exam_id = ?
			AND id = ?
			AND archived_at IS NULL`,
		object.ID.String(),
		at,
		input.ActorUserID.String(),
		input.ExamID.String(),
		input.EntryID.String(),
	); err != nil {
		return nil, translateStarterWorkspaceWriteError("restore Starter Workspace file", err)
	}

	item.Entry.CurrentObjectID = object.ID
	item.Entry.UpdatedAt = at
	item.Entry.UpdatedByUserID = input.ActorUserID
	return completeStarterWorkspaceMutation(ctx, tx, input, &item.Entry, object, "file_restored", item.Object.ID)
}

func removeStarterWorkspaceEntry(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	if _, err := lockStarterWorkspaceDraft(
		ctx,
		tx,
		input.ExamID,
		input.ActorUserID,
		input.ManagerOverride,
		input.ExpectedDraftRevision,
	); err != nil {
		return nil, err
	}

	item, err := getStarterWorkspaceItemForUpdate(ctx, tx, input.ExamID, input.EntryID)
	if err != nil {
		return nil, err
	}

	if item.Entry.Kind == model.StarterWorkspaceEntryDirectory {
		var descendants int
		if err = tx.Get(
			ctx,
			&descendants,
			`SELECT count(*)
			FROM exam_starter_workspace_entries
			WHERE exam_id = ?
				AND archived_at IS NULL
				AND path LIKE ? ESCAPE '!'`,
			input.ExamID.String(),
			escapeLike(item.Entry.Path)+"/%",
		); err != nil {
			return nil, fmt.Errorf("count Starter Workspace descendants: %w", err)
		}

		if descendants != 0 && !input.Recursive {
			return nil, store.NewErrConflict("exam_starter_workspace_entry", "workspace_directory_not_empty", nil)
		}
	} else if input.Recursive {
		return nil, store.NewErrInvalidInput("exam_starter_workspace", "recursive_remove", nil)
	}

	at := input.ChangedAt
	if input.Recursive {
		if _, err = tx.Exec(
			ctx,
			`UPDATE exam_starter_workspace_objects objects
			SET state = 'reclaimable', updated_at = ?, reclaim_after = ?,
				retired_by_audit_event_id = ?
			WHERE objects.exam_id = ?
				AND objects.state = 'current'
				AND EXISTS (
					SELECT 1
					FROM exam_starter_workspace_entries entries
					WHERE entries.exam_id = objects.exam_id
						AND entries.current_object_id = objects.id
						AND entries.archived_at IS NULL
						AND (entries.path = ? OR entries.path LIKE ? ESCAPE '!')
				)`,
			at,
			at.Add(model.StarterWorkspaceReclaimSafetyWindow),
			input.AuditEventID,
			input.ExamID.String(),
			item.Entry.Path,
			escapeLike(item.Entry.Path)+"/%",
		); err != nil {
			return nil, fmt.Errorf("retire Starter Workspace subtree objects: %w", err)
		}

		if _, err = tx.Exec(
			ctx,
			`UPDATE exam_starter_workspace_entries
			SET archived_at = ?, updated_at = ?, updated_by_user_id = ?
			WHERE exam_id = ?
				AND archived_at IS NULL
				AND (path = ? OR path LIKE ? ESCAPE '!')`,
			at,
			at,
			input.ActorUserID.String(),
			input.ExamID.String(),
			item.Entry.Path,
			escapeLike(item.Entry.Path)+"/%",
		); err != nil {
			return nil, fmt.Errorf("remove Starter Workspace subtree: %w", err)
		}
	} else {
		if _, err = tx.Exec(
			ctx,
			`UPDATE exam_starter_workspace_entries
			SET archived_at = ?, updated_at = ?, updated_by_user_id = ?
			WHERE exam_id = ?
				AND id = ?
				AND archived_at IS NULL`,
			at,
			at,
			input.ActorUserID.String(),
			input.ExamID.String(),
			input.EntryID.String(),
		); err != nil {
			return nil, fmt.Errorf("remove Starter Workspace entry: %w", err)
		}
	}

	reclaimID := model.StarterWorkspaceObjectID("")
	if item.Object != nil {
		reclaimID = item.Object.ID
		if _, err = tx.Exec(
			ctx,
			`UPDATE exam_starter_workspace_objects
			SET state = 'reclaimable', updated_at = ?, reclaim_after = ?
			WHERE id = ?
				AND state = 'current'`,
			at,
			at.Add(model.StarterWorkspaceReclaimSafetyWindow),
			reclaimID.String(),
		); err != nil {
			return nil, fmt.Errorf("retire removed Starter Workspace object: %w", err)
		}
	}

	item.Entry.ArchivedAt = model.OptionalTimeFrom(at)
	item.Entry.UpdatedAt = at
	item.Entry.UpdatedByUserID = input.ActorUserID
	return completeStarterWorkspaceMutation(ctx, tx, input, &item.Entry, item.Object, "entry_removed", reclaimID)
}

type starterWorkspaceDraftLock struct {
	Revision int64 `db:"revision"`
}

func lockStarterWorkspaceDraft(
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	actorID model.UserID,
	override bool,
	expectedRevision int64,
) (*starterWorkspaceDraftLock, error) {
	var row struct {
		Revision       int64        `db:"revision"`
		ArchivedAt     sql.NullTime `db:"archived_at"`
		ActorIsManager bool         `db:"actor_is_manager"`
	}
	err := tx.Get(ctx, &row, `SELECT d.revision, e.archived_at,
			`+examManagerExistsSQL+` AS actor_is_manager
		FROM exams e
		JOIN exam_drafts d ON d.exam_id = e.id
		WHERE e.id = ?
			AND e.copying_until IS NULL
		FOR UPDATE OF e, d`, actorID.String(), examID.String())
	if err != nil {
		return nil, translateError("exam", examID.String(), err)
	}
	if !row.ActorIsManager && !override {
		return nil, store.NewErrNotFound("exam_manager", actorID.String())
	}
	if row.ArchivedAt.Valid {
		return nil, store.NewErrConflict("exam", "exam_archived", nil)
	}
	if row.Revision != expectedRevision {
		return nil, store.NewErrConflict("exam_draft", "exam_draft_revision", nil)
	}

	return &starterWorkspaceDraftLock{Revision: row.Revision}, nil
}

func ensureStarterWorkspaceCapacity(
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	entryDelta int,
	byteDelta, fileBytes int64,
) error {
	capacity, err := currentExamCapacityPolicy(ctx, tx)
	if err != nil {
		return err
	}

	var usage struct {
		Entries int   `db:"entries"`
		Bytes   int64 `db:"bytes"`
	}
	if err := tx.Get(ctx, &usage, `SELECT count(*) AS entries,
			COALESCE(sum(o.size_bytes), 0) AS bytes
		FROM exam_starter_workspace_entries e
		LEFT JOIN exam_starter_workspace_objects o ON o.id = e.current_object_id
		WHERE e.exam_id = ?
			AND e.archived_at IS NULL`, examID.String()); err != nil {
		return fmt.Errorf("read Starter Workspace usage: %w", err)
	}

	if usage.Entries+entryDelta > capacity.WorkspaceMaximumEntries {
		return store.NewErrConflict("exam_starter_workspace", "workspace_entry_limit", nil)
	}
	if fileBytes > capacity.WorkspaceMaximumFileBytes || usage.Bytes+byteDelta > capacity.WorkspaceMaximumTotalBytes {
		return store.NewErrConflict("exam_starter_workspace", "workspace_total_size", nil)
	}

	return nil
}

func ensureStarterWorkspaceParent(ctx context.Context, tx *sqlxTxWrapper, examID model.ExamID, path string) error {
	parent := starterWorkspaceParent(path)
	if parent == "" {
		return nil
	}

	var exists bool
	if err := tx.Get(
		ctx,
		&exists,
		`SELECT EXISTS (
			SELECT 1
			FROM exam_starter_workspace_entries
			WHERE exam_id = ?
				AND path = ?
				AND kind = 'directory'
				AND archived_at IS NULL
		)`,
		examID.String(),
		parent,
	); err != nil {
		return fmt.Errorf("find Starter Workspace parent: %w", err)
	}

	if !exists {
		return store.NewErrConflict("exam_starter_workspace_entry", "workspace_parent_missing", nil)
	}

	return nil
}

func ensureStarterWorkspaceParentFromEntries(entries []model.StarterWorkspaceEntry, path, movedRoot string) error {
	parent := starterWorkspaceParent(path)
	if parent == "" {
		return nil
	}

	for _, entry := range entries {
		if entry.Path == parent &&
			entry.Kind == model.StarterWorkspaceEntryDirectory &&
			entry.Path != movedRoot &&
			!strings.HasPrefix(entry.Path, movedRoot+"/") {
			return nil
		}
	}

	return store.NewErrConflict("exam_starter_workspace_entry", "workspace_parent_missing", nil)
}

func consumeStarterWorkspaceObject(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
) (*model.StarterWorkspaceObject, error) {
	var row struct {
		ID              string    `db:"id"`
		ExamID          string    `db:"exam_id"`
		CreatedByUserID string    `db:"created_by_user_id"`
		CreatedAt       time.Time `db:"created_at"`
		UpdatedAt       time.Time `db:"updated_at"`
		ExpiresAt       time.Time `db:"expires_at"`
		State           string    `db:"state"`
	}
	if err := tx.Get(
		ctx,
		&row,
		`SELECT id, exam_id, created_by_user_id, created_at, updated_at, expires_at, state
		FROM exam_starter_workspace_objects
		WHERE id = ?
			AND exam_id = ?
		FOR UPDATE`,
		input.ObjectID.String(),
		input.ExamID.String(),
	); err != nil {
		return nil, translateError("exam_starter_workspace_object", input.ObjectID.String(), err)
	}

	if row.State != string(model.StarterWorkspaceObjectStaged) {
		return nil, store.NewErrConflict("exam_starter_workspace_object", "workspace_object_state", nil)
	}

	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("check Starter Workspace object expiry: %w", err)
	}
	if !now.Before(row.ExpiresAt) {
		return nil, store.NewErrConflict("exam_starter_workspace_object", "workspace_object_expired", nil)
	}

	object := &model.StarterWorkspaceObject{
		ID:              model.StarterWorkspaceObjectID(row.ID),
		ExamID:          model.ExamID(row.ExamID),
		CreatedByUserID: model.UserID(row.CreatedByUserID),
		CreatedAt:       model.TimeUTC(row.CreatedAt),
		UpdatedAt:       model.TimeUTC(row.UpdatedAt),
		ExpiresAt:       model.TimeUTC(row.ExpiresAt),
		State:           model.StarterWorkspaceObjectStaged,
	}
	if err = object.MarkCurrent(input.ContentVersion, input.MediaType, input.SizeBytes, input.SHA256, transitionInstant(now, row.UpdatedAt)); err != nil {
		return nil, store.NewErrInvalidInput("exam_starter_workspace_object", "content", nil).Wrap(err)
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE exam_starter_workspace_objects
		SET state = 'current', updated_at = ?, content_version = ?, media_type = ?, size_bytes = ?,
			sha256 = ?
		WHERE id = ?
			AND state = 'staged'`,
		object.UpdatedAt,
		object.ContentVersion.String(),
		object.MediaType,
		object.SizeBytes,
		object.SHA256,
		object.ID.String(),
	)
	if err != nil {
		return nil, fmt.Errorf("publish Starter Workspace object: %w", err)
	}

	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return nil, fmt.Errorf("inspect Starter Workspace object publication: %w", err)
		}
		return nil, store.NewErrConflict("exam_starter_workspace_object", "workspace_object_state", nil)
	}

	return object, nil
}

// insertStarterWorkspaceEntry records by as the entry's editor.
func insertStarterWorkspaceEntry(ctx context.Context, tx *sqlxTxWrapper, entry *model.StarterWorkspaceEntry, by model.UserID) error {
	entry.UpdatedByUserID = by
	_, err := tx.Exec(
		ctx,
		`INSERT INTO exam_starter_workspace_entries (
			id, exam_id, kind, path, current_object_id, created_at, updated_at, updated_by_user_id
		)
		VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?)`,
		entry.ID.String(),
		entry.ExamID.String(),
		string(entry.Kind),
		entry.Path,
		entry.CurrentObjectID.String(),
		entry.CreatedAt,
		entry.UpdatedAt,
		by.String(),
	)
	if err != nil {
		return translateStarterWorkspaceWriteError("create Starter Workspace entry", err)
	}

	return nil
}

func completeStarterWorkspaceMutation(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamStarterWorkspaceMutation,
	entry *model.StarterWorkspaceEntry,
	object *model.StarterWorkspaceObject,
	operation string,
	reclaimable model.StarterWorkspaceObjectID,
) (*store.ExamStarterWorkspaceMutationResult, error) {
	revision, err := advanceStarterWorkspaceDraft(ctx, tx, input.ExamID, input.ActorUserID, input.ChangedAt)
	if err != nil {
		return nil, err
	}

	encoded, err := model.EncodeAuditData(map[string]any{
		"exam_id":        input.ExamID.String(),
		"entry_id":       entry.ID.String(),
		"operation":      operation,
		"draft_revision": revision,
	})
	if err != nil {
		return nil, err
	}
	if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt); err != nil {
		return nil, err
	}

	return &store.ExamStarterWorkspaceMutationResult{
		Entry:             entry,
		Object:            object,
		DraftRevision:     revision,
		ReclaimableObject: reclaimable,
	}, nil
}

func advanceStarterWorkspaceDraft(
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	actorUserID model.UserID,
	at time.Time,
) (int64, error) {
	var revision int64
	if err := tx.Get(
		ctx,
		&revision,
		`UPDATE exam_drafts
		SET revision = revision + 1, updated_at = ?, updated_by_user_id = ?
		WHERE exam_id = ?
		RETURNING revision`,
		at,
		actorUserID.String(),
		examID.String(),
	); err != nil {
		return 0, fmt.Errorf("advance Starter Workspace Draft revision: %w", err)
	}
	return revision, nil
}

func loadActiveStarterWorkspaceEntries(
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	lock bool,
) ([]model.StarterWorkspaceEntry, error) {
	query := `SELECT id, exam_id, kind, path, current_object_id, created_at, updated_at, updated_by_user_id, archived_at
		FROM exam_starter_workspace_entries
		WHERE exam_id = ?
			AND archived_at IS NULL
		ORDER BY path`
	if lock {
		query += ` FOR UPDATE`
	}

	var rows []struct {
		ID              string         `db:"id"`
		ExamID          string         `db:"exam_id"`
		Kind            string         `db:"kind"`
		Path            string         `db:"path"`
		CurrentObjectID sql.NullString `db:"current_object_id"`
		CreatedAt       time.Time      `db:"created_at"`
		UpdatedAt       time.Time      `db:"updated_at"`
		UpdatedByUserID string         `db:"updated_by_user_id"`
		ArchivedAt      sql.NullTime   `db:"archived_at"`
	}
	if err := tx.Select(ctx, &rows, query, examID.String()); err != nil {
		return nil, fmt.Errorf("load Starter Workspace hierarchy: %w", err)
	}
	if len(rows) > model.StarterWorkspaceMaximumEntries {
		return nil, fmt.Errorf("Starter Workspace exceeds bounded entry limit")
	}

	entries := make([]model.StarterWorkspaceEntry, 0, len(rows))
	for _, row := range rows {
		entry := model.StarterWorkspaceEntry{
			ID:              model.StarterWorkspaceEntryID(row.ID),
			ExamID:          model.ExamID(row.ExamID),
			Kind:            model.StarterWorkspaceEntryKind(row.Kind),
			Path:            row.Path,
			CurrentObjectID: model.StarterWorkspaceObjectID(row.CurrentObjectID.String),
			CreatedAt:       model.TimeUTC(row.CreatedAt),
			UpdatedAt:       model.TimeUTC(row.UpdatedAt),
			UpdatedByUserID: model.UserID(row.UpdatedByUserID),
			ArchivedAt:      optionalTime(row.ArchivedAt),
		}
		if err := entry.Validate(); err != nil {
			return nil, fmt.Errorf("rehydrate Starter Workspace entry: %w", err)
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

func getStarterWorkspaceItem(
	ctx context.Context,
	executor sqlxExecutor,
	examID model.ExamID,
	entryID model.StarterWorkspaceEntryID,
) (*store.ExamStarterWorkspaceItem, error) {
	row, err := getOne[starterWorkspaceRow](ctx, executor, "exam_starter_workspace_entry", entryID.String(),
		starterWorkspaceSelect+` WHERE e.exam_id = ? AND e.id = ? AND e.archived_at IS NULL`,
		examID.String(), entryID.String(),
	)
	if err != nil {
		return nil, err
	}

	return row.item()
}

func getStarterWorkspaceItemForUpdate(
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	entryID model.StarterWorkspaceEntryID,
) (*store.ExamStarterWorkspaceItem, error) {
	var row starterWorkspaceRow
	if err := tx.Get(
		ctx,
		&row,
		starterWorkspaceSelect+`
		WHERE e.exam_id = ?
			AND e.id = ?
			AND e.archived_at IS NULL
		FOR UPDATE OF e`,
		examID.String(),
		entryID.String(),
	); err != nil {
		return nil, translateError("exam_starter_workspace_entry", entryID.String(), err)
	}

	item, err := row.item()
	if err != nil {
		return nil, err
	}

	if item.Object != nil {
		var locked bool
		if err := tx.Get(
			ctx,
			&locked,
			`SELECT true FROM exam_starter_workspace_objects WHERE id = ? FOR UPDATE`,
			item.Object.ID.String(),
		); err != nil {
			return nil, translateError("exam_starter_workspace_object", item.Object.ID.String(), err)
		}
	}

	return item, nil
}

func (row starterWorkspaceRow) item() (*store.ExamStarterWorkspaceItem, error) {
	entry := model.StarterWorkspaceEntry{
		ID:              model.StarterWorkspaceEntryID(row.EntryID),
		ExamID:          model.ExamID(row.ExamID),
		Kind:            model.StarterWorkspaceEntryKind(row.Kind),
		Path:            row.Path,
		CurrentObjectID: model.StarterWorkspaceObjectID(row.CurrentObjectID.String),
		CreatedAt:       model.TimeUTC(row.EntryCreatedAt),
		UpdatedAt:       model.TimeUTC(row.EntryUpdatedAt),
		UpdatedByUserID: model.UserID(row.EntryUpdatedBy),
		ArchivedAt:      optionalTime(row.EntryArchivedAt),
	}
	if err := entry.Validate(); err != nil {
		return nil, fmt.Errorf("rehydrate Starter Workspace entry: %w", err)
	}

	item := &store.ExamStarterWorkspaceItem{Entry: entry}
	if entry.Kind == model.StarterWorkspaceEntryDirectory {
		return item, nil
	}

	if !row.ObjectID.Valid ||
		!row.CreatedByUserID.Valid ||
		!row.ObjectCreatedAt.Valid ||
		!row.ObjectUpdatedAt.Valid ||
		!row.ExpiresAt.Valid ||
		!row.State.Valid ||
		!row.ContentVersion.Valid ||
		!row.MediaType.Valid ||
		!row.SizeBytes.Valid ||
		!row.SHA256.Valid {
		return nil, fmt.Errorf("Starter Workspace file has incomplete object metadata")
	}

	object := model.StarterWorkspaceObject{
		ID:              model.StarterWorkspaceObjectID(row.ObjectID.String),
		ExamID:          entry.ExamID,
		CreatedByUserID: model.UserID(row.CreatedByUserID.String),
		CreatedAt:       model.TimeUTC(row.ObjectCreatedAt.Time),
		UpdatedAt:       model.TimeUTC(row.ObjectUpdatedAt.Time),
		ExpiresAt:       model.TimeUTC(row.ExpiresAt.Time),
		State:           model.StarterWorkspaceObjectState(row.State.String),
		ContentVersion:  model.WorkspaceContentVersion(row.ContentVersion.String),
		MediaType:       row.MediaType.String,
		SizeBytes:       row.SizeBytes.Int64,
		SHA256:          row.SHA256.String,
		ReclaimAfter:    optionalTime(row.ReclaimAfter),
		ClaimToken:      row.ClaimToken.String,
		ClaimedAt:       optionalTime(row.ClaimedAt),
	}
	if err := object.Validate(); err != nil {
		return nil, fmt.Errorf("rehydrate Starter Workspace object: %w", err)
	}
	if object.State != model.StarterWorkspaceObjectCurrent || object.ID != entry.CurrentObjectID {
		return nil, fmt.Errorf("Starter Workspace entry selects non-current object")
	}

	item.Object = &object
	return item, nil
}

func validateStarterWorkspaceReservation(input *store.ExamStarterWorkspaceReservation) error {
	if input == nil || input.Object == nil || input.Object.Validate() != nil || input.Object.State != model.StarterWorkspaceObjectStaged {
		return store.NewErrInvalidInput("exam_starter_workspace_object", "reservation", nil)
	}
	return nil
}

func prepareStarterWorkspaceMutation(input *store.ExamStarterWorkspaceMutation) (*store.ExamStarterWorkspaceMutation, error) {
	if input == nil ||
		!input.ExamID.IsValid() ||
		!input.ActorUserID.IsValid() ||
		!input.EntryID.IsValid() ||
		input.ExpectedDraftRevision < 1 ||
		input.ChangedAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("exam_starter_workspace", "mutation", nil)
	}

	prepared := *input
	prepared.ChangedAt = model.TimeUTC(prepared.ChangedAt)
	if !prepared.ExpectedContentVersion.IsZero() && !prepared.ExpectedContentVersion.IsValid() {
		return nil, store.NewErrInvalidInput("exam_starter_workspace_object", "expected_content_version", nil)
	}

	if prepared.ObjectID.IsZero() {
		if !prepared.ContentVersion.IsZero() || prepared.MediaType != "" || prepared.SizeBytes != 0 || prepared.SHA256 != "" {
			return nil, store.NewErrInvalidInput("exam_starter_workspace_object", "content", nil)
		}
	} else if !prepared.ObjectID.IsValid() ||
		!prepared.ContentVersion.IsValid() ||
		strings.TrimSpace(prepared.MediaType) == "" ||
		prepared.SizeBytes < 0 ||
		prepared.SizeBytes > model.StarterWorkspaceMaximumFileBytes ||
		len(prepared.SHA256) != 64 {
		return nil, store.NewErrInvalidInput("exam_starter_workspace_object", "content", nil)
	}

	return &prepared, nil
}

func translateStarterWorkspaceWriteError(operation string, err error) error {
	translated := translateError("exam_starter_workspace_entry", "", err)
	var conflict *store.ErrConflict
	if errors.As(translated, &conflict) && conflict.Constraint == "exam_starter_workspace_entries_active_path_key" {
		return store.NewErrConflict("exam_starter_workspace_entry", "workspace_path_collision", err)
	}
	return fmt.Errorf("%s: %w", operation, translated)
}

func starterWorkspaceParent(path string) string {
	index := strings.LastIndexByte(path, '/')
	if index < 0 {
		return ""
	}
	return path[:index]
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `!`, `!!`)
	value = strings.ReplaceAll(value, `%`, `!%`)
	return strings.ReplaceAll(value, `_`, `!_`)
}

func optionalTime(value sql.NullTime) model.OptionalTime {
	if !value.Valid {
		return model.OptionalTime{}
	}
	return model.OptionalTimeFrom(value.Time)
}

var _ store.ExamStarterWorkspaceStore = (*SQLExamStarterWorkspaceStore)(nil)

// starterWorkspaceMovesOutcome is the persisted outcome of a batch move.
type starterWorkspaceMovesOutcome struct {
	DraftRevision int64 `json:"draft_revision"`
}

func (starterWorkspaceMovesOutcome) outcomeDocument() {}

// starterWorkspaceMutationOutcome is the persisted outcome of a starter
// workspace mutation.
type starterWorkspaceMutationOutcome struct {
	Entry             *starterWorkspaceEntryDocument  `json:"entry"`
	Object            *starterWorkspaceObjectDocument `json:"object,omitempty"`
	DraftRevision     int64                           `json:"draft_revision"`
	ReclaimableObject model.StarterWorkspaceObjectID  `json:"reclaimable_object,omitempty"`
}

func (starterWorkspaceMutationOutcome) outcomeDocument() {}

type starterWorkspaceEntryDocument struct {
	ID              model.StarterWorkspaceEntryID   `json:"id"`
	ExamID          model.ExamID                    `json:"exam_id"`
	Kind            model.StarterWorkspaceEntryKind `json:"kind"`
	Path            string                          `json:"path"`
	CurrentObjectID model.StarterWorkspaceObjectID  `json:"current_object_id,omitempty"`
	CreatedAt       time.Time                       `json:"created_at"`
	UpdatedAt       time.Time                       `json:"updated_at"`
	UpdatedByUserID model.UserID                    `json:"updated_by_user_id"`
	ArchivedAt      model.OptionalTime              `json:"archived_at"`
}

type starterWorkspaceObjectDocument struct {
	ID              model.StarterWorkspaceObjectID    `json:"id"`
	ExamID          model.ExamID                      `json:"exam_id"`
	CreatedByUserID model.UserID                      `json:"created_by_user_id"`
	CreatedAt       time.Time                         `json:"created_at"`
	UpdatedAt       time.Time                         `json:"updated_at"`
	ExpiresAt       time.Time                         `json:"expires_at"`
	State           model.StarterWorkspaceObjectState `json:"state"`
	ContentVersion  model.WorkspaceContentVersion     `json:"content_version"`
	MediaType       string                            `json:"media_type"`
	SizeBytes       int64                             `json:"size_bytes"`
	SHA256          string                            `json:"sha256"`
	ReclaimAfter    model.OptionalTime                `json:"reclaim_after"`
	ClaimToken      string                            `json:"claim_token"`
	ClaimedAt       model.OptionalTime                `json:"claimed_at"`
}

func newStarterWorkspaceMutationOutcome(value *store.ExamStarterWorkspaceMutationResult) starterWorkspaceMutationOutcome {
	outcome := starterWorkspaceMutationOutcome{DraftRevision: value.DraftRevision, ReclaimableObject: value.ReclaimableObject}
	if entry := value.Entry; entry != nil {
		outcome.Entry = &starterWorkspaceEntryDocument{
			ID:              entry.ID,
			ExamID:          entry.ExamID,
			Kind:            entry.Kind,
			Path:            entry.Path,
			CurrentObjectID: entry.CurrentObjectID,
			CreatedAt:       entry.CreatedAt,
			UpdatedAt:       entry.UpdatedAt,
			UpdatedByUserID: entry.UpdatedByUserID,
			ArchivedAt:      entry.ArchivedAt,
		}
	}

	if object := value.Object; object != nil {
		outcome.Object = &starterWorkspaceObjectDocument{
			ID:              object.ID,
			ExamID:          object.ExamID,
			CreatedByUserID: object.CreatedByUserID,
			CreatedAt:       object.CreatedAt,
			UpdatedAt:       object.UpdatedAt,
			ExpiresAt:       object.ExpiresAt,
			State:           object.State,
			ContentVersion:  object.ContentVersion,
			MediaType:       object.MediaType,
			SizeBytes:       object.SizeBytes,
			SHA256:          object.SHA256,
			ReclaimAfter:    object.ReclaimAfter,
			ClaimToken:      object.ClaimToken,
			ClaimedAt:       object.ClaimedAt,
		}
	}

	return outcome
}

func (o starterWorkspaceMutationOutcome) result() *store.ExamStarterWorkspaceMutationResult {
	value := &store.ExamStarterWorkspaceMutationResult{DraftRevision: o.DraftRevision, ReclaimableObject: o.ReclaimableObject}
	if entry := o.Entry; entry != nil {
		value.Entry = &model.StarterWorkspaceEntry{
			ID:              entry.ID,
			ExamID:          entry.ExamID,
			Kind:            entry.Kind,
			Path:            entry.Path,
			CurrentObjectID: entry.CurrentObjectID,
			CreatedAt:       entry.CreatedAt,
			UpdatedAt:       entry.UpdatedAt,
			UpdatedByUserID: entry.UpdatedByUserID,
			ArchivedAt:      entry.ArchivedAt,
		}
	}

	if object := o.Object; object != nil {
		value.Object = &model.StarterWorkspaceObject{
			ID:              object.ID,
			ExamID:          object.ExamID,
			CreatedByUserID: object.CreatedByUserID,
			CreatedAt:       object.CreatedAt,
			UpdatedAt:       object.UpdatedAt,
			ExpiresAt:       object.ExpiresAt,
			State:           object.State,
			ContentVersion:  object.ContentVersion,
			MediaType:       object.MediaType,
			SizeBytes:       object.SizeBytes,
			SHA256:          object.SHA256,
			ReclaimAfter:    object.ReclaimAfter,
			ClaimToken:      object.ClaimToken,
			ClaimedAt:       object.ClaimedAt,
		}
	}

	return value
}
