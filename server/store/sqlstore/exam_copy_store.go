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
	"fmt"
	"slices"
	"strings"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (s SQLExamAuthoringStore) ReserveCopy(ctx context.Context, input *store.ExamCopyReservation) error {
	if input == nil || input.Exam == nil || input.Draft == nil || input.Manager == nil ||
		input.Exam.Validate() != nil || input.Draft.Validate() != nil || input.Manager.Validate() != nil ||
		input.Draft.ExamID != input.Exam.ID || input.Manager.ExamID != input.Exam.ID ||
		input.Manager.UserID != input.Exam.OwnerUserID ||
		!input.CopyingUntil.After(input.Exam.CreatedAt) ||
		len(input.StarterObjects) > model.StarterWorkspaceMaximumEntries {
		return store.NewErrInvalidInput("exam", "copy_reservation", nil)
	}
	for _, object := range input.StarterObjects {
		if object == nil || object.Validate() != nil || object.ExamID != input.Exam.ID ||
			object.State != model.StarterWorkspaceObjectStaged {
			return store.NewErrInvalidInput("exam", "copy_reservation_object", nil)
		}
	}

	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "reserve exam copy", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if len(input.StarterObjects) > 0 {
			if err := guardStorageUpload(ctx, tx); err != nil {
				return struct{}{}, err
			}
		}
		if _, err := insertExamAggregate(ctx, tx, input.Exam, input.Draft, input.Manager,
			sql.NullTime{Time: model.TimeUTC(input.CopyingUntil), Valid: true}); err != nil {
			return struct{}{}, err
		}
		for _, object := range input.StarterObjects {
			if _, err := tx.Exec(ctx, `INSERT INTO exam_starter_workspace_objects (
					id, exam_id, created_by_user_id, created_at, updated_at, expires_at, state
				)
				VALUES (?, ?, ?, ?, ?, ?, 'staged')`,
				object.ID.String(), object.ExamID.String(), object.CreatedByUserID.String(),
				object.CreatedAt, object.UpdatedAt, object.ExpiresAt); err != nil {
				return struct{}{}, fmt.Errorf("reserve exam copy object: %w",
					translateError("exam_starter_workspace_object", object.ID.String(), err))
			}
		}
		return struct{}{}, nil
	})
	return err
}

func (s SQLExamAuthoringStore) FindCopy(ctx context.Context, command *store.CommandIdempotency) (model.ExamID, error) {
	result, err := replayIdempotentMutation(ctx, s.SQLStore, "find exam copy", idempotentMutation[model.ExamID]{
		command:           command,
		decode:            decodeExamCreation,
		freshAuditEventID: func(model.ExamID) (model.AuditEventID, error) { return "", nil },
	})
	if err != nil {
		return "", err
	}
	return result.Value, nil
}

func (s SQLExamAuthoringStore) ReplayCopy(
	ctx context.Context,
	command *store.CommandIdempotency,
	replay store.ExamCopyReplay,
) (*store.ExamAuthoringSnapshot, error) {
	if command == nil || !replay.SourceExamID.IsValid() || !replay.CreateAuditEventID.IsValid() || !replay.SourceAuditEventID.IsValid() ||
		replay.CreateAuditEventID == replay.SourceAuditEventID {
		return nil, store.NewErrInvalidInput("exam", "copy_replay_audit", nil)
	}
	result, err := replayIdempotentMutation(ctx, s.SQLStore, "replay exam copy", idempotentMutation[*store.ExamAuthoringSnapshot]{
		command:        command,
		auditEventID:   replay.CreateAuditEventID,
		decode:         replayedExam,
		hydrateReplay:  readExamAsNow(command.UserID),
		completeReplay: completeExamCopyReplay(replay),
	})
	if err != nil {
		return nil, err
	}
	return result.Value, nil
}

func (s SQLExamAuthoringStore) CommitCopy(
	ctx context.Context,
	input *store.ExamCopyCommit,
	command *store.CommandIdempotency,
) (*store.ExamCreationResult, error) {
	if err := validateExamCopyCommit(input); err != nil {
		return nil, err
	}
	if command == nil {
		return nil, store.NewErrInvalidInput("exam", "idempotency", nil)
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, "exam copy", idempotentMutation[*store.ExamAuthoringSnapshot]{
		command:      command,
		auditEventID: input.CreateAuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamAuthoringSnapshot, error) {
			return commitExamCopy(ctx, tx, input)
		},
		encode:        encodeExamCreation,
		decode:        replayedExam,
		hydrateReplay: readExamAsNow(input.SourceAuthority.UserID()),
		completeReplay: completeExamCopyReplay(store.ExamCopyReplay{
			SourceExamID:       input.SourceExamID,
			CreateAuditEventID: input.CreateAuditEventID,
			SourceAuditEventID: input.SourceAuditEventID,
		}),
	})
	if err != nil {
		return nil, err
	}

	return &store.ExamCreationResult{Value: result.Value, Replayed: result.Replayed}, nil
}

func completeExamCopyReplay(replay store.ExamCopyReplay) func(context.Context, *sqlxTxWrapper, *store.ExamAuthoringSnapshot, string) error {
	return func(ctx context.Context, tx *sqlxTxWrapper, snapshot *store.ExamAuthoringSnapshot, originalAuditID string) error {
		audit := commandAudit{result: map[string]any{
			"exam_id": snapshot.Exam.ID.String(), "source_exam_id": replay.SourceExamID.String(),
			"idempotency_replayed": true, "original_audit_event_id": originalAuditID,
		}}
		if err := completeCommandAuditNow(ctx, tx, replay.CreateAuditEventID, audit); err != nil {
			return err
		}
		return completeCommandAuditNow(ctx, tx, replay.SourceAuditEventID, audit)
	}
}

func validateExamCopyCommit(input *store.ExamCopyCommit) error {
	if input == nil || !input.SourceExamID.IsValid() || !input.ExamID.IsValid() || input.SourceExamID == input.ExamID ||
		input.ExpectedSourceDraftRevision < 1 ||
		!input.SourceAuthority.IsFor(model.ActionExamManage) || !input.CreationAuthority().IsValid() ||
		!input.CreateAuditEventID.IsValid() || !input.SourceAuditEventID.IsValid() ||
		input.CreateAuditEventID == input.SourceAuditEventID ||
		len(input.Resources) > model.ExamResourceMaximumCount ||
		len(input.StarterEntries) > model.StarterWorkspaceMaximumEntries {
		return store.NewErrInvalidInput("exam", "copy", nil)
	}
	for index, resource := range input.Resources {
		if resource.Resource == nil || resource.Rendition == nil || resource.Resource.Validate() != nil ||
			resource.Rendition.Validate() != nil || resource.Resource.ExamID != input.ExamID ||
			resource.Resource.Position != index || !resource.LeaseID.IsValid() ||
			resource.Resource.SelectedFileRevisionID != resource.Rendition.RevisionID {
			return store.NewErrInvalidInput("exam", "copy_resource", nil)
		}
	}
	for _, entry := range input.StarterEntries {
		if entry.Entry == nil || entry.Entry.Validate() != nil || entry.Entry.ExamID != input.ExamID ||
			(entry.Entry.Kind == model.StarterWorkspaceEntryFile) != entry.Entry.CurrentObjectID.IsValid() {
			return store.NewErrInvalidInput("exam", "copy_starter_entry", nil)
		}
	}
	return nil
}

type reservedExamCopyRow struct {
	AcademicUnitID model.AcademicUnitID `db:"academic_unit_id"`
	CopyingUntil   sql.NullTime         `db:"copying_until"`
}

// lockExamCopy locks the source, the reserved copy, and what lets someone
// manage the one and create the other. The source is only kept as it is, so
// copies of one exam do not wait for each other.
//
// Both units' memberships are locked before either role binding. Ending a
// membership locks it and then the bindings that came with it, and one of those
// may be what grants the action in the other unit.
func lockExamCopy(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamCopyCommit) (*lockedAuthority, reservedExamCopyRow, error) {
	var reserved reservedExamCopyRow
	authority, err := lockAuthority(ctx, tx, input.SourceAuthority.Principal)
	if err != nil {
		return nil, reserved, err
	}
	source, err := lockExamRow(ctx, tx, input.SourceExamID, lockExamToKeep)
	if err != nil {
		return nil, reserved, err
	}
	if err = tx.Get(ctx, &reserved, `SELECT academic_unit_id, copying_until
		FROM exams
		WHERE id = ?
		FOR UPDATE`, input.ExamID.String()); err != nil {
		return nil, reserved, translateError("exam", input.ExamID.String(), err)
	}

	creation := input.CreationAuthority()
	if err = authority.lockExamRelationship(ctx, tx, input.SourceAuthority, source.ID, source.AcademicUnitID); err != nil {
		return nil, reserved, err
	}
	if err = authority.lockExamCreatorMembership(ctx, tx, creation, reserved.AcademicUnitID); err != nil {
		return nil, reserved, err
	}
	if err = authority.lockExamGrant(ctx, tx, creation.Principal, input.SourceAuthority.Action, source.AcademicUnitID); err != nil {
		return nil, reserved, err
	}
	return authority, reserved, authority.lockExamGrant(ctx, tx, creation.Principal, creation.Action, reserved.AcademicUnitID)
}

// commitExamCopy makes the reserved exam appear with everything that was copied
// for it. The source may be archived.
func commitExamCopy(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamCopyCommit) (*store.ExamAuthoringSnapshot, error) {
	copyID, actorID := input.ExamID, input.SourceAuthority.UserID()
	authority, reserved, err := lockExamCopy(ctx, tx, input)
	if err != nil {
		return nil, err
	}

	var sourceDraftRevision int64
	if err = tx.Get(ctx, &sourceDraftRevision, `SELECT revision FROM exam_drafts WHERE exam_id = ? FOR SHARE`,
		input.SourceExamID.String()); err != nil {
		return nil, translateError("exam_draft", input.SourceExamID.String(), err)
	}
	if sourceDraftRevision != input.ExpectedSourceDraftRevision {
		return nil, store.NewErrConflict("exam", "exam_copy_source_changed", nil)
	}

	at, err := authority.requireNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !reserved.CopyingUntil.Valid || !at.Before(reserved.CopyingUntil.Time) {
		return nil, store.NewErrConflict("exam", "exam_copy_lapsed", nil)
	}

	capacity, err := currentExamCapacityPolicy(ctx, tx)
	if err != nil {
		return nil, err
	}
	if exceedsCopyCapacity(capacity, input) {
		return nil, store.NewErrConflict("exam_revision", "exam_revision_capacity", nil)
	}

	for _, copied := range input.Resources {
		upload := examResourceUpload{actorID: actorID, resource: copied.Resource, leaseID: copied.LeaseID, rendition: copied.Rendition}
		if err = upload.makeCurrent(ctx, tx); err != nil {
			return nil, err
		}
		if err = insertExamResource(ctx, tx, copied.Resource, actorID, at); err != nil {
			return nil, err
		}
	}

	// Parents sort before their children, so every entry's parent exists
	// when it is inserted.
	entries := slices.Clone(input.StarterEntries)
	slices.SortFunc(entries, func(a, b store.ExamCopyStarterEntry) int { return strings.Compare(a.Entry.Path, b.Entry.Path) })
	for _, copied := range entries {
		if copied.Entry.Kind == model.StarterWorkspaceEntryFile {
			if _, err = consumeStarterWorkspaceObject(ctx, tx, starterWorkspaceUpload{
				examID: copyID, objectID: copied.Entry.CurrentObjectID, contentVersion: copied.ContentVersion,
				mediaType: copied.MediaType, sizeBytes: copied.SizeBytes, sha256: copied.SHA256,
			}); err != nil {
				return nil, err
			}
		}
		if err = insertStarterWorkspaceEntry(ctx, tx, copied.Entry, actorID); err != nil {
			return nil, err
		}
	}

	if _, err = tx.Exec(ctx, `UPDATE exams SET copying_until = NULL WHERE id = ?`, copyID.String()); err != nil {
		return nil, fmt.Errorf("publish exam copy: %w", err)
	}
	snapshot, err := getExamAuthoring(ctx, tx, copyID, actorID)
	if err != nil {
		return nil, err
	}

	created := snapshot.Exam.Auditable()
	created["source_exam_id"] = input.SourceExamID.String()
	created["resource_count"], created["starter_entry_count"] = len(input.Resources), len(input.StarterEntries)
	if err = completeCommandAudit(ctx, tx, input.CreateAuditEventID, at, commandAudit{result: created, operation: "exam copy"}); err != nil {
		return nil, err
	}
	if err = completeCommandAudit(ctx, tx, input.SourceAuditEventID, at, commandAudit{
		result:    map[string]any{"exam_id": input.SourceExamID.String(), "copy_exam_id": copyID.String()},
		operation: "exam copy source",
	}); err != nil {
		return nil, err
	}

	// The uploads and staged objects were locked after the first look.
	_, err = authority.requireNow(ctx, tx)
	return snapshot, err
}

func exceedsCopyCapacity(capacity model.ExamCapacityPolicy, input *store.ExamCopyCommit) bool {
	if len(input.Resources) > capacity.ResourceMaximumCount || len(input.StarterEntries) > capacity.WorkspaceMaximumEntries {
		return true
	}
	for _, resource := range input.Resources {
		if resource.Rendition.Size > capacity.ResourceMaximumBytes {
			return true
		}
	}
	var total int64
	for _, entry := range input.StarterEntries {
		if entry.SizeBytes > capacity.WorkspaceMaximumFileBytes {
			return true
		}
		total += entry.SizeBytes
	}
	return total > capacity.WorkspaceMaximumTotalBytes
}

// DeleteLapsedExamCopies removes copies whose reservation lapsed. It waits for
// the purge job to remove their staged objects first, so no bytes lose their
// record.
func (s SQLExamStarterWorkspaceStore) DeleteLapsedExamCopies(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 100 {
		return 0, store.NewErrInvalidInput("exam", "lapsed_copies", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "delete lapsed exam copies", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (int, error) {
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return 0, err
		}
		var ids []string
		if err = tx.Select(ctx, &ids, `SELECT e.id FROM exams e
			WHERE e.copying_until IS NOT NULL
				AND e.copying_until <= ?
				AND NOT EXISTS (
					SELECT 1 FROM exam_starter_workspace_objects o WHERE o.exam_id = e.id
				)
			ORDER BY e.copying_until, e.id
			LIMIT ?
			FOR UPDATE SKIP LOCKED`, at, limit); err != nil {
			return 0, fmt.Errorf("lock lapsed exam copies: %w", err)
		}
		if len(ids) == 0 {
			return 0, nil
		}

		// The owner-manager reference from exams is deferred until commit.
		for _, query := range []string{
			`DELETE FROM exam_starter_workspace_entries WHERE exam_id = ANY(?)`,
			`DELETE FROM exam_resources WHERE exam_id = ANY(?)`,
			`DELETE FROM exam_resource_identities WHERE exam_id = ANY(?)`,
			`DELETE FROM exam_drafts WHERE exam_id = ANY(?)`,
			`DELETE FROM exam_managers WHERE exam_id = ANY(?)`,
		} {
			if _, err = tx.Exec(ctx, query, pq.Array(ids)); err != nil {
				return 0, fmt.Errorf("delete lapsed exam copy children: %w", err)
			}
		}

		result, err := tx.Exec(ctx, `DELETE FROM exams WHERE id = ANY(?)`, pq.Array(ids))
		if err != nil {
			return 0, fmt.Errorf("delete lapsed exam copies: %w", err)
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("count deleted lapsed exam copies: %w", err)
		}
		return int(deleted), nil
	})
}
