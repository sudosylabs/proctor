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
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLExamAuthoringStore implements store.ExamAuthoringStore over exams,
// exam_drafts and exam_managers, locking the exam and its draft rows before any
// change.
type SQLExamAuthoringStore struct {
	*SQLStore
	catalogReader examCatalogReader
}

type examAuthoringRow struct {
	ID                string         `db:"id"`
	AcademicUnitID    string         `db:"academic_unit_id"`
	CreatorUserID     string         `db:"creator_user_id"`
	OwnerUserID       string         `db:"owner_user_id"`
	DefaultRevisionID sql.NullString `db:"default_revision_id"`
	CreatedAt         time.Time      `db:"created_at"`
	UpdatedAt         time.Time      `db:"updated_at"`
	ArchivedAt        sql.NullTime   `db:"archived_at"`
	ExamRevision      int64          `db:"exam_revision"`
	examDraftRow
	ManagerCount   int  `db:"manager_count"`
	ActorIsManager bool `db:"actor_is_manager"`
	OwnerIsManager bool `db:"owner_is_manager"`
	examCapacityPolicyRow
	ResourceCount       int  `db:"resource_count"`
	HasStarterWorkspace bool `db:"has_starter_workspace"`
	// CopyingUntil is written on insert only; reads never select a copying
	// exam.
	CopyingUntil sql.NullTime `db:"copying_until"`
}

// examDraftColumns selects an examDraftRow from exam_drafts under alias d.
const examDraftColumns = `d.title AS draft_title, d.instructions_markdown, d.policy,
		d.base_revision_id, d.browser_policy, d.updated_at AS draft_updated_at,
		d.updated_by_user_id AS draft_updated_by_user_id, d.revision AS draft_revision`

type examDraftRow struct {
	DraftTitle           string         `db:"draft_title"`
	InstructionsMarkdown string         `db:"instructions_markdown"`
	Policy               jsonValue      `db:"policy"`
	BrowserPolicy        jsonValue      `db:"browser_policy"`
	BaseRevisionID       sql.NullString `db:"base_revision_id"`
	DraftUpdatedAt       time.Time      `db:"draft_updated_at"`
	DraftUpdatedBy       string         `db:"draft_updated_by_user_id"`
	DraftRevision        int64          `db:"draft_revision"`
}

// examCreationOutcome is what a replayed creation or copy starts from. It names
// the exam and holds none of it: the instructions alone may be as large as an
// outcome can be.
type examCreationOutcome struct {
	ExamID model.ExamID `json:"exam_id"`
}

func (examCreationOutcome) outcomeDocument() {}

func encodeExamCreation(snapshot *store.ExamAuthoringSnapshot) ([]byte, error) {
	return encodeOutcome(examCreationOutcome{ExamID: snapshot.Exam.ID})
}

func decodeExamCreation(data []byte) (model.ExamID, error) {
	var outcome examCreationOutcome
	if err := decodeOutcome(data, &outcome); err != nil {
		return "", err
	}
	if !outcome.ExamID.IsValid() {
		return "", invalidPersistedState("command_outcome", "exam_id", nil)
	}
	return outcome.ExamID, nil
}

// replayedExam is a snapshot that only says which exam a replay has to read.
func replayedExam(data []byte) (*store.ExamAuthoringSnapshot, error) {
	id, err := decodeExamCreation(data)
	if err != nil {
		return nil, err
	}
	return &store.ExamAuthoringSnapshot{Exam: &model.Exam{ID: id}}, nil
}

// readExamAsNow reads the exam that replayedExam names, as actorID sees it.
func readExamAsNow(actorID model.UserID) func(context.Context, *sqlxTxWrapper, *store.ExamAuthoringSnapshot) (*store.ExamAuthoringSnapshot, error) {
	return func(ctx context.Context, tx *sqlxTxWrapper, snapshot *store.ExamAuthoringSnapshot) (*store.ExamAuthoringSnapshot, error) {
		return getExamAuthoring(ctx, tx, snapshot.Exam.ID, actorID)
	}
}

func getExamAuthoring(ctx context.Context, executor sqlxExecutor, examID model.ExamID, actorID model.UserID) (*store.ExamAuthoringSnapshot, error) {
	row, err := getOne[examAuthoringRow](ctx, executor, "exam", examID.String(), examAuthoringSelect+` AND e.id = ?`, actorID.String(), examID.String())
	if err != nil {
		return nil, err
	}
	return row.model()
}

// examRow is an exam without its draft, as examColumns selects it under alias e.
type examRow struct {
	ID                string         `db:"id"`
	AcademicUnitID    string         `db:"academic_unit_id"`
	CreatorUserID     string         `db:"creator_user_id"`
	OwnerUserID       string         `db:"owner_user_id"`
	DefaultRevisionID sql.NullString `db:"default_revision_id"`
	CreatedAt         time.Time      `db:"created_at"`
	UpdatedAt         time.Time      `db:"updated_at"`
	ArchivedAt        sql.NullTime   `db:"archived_at"`
	Revision          int64          `db:"revision"`
}

const examColumns = `e.id, e.academic_unit_id, e.creator_user_id, e.owner_user_id,
		e.default_revision_id, e.created_at, e.updated_at, e.archived_at, e.revision`

type examAccessRow struct {
	examRow
	ActorIsManager bool `db:"actor_is_manager"`
}

func newSQLExamAuthoringStore(sqlStore *SQLStore) store.ExamAuthoringStore {
	return &SQLExamAuthoringStore{SQLStore: sqlStore}
}

func (s SQLExamAuthoringStore) Create(
	ctx context.Context,
	input *store.ExamAuthoringCreation,
	command *store.CommandIdempotency,
) (*store.ExamCreationResult, error) {
	if err := validateExamAuthoringCreation(input); err != nil {
		return nil, err
	}
	if command == nil {
		return nil, store.NewErrInvalidInput("exam", "idempotency", nil)
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, "exam creation", idempotentMutation[*store.ExamAuthoringSnapshot]{
		command:      command,
		auditEventID: input.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamAuthoringSnapshot, error) {
			return createExamAuthoring(ctx, tx, input)
		},
		encode:        encodeExamCreation,
		decode:        replayedExam,
		hydrateReplay: readExamAsNow(input.Authority.Principal.UserID),
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, snapshot *store.ExamAuthoringSnapshot, originalAuditID string) error {
			return completeCommandAuditNow(ctx, tx, input.AuditEventID, commandAudit{result: map[string]any{
				"exam_id":                 snapshot.Exam.ID.String(),
				"idempotency_replayed":    true,
				"original_audit_event_id": originalAuditID,
			}})
		},
	})
	if err != nil {
		return nil, err
	}

	return &store.ExamCreationResult{Value: result.Value, Replayed: result.Replayed}, nil
}

func (s SQLExamAuthoringStore) Get(ctx context.Context, examID model.ExamID, actorID model.UserID) (*store.ExamAuthoringSnapshot, error) {
	if !examID.IsValid() || !actorID.IsValid() {
		return nil, store.NewErrInvalidInput("exam", "identity", nil)
	}
	return getExamAuthoring(ctx, s.GetMaster(), examID, actorID)
}

func (s SQLExamAuthoringStore) Access(ctx context.Context, examID model.ExamID, actorID model.UserID) (*store.ExamAccessSnapshot, error) {
	if !examID.IsValid() || !actorID.IsValid() {
		return nil, store.NewErrInvalidInput("exam", "identity", nil)
	}
	return s.getAccess(ctx, examID, actorID.String())
}

func (s SQLExamAuthoringStore) Resolve(ctx context.Context, examID model.ExamID) (*model.Exam, error) {
	access, err := s.getAccess(ctx, examID, "")
	if err != nil {
		return nil, err
	}
	return access.Exam, nil
}

func (s SQLExamAuthoringStore) getAccess(ctx context.Context, examID model.ExamID, actorID string) (*store.ExamAccessSnapshot, error) {
	row, err := getOne[examAccessRow](ctx, s.GetMaster(), "exam", examID.String(), examAccessSelect, actorID, examID.String())
	if err != nil {
		return nil, err
	}
	exam, err := row.model()
	if err != nil {
		return nil, err
	}
	return &store.ExamAccessSnapshot{Exam: exam, ActorIsManager: row.ActorIsManager}, nil
}

const examAccessSelect = `SELECT ` + examColumns + `,
		` + actorExamManagerExistsSQL + ` AS actor_is_manager
	FROM exams e
	WHERE e.id = ?
		AND e.copying_until IS NULL`

const examAuthoringSelect = `SELECT e.id, e.academic_unit_id, e.creator_user_id, e.owner_user_id,
		e.default_revision_id, e.created_at, e.updated_at, e.archived_at,
		e.revision AS exam_revision, ` + examDraftColumns + `,
		(
			SELECT COUNT(*)
			FROM exam_managers count_managers
			WHERE count_managers.exam_id = e.id
		) AS manager_count,
		` + actorExamManagerExistsSQL + ` AS actor_is_manager,
		EXISTS (
			SELECT 1
			FROM exam_managers owner_manager
			WHERE owner_manager.exam_id = e.id
				AND owner_manager.user_id = e.owner_user_id
		) AS owner_is_manager,
		i.exam_resource_max_count, i.exam_resource_max_bytes, i.exam_workspace_max_entries,
		i.exam_workspace_max_file_bytes, i.exam_workspace_max_total_bytes,
		(
			SELECT COUNT(*)
			FROM exam_resources resource
			WHERE resource.exam_id = e.id
				AND resource.archived_at IS NULL
		) AS resource_count,
		EXISTS (
			SELECT 1
			FROM exam_starter_workspace_entries entry
			WHERE entry.exam_id = e.id
				AND entry.archived_at IS NULL
		) AS has_starter_workspace
	FROM exams e
	JOIN exam_drafts d ON d.exam_id = e.id
	JOIN institutions i ON i.singleton = TRUE
		AND i.archived_at IS NULL
	WHERE e.copying_until IS NULL`

func validateExamAuthoringCreation(input *store.ExamAuthoringCreation) error {
	if input == nil ||
		input.Exam == nil ||
		input.Draft == nil ||
		input.Manager == nil ||
		!input.Authority.IsValid() ||
		!input.AuditEventID.IsValid() {
		return store.NewErrInvalidInput("exam", "creation", nil)
	}
	exam, manager := input.Exam, input.Manager
	if input.Draft.ExamID != exam.ID ||
		manager.ExamID != exam.ID ||
		manager.UserID != exam.OwnerUserID ||
		manager.UserID != exam.CreatorUserID ||
		manager.UserID != input.Authority.Principal.UserID ||
		manager.GrantedByUserID != exam.CreatorUserID {
		return store.NewErrInvalidInput("exam", "aggregate", nil)
	}
	return nil
}

func createExamAuthoring(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamAuthoringCreation) (*store.ExamAuthoringSnapshot, error) {
	authority, err := lockAuthority(ctx, tx, input.Authority.Principal)
	if err != nil {
		return nil, err
	}
	if err = authority.lockExamCreation(ctx, tx, input.Authority, input.Exam.AcademicUnitID); err != nil {
		return nil, err
	}
	row, err := insertExamAggregate(ctx, tx, input.Exam, input.Draft, input.Manager, sql.NullTime{})
	if err != nil {
		return nil, err
	}
	at, err := authority.requireNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err = completeCommandAudit(ctx, tx, input.AuditEventID, at, commandAudit{result: input.Exam.Auditable(), operation: "exam creation"}); err != nil {
		return nil, err
	}
	return row.model()
}

// insertExamAggregate inserts an exam, its draft and its owner as manager. A
// valid copyingUntil marks a copy still being reserved, which every exam read
// treats as absent.
func insertExamAggregate(
	ctx context.Context,
	tx *sqlxTxWrapper,
	exam *model.Exam,
	draft *model.ExamDraft,
	manager *model.ExamManager,
	copyingUntil sql.NullTime,
) (examAuthoringRow, error) {
	input := struct {
		Exam    *model.Exam
		Draft   *model.ExamDraft
		Manager *model.ExamManager
	}{exam, draft, manager}
	policy, err := model.EncodeExamPolicySet(input.Draft.Policy)
	if err != nil {
		return examAuthoringRow{}, err
	}

	capacity, err := currentExamCapacityPolicy(ctx, tx)
	if err != nil {
		return examAuthoringRow{}, err
	}

	row, err := newExamAuthoringRow(&store.ExamAuthoringSnapshot{
		Exam:           input.Exam,
		Draft:          input.Draft,
		OwnerUserID:    input.Exam.OwnerUserID,
		ManagerCount:   1,
		ActorIsManager: true,
		Capacity:       capacity,
	}, true)
	if err != nil {
		return examAuthoringRow{}, err
	}

	row.Policy = jsonValue(policy)
	browserPolicy := input.Draft.BrowserPolicy
	browserPolicyBytes, err := model.EncodeBrowserPolicy(browserPolicy)
	if err != nil {
		return examAuthoringRow{}, err
	}

	row.BrowserPolicy = jsonValue(browserPolicyBytes)
	row.CopyingUntil = copyingUntil
	if _, err := tx.NamedExec(ctx, `INSERT INTO exams (
			id, academic_unit_id, creator_user_id, owner_user_id, default_revision_id, created_at,
				updated_at, archived_at, revision, copying_until
		)
		VALUES (
			:id, :academic_unit_id, :creator_user_id, :owner_user_id, :default_revision_id,
				:created_at, :updated_at, :archived_at, :exam_revision, :copying_until
		)`, &row); err != nil {
		return examAuthoringRow{}, fmt.Errorf("create exam: %w", translateError("exam", input.Exam.ID.String(), err))
	}

	if _, err := tx.NamedExec(ctx, `INSERT INTO exam_drafts (
			exam_id, title, instructions_markdown, policy, browser_policy,
				base_revision_id, updated_at, updated_by_user_id, revision
		)
		VALUES (
			:id, :draft_title, :instructions_markdown, :policy, :browser_policy,
				:base_revision_id, :draft_updated_at, :draft_updated_by_user_id, :draft_revision
		)`, &row); err != nil {
		return examAuthoringRow{}, fmt.Errorf("create exam draft: %w", translateError("exam_draft", input.Exam.ID.String(), err))
	}

	if _, err := tx.Exec(
		ctx,
		`INSERT INTO exam_managers (exam_id, user_id, granted_by_user_id, granted_at)
		VALUES (?, ?, ?, ?)`,
		input.Manager.ExamID.String(),
		input.Manager.UserID.String(),
		input.Manager.GrantedByUserID.String(),
		input.Manager.GrantedAt,
	); err != nil {
		return examAuthoringRow{}, fmt.Errorf("create exam manager: %w", translateError("exam_manager", input.Manager.UserID.String(), err))
	}

	return row, nil
}

func newExamAuthoringRow(snapshot *store.ExamAuthoringSnapshot, actorIsManager bool) (examAuthoringRow, error) {
	if snapshot == nil || snapshot.Exam == nil || snapshot.Draft == nil {
		return examAuthoringRow{}, store.NewErrInvalidInput("exam", "snapshot", nil)
	}

	policy, err := model.EncodeExamPolicySet(snapshot.Draft.Policy)
	if err != nil {
		return examAuthoringRow{}, err
	}

	browserPolicy := snapshot.Draft.BrowserPolicy
	browserPolicyBytes, err := model.EncodeBrowserPolicy(browserPolicy)
	if err != nil {
		return examAuthoringRow{}, err
	}

	capacity := snapshot.Capacity
	if err := capacity.Validate(); err != nil {
		return examAuthoringRow{}, store.NewErrInvalidInput("exam", "capacity", nil).Wrap(err)
	}

	return examAuthoringRow{
		ID:                snapshot.Exam.ID.String(),
		AcademicUnitID:    snapshot.Exam.AcademicUnitID.String(),
		CreatorUserID:     snapshot.Exam.CreatorUserID.String(),
		OwnerUserID:       snapshot.Exam.OwnerUserID.String(),
		DefaultRevisionID: nullableString(snapshot.Exam.DefaultRevisionID.String()),
		CreatedAt:         snapshot.Exam.CreatedAt,
		UpdatedAt:         snapshot.Exam.UpdatedAt,
		ArchivedAt:        NullTimeFromOptional(snapshot.Exam.ArchivedAt),
		ExamRevision:      snapshot.Exam.Revision,
		examDraftRow: examDraftRow{
			DraftTitle:           snapshot.Draft.Title,
			InstructionsMarkdown: snapshot.Draft.InstructionsMarkdown,
			Policy:               jsonValue(policy),
			BaseRevisionID:       nullableString(snapshot.Draft.BaseRevisionID.String()),
			BrowserPolicy:        jsonValue(browserPolicyBytes),
			DraftUpdatedAt:       snapshot.Draft.UpdatedAt,
			DraftUpdatedBy:       snapshot.Draft.UpdatedByUserID.String(),
			DraftRevision:        snapshot.Draft.Revision,
		},
		ManagerCount:   snapshot.ManagerCount,
		ActorIsManager: actorIsManager,
		OwnerIsManager: true,
		examCapacityPolicyRow: examCapacityPolicyRow{
			ResourceMaximumCount:       capacity.ResourceMaximumCount,
			ResourceMaximumBytes:       capacity.ResourceMaximumBytes,
			WorkspaceMaximumEntries:    capacity.WorkspaceMaximumEntries,
			WorkspaceMaximumFileBytes:  capacity.WorkspaceMaximumFileBytes,
			WorkspaceMaximumTotalBytes: capacity.WorkspaceMaximumTotalBytes,
		},
		ResourceCount:       snapshot.ResourceCount,
		HasStarterWorkspace: snapshot.HasStarterWorkspace,
	}, nil
}

func (r examDraftRow) draft(examID model.ExamID) (*model.ExamDraft, error) {
	baseRevisionID, err := parseNullablePersistedID[model.ExamRevisionID](
		"exam_draft",
		"base_revision_id",
		r.BaseRevisionID,
		model.ParseExamRevisionID,
	)
	if err != nil {
		return nil, err
	}

	policy, err := model.DecodeExamPolicySet([]byte(r.Policy))
	if err != nil {
		return nil, invalidPersistedState("exam_draft", "policy", err)
	}

	browserPolicy, err := model.ParseBrowserPolicyDocument([]byte(r.BrowserPolicy))
	if err != nil {
		return nil, invalidPersistedState("exam_draft", "browser_policy", err)
	}

	updatedBy, err := parsePersistedID[model.UserID]("exam_draft", "updated_by_user_id", r.DraftUpdatedBy, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	draft := &model.ExamDraft{
		ExamID:               examID,
		UpdatedByUserID:      updatedBy,
		Title:                r.DraftTitle,
		InstructionsMarkdown: r.InstructionsMarkdown,
		Policy:               policy,
		BrowserPolicy:        browserPolicy,
		BaseRevisionID:       baseRevisionID,
		UpdatedAt:            r.DraftUpdatedAt,
		Revision:             r.DraftRevision,
	}
	if validateErr := validatePersistedModel("exam_draft", draft); validateErr != nil {
		return nil, validateErr
	}
	return draft, nil
}

func (r examAuthoringRow) model() (*store.ExamAuthoringSnapshot, error) {
	exam, err := r.examRow().model()
	if err != nil {
		return nil, err
	}

	draft, err := r.draft(exam.ID)
	if err != nil {
		return nil, err
	}
	if r.ManagerCount < 1 || !r.OwnerIsManager || r.ResourceCount < 0 {
		return nil, invalidPersistedState("exam", "aggregate", fmt.Errorf("invalid aggregate counts"))
	}

	capacity, err := r.examCapacityPolicyRow.policy()
	if err != nil {
		return nil, err
	}

	return &store.ExamAuthoringSnapshot{
		Exam:                exam,
		Draft:               draft,
		OwnerUserID:         exam.OwnerUserID,
		ManagerCount:        r.ManagerCount,
		ActorIsManager:      r.ActorIsManager,
		Capacity:            capacity,
		ResourceCount:       r.ResourceCount,
		HasStarterWorkspace: r.HasStarterWorkspace,
	}, nil
}

func (r examAuthoringRow) examRow() examRow {
	return examRow{
		ID:                r.ID,
		AcademicUnitID:    r.AcademicUnitID,
		CreatorUserID:     r.CreatorUserID,
		OwnerUserID:       r.OwnerUserID,
		DefaultRevisionID: r.DefaultRevisionID,
		CreatedAt:         r.CreatedAt,
		UpdatedAt:         r.UpdatedAt,
		ArchivedAt:        r.ArchivedAt,
		Revision:          r.ExamRevision,
	}
}

func (r examRow) model() (*model.Exam, error) {
	examID, err := parsePersistedID[model.ExamID]("exam", "id", r.ID, model.ParseExamID)
	if err != nil {
		return nil, err
	}

	unitID, err := parsePersistedID[model.AcademicUnitID]("exam", "academic_unit_id", r.AcademicUnitID, model.ParseAcademicUnitID)
	if err != nil {
		return nil, err
	}

	creatorID, err := parsePersistedID[model.UserID]("exam", "creator_user_id", r.CreatorUserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	ownerID, err := parsePersistedID[model.UserID]("exam", "owner_user_id", r.OwnerUserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	defaultRevisionID, err := parseNullablePersistedID[model.ExamRevisionID](
		"exam",
		"default_revision_id",
		r.DefaultRevisionID,
		model.ParseExamRevisionID,
	)
	if err != nil {
		return nil, err
	}

	exam := &model.Exam{
		ID:                examID,
		AcademicUnitID:    unitID,
		CreatorUserID:     creatorID,
		OwnerUserID:       ownerID,
		DefaultRevisionID: defaultRevisionID,
		CreatedAt:         r.CreatedAt,
		UpdatedAt:         r.UpdatedAt,
		ArchivedAt:        OptionalTimeFromNullTime(r.ArchivedAt),
		Revision:          r.Revision,
	}
	if err := validatePersistedModel("exam", exam); err != nil {
		return nil, err
	}

	return exam, nil
}

var _ store.ExamAuthoringStore = (*SQLExamAuthoringStore)(nil)
