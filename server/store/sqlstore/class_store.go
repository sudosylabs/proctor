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
// model lifecycle, and store-error boundary while implementing concrete class
// rosters scoped by programme level and academic period.

package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLClassStore implements store.ClassStore on the classes table, resolving
// each class's programme level, programme and academic-unit lineage.
type SQLClassStore struct {
	*SQLStore
	classesQuery sq.SelectBuilder
}

const classLifecycleLock = "proctor:class-lifecycle"

type classRow struct {
	ID               string       `db:"id"`
	CreatedAt        time.Time    `db:"created_at"`
	UpdatedAt        time.Time    `db:"updated_at"`
	ArchivedAt       sql.NullTime `db:"archived_at"`
	Revision         int64        `db:"revision"`
	ProgrammeLevelID string       `db:"programme_level_id"`
	AcademicPeriodID string       `db:"academic_period_id"`
	Name             string       `db:"name"`
	DisplayName      string       `db:"display_name"`
	Description      string       `db:"description"`
}

func classSliceColumns() []string {
	return []string{
		"classes.id",
		"classes.created_at",
		"classes.updated_at",
		"classes.archived_at",
		"classes.revision",
		"classes.programme_level_id",
		"classes.academic_period_id",
		"classes.name",
		"classes.display_name",
		"classes.description",
	}
}

func newSQLClassStore(sqlStore *SQLStore) store.ClassStore {
	s := &SQLClassStore{SQLStore: sqlStore}
	s.classesQuery = s.getQueryBuilder().
		Select(classSliceColumns()...).
		From("classes")
	return s
}

func (s SQLClassStore) Create(ctx context.Context, input *store.ClassCreation) (*model.Class, error) {
	if input == nil || input.Class == nil || !input.AuditEventID.IsValid() || input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("class", "creation", nil)
	}
	if !input.Class.ID.IsValid() {
		return nil, store.NewErrInvalidInput("class", "id", input.Class.ID.String())
	}
	candidate := *input.Class
	if err := s.validateInstitution(ctx, &candidate); err != nil {
		return nil, err
	}
	return s.createClass(ctx, &candidate, &academicMutationAudit{eventID: input.AuditEventID, at: input.AuditAt})
}

func (s SQLClassStore) createClass(ctx context.Context, candidate *model.Class, audit *academicMutationAudit) (*model.Class, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "class creation", func(ctx context.Context, tx *sqlxTxWrapper) (*model.Class, error) {
		if err := lockAcademicUnitHierarchy(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockProgrammeLevelLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockAcademicPeriodLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := validateActiveProgrammeLevel(ctx, tx, candidate.ProgrammeLevelID.String()); err != nil {
			return nil, err
		}

		if err := validateAcademicPeriodApplicable(
			ctx,
			tx,
			candidate.ProgrammeLevelID.String(),
			candidate.AcademicPeriodID.String(),
		); err != nil {
			return nil, err
		}

		row := newClassRow(candidate)
		if _, err := tx.NamedExec(ctx, `INSERT INTO classes (
				id, created_at, updated_at, archived_at, revision, programme_level_id,
				academic_period_id, name, display_name, description
			)
			VALUES (
				:id, :created_at, :updated_at, :archived_at, :revision, :programme_level_id,
				:academic_period_id, :name, :display_name, :description
			)`, &row); err != nil {
			return nil, fmt.Errorf("create class: %w", translateError("class", candidate.ID.String(), err))
		}

		if err := audit.complete(ctx, tx, candidate.Auditable()); err != nil {
			return nil, err
		}

		return candidate, nil
	})
}

// Get returns the unarchived class with id, or a not-found error.
func (s SQLClassStore) Get(ctx context.Context, id model.ClassID) (*model.Class, error) {

	query := s.classesQuery.Where(sq.Eq{
		"classes.id":          id,
		"classes.archived_at": nil,
	})
	row, readErr := getOneBuilder[classRow](ctx, s.GetMaster(), "class", id.String(), query)
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// GetByName returns the unarchived class with name in the given programme level
// and academic period, or a not-found error.
func (s SQLClassStore) GetByName(
	ctx context.Context,
	programmeLevelID model.ProgrammeLevelID,
	academicPeriodID model.AcademicPeriodID,
	name string,
) (*model.Class, error) {
	query := s.classesQuery.Where(sq.Eq{
		"classes.programme_level_id": programmeLevelID,
		"classes.academic_period_id": academicPeriodID,
		"classes.name":               name,
		"classes.archived_at":        nil,
	})
	key := programmeLevelID.String() + "/" + academicPeriodID.String() + "/" + name
	row, err := getOneBuilder[classRow](ctx, s.GetMaster(), "class", key, query)
	if err != nil {
		return nil, err
	}

	return row.model()
}

// ListByProgrammeLevel returns one page of the programme level's unarchived
// classes ordered by name then identity.
func (s SQLClassStore) ListByProgrammeLevel(
	ctx context.Context,
	programmeLevelID model.ProgrammeLevelID,
	options store.ClassListOptions,
) ([]*model.Class, error) {
	query, valid := academicNamePage(classesInPeriod(classesInLevel(s.classesQuery, programmeLevelID), options), "classes", options.AcademicNameListOptions)
	if !valid {
		return nil, store.NewErrInvalidInput("class", "list_options", options)
	}

	return s.selectClasses(ctx, query, "list classes by programme level")
}

// ListByAcademicPeriod returns the unarchived classes of the academic period,
// ordered by programme level and name.
func (s SQLClassStore) ListByAcademicPeriod(ctx context.Context, academicPeriodID model.AcademicPeriodID) ([]*model.Class, error) {
	query := s.classesQuery.
		Where(sq.Eq{
			"classes.academic_period_id": academicPeriodID,
			"classes.archived_at":        nil,
		}).
		OrderBy("classes.programme_level_id", "classes.name", "classes.id")
	return s.selectClasses(ctx, query, "list classes by academic period")
}

// SearchByAcademicUnit returns one page of unarchived classes under the
// academic unit's unarchived programmes selected and ordered by options.
func (s SQLClassStore) SearchByAcademicUnit(
	ctx context.Context,
	academicUnitID model.AcademicUnitID,
	options store.ClassListOptions,
) ([]*model.Class, error) {
	query, valid := academicNamePage(classesInPeriod(classesInUnit(s.classesQuery, academicUnitID), options), "classes", options.AcademicNameListOptions)
	if !valid {
		return nil, store.NewErrInvalidInput("class", "list_options", options)
	}

	return s.selectClasses(ctx, query, "search classes by academic unit")
}

// SearchVisible returns up to options.Limit unarchived classes within the
// caller's class.view visibility. The academic unit subtrees expand in the
// same statement, so no class outside the scope is ever loaded.
func (s SQLClassStore) SearchVisible(ctx context.Context, options store.ClassSearchOptions) ([]*model.Class, error) {
	visibility := options.Visibility
	if options.Limit < 1 ||
		options.Limit > maximumAcademicPageProbe ||
		len(visibility.AcademicUnitRootIDs)+len(visibility.ClassIDs) > 256 ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) ||
		!validVisibilityIDs(visibility.ClassIDs) {
		return nil, store.NewErrInvalidInput("class", "search_options", nil)
	}

	query := filterClassVisibility(s.classesQuery, visibility)
	if term := strings.TrimSpace(options.Term); term != "" {
		pattern := directorySearchPattern(term)
		query = query.Where("(classes.name ILIKE ? ESCAPE '!' OR classes.display_name ILIKE ? ESCAPE '!')", pattern, pattern)
	}

	query = query.OrderBy("classes.name", "classes.id").Limit(uint64(options.Limit))
	return s.selectClasses(ctx, query, "search visible classes")
}

// filterClassVisibility restricts a selection from classes to the unarchived
// classes, under unarchived programme levels and programmes, inside a
// class.view visibility. The academic unit subtrees expand in the same
// statement, so no class outside the scope is ever loaded.
func filterClassVisibility(query sq.SelectBuilder, visibility store.ClassVisibilityScope) sq.SelectBuilder {
	return query.
		Prefix(`WITH RECURSIVE class_visible_units AS (
				SELECT id
				FROM academic_units
				WHERE id = ANY(?)
					AND archived_at IS NULL
				UNION ALL
				SELECT child.id
				FROM academic_units child
				JOIN class_visible_units parent ON child.parent_id = parent.id
				WHERE child.archived_at IS NULL
			)`, pq.Array(idStrings(visibility.AcademicUnitRootIDs))).
		Join("programme_levels ON programme_levels.id = classes.programme_level_id").
		Join("programmes ON programmes.id = programme_levels.programme_id").
		Where(sq.Eq{
			"programmes.archived_at":       nil,
			"programme_levels.archived_at": nil,
			"classes.archived_at":          nil,
		}).
		Where(
			`(
				?
				OR programmes.academic_unit_id IN (SELECT id FROM class_visible_units)
				OR classes.id = ANY(?)
			)`,
			visibility.InstitutionWide,
			pq.Array(idStrings(visibility.ClassIDs)),
		)
}

// GetAcademicUnitID returns the academic unit that owns the class through its
// programme level and programme, or a not-found error when any link is absent
// or archived.
func (s SQLClassStore) GetAcademicUnitID(ctx context.Context, id model.ClassID) (model.AcademicUnitID, error) {
	academicUnitID, readErr2 := getOne[string](ctx, s.GetMaster(), "class", id.String(), `
		SELECT programmes.academic_unit_id
		FROM classes
		JOIN programme_levels ON programme_levels.id = classes.programme_level_id
		JOIN programmes ON programmes.id = programme_levels.programme_id
		WHERE classes.id = ?
			AND classes.archived_at IS NULL
			AND programme_levels.archived_at IS NULL
			AND programmes.archived_at IS NULL`, id)
	if readErr2 != nil {
		return "", readErr2
	}
	parsed, err := parsePersistedID("class", "academic_unit_id", academicUnitID, model.ParseAcademicUnitID)
	if err != nil {
		return "", err
	}
	return parsed, nil
}

func (s SQLClassStore) selectClasses(
	ctx context.Context,
	query sq.SelectBuilder,
	operation string,
) ([]*model.Class, error) {
	rows, err := listBuilder[classRow](ctx, s.GetMaster(), "class", "", query)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	classes := make([]*model.Class, 0, len(rows))
	for _, row := range rows {
		class, err := row.model()
		if err != nil {
			return nil, err
		}
		classes = append(classes, class)
	}
	return classes, nil
}

// Update writes input.Class as revision ExpectedRevision+1 in one audited
// transaction. The class must still be at ExpectedRevision and owned by
// ExpectedAcademicUnitID; otherwise the update conflicts or is not found.
func (s SQLClassStore) Update(ctx context.Context, input *store.ClassUpdate) (*model.Class, error) {
	if input == nil ||
		input.Class == nil ||
		!input.ExpectedAcademicUnitID.IsValid() ||
		input.ExpectedRevision <= 0 || input.ExpectedRevision == math.MaxInt64 ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("class", "update", nil)
	}

	candidate := *input.Class
	candidate.Revision = input.ExpectedRevision + 1
	if err := s.validateInstitution(ctx, &candidate); err != nil {
		return nil, err
	}

	return s.updateClass(ctx, &candidate, input.ExpectedAcademicUnitID, &academicMutationAudit{eventID: input.AuditEventID, at: input.AuditAt})
}

func (s SQLClassStore) updateClass(
	ctx context.Context,
	candidate *model.Class,
	expectedUnitID model.AcademicUnitID,
	audit *academicMutationAudit,
) (*model.Class, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "class update", func(ctx context.Context, tx *sqlxTxWrapper) (*model.Class, error) {
		if err := lockAcademicUnitHierarchy(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockProgrammeLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockProgrammeLevelLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockAcademicPeriodLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockClassLifecycle(ctx, tx); err != nil {
			return nil, err
		}

		if expectedUnitID != "" {
			if err := requireExpectedClassSnapshot(ctx, tx, candidate.ID, expectedUnitID, candidate.Revision-1); err != nil {
				return nil, err
			}
		}

		if err := validateActiveProgrammeLevel(ctx, tx, candidate.ProgrammeLevelID.String()); err != nil {
			return nil, err
		}

		if err := validateAcademicPeriodApplicable(
			ctx,
			tx,
			candidate.ProgrammeLevelID.String(),
			candidate.AcademicPeriodID.String(),
		); err != nil {
			return nil, err
		}

		var moved bool
		if err := tx.Get(ctx, &moved,
			`SELECT (SELECT programme_level_id FROM classes WHERE id = ? FOR UPDATE) IS DISTINCT FROM ?`,
			candidate.ID.String(), candidate.ProgrammeLevelID.String(),
		); err != nil {
			return nil, fmt.Errorf("read previous academic placement: %w", err)
		}

		result, err := tx.NamedExec(ctx, `UPDATE classes
			SET updated_at = :updated_at, programme_level_id = :programme_level_id,
				academic_period_id = :academic_period_id, revision = :revision, name = :name,
				display_name = :display_name, description = :description
			WHERE id = :id
				AND archived_at IS NULL
				AND revision = :expected_revision`, map[string]any{
			"id":                 candidate.ID.String(),
			"updated_at":         candidate.UpdatedAt,
			"programme_level_id": candidate.ProgrammeLevelID.String(),
			"academic_period_id": candidate.AcademicPeriodID.String(),
			"revision":           candidate.Revision,
			"name":               candidate.Name,
			"display_name":       candidate.DisplayName,
			"description":        candidate.Description,
			"expected_revision":  candidate.Revision - 1,
		})
		if err != nil {
			return nil, fmt.Errorf("update class: %w", translateError("class", candidate.ID.String(), err))
		}
		if err := requireClassRevisionAffected(ctx, tx, result, candidate.ID.String()); err != nil {
			return nil, err
		}
		if moved {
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

// Archive archives the class at input.ArchiveAt and completes its audit event,
// fenced on ExpectedRevision and ExpectedAcademicUnitID.
func (s SQLClassStore) Archive(ctx context.Context, input *store.ClassArchive) (*model.Class, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		!input.ExpectedAcademicUnitID.IsValid() ||
		input.ExpectedRevision <= 0 ||
		input.ArchiveAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("class", "archive", nil)
	}

	return s.archiveClass(
		ctx,
		input.ID,
		input.ArchiveAt,
		input.ExpectedRevision,
		input.ExpectedAcademicUnitID,
		&academicMutationAudit{eventID: input.AuditEventID, at: input.AuditAt},
	)
}

// A relationship blocks archival while active or scheduled. For a valid
// half-open interval this means its end is still ahead or absent. A
// cancelled future grant has an empty interval and blocks nothing.
const academicArchiveDependency = `archived_at IS NULL
	AND (end_at IS NULL OR (end_at > start_at AND end_at > ?))`

func (s SQLClassStore) archiveClass(
	ctx context.Context,
	id model.ClassID,
	archiveAt time.Time,
	expectedRevision int64,
	expectedUnitID model.AcademicUnitID,
	audit *academicMutationAudit,
) (*model.Class, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "class archive", func(ctx context.Context, tx *sqlxTxWrapper) (*model.Class, error) {
		if err := lockProgrammeLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockClassLifecycle(ctx, tx); err != nil {
			return nil, err
		}

		if expectedUnitID != "" {
			if err := requireExpectedClassSnapshot(ctx, tx, id, expectedUnitID, expectedRevision); err != nil {
				return nil, err
			}
		}

		var row classRow
		query := s.classesQuery.Where(sq.Eq{"classes.id": id, "classes.archived_at": nil})
		if err := tx.GetBuilder(ctx, &row, query.Suffix("FOR UPDATE")); err != nil {
			return nil, translateError("class", id.String(), err)
		}
		if err := requireAcademicRevision("class", expectedRevision, row.Revision); err != nil {
			return nil, err
		}

		decisionAt, clockErr := databaseWallTime(ctx, tx)
		if clockErr != nil {
			return nil, fmt.Errorf("read academic archive decision time: %w", clockErr)
		}
		var dependent bool
		if err := tx.Get(ctx, &dependent, `SELECT EXISTS (
				SELECT 1
				FROM class_members
				WHERE class_id = ?
					AND `+academicArchiveDependency+`
				UNION ALL
				SELECT 1
				FROM role_bindings
				WHERE scope_type = 'class'
					AND scope_id = ?
					AND `+academicArchiveDependency+`
				UNION ALL
				SELECT 1
				FROM exam_sittings
				WHERE class_id = ? AND state IN ('scheduled', 'open', 'paused', 'closing')
			)`, id, decisionAt, id, decisionAt, id); err != nil {
			return nil, fmt.Errorf("check class archive dependencies: %w", err)
		}

		if dependent {
			return nil, store.NewErrConflict("class", "class_has_active_dependents", nil)
		}

		result, err := tx.Exec(
			ctx,
			`UPDATE classes
			SET updated_at = GREATEST(updated_at, ?), archived_at = GREATEST(created_at, ?),
				revision = revision + 1
			WHERE id = ?
				AND archived_at IS NULL
				AND revision = ?`,
			model.TimeUTC(archiveAt),
			model.TimeUTC(archiveAt),
			id,
			row.Revision,
		)
		if err != nil {
			return nil, fmt.Errorf("archive class: %w", err)
		}
		if err = requireClassRevisionAffected(ctx, tx, result, id.String()); err != nil {
			return nil, err
		}
		if getBuilderErr := tx.GetBuilder(ctx, &row, s.classesQuery.Where(sq.Eq{"classes.id": id})); getBuilderErr != nil {
			return nil, fmt.Errorf("read archived class: %w", getBuilderErr)
		}

		class, err := row.model()
		if err != nil {
			return nil, err
		}
		if err := audit.complete(ctx, tx, class.Auditable()); err != nil {
			return nil, err
		}

		return class, nil
	})
}

func lockClassLifecycle(ctx context.Context, tx sqlxExecutor) error {
	if err := lockAdvisory(ctx, tx, classLifecycleLock); err != nil {
		return fmt.Errorf("lock class lifecycle: %w", err)
	}
	return nil
}

func requireExpectedClassSnapshot(
	ctx context.Context,
	executor sqlxExecutor,
	id model.ClassID,
	expectedAcademicUnitID model.AcademicUnitID,
	expectedRevision int64,
) error {
	var snapshot struct {
		AcademicUnitID string `db:"academic_unit_id"`
		Revision       int64  `db:"revision"`
	}
	if err := executor.Get(ctx, &snapshot, `
		SELECT academic_units.id AS academic_unit_id, classes.revision
		FROM classes
		JOIN programme_levels ON programme_levels.id = classes.programme_level_id
		JOIN programmes ON programmes.id = programme_levels.programme_id
		JOIN academic_units ON academic_units.id = programmes.academic_unit_id
		WHERE classes.id = ?
			AND classes.archived_at IS NULL
			AND programme_levels.archived_at IS NULL
			AND programmes.archived_at IS NULL
			AND academic_units.archived_at IS NULL`, id); err != nil {
		return translateError("class", id.String(), err)
	}

	academicUnitID, err := parsePersistedID("class", "academic_unit_id", snapshot.AcademicUnitID, model.ParseAcademicUnitID)
	if err != nil {
		return err
	}
	if academicUnitID != expectedAcademicUnitID || snapshot.Revision != expectedRevision {
		return store.NewErrConflict("class", "class_changed", nil)
	}

	return nil
}

func requireClassRevisionAffected(ctx context.Context, executor sqlxExecutor, result sql.Result, id string) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read class affected rows: %w", err)
	}
	if affected != 0 {
		return nil
	}
	var exists bool
	if err := executor.Get(ctx, &exists, `SELECT EXISTS (
			SELECT 1 FROM classes WHERE id = ? AND archived_at IS NULL
		)`, id); err != nil {
		return fmt.Errorf("check class revision conflict: %w", err)
	}
	if exists {
		return store.NewErrConflict("class", "class_changed", nil)
	}
	return store.NewErrNotFound("class", id).Wrap(sql.ErrNoRows)
}

func (s SQLClassStore) validateInstitution(
	ctx context.Context,
	class *model.Class,
) error {
	return validateAcademicPeriodApplicable(
		ctx, s.GetMaster(), class.ProgrammeLevelID.String(), class.AcademicPeriodID.String(),
	)
}

// Validate the proposed placement before committing the topology revision.
// Class creation, placement changes and ancestor moves hold the same
// hierarchy lock. Walk each affected unit's lineage once for all its classes.
func validateDescendantClassPeriods(ctx context.Context, tx *sqlxTxWrapper, entity, id string) error {
	var invalid bool
	err := tx.Get(ctx, &invalid, `WITH RECURSIVE descendants AS (
			SELECT id FROM academic_units WHERE ? = 'academic_unit' AND id = ?
			UNION ALL
			SELECT u.id FROM academic_units u JOIN descendants d ON d.id = u.parent_id WHERE u.archived_at IS NULL
		), affected AS (
			SELECT DISTINCT p.academic_unit_id AS unit_id, c.academic_period_id AS period_id
			FROM programmes p
			JOIN programme_levels l ON l.programme_id = p.id AND l.archived_at IS NULL
			JOIN classes c ON c.programme_level_id = l.id AND c.archived_at IS NULL
			WHERE p.archived_at IS NULL AND (
				p.academic_unit_id IN (SELECT id FROM descendants)
				OR (? = 'programme' AND p.id = ?)
				OR (? = 'programme_level' AND l.id = ?)
			)
		), lineage AS (
			SELECT id AS root_id, id, parent_id, institution_id FROM academic_units
			WHERE archived_at IS NULL AND id IN (SELECT unit_id FROM affected)
			UNION ALL
			SELECT child.root_id, u.id, u.parent_id, u.institution_id
			FROM academic_units u JOIN lineage child ON child.parent_id = u.id
			WHERE u.archived_at IS NULL
		)
		SELECT EXISTS (
			SELECT 1 FROM affected a WHERE NOT EXISTS (
				SELECT 1 FROM academic_periods ap
				JOIN lineage l ON l.root_id = a.unit_id
				WHERE ap.id = a.period_id AND ap.archived_at IS NULL AND (
					(ap.owner_type = 'institution' AND ap.institution_id = l.institution_id)
					OR (ap.owner_type = 'academic_unit' AND ap.academic_unit_id = l.id)
				)
			)
		)`, entity, id, entity, id, entity, id)
	if err != nil {
		return fmt.Errorf("validate descendant class periods: %w", err)
	}
	if invalid {
		return store.NewErrConflict(entity, "descendant_class_period_not_applicable", nil)
	}
	return nil
}

func validateAcademicPeriodApplicable(ctx context.Context, executor sqlxExecutor, levelID, periodID string) error {
	var applicable bool
	if err := executor.Get(ctx, &applicable, `WITH RECURSIVE lineage AS (
			SELECT au.id, au.parent_id, au.institution_id
			FROM programme_levels pl
			JOIN programmes p ON p.id = pl.programme_id
				AND p.archived_at IS NULL
			JOIN academic_units au ON au.id = p.academic_unit_id
				AND au.archived_at IS NULL
			WHERE pl.id = ?
				AND pl.archived_at IS NULL
			UNION ALL
			SELECT parent.id, parent.parent_id, parent.institution_id
			FROM academic_units parent
			JOIN lineage child ON child.parent_id = parent.id
			WHERE parent.archived_at IS NULL
		)
		SELECT EXISTS (
			SELECT 1
			FROM academic_periods ap
			WHERE ap.id = ?
				AND ap.archived_at IS NULL
				AND (
					(
						ap.owner_type = 'institution'
						AND ap.institution_id = (SELECT institution_id FROM lineage LIMIT 1)
					)
					OR (
						ap.owner_type = 'academic_unit'
						AND ap.academic_unit_id IN (SELECT id FROM lineage)
					)
				)
		)`, levelID, periodID); err != nil {
		return fmt.Errorf("validate class academic period applicability: %w", err)
	}

	if !applicable {
		var levelExists, periodExists bool
		if err := executor.Get(ctx, &levelExists, "SELECT EXISTS (SELECT 1 FROM programme_levels WHERE id = ?)", levelID); err != nil {
			return fmt.Errorf("check class programme level reference: %w", err)
		}
		if !levelExists {
			return store.NewErrReference("class", "classes_programme_level_id_fkey", nil)
		}
		if err := executor.Get(ctx, &periodExists, "SELECT EXISTS (SELECT 1 FROM academic_periods WHERE id = ?)", periodID); err != nil {
			return fmt.Errorf("check class academic period reference: %w", err)
		}
		if !periodExists {
			return store.NewErrReference("class", "classes_academic_period_id_fkey", nil)
		}

		return store.NewErrReference("class", "classes_academic_period_not_applicable", nil)
	}

	return nil
}

func newClassRow(class *model.Class) classRow {
	return classRow{
		ID:               class.ID.String(),
		CreatedAt:        UTCTime(class.CreatedAt),
		UpdatedAt:        UTCTime(class.UpdatedAt),
		ArchivedAt:       NullTimeFromOptional(class.ArchivedAt),
		Revision:         class.Revision,
		ProgrammeLevelID: class.ProgrammeLevelID.String(),
		AcademicPeriodID: class.AcademicPeriodID.String(),
		Name:             class.Name,
		DisplayName:      class.DisplayName,
		Description:      class.Description,
	}
}

func (row classRow) model() (*model.Class, error) {
	id, err := parsePersistedID("class", "id", row.ID, model.ParseClassID)
	if err != nil {
		return nil, err
	}
	levelID, err := parsePersistedID("class", "programme_level_id", row.ProgrammeLevelID, model.ParseProgrammeLevelID)
	if err != nil {
		return nil, err
	}
	periodID, err := parsePersistedID("class", "academic_period_id", row.AcademicPeriodID, model.ParseAcademicPeriodID)
	if err != nil {
		return nil, err
	}
	class := &model.Class{
		ID:               id,
		CreatedAt:        row.CreatedAt.UTC(),
		UpdatedAt:        row.UpdatedAt.UTC(),
		ArchivedAt:       OptionalTimeFromNullTime(row.ArchivedAt),
		Revision:         row.Revision,
		ProgrammeLevelID: levelID,
		AcademicPeriodID: periodID,
		Name:             row.Name,
		DisplayName:      row.DisplayName,
		Description:      row.Description,
	}
	if err := validatePersistedModel("class", class); err != nil {
		return nil, err
	}
	return class, nil
}

var _ store.ClassStore = (*SQLClassStore)(nil)

// CountByProgrammeLevel counts through the same level filter as
// ListByProgrammeLevel.
func (s SQLClassStore) CountByProgrammeLevel(
	ctx context.Context,
	programmeLevelID model.ProgrammeLevelID,
	options store.ClassListOptions,
	maximum int,
) (int, error) {
	rows := classesInPeriod(classesInLevel(sq.Select("classes.id").From("classes"), programmeLevelID), options)
	return countAcademicNamePage(ctx, s.GetMaster(), rows, "classes", options.AcademicNameListOptions, maximum)
}

// CountByAcademicUnit counts through the same unit and term filter as
// SearchByAcademicUnit.
func (s SQLClassStore) CountByAcademicUnit(
	ctx context.Context,
	academicUnitID model.AcademicUnitID,
	options store.ClassListOptions,
	maximum int,
) (int, error) {
	rows := classesInPeriod(classesInUnit(sq.Select("classes.id").From("classes"), academicUnitID), options)
	return countAcademicNamePage(ctx, s.GetMaster(), rows, "classes", options.AcademicNameListOptions, maximum)
}

// classesInPeriod keeps the classes of options' Academic Period, when it
// names one.
func classesInPeriod(query sq.SelectBuilder, options store.ClassListOptions) sq.SelectBuilder {
	if options.AcademicPeriodID.IsZero() {
		return query
	}
	return query.Where(sq.Eq{"classes.academic_period_id": options.AcademicPeriodID})
}

// classesInLevel keeps the programme level's unarchived classes.
func classesInLevel(query sq.SelectBuilder, programmeLevelID model.ProgrammeLevelID) sq.SelectBuilder {
	return query.Where(sq.Eq{"classes.programme_level_id": programmeLevelID, "classes.archived_at": nil})
}

// classesInUnit keeps the unarchived classes under the unit's unarchived
// programmes and programme levels.
func classesInUnit(query sq.SelectBuilder, academicUnitID model.AcademicUnitID) sq.SelectBuilder {
	return query.
		Join("programme_levels ON programme_levels.id = classes.programme_level_id").
		Join("programmes ON programmes.id = programme_levels.programme_id").
		Where(sq.Eq{
			"programmes.academic_unit_id":  academicUnitID,
			"programmes.archived_at":       nil,
			"programme_levels.archived_at": nil,
			"classes.archived_at":          nil,
		})
}
