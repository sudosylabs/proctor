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
	"maps"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLExamResourceStore implements store.ExamResourceStore. A finalized upload
// publishes its file revision, selects it on the draft and records the outcome
// in one transaction.
type SQLExamResourceStore struct{ *SQLStore }

func newSQLExamResourceStore(sqlStore *SQLStore) store.ExamResourceStore {
	return &SQLExamResourceStore{SQLStore: sqlStore}
}

type examResourceRow struct {
	ID                  string       `db:"id"`
	ExamID              string       `db:"exam_id"`
	FileEntryID         string       `db:"file_entry_id"`
	SelectedRevisionID  string       `db:"selected_file_revision_id"`
	DisplayName         string       `db:"display_name"`
	DescriptionMarkdown string       `db:"description_markdown"`
	Position            int          `db:"position"`
	CreatedAt           time.Time    `db:"created_at"`
	UpdatedAt           time.Time    `db:"updated_at"`
	UpdatedByUserID     string       `db:"updated_by_user_id"`
	ArchivedAt          sql.NullTime `db:"archived_at"`
	DraftRevision       int64        `db:"draft_revision"`
	RenditionID         string       `db:"rendition_id"`
	RenditionRevisionID string       `db:"rendition_revision_id"`
	RenditionCreatedAt  time.Time    `db:"rendition_created_at"`
	RenditionName       string       `db:"rendition_name"`
	MediaType           string       `db:"media_type"`
	Size                int64        `db:"size_bytes"`
	Width               int          `db:"width"`
	Height              int          `db:"height"`
	SHA256              string       `db:"sha256"`
}

// examResourceOutcome is the persisted form of an ExamResourceReceipt.
type examResourceOutcome struct {
	// ResourceID is empty for a command about the order of all of them.
	ResourceID    model.ExamResourceID `json:"resource_id,omitempty"`
	DraftRevision int64                `json:"draft_revision"`
	Changed       bool                 `json:"changed"`
}

func (examResourceOutcome) outcomeDocument() {}

const examResourceSelect = `SELECT r.id, r.exam_id, r.file_entry_id, r.selected_file_revision_id,
		r.display_name, r.description_markdown, r.position, r.created_at, r.updated_at,
		r.updated_by_user_id, r.archived_at, d.revision AS draft_revision, x.id AS rendition_id,
		x.file_revision_id AS rendition_revision_id, x.created_at AS rendition_created_at,
		x.name AS rendition_name, x.media_type, x.size_bytes, x.width, x.height, x.sha256
	FROM exam_resources r
	JOIN exam_drafts d ON d.exam_id = r.exam_id
	JOIN file_revisions v ON v.id = r.selected_file_revision_id
		AND v.file_entry_id = r.file_entry_id
		AND v.availability = 'available'
	JOIN file_renditions x ON x.file_revision_id = v.id AND x.name = 'original'`

func (r examResourceRow) record() (*store.ExamResourceRecord, error) {
	id, err := parsePersistedID("exam_resource", "id", r.ID, model.ParseExamResourceID)
	if err != nil {
		return nil, err
	}

	examID, err := parsePersistedID("exam_resource", "exam_id", r.ExamID, model.ParseExamID)
	if err != nil {
		return nil, err
	}

	entryID, err := parsePersistedID("exam_resource", "file_entry_id", r.FileEntryID, model.ParseFileEntryID)
	if err != nil {
		return nil, err
	}

	revisionID, err := parsePersistedID("exam_resource", "selected_file_revision_id", r.SelectedRevisionID, model.ParseFileRevisionID)
	if err != nil {
		return nil, err
	}

	updatedBy, err := parsePersistedID("exam_resource", "updated_by_user_id", r.UpdatedByUserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	resource := &model.ExamResource{
		ID:                     id,
		ExamID:                 examID,
		FileEntryID:            entryID,
		SelectedFileRevisionID: revisionID,
		DisplayName:            r.DisplayName,
		DescriptionMarkdown:    r.DescriptionMarkdown,
		Position:               r.Position,
		CreatedAt:              r.CreatedAt.UTC(),
		UpdatedAt:              r.UpdatedAt.UTC(),
		UpdatedByUserID:        updatedBy,
		ArchivedAt:             OptionalTimeFromNullTime(r.ArchivedAt),
	}
	if err = validatePersistedModel("exam_resource", resource); err != nil {
		return nil, err
	}

	rendition, err := (fileRenditionRow{
		ID:         r.RenditionID,
		RevisionID: r.RenditionRevisionID,
		CreatedAt:  r.RenditionCreatedAt,
		Name:       r.RenditionName,
		MediaType:  r.MediaType,
		Size:       r.Size,
		Width:      r.Width,
		Height:     r.Height,
		SHA256:     r.SHA256,
	}).model("exam_resource_rendition")
	if err != nil {
		return nil, err
	}

	if rendition.RevisionID != resource.SelectedFileRevisionID ||
		rendition.Name != "original" ||
		!model.ExamResourceMediaType(rendition.MediaType).IsValid() ||
		rendition.Size < 0 ||
		rendition.Size > model.ExamResourceMaximumBytes ||
		r.DraftRevision < 1 {
		return nil, invalidPersistedState("exam_resource", "aggregate", errors.New("invalid selected rendition"))
	}

	return &store.ExamResourceRecord{Resource: resource, Rendition: rendition, DraftRevision: r.DraftRevision}, nil
}

func (s SQLExamResourceStore) List(ctx context.Context, examID model.ExamID) ([]store.ExamResourceRecord, error) {
	rows, err := list[examResourceRow](ctx, s.GetMaster(), "exam_resource", "",
		examResourceSelect+` WHERE r.exam_id = ? AND r.archived_at IS NULL ORDER BY r.position`, examID.String())
	if err != nil {
		return nil, fmt.Errorf("list exam resources: %w", err)
	}

	if len(rows) > model.ExamResourceMaximumCount {
		return nil, invalidPersistedState("exam_resource", "count", errors.New("too many active resources"))
	}

	items := make([]store.ExamResourceRecord, 0, len(rows))
	for index, row := range rows {
		record, err := row.record()
		if err != nil {
			return nil, err
		}
		if record.Resource.Position != index {
			return nil, invalidPersistedState("exam_resource", "position", errors.New("non-contiguous order"))
		}

		items = append(items, *record)
	}

	return items, nil
}

func (s SQLExamResourceStore) Get(
	ctx context.Context,
	examID model.ExamID,
	resourceID model.ExamResourceID,
) (*store.ExamResourceRecord, error) {
	row, err := getOne[examResourceRow](ctx, s.GetMaster(), "exam_resource", resourceID.String(),
		examResourceSelect+` WHERE r.exam_id = ? AND r.id = ? AND r.archived_at IS NULL`, examID.String(), resourceID.String())
	if err != nil {
		return nil, err
	}

	return row.record()
}

func (s SQLExamResourceStore) ReserveUpload(ctx context.Context, input *store.ExamResourceUploadReservation) (*store.FileUpload, error) {
	if err := validateResourceReservation(input); err != nil {
		return nil, err
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "exam resource upload reservation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.FileUpload, error) {
		if err := guardStorageUpload(ctx, tx); err != nil {
			return nil, err
		}
		entryID := input.EntryID
		if !input.Replacement {
			entryID = input.Entry.ID
			if _, err := tx.Exec(
				ctx,
				`INSERT INTO file_entries (
					id, created_at, updated_at, archived_at, revision, current_revision_id,
					indexing_policy, purpose
				)
				VALUES (?, ?, ?, NULL, ?, NULL, ?, ?)`,
				entryID.String(),
				input.Entry.CreatedAt,
				input.Entry.UpdatedAt,
				input.Entry.Revision,
				string(input.Entry.IndexingPolicy),
				string(input.Entry.Purpose),
			); err != nil {
				return nil, fmt.Errorf("reserve exam resource entry: %w", translateError("file_entry", entryID.String(), err))
			}
		}

		if _, err := tx.Exec(
			ctx,
			`INSERT INTO file_revisions (
				id, file_entry_id, created_at, availability, indexing_state
			)
			VALUES (?, ?, ?, 'pending', 'not_required')`,
			input.Revision.ID.String(),
			entryID.String(),
			input.Revision.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("reserve exam resource revision: %w", translateError("file_revision", input.Revision.ID.String(), err))
		}

		if _, err := tx.Exec(
			ctx,
			`INSERT INTO upload_leases (
				id, file_revision_id, created_by_user_id, created_at, updated_at, expires_at,
				consumed_at, revision, bytes_received
			)
			VALUES (?, ?, ?, ?, ?, ?, NULL, ?, 0)`,
			input.Lease.ID.String(),
			input.Revision.ID.String(),
			input.Lease.CreatedByUserID.String(),
			input.Lease.CreatedAt,
			input.Lease.UpdatedAt,
			input.Lease.ExpiresAt,
			input.Lease.Revision,
		); err != nil {
			return nil, fmt.Errorf("reserve exam resource lease: %w", translateError("upload_lease", input.Lease.ID.String(), err))
		}

		return &store.FileUpload{Entry: input.Entry, Revision: input.Revision, Lease: input.Lease}, nil
	})
}

func validateResourceReservation(input *store.ExamResourceUploadReservation) error {
	if input == nil ||
		!input.ActorUserID.IsValid() ||
		input.Revision == nil ||
		input.Lease == nil ||
		input.Revision.Validate() != nil ||
		input.Lease.Validate() != nil ||
		input.Revision.Availability != model.FileAvailabilityPending ||
		input.Lease.FileRevisionID != input.Revision.ID ||
		input.Lease.CreatedByUserID != input.ActorUserID {
		return store.NewErrInvalidInput("exam_resource", "reservation", nil)
	}

	if input.Replacement {
		if input.Entry != nil || !input.EntryID.IsValid() || input.Revision.FileEntryID != input.EntryID {
			return store.NewErrInvalidInput("exam_resource", "replacement", nil)
		}
	} else if input.Entry == nil ||
		input.Entry.Validate() != nil ||
		input.Entry.Purpose != model.FilePurposeExamResource ||
		input.Entry.IndexingPolicy != model.FileIndexingNone ||
		!input.EntryID.IsZero() ||
		input.Revision.FileEntryID != input.Entry.ID {
		return store.NewErrInvalidInput("exam_resource", "entry", nil)
	}

	return nil
}

// examResourceChange is what changing a draft's resources did. The audit also
// names the exam and the draft revision.
type examResourceChange struct {
	resourceID model.ExamResourceID
	changed    bool
	audit      map[string]any
}

// changeResources runs one resource command, in this order: a command already
// committed under the same key returns its receipt; otherwise the actor's
// authority, the exam and its draft are locked, the draft must be at the
// revision the author saw, change alters the resource rows, and then the draft
// revision, the audit and the outcome follow from what change says it did.
// Every resource command goes through here, so no resource can move without
// the draft revision moving too.
//
// change may lock rows of its own (an upload lease, a published revision), so
// the authority is checked again once it returns.
func (s SQLExamResourceStore) changeResources(
	ctx context.Context,
	operation string,
	input store.ExamDraftContentChange,
	command *store.CommandIdempotency,
	change func(ctx context.Context, tx *sqlxTxWrapper, at time.Time) (examResourceChange, error),
) (*store.ExamResourceReceipt, error) {
	if !input.IsValid() || !isPlainCommand(command) {
		return nil, store.NewErrInvalidInput("exam_resource", operation, nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "exam resource "+operation, func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.ExamResourceReceipt, error) {
		if err := lockCommandIdempotency(ctx, tx, command); err != nil {
			return nil, err
		}
		earlier, err := findCommandOutcome(ctx, tx, command)
		if err != nil {
			return nil, err
		}
		if earlier != nil {
			return replayExamResourceCommand(ctx, tx, input, earlier)
		}

		exam, err := lockExam(ctx, tx, input.ExamID, input.Authority, lockExamToChange)
		if err != nil {
			return nil, err
		}
		if err = exam.requireActive(); err != nil {
			return nil, err
		}
		draft, err := lockExamDraft(ctx, tx, input.ExamID, lockExamToChange)
		if err != nil {
			return nil, err
		}
		if draft.DraftRevision != input.ExpectedDraftRevision {
			return nil, store.NewErrConflict("exam_draft", "exam_draft_revision", nil)
		}

		done, err := change(ctx, tx, exam.at)
		if err != nil {
			return nil, err
		}
		if _, err = exam.authority.requireNow(ctx, tx); err != nil {
			return nil, err
		}

		outcome := examResourceOutcome{ResourceID: done.resourceID, DraftRevision: input.ExpectedDraftRevision, Changed: done.changed}
		if done.changed {
			if outcome.DraftRevision, err = advanceExamDraft(ctx, tx, input.ExamID, input.Authority.UserID(), exam.at); err != nil {
				return nil, err
			}
		}
		audit := examResourceAudit(input.ExamID, outcome)
		maps.Copy(audit, done.audit)
		if err = completeCommandAudit(ctx, tx, input.AuditEventID, exam.at, commandAudit{result: audit}); err != nil {
			return nil, err
		}
		encoded, err := encodeOutcome(outcome)
		if err != nil {
			return nil, err
		}
		if err = recordCommandOutcome(ctx, tx, command, input.AuditEventID, encoded); err != nil {
			return nil, err
		}
		return outcome.receipt(false), nil
	})
}

// replayExamResourceCommand returns the receipt of the submission that
// committed first. It reads no resource and rechecks no authority: what has
// happened since does not change what that submission did, and the application
// has just authorized this one to change the exam's resources.
func replayExamResourceCommand(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input store.ExamDraftContentChange,
	earlier *commandOutcomeRow,
) (*store.ExamResourceReceipt, error) {
	var outcome examResourceOutcome
	if err := decodeOutcome([]byte(earlier.Outcome), &outcome); err != nil {
		return nil, invalidPersistedState("command_outcome", "outcome", err)
	}
	audit := markReplayAudit(examResourceAudit(input.ExamID, outcome), earlier)
	if err := completeCommandAuditNow(ctx, tx, input.AuditEventID, commandAudit{result: audit}); err != nil {
		return nil, err
	}
	return outcome.receipt(true), nil
}

func (s SQLExamResourceStore) Committed(ctx context.Context, command *store.CommandIdempotency) (bool, error) {
	if !isPlainCommand(command) {
		return false, store.NewErrInvalidInput("exam_resource", "command", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "exam resource command lookup", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (bool, error) {
		if err := lockCommandIdempotency(ctx, tx, command); err != nil {
			return false, err
		}
		earlier, err := findCommandOutcome(ctx, tx, command)
		return earlier != nil, err
	})
}

// Replay goes through changeResources so that it replays under the same lock
// and audit as every other resource command. Its change runs only when nothing
// committed under the key, which Committed has just ruled out.
func (s SQLExamResourceStore) Replay(
	ctx context.Context,
	input store.ExamDraftContentChange,
	command *store.CommandIdempotency,
) (*store.ExamResourceReceipt, error) {
	return s.changeResources(ctx, "replay", input, command,
		func(context.Context, *sqlxTxWrapper, time.Time) (examResourceChange, error) {
			return examResourceChange{}, store.NewErrConflict("command_outcome", "command_outcome_missing", nil)
		})
}

func (o examResourceOutcome) receipt(replayed bool) *store.ExamResourceReceipt {
	return &store.ExamResourceReceipt{ResourceID: o.ResourceID, DraftRevision: o.DraftRevision, Changed: o.Changed, Replayed: replayed}
}

func examResourceAudit(examID model.ExamID, outcome examResourceOutcome) map[string]any {
	audit := map[string]any{"exam_id": examID.String(), "draft_revision": outcome.DraftRevision}
	if outcome.ResourceID.IsValid() {
		audit["exam_resource_id"] = outcome.ResourceID.String()
	}
	if !outcome.Changed {
		audit["no_op"] = true
	}
	return audit
}

func (s SQLExamResourceStore) FinalizeUpload(
	ctx context.Context,
	input *store.ExamResourceUploadFinalization,
	command *store.CommandIdempotency,
) (*store.ExamResourceReceipt, error) {
	if input == nil ||
		input.Resource == nil ||
		input.Rendition == nil ||
		input.Resource.Validate() != nil ||
		input.Rendition.Validate() != nil ||
		!input.LeaseID.IsValid() ||
		input.Resource.ExamID != input.ExamID ||
		input.Resource.SelectedFileRevisionID != input.Rendition.RevisionID ||
		input.Rendition.Name != "original" ||
		!model.ExamResourceMediaType(input.Rendition.MediaType).IsValid() ||
		input.Rendition.Size < 0 ||
		input.Rendition.Size > model.ExamResourceMaximumBytes {
		return nil, store.NewErrInvalidInput("exam_resource", "finalization", nil)
	}
	return s.changeResources(ctx, "upload finalization", input.ExamDraftContentChange, command,
		func(ctx context.Context, tx *sqlxTxWrapper, at time.Time) (examResourceChange, error) {
			return finalizeExamResourceUpload(ctx, tx, input, at)
		})
}

func finalizeExamResourceUpload(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamResourceUploadFinalization,
	at time.Time,
) (examResourceChange, error) {
	var none examResourceChange
	resource, revisionID, actorID := input.Resource, input.Rendition.RevisionID, input.Authority.UserID()
	capacity, err := currentExamCapacityPolicy(ctx, tx)
	if err != nil {
		return none, err
	}
	if input.Rendition.Size > capacity.ResourceMaximumBytes {
		return none, store.NewErrConflict("exam_resource", "exam_resource_limit", nil)
	}

	var selected []struct {
		ID          string `db:"id"`
		FileEntryID string `db:"file_entry_id"`
	}
	if err = tx.Select(ctx, &selected, `SELECT id, file_entry_id
		FROM exam_resources
		WHERE exam_id = ?
			AND archived_at IS NULL`, input.ExamID.String()); err != nil {
		return none, fmt.Errorf("list exam resources: %w", err)
	}
	creating := true
	for _, row := range selected {
		if row.ID != resource.ID.String() {
			continue
		}
		creating = false
		if row.FileEntryID != resource.FileEntryID.String() {
			return none, store.NewErrConflict("exam_resource", "exam_resource_changed", nil)
		}
	}
	if len(selected) > capacity.ResourceMaximumCount ||
		creating && (len(selected) >= capacity.ResourceMaximumCount || resource.Position != len(selected)) {
		return none, store.NewErrConflict("exam_resource", "exam_resource_limit", nil)
	}

	upload := examResourceUpload{
		actorID:   actorID,
		resource:  resource,
		leaseID:   input.LeaseID,
		rendition: input.Rendition,
	}
	if err = upload.makeCurrent(ctx, tx); err != nil {
		return none, err
	}

	if creating {
		err = insertExamResource(ctx, tx, resource, actorID, at)
	} else {
		err = updateExamResource(ctx, tx, `UPDATE exam_resources
			SET selected_file_revision_id = ?, updated_at = GREATEST(updated_at, ?), updated_by_user_id = ?
			WHERE exam_id = ?
				AND id = ?
				AND archived_at IS NULL`,
			revisionID.String(), at, actorID.String(), input.ExamID.String(), resource.ID.String())
	}
	if err != nil {
		return none, err
	}
	return examResourceChange{resourceID: resource.ID, changed: true, audit: map[string]any{"file_revision_id": revisionID.String()}}, nil
}

func insertExamResource(ctx context.Context, tx *sqlxTxWrapper, resource *model.ExamResource, actorID model.UserID, at time.Time) error {
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO exam_resource_identities (id, exam_id, file_entry_id) VALUES (?, ?, ?)`,
		resource.ID.String(),
		resource.ExamID.String(),
		resource.FileEntryID.String(),
	); err != nil {
		return fmt.Errorf("create exam resource identity: %w", translateError("exam_resource", resource.ID.String(), err))
	}
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO exam_resources (
			id, exam_id, file_entry_id, selected_file_revision_id, display_name,
			description_markdown, position, created_at, updated_at, updated_by_user_id, archived_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
		resource.ID.String(),
		resource.ExamID.String(),
		resource.FileEntryID.String(),
		resource.SelectedFileRevisionID.String(),
		resource.DisplayName,
		resource.DescriptionMarkdown,
		resource.Position,
		resource.CreatedAt,
		latestTime(resource.CreatedAt, at),
		actorID.String(),
	); err != nil {
		return fmt.Errorf("attach exam resource: %w", translateError("exam_resource", resource.ID.String(), err))
	}
	return nil
}

// examResourceUpload is one uploaded file about to be selected for a resource.
type examResourceUpload struct {
	actorID   model.UserID
	resource  *model.ExamResource
	leaseID   model.UploadLeaseID
	rendition *model.FileRendition
}

// lock holds the actor's unconsumed upload lease and the pending file revision
// it is for, and returns when the lease expires.
func (u examResourceUpload) lock(ctx context.Context, tx *sqlxTxWrapper) (time.Time, error) {
	var lease struct {
		EntryID      string       `db:"file_entry_id"`
		Purpose      string       `db:"purpose"`
		Availability string       `db:"availability"`
		CreatedBy    string       `db:"created_by_user_id"`
		ExpiresAt    time.Time    `db:"expires_at"`
		ConsumedAt   sql.NullTime `db:"consumed_at"`
	}
	if err := tx.Get(
		ctx,
		&lease,
		`SELECT v.file_entry_id, e.purpose, v.availability, l.created_by_user_id, l.expires_at,
			l.consumed_at
		FROM upload_leases l
		JOIN file_revisions v ON v.id = l.file_revision_id
		JOIN file_entries e ON e.id = v.file_entry_id
		WHERE l.id = ?
			AND v.id = ?
			AND e.archived_at IS NULL
			AND v.purge_claim_id IS NULL
		FOR UPDATE OF l, v, e`,
		u.leaseID.String(),
		u.rendition.RevisionID.String(),
	); err != nil {
		return time.Time{}, translateError("upload_lease", u.leaseID.String(), err)
	}

	if lease.EntryID != u.resource.FileEntryID.String() ||
		lease.Purpose != string(model.FilePurposeExamResource) ||
		lease.Availability != string(model.FileAvailabilityPending) ||
		lease.CreatedBy != u.actorID.String() ||
		lease.ConsumedAt.Valid {
		return time.Time{}, store.NewErrConflict("exam_resource", "exam_resource_upload", nil)
	}

	return lease.ExpiresAt, nil
}

// makeCurrent records the rendition, makes the uploaded revision available and
// current, and consumes its upload lease.
func (u examResourceUpload) makeCurrent(ctx context.Context, tx *sqlxTxWrapper) error {
	expiresAt, err := u.lock(ctx, tx)
	if err != nil {
		return err
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	if !at.Before(expiresAt) {
		return store.NewErrConflict("exam_resource", "exam_resource_upload", nil)
	}
	r := u.rendition
	if _, err = tx.Exec(
		ctx,
		`INSERT INTO file_renditions (
			id, file_revision_id, created_at, name, media_type, size_bytes, width, height, sha256
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(),
		r.RevisionID.String(),
		r.CreatedAt,
		r.Name,
		r.MediaType,
		r.Size,
		r.Width,
		r.Height,
		r.SHA256,
	); err != nil {
		return fmt.Errorf("persist exam resource rendition: %w", translateError("file_rendition", r.ID.String(), err))
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE file_revisions
		SET availability = 'available'
		WHERE id = ?
			AND availability = 'pending'`,
		r.RevisionID.String(),
	)
	if err != nil {
		return err
	}
	if err = requireExamResourceAffected(result, 1, "file_revision_changed"); err != nil {
		return err
	}

	result, err = tx.Exec(
		ctx,
		`UPDATE upload_leases
		SET consumed_at = GREATEST(created_at, ?), updated_at = GREATEST(updated_at, ?),
			revision = revision+1, bytes_received = ?
		WHERE id = ?
			AND consumed_at IS NULL`,
		at,
		at,
		r.Size,
		u.leaseID.String(),
	)
	if err != nil {
		return err
	}
	if err = requireExamResourceAffected(result, 1, "upload_lease_changed"); err != nil {
		return err
	}

	result, err = tx.Exec(
		ctx,
		`UPDATE file_entries
		SET current_revision_id = ?, updated_at = GREATEST(updated_at, ?), revision = revision+1
		WHERE id = ?`,
		r.RevisionID.String(),
		at,
		u.resource.FileEntryID.String(),
	)
	if err != nil {
		return err
	}
	if err = requireExamResourceAffected(result, 1, "file_entry_changed"); err != nil {
		return err
	}

	return nil
}

func getExamResourceRecord(
	ctx context.Context,
	executor sqlxExecutor,
	examID model.ExamID,
	resourceID model.ExamResourceID,
) (*store.ExamResourceRecord, error) {
	row, err := getOne[examResourceRow](ctx, executor, "exam_resource", resourceID.String(),
		examResourceSelect+` WHERE r.exam_id = ? AND r.id = ? AND r.archived_at IS NULL`, examID.String(), resourceID.String())
	if err != nil {
		return nil, err
	}

	return row.record()
}

func (s SQLExamResourceStore) UpdateMetadata(
	ctx context.Context,
	input *store.ExamResourceMetadataUpdate,
	command *store.CommandIdempotency,
) (*store.ExamResourceReceipt, error) {
	if input == nil || !input.ResourceID.IsValid() || input.DisplayName == nil && input.DescriptionMarkdown == nil {
		return nil, store.NewErrInvalidInput("exam_resource", "metadata_update", nil)
	}
	return s.changeResources(ctx, "metadata update", input.ExamDraftContentChange, command,
		func(ctx context.Context, tx *sqlxTxWrapper, at time.Time) (examResourceChange, error) {
			current, err := getExamResourceRecord(ctx, tx, input.ExamID, input.ResourceID)
			if err != nil {
				return examResourceChange{}, err
			}
			resource := current.Resource
			displayName, description := resource.DisplayName, resource.DescriptionMarkdown
			if input.DisplayName != nil {
				displayName = *input.DisplayName
			}
			if input.DescriptionMarkdown != nil {
				description = *input.DescriptionMarkdown
			}
			changed, err := resource.ApplyMetadata(displayName, description, at)
			if err != nil {
				return examResourceChange{}, store.NewErrInvalidInput("exam_resource", "metadata", nil).Wrap(err)
			}
			if changed {
				if err = updateExamResource(ctx, tx, `UPDATE exam_resources
					SET display_name = ?, description_markdown = ?, updated_at = ?, updated_by_user_id = ?
					WHERE exam_id = ?
						AND id = ?
						AND archived_at IS NULL`,
					resource.DisplayName, resource.DescriptionMarkdown, resource.UpdatedAt, input.Authority.UserID().String(),
					input.ExamID.String(), input.ResourceID.String()); err != nil {
					return examResourceChange{}, err
				}
			}
			return examResourceChange{resourceID: input.ResourceID, changed: changed}, nil
		})
}

// RestoreContent selects again the file revision a published revision froze
// for the resource. The revision row is read FOR SHARE so it can't be purged
// mid-restore; resource file revisions are never purged while available.
func (s SQLExamResourceStore) RestoreContent(
	ctx context.Context,
	input *store.ExamResourceContentRestore,
	command *store.CommandIdempotency,
) (*store.ExamResourceReceipt, error) {
	if input == nil || !input.ResourceID.IsValid() || !input.FromRevisionID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_resource", "content_restore", nil)
	}
	return s.changeResources(ctx, "content restore", input.ExamDraftContentChange, command,
		func(ctx context.Context, tx *sqlxTxWrapper, at time.Time) (examResourceChange, error) {
			return restoreExamResourceContent(ctx, tx, input, at)
		})
}

func restoreExamResourceContent(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamResourceContentRestore,
	at time.Time,
) (examResourceChange, error) {
	var none examResourceChange
	current, err := getExamResourceRecord(ctx, tx, input.ExamID, input.ResourceID)
	if err != nil {
		return none, err
	}

	var frozen struct {
		FileEntryID    string `db:"file_entry_id"`
		FileRevisionID string `db:"file_revision_id"`
		SizeBytes      int64  `db:"size_bytes"`
	}
	if err = tx.Get(ctx, &frozen, `SELECT file_entry_id, file_revision_id, size_bytes
		FROM exam_revision_resources
		WHERE exam_id = ?
			AND exam_revision_id = ?
			AND resource_id = ?
		FOR SHARE`,
		input.ExamID.String(), input.FromRevisionID.String(), input.ResourceID.String(),
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return none, store.NewErrConflict("exam_resource", "exam_resource_not_in_revision", nil)
		}
		return none, fmt.Errorf("read the revision's exam resource: %w", err)
	}
	if frozen.FileEntryID != current.Resource.FileEntryID.String() {
		return none, store.NewErrConflict("exam_resource", "exam_resource_changed", nil)
	}
	done := examResourceChange{resourceID: input.ResourceID, audit: map[string]any{
		"from_revision_id":          input.FromRevisionID.String(),
		"file_revision_id":          frozen.FileRevisionID,
		"previous_file_revision_id": current.Resource.SelectedFileRevisionID.String(),
	}}
	if frozen.FileRevisionID == current.Resource.SelectedFileRevisionID.String() {
		return done, nil
	}

	capacity, err := currentExamCapacityPolicy(ctx, tx)
	if err != nil {
		return none, err
	}
	if frozen.SizeBytes > capacity.ResourceMaximumBytes {
		return none, store.NewErrConflict("exam_resource", "exam_resource_limit", nil)
	}
	done.changed = true
	return done, updateExamResource(ctx, tx, `UPDATE exam_resources
		SET selected_file_revision_id = ?, updated_at = GREATEST(updated_at, ?), updated_by_user_id = ?
		WHERE exam_id = ?
			AND id = ?
			AND archived_at IS NULL`,
		frozen.FileRevisionID, at, input.Authority.UserID().String(), input.ExamID.String(), input.ResourceID.String())
}

func (s SQLExamResourceStore) Reorder(
	ctx context.Context,
	input *store.ExamResourceReorder,
	command *store.CommandIdempotency,
) (*store.ExamResourceReceipt, error) {
	if input == nil || len(input.ResourceIDs) > model.ExamResourceMaximumCount {
		return nil, store.NewErrInvalidInput("exam_resource", "reorder", nil)
	}
	if err := input.Validate(); err != nil {
		return nil, err
	}
	return s.changeResources(ctx, "reorder", input.ExamDraftContentChange, command,
		func(ctx context.Context, tx *sqlxTxWrapper, at time.Time) (examResourceChange, error) {
			changed, err := reorderExamResources(ctx, tx, input, at)
			return examResourceChange{changed: changed, audit: map[string]any{"resource_count": len(input.ResourceIDs)}}, err
		})
}

// reorderExamResources needs an order of exactly the active resources.
func reorderExamResources(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamResourceReorder, at time.Time) (bool, error) {
	var current []model.ExamResourceID
	if err := tx.Select(ctx, &current, `SELECT id
		FROM exam_resources
		WHERE exam_id = ?
			AND archived_at IS NULL
		ORDER BY position`, input.ExamID.String()); err != nil {
		return false, fmt.Errorf("read exam resource order: %w", err)
	}
	if slices.Equal(current, input.ResourceIDs) {
		return false, nil
	}
	requested := slices.Sorted(slices.Values(input.ResourceIDs))
	slices.Sort(current)
	if !slices.Equal(current, requested) {
		return false, store.NewErrConflict("exam_resource", "exam_resource_order", nil)
	}

	// Positions are unique, so every resource steps aside before any takes its
	// new place.
	if _, err := tx.Exec(ctx, `UPDATE exam_resources
		SET position = position+100
		WHERE exam_id = ?
			AND archived_at IS NULL`, input.ExamID.String()); err != nil {
		return false, fmt.Errorf("move exam resources aside: %w", err)
	}
	for position, id := range input.ResourceIDs {
		if err := updateExamResource(ctx, tx, `UPDATE exam_resources
			SET position = ?, updated_at = GREATEST(updated_at, ?), updated_by_user_id = ?
			WHERE exam_id = ?
				AND id = ?
				AND archived_at IS NULL`,
			position, at, input.Authority.UserID().String(), input.ExamID.String(), id.String()); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s SQLExamResourceStore) Remove(
	ctx context.Context,
	input *store.ExamResourceRemoval,
	command *store.CommandIdempotency,
) (*store.ExamResourceReceipt, error) {
	if input == nil || !input.ResourceID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_resource", "removal", nil)
	}
	return s.changeResources(ctx, "removal", input.ExamDraftContentChange, command,
		func(ctx context.Context, tx *sqlxTxWrapper, at time.Time) (examResourceChange, error) {
			return examResourceChange{resourceID: input.ResourceID, changed: true}, removeExamResource(ctx, tx, input, at)
		})
}

// removeExamResource archives the resource and closes the gap it leaves.
func removeExamResource(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamResourceRemoval, at time.Time) error {
	current, err := getExamResourceRecord(ctx, tx, input.ExamID, input.ResourceID)
	if err != nil {
		return err
	}
	removed := current.Resource
	if err = removed.Archive(at); err != nil {
		return err
	}
	actorID := input.Authority.UserID().String()
	if err = updateExamResource(ctx, tx, `UPDATE exam_resources
		SET archived_at = ?, updated_at = ?, updated_by_user_id = ?
		WHERE exam_id = ?
			AND id = ?
			AND archived_at IS NULL`,
		removed.ArchivedAt.Time, removed.UpdatedAt, actorID, input.ExamID.String(), input.ResourceID.String()); err != nil {
		return err
	}

	// Positions are unique, so the later resources step aside before they move
	// down by one.
	if _, err = tx.Exec(ctx, `UPDATE exam_resources
		SET position = position+100
		WHERE exam_id = ?
			AND archived_at IS NULL
			AND position > ?`, input.ExamID.String(), removed.Position); err != nil {
		return fmt.Errorf("move exam resources aside: %w", err)
	}
	if _, err = tx.Exec(ctx, `UPDATE exam_resources
		SET position = position-101, updated_at = GREATEST(updated_at, ?), updated_by_user_id = ?
		WHERE exam_id = ?
			AND archived_at IS NULL
			AND position > ?`, at, actorID, input.ExamID.String(), 100+removed.Position); err != nil {
		return fmt.Errorf("close the exam resource gap: %w", err)
	}
	return nil
}

// updateExamResource changes exactly one active resource.
func updateExamResource(ctx context.Context, tx *sqlxTxWrapper, query string, args ...any) error {
	result, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update exam resource: %w", err)
	}
	return requireExamResourceAffected(result, 1, "exam_resource_changed")
}

func requireExamResourceAffected(result sql.Result, expected int64, reason string) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read exam resource affected rows: %w", err)
	}
	if affected != expected {
		return store.NewErrConflict("exam_resource", reason, nil)
	}
	return nil
}
func listExamResourceRecords(ctx context.Context, executor sqlxExecutor, examID model.ExamID) ([]store.ExamResourceRecord, error) {
	rows, err := list[examResourceRow](ctx, executor, "exam_resource", "",
		examResourceSelect+` WHERE r.exam_id = ? AND r.archived_at IS NULL ORDER BY r.position`, examID.String())
	if err != nil {
		return nil, err
	}

	items := make([]store.ExamResourceRecord, 0, len(rows))
	for _, row := range rows {
		record, err := row.record()
		if err != nil {
			return nil, err
		}

		items = append(items, *record)
	}

	return items, nil
}
