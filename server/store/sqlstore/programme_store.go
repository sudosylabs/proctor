// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/team_store.go. Proctor
// retains the per-model SQL store, reusable select builder, named writes,
// model lifecycle, and store-error boundary while implementing programmes
// scoped to academic units.

package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLProgrammeStore implements store.ProgrammeStore on programmes, each owned
// by an academic unit.
type SQLProgrammeStore struct {
	*SQLStore
	programmesQuery sq.SelectBuilder
}

const programmeLifecycleLock = "proctor:programme-lifecycle"

type programmeRow struct {
	ID             string       `db:"id"`
	CreatedAt      time.Time    `db:"created_at"`
	UpdatedAt      time.Time    `db:"updated_at"`
	ArchivedAt     sql.NullTime `db:"archived_at"`
	Revision       int64        `db:"revision"`
	AcademicUnitID string       `db:"academic_unit_id"`
	Kind           string       `db:"kind"`
	Name           string       `db:"name"`
	DisplayName    string       `db:"display_name"`
	Description    string       `db:"description"`
}

func programmeSliceColumns() []string {
	return []string{
		"programmes.id",
		"programmes.created_at",
		"programmes.updated_at",
		"programmes.archived_at",
		"programmes.revision",
		"programmes.academic_unit_id",
		"programmes.kind",
		"programmes.name",
		"programmes.display_name",
		"programmes.description",
	}
}

func newSQLProgrammeStore(sqlStore *SQLStore) store.ProgrammeStore {
	s := &SQLProgrammeStore{SQLStore: sqlStore}
	s.programmesQuery = s.getQueryBuilder().
		Select(programmeSliceColumns()...).
		From("programmes")
	return s
}

func (s SQLProgrammeStore) Create(
	ctx context.Context,
	input *store.ProgrammeCreation,
) (*model.Programme, error) {
	if input == nil ||
		input.Programme == nil ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("programme", "creation", nil)
	}
	if !input.Programme.ID.IsValid() {
		return nil, store.NewErrInvalidInput("programme", "id", input.Programme.ID.String())
	}
	candidate := *input.Programme
	return s.createProgramme(ctx, &candidate, &academicMutationAudit{eventID: input.AuditEventID, at: input.AuditAt})
}

func (s SQLProgrammeStore) createProgramme(
	ctx context.Context,
	candidate *model.Programme,
	audit *academicMutationAudit,
) (*model.Programme, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "programme creation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.Programme, error) {
		if err := lockAcademicUnitHierarchy(ctx, tx); err != nil {
			return nil, err
		}
		if err := validateActiveAcademicUnit(ctx, tx, candidate.AcademicUnitID.String()); err != nil {
			return nil, err
		}
		row := newProgrammeRow(candidate)
		if _, err := tx.NamedExec(ctx, `
			INSERT INTO programmes (
				id, created_at, updated_at, archived_at, revision, academic_unit_id,
				kind, name, display_name, description
			)
			VALUES (
				:id, :created_at, :updated_at, :archived_at, :revision, :academic_unit_id,
				:kind, :name, :display_name, :description
			)`, &row); err != nil {
			return nil, fmt.Errorf("create programme: %w", translateError("programme", candidate.ID.String(), err))
		}
		if err := audit.complete(ctx, tx, candidate.Auditable()); err != nil {
			return nil, err
		}
		return candidate, nil
	})
}

// Get returns the unarchived programme with id, or a not-found error.
func (s SQLProgrammeStore) Get(ctx context.Context, id model.ProgrammeID) (*model.Programme, error) {

	query := s.programmesQuery.Where(sq.Eq{
		"programmes.id":          id,
		"programmes.archived_at": nil,
	})
	row, readErr := getOneBuilder[programmeRow](ctx, s.GetMaster(), "programme", id.String(), query)
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// GetByName returns the unarchived programme of the academic unit with the
// exact name, or a not-found error.
func (s SQLProgrammeStore) GetByName(ctx context.Context, academicUnitID model.AcademicUnitID, name string) (*model.Programme, error) {

	query := s.programmesQuery.Where(sq.Eq{
		"programmes.academic_unit_id": academicUnitID,
		"programmes.name":             name,
		"programmes.archived_at":      nil,
	})
	row, readErr2 := getOneBuilder[programmeRow](ctx, s.GetMaster(), "programme", academicUnitID.String()+"/"+name, query)
	if readErr2 != nil {
		return nil, readErr2
	}
	return row.model()
}

// ListByAcademicUnit returns the unarchived programmes of the academic unit,
// ordered by name.
func (s SQLProgrammeStore) ListByAcademicUnit(ctx context.Context, academicUnitID model.AcademicUnitID) ([]*model.Programme, error) {
	query := s.programmesQuery.
		Where(sq.Eq{
			"programmes.academic_unit_id": academicUnitID,
			"programmes.archived_at":      nil,
		}).
		OrderBy("programmes.name", "programmes.id")

	rows, readErr3 := listBuilder[programmeRow](ctx, s.GetMaster(), "programme", "", query)
	if readErr3 != nil {
		return nil, fmt.Errorf("list programmes by academic unit: %w", readErr3)
	}
	programmes := make([]*model.Programme, 0, len(rows))
	for _, row := range rows {
		programme, err := row.model()
		if err != nil {
			return nil, err
		}
		programmes = append(programmes, programme)
	}
	return programmes, nil
}

// SearchByAcademicUnit returns one page of unarchived programmes of the
// academic unit selected and ordered by options.
func (s SQLProgrammeStore) SearchByAcademicUnit(
	ctx context.Context,
	academicUnitID model.AcademicUnitID,
	options store.AcademicNameListOptions,
) ([]*model.Programme, error) {
	query, valid := academicNamePage(programmesInUnit(s.programmesQuery, academicUnitID), "programmes", options)
	if !valid {
		return nil, store.NewErrInvalidInput("programme", "list_options", options)
	}
	rows, readErr4 := listBuilder[programmeRow](ctx, s.GetMaster(), "programme", "", query)
	if readErr4 != nil {
		return nil, fmt.Errorf("search programmes: %w", readErr4)
	}
	result := make([]*model.Programme, 0, len(rows))
	for _, row := range rows {
		programme, err := row.model()
		if err != nil {
			return nil, err
		}
		result = append(result, programme)
	}
	return result, nil
}

func (s SQLProgrammeStore) updateProgramme(
	ctx context.Context,
	candidate *model.Programme,
	expectedOwner string,
	audit *academicMutationAudit,
) (*model.Programme, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "programme update", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.Programme, error) {
		if err := lockAcademicUnitHierarchy(ctx, tx); err != nil {
			return nil, err
		}
		if err := validateActiveAcademicUnit(ctx, tx, candidate.AcademicUnitID.String()); err != nil {
			return nil, err
		}

		row := newProgrammeRow(candidate)
		var moved bool
		if err := tx.Get(ctx, &moved,
			`SELECT (SELECT academic_unit_id FROM programmes WHERE id = ? FOR UPDATE) IS DISTINCT FROM ?`,
			candidate.ID.String(), row.AcademicUnitID,
		); err != nil {
			return nil, fmt.Errorf("read previous academic placement: %w", err)
		}

		result, err := tx.NamedExec(ctx, `
			UPDATE programmes
			   SET updated_at = :updated_at,
			       revision = :revision,
			       academic_unit_id = :academic_unit_id,
			       kind = :kind,
			       name = :name,
			       display_name = :display_name,
			       description = :description
			 WHERE id = :id AND archived_at IS NULL
			   AND (:expected_owner = '' OR academic_unit_id = :expected_owner)
			   AND revision = :expected_revision`, map[string]any{
			"expected_owner":    expectedOwner,
			"id":                candidate.ID.String(),
			"updated_at":        row.UpdatedAt,
			"revision":          candidate.Revision,
			"academic_unit_id":  row.AcademicUnitID,
			"kind":              row.Kind,
			"name":              row.Name,
			"display_name":      row.DisplayName,
			"description":       row.Description,
			"expected_revision": candidate.Revision - 1,
		})
		if err != nil {
			return nil, fmt.Errorf("update programme: %w", translateError("programme", candidate.ID.String(), err))
		}

		if expectedOwner != "" {
			if err := requireOwnedRevisionAffected(
				ctx,
				tx,
				result,
				"programme",
				"programmes",
				"academic_unit_id",
				candidate.ID.String(),
				expectedOwner,
			); err != nil {
				return nil, err
			}
		} else if err := requireRevisionAffected(ctx, tx, result, "programme", "programmes", candidate.ID.String()); err != nil {
			return nil, err
		}

		if moved {
			if err := validateDescendantClassPeriods(ctx, tx, "programme", candidate.ID.String()); err != nil {
				return nil, err
			}
			if err := bumpAcademicTopologyRevision(ctx, tx); err != nil {
				return nil, err
			}
		}
		if err := audit.complete(ctx, tx, candidate.Auditable()); err != nil {
			return nil, err
		}

		return candidate, nil
	})
}

// Update validates input.Programme and writes it in one audited transaction
// fenced on the stored revision immediately preceding the candidate's Revision.
func (s SQLProgrammeStore) Update(
	ctx context.Context,
	input *store.ProgrammeUpdate,
) (*model.Programme, error) {
	if input == nil ||
		input.Programme == nil ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("programme", "update", nil)
	}
	candidate := *input.Programme
	return s.updateProgramme(
		ctx,
		&candidate,
		candidate.AcademicUnitID.String(),
		&academicMutationAudit{eventID: input.AuditEventID, at: input.AuditAt},
	)
}

func (s SQLProgrammeStore) Archive(
	ctx context.Context,
	input *store.ProgrammeArchive,
) (*model.Programme, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		input.ArchiveAt.IsZero() ||
		input.ExpectedRevision < 0 ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("programme", "archive", nil)
	}
	return s.archiveProgramme(
		ctx,
		input.ID,
		input.ArchiveAt,
		input.ExpectedRevision,
		&academicMutationAudit{eventID: input.AuditEventID, at: input.AuditAt},
	)
}

func (s SQLProgrammeStore) archiveProgramme(
	ctx context.Context,
	id model.ProgrammeID,
	archiveAt time.Time,
	expectedRevision int64,
	audit *academicMutationAudit,
) (*model.Programme, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "programme archive", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.Programme, error) {
		if err := lockProgrammeLifecycle(ctx, tx); err != nil {
			return nil, err
		}

		var row programmeRow
		query := s.programmesQuery.Where(sq.Eq{
			"programmes.id":          id,
			"programmes.archived_at": nil,
		})
		if err := tx.GetBuilder(ctx, &row, query); err != nil {
			return nil, translateError("programme", id.String(), err)
		}
		if err := requireAcademicRevision("programme", expectedRevision, row.Revision); err != nil {
			return nil, err
		}

		var dependent bool
		if err := tx.Get(ctx, &dependent, `
			SELECT EXISTS (SELECT 1 FROM programme_levels
			 WHERE programme_id = ? AND archived_at IS NULL)`, id); err != nil {
			return nil, fmt.Errorf("check programme archive dependencies: %w", err)
		}

		if dependent {
			return nil, store.NewErrConflict("programme", "programme_has_active_levels", nil)
		}

		result, err := tx.Exec(ctx, `
			UPDATE programmes SET updated_at = GREATEST(updated_at, ?), archived_at = GREATEST(created_at, ?), revision = revision + 1
			 WHERE id = ? AND archived_at IS NULL AND revision = ?`, model.TimeUTC(archiveAt), model.TimeUTC(archiveAt), id, row.Revision)
		if err != nil {
			return nil, fmt.Errorf("archive programme: %w", err)
		}
		if err = requireRevisionAffected(ctx, tx, result, "programme", "programmes", id.String()); err != nil {
			return nil, err
		}
		if getBuilderErr := tx.GetBuilder(ctx, &row, s.programmesQuery.Where(sq.Eq{"programmes.id": id})); getBuilderErr != nil {
			return nil, fmt.Errorf("read archived programme: %w", getBuilderErr)
		}

		programme, err := row.model()
		if err != nil {
			return nil, err
		}
		if err := audit.complete(ctx, tx, programme.Auditable()); err != nil {
			return nil, err
		}

		return programme, nil
	})
}

func lockProgrammeLifecycle(ctx context.Context, tx sqlxExecutor) error {
	if err := lockAdvisory(ctx, tx, programmeLifecycleLock); err != nil {
		return fmt.Errorf("lock programme lifecycle: %w", err)
	}
	return nil
}

func validateActiveAcademicUnit(ctx context.Context, executor sqlxExecutor, id string) error {
	var exists bool
	if err := executor.Get(ctx, &exists, `
		SELECT EXISTS (SELECT 1 FROM academic_units WHERE id = ? AND archived_at IS NULL)`, id); err != nil {
		return fmt.Errorf("validate programme academic unit: %w", err)
	}
	if !exists {
		return store.NewErrReference("programme", "programmes_academic_unit_id_fkey", nil)
	}
	return nil
}

func validateActiveProgramme(ctx context.Context, executor sqlxExecutor, id string) error {
	var exists bool
	if err := executor.Get(ctx, &exists, `
		SELECT EXISTS (SELECT 1 FROM programmes WHERE id = ? AND archived_at IS NULL)`, id); err != nil {
		return fmt.Errorf("validate programme level programme: %w", err)
	}
	if !exists {
		return store.NewErrReference("programme_level", "programme_levels_programme_id_fkey", nil)
	}
	return nil
}

func newProgrammeRow(programme *model.Programme) programmeRow {
	return programmeRow{
		ID:             programme.ID.String(),
		CreatedAt:      UTCTime(programme.CreatedAt),
		UpdatedAt:      UTCTime(programme.UpdatedAt),
		ArchivedAt:     NullTimeFromOptional(programme.ArchivedAt),
		Revision:       programme.Revision,
		AcademicUnitID: programme.AcademicUnitID.String(),
		Kind:           string(programme.Kind),
		Name:           programme.Name,
		DisplayName:    programme.DisplayName,
		Description:    programme.Description,
	}
}

func (row programmeRow) model() (*model.Programme, error) {
	id, err := parsePersistedID("programme", "id", row.ID, model.ParseProgrammeID)
	if err != nil {
		return nil, err
	}
	academicUnitID, err := parsePersistedID(
		"programme", "academic_unit_id", row.AcademicUnitID, model.ParseAcademicUnitID,
	)
	if err != nil {
		return nil, err
	}
	programme := &model.Programme{
		ID:             id,
		CreatedAt:      row.CreatedAt.UTC(),
		UpdatedAt:      row.UpdatedAt.UTC(),
		ArchivedAt:     OptionalTimeFromNullTime(row.ArchivedAt),
		Revision:       row.Revision,
		AcademicUnitID: academicUnitID,
		Kind:           model.ProgrammeKind(row.Kind),
		Name:           row.Name,
		DisplayName:    row.DisplayName,
		Description:    row.Description,
	}
	if err := validatePersistedModel("programme", programme); err != nil {
		return nil, err
	}
	return programme, nil
}

var _ store.ProgrammeStore = (*SQLProgrammeStore)(nil)

// SeedUpdate is an unaudited fixture write that may also change what the
// audited Update forbids (moving the owner, or editing a bound role); production
// code never calls it, which an architecture test enforces.
func (s SQLProgrammeStore) SeedUpdate(ctx context.Context, programme *model.Programme) (*model.Programme, error) {
	if programme == nil {
		return nil, store.NewErrInvalidInput("programme", "value", nil)
	}
	candidate := *programme
	candidate.PrepareUpdate(model.NowUTC())
	if err := candidate.Validate(); err != nil {
		return nil, store.NewErrInvalidInput("programme", "value", nil).Wrap(err)
	}

	return s.updateProgramme(ctx, &candidate, "", nil)
}

// CountByAcademicUnit counts through the same unit and term filter as
// SearchByAcademicUnit.
func (s SQLProgrammeStore) CountByAcademicUnit(
	ctx context.Context,
	academicUnitID model.AcademicUnitID,
	options store.AcademicNameListOptions,
	maximum int,
) (int, error) {
	rows := programmesInUnit(sq.Select("programmes.id").From("programmes"), academicUnitID)
	return countAcademicNamePage(ctx, s.GetMaster(), rows, "programmes", options, maximum)
}

// programmesInUnit keeps the unit's unarchived programmes.
func programmesInUnit(query sq.SelectBuilder, academicUnitID model.AcademicUnitID) sq.SelectBuilder {
	return query.Where(sq.Eq{"programmes.academic_unit_id": academicUnitID, "programmes.archived_at": nil})
}
