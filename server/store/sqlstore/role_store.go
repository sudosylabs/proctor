// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/role_store.go.
// Proctor retains a dedicated role store, reusable select builder, explicit
// row conversion, lifecycle validation, batch lookup, and archival.

package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLRoleStore implements store.RoleStore on roles. It refuses to change the
// permissions of a role that a live binding still grants.
type SQLRoleStore struct {
	*SQLStore
	rolesQuery sq.SelectBuilder
}

// roleRow is the persisted role column layout. Domain role uses
// time.Time / OptionalTime; conversion is at this boundary.
type roleRow struct {
	ID          string         `db:"id"`
	CreatedAt   time.Time      `db:"created_at"`
	UpdatedAt   time.Time      `db:"updated_at"`
	ArchivedAt  sql.NullTime   `db:"archived_at"`
	Name        string         `db:"name"`
	DisplayName string         `db:"display_name"`
	Description string         `db:"description"`
	Permissions pq.StringArray `db:"permissions"`
	BuiltIn     bool           `db:"built_in"`
	UpdatedBy   sql.NullString `db:"updated_by_user_id"`
}

func roleSliceColumns() []string {
	return []string{
		"roles.id",
		"roles.created_at",
		"roles.updated_at",
		"roles.archived_at",
		"roles.name",
		"roles.display_name",
		"roles.description",
		"roles.permissions",
		"roles.built_in",
		"roles.updated_by_user_id",
	}
}

func newSQLRoleStore(sqlStore *SQLStore) store.RoleStore {
	s := &SQLRoleStore{SQLStore: sqlStore}
	s.rolesQuery = s.getQueryBuilder().Select(roleSliceColumns()...).From("roles")
	return s
}

// Save creates input.Role as a new custom role and completes its audit event in
// the same transaction.
func (s SQLRoleStore) Save(ctx context.Context, input *store.RoleCreation) (*model.Role, error) {
	if input == nil ||
		input.Role == nil ||
		!input.Role.ID.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("role", "creation", nil)
	}

	candidate := input.Role.Clone()
	candidate.BuiltIn = false
	at := model.TimeUTC(input.AuditAt)
	if at.IsZero() {
		at = model.NowUTC()
	}

	candidate.PrepareCreate(model.NewRoleID(), at)
	if err := candidate.ValidateLifecycle(); err != nil {
		return nil, store.NewErrInvalidInput("role", "value", nil).Wrap(err)
	}
	if err := input.Validate(); err != nil {
		return nil, err
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "audited role creation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.Role, error) {
		if _, err := insertRole(ctx, tx, candidate); err != nil {
			return nil, err
		}

		encoded, appErr := model.EncodeAuditData(candidate.Auditable())
		if appErr != nil {
			return nil, appErr
		}

		if _, err := completeAuditEvent(
			ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt,
		); err != nil {
			return nil, fmt.Errorf("complete role creation audit: %w", err)
		}

		return candidate, nil
	})
}

func insertRole(ctx context.Context, executor sqlxExecutor, role *model.Role) (roleRow, error) {
	row := newRoleRow(role)
	if _, err := executor.NamedExec(ctx, `
		INSERT INTO roles (
			id, created_at, updated_at, archived_at, name, display_name,
			description, permissions, built_in, updated_by_user_id
		)
		VALUES (
			:id, :created_at, :updated_at, :archived_at, :name, :display_name,
			:description, :permissions, :built_in, :updated_by_user_id
		)`, &row); err != nil {
		return roleRow{}, fmt.Errorf("save role: %w", translateError("role", role.ID.String(), err))
	}
	return row, nil
}

// Get returns the unarchived role with id, or a not-found error.
func (s SQLRoleStore) Get(ctx context.Context, id model.RoleID) (*model.Role, error) {
	return s.get(ctx, s.rolesQuery.Where(sq.Eq{"roles.id": id, "roles.archived_at": nil}), id.String())
}

// GetIncludingArchived returns the role with id even when archived, or a
// not-found error.
func (s SQLRoleStore) GetIncludingArchived(ctx context.Context, id model.RoleID) (*model.Role, error) {
	return s.get(ctx, s.rolesQuery.Where(sq.Eq{"roles.id": id}), id.String())
}

func (s SQLRoleStore) GetByName(ctx context.Context, name string) (*model.Role, error) {
	return s.get(
		ctx,
		s.rolesQuery.Where(sq.Eq{"roles.name": name, "roles.archived_at": nil}),
		"name="+name,
	)
}

func (s SQLRoleStore) get(ctx context.Context, query sq.SelectBuilder, key string) (*model.Role, error) {
	row, readErr := getOneBuilder[roleRow](ctx, s.GetMaster(), "role", key, query)
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// GetByIDs returns the unarchived roles among ids, ordered by name; absent or
// archived IDs are omitted.
func (s SQLRoleStore) GetByIDs(ctx context.Context, ids []model.RoleID) ([]*model.Role, error) {
	if len(ids) == 0 {
		return []*model.Role{}, nil
	}
	return s.selectRoles(
		ctx,
		s.rolesQuery.
			Where(sq.Eq{"roles.id": ids, "roles.archived_at": nil}).
			OrderBy("roles.name", "roles.id"),
		"get roles by ids",
	)
}

func (s SQLRoleStore) List(ctx context.Context) ([]*model.Role, error) {
	return s.selectRoles(
		ctx,
		s.rolesQuery.Where(sq.Eq{"roles.archived_at": nil}).OrderBy("roles.name", "roles.id"),
		"list roles",
	)
}

func (s SQLRoleStore) selectRoles(
	ctx context.Context,
	query sq.SelectBuilder,
	operation string,
) ([]*model.Role, error) {
	rows, err := listBuilder[roleRow](ctx, s.GetMaster(), "role", "", query)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	roles := make([]*model.Role, 0, len(rows))
	for _, row := range rows {
		role, err := row.model()
		if err != nil {
			return nil, err
		}
		roles = append(roles, role)
	}
	return roles, nil
}

// Update writes input.Role in one audited transaction, fenced on the role's
// UpdatedAt. Built-in roles are protected, and changing the permissions of a
// role with current bindings is a conflict.
func (s SQLRoleStore) Update(ctx context.Context, input *store.RoleUpdate) (*model.Role, error) {
	if input == nil ||
		input.Role == nil ||
		!input.Role.ID.IsValid() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("role", "update", nil)
	}

	if input.Role.BuiltIn {
		return nil, store.NewErrConflict("role", "roles_built_in_protected", nil)
	}

	expectedUpdatedAt := input.Role.UpdatedAt
	candidate := input.Role.Clone()
	at := model.TimeUTC(input.AuditAt)
	if at.IsZero() {
		at = model.NowUTC()
	}

	candidate.PrepareUpdate(at)
	if err := candidate.ValidateLifecycle(); err != nil {
		return nil, store.NewErrInvalidInput("role", "value", nil).Wrap(err)
	}
	if err := input.Validate(); err != nil {
		return nil, err
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "audited role update", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.Role, error) {
		var locked roleRow
		if err := tx.Get(
			ctx,
			&locked,
			`SELECT id, created_at, updated_at, archived_at, name, display_name, description, permissions,
				built_in, updated_by_user_id
			FROM roles
			WHERE id = ?
				AND archived_at IS NULL
			FOR UPDATE`,
			candidate.ID.String(),
		); err != nil {
			return nil, translateError("role", candidate.ID.String(), err)
		}

		if locked.BuiltIn {
			return nil, store.NewErrConflict("role", "roles_built_in_protected", nil)
		}
		if !locked.UpdatedAt.Equal(expectedUpdatedAt) {
			return nil, store.NewErrConflict("role", "roles_revision", nil)
		}

		if !slices.Equal([]string(locked.Permissions), candidate.Permissions) {
			bound, err := roleBound(ctx, tx, candidate.ID, at)
			if err != nil {
				return nil, err
			}
			if bound {
				return nil, store.NewErrConflict("role", "roles_permissions_bound", nil)
			}
		}

		if err := updateRole(ctx, tx, candidate, expectedUpdatedAt); err != nil {
			return nil, err
		}

		fields := make([]string, 0, 3)
		if locked.DisplayName != candidate.DisplayName {
			fields = append(fields, "display_name")
		}
		if locked.Description != candidate.Description {
			fields = append(fields, "description")
		}
		if !slices.Equal([]string(locked.Permissions), candidate.Permissions) {
			fields = append(fields, "permissions")
		}
		result := candidate.Auditable()
		result["changed_fields"] = fields
		encoded, appErr := model.EncodeAuditData(result)
		if appErr != nil {
			return nil, appErr
		}

		if _, err := completeAuditEvent(
			ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt,
		); err != nil {
			return nil, fmt.Errorf("complete role update audit: %w", err)
		}

		return candidate, nil
	})
}

func updateRole(ctx context.Context, executor sqlxExecutor, role *model.Role, expectedUpdatedAt time.Time) error {
	row := newRoleRow(role)
	result, err := executor.Exec(
		ctx,
		`
		UPDATE roles
		   SET updated_at = ?, name = ?, display_name = ?,
		       description = ?, permissions = ?, updated_by_user_id = ?
		 WHERE id = ? AND archived_at IS NULL AND built_in = ? AND updated_at = ?`,
		row.UpdatedAt,
		row.Name,
		row.DisplayName,
		row.Description,
		row.Permissions,
		row.UpdatedBy,
		row.ID,
		row.BuiltIn,
		expectedUpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("update role: %w", translateError("role", role.ID.String(), err))
	}
	return requireRevisionAffected(ctx, executor, result, "role", "roles", role.ID.String())
}

// Archive archives the custom role at input.ArchiveAt and completes its audit
// event; built-in roles are protected.
func (s SQLRoleStore) Archive(ctx context.Context, input *store.RoleArchive) (*model.Role, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		input.ArchiveAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("role", "archive", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "audited role archive", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.Role, error) {
		var row roleRow
		if err := tx.Get(ctx, &row, `
		SELECT id, created_at, updated_at, archived_at, name, display_name,
		       description, permissions, built_in, updated_by_user_id
		  FROM roles
		 WHERE id = ? AND archived_at IS NULL
		 FOR UPDATE`, input.ID); err != nil {
			return nil, translateError("role", input.ID.String(), err)
		}

		role, err := row.model()
		if err != nil {
			return nil, err
		}
		if role.BuiltIn {
			return nil, store.NewErrConflict("role", "roles_built_in_protected", nil)
		}
		// Archiving a role others hold would end their authority without
		// ending their bindings; they are ended first. A binding still holds
		// the role by the database's clock, read once the role is locked.
		now, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		bound, err := roleBound(ctx, tx, input.ID, now)
		if err != nil {
			return nil, err
		}
		if bound {
			return nil, store.NewErrConflict("role", "roles_bound", nil)
		}
		if err := archiveRole(ctx, tx, input.ID.String(), input.ArchiveAt, input.ArchivedBy); err != nil {
			return nil, err
		}

		at := model.TimeUTC(input.ArchiveAt)
		role.UpdatedAt = at
		role.ArchivedAt = model.OptionalTimeFrom(at)
		role.UpdatedByUserID = input.ArchivedBy
		encoded, appErr := model.EncodeAuditData(role.Auditable())
		if appErr != nil {
			return nil, appErr
		}

		if _, err := completeAuditEvent(
			ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt,
		); err != nil {
			return nil, fmt.Errorf("complete role archive audit: %w", err)
		}

		return role, nil
	})
}

// roleBound reports whether a binding holds the role at or after at. The
// caller holds the role row FOR UPDATE, and a new binding takes it FOR SHARE,
// so none can appear meanwhile.
func roleBound(ctx context.Context, tx *sqlxTxWrapper, id model.RoleID, at time.Time) (bool, error) {
	var bound bool
	err := tx.Get(ctx, &bound, `SELECT EXISTS (
		SELECT 1 FROM role_bindings
		 WHERE role_id = ? AND archived_at IS NULL
		   AND (end_at IS NULL OR end_at > ?)
	)`, id.String(), model.TimeUTC(at))
	if err != nil {
		return false, fmt.Errorf("check role bindings: %w", err)
	}
	return bound, nil
}

func archiveRole(ctx context.Context, executor sqlxExecutor, id string, archiveAt time.Time, archivedBy model.UserID) error {
	result, err := executor.Exec(ctx, `
		UPDATE roles SET updated_at = ?, archived_at = ?, updated_by_user_id = ?
		 WHERE id = ? AND archived_at IS NULL AND built_in = false`, model.TimeUTC(archiveAt), model.TimeUTC(archiveAt), nullableID(archivedBy.String()), id)
	if err != nil {
		return fmt.Errorf("archive role: %w", err)
	}
	return requireAffected(result, "role", id)
}

func newRoleRow(role *model.Role) roleRow {
	permissions := pq.StringArray(role.Permissions)
	if permissions == nil {
		permissions = pq.StringArray{}
	}
	return roleRow{
		ID:          role.ID.String(),
		CreatedAt:   UTCTime(role.CreatedAt),
		UpdatedAt:   UTCTime(role.UpdatedAt),
		ArchivedAt:  NullTimeFromOptional(role.ArchivedAt),
		Name:        role.Name,
		DisplayName: role.DisplayName,
		Description: role.Description,
		Permissions: permissions,
		BuiltIn:     role.BuiltIn,
		UpdatedBy:   nullableID(role.UpdatedByUserID.String()),
	}
}

func (row roleRow) model() (*model.Role, error) {
	id, err := parsePersistedID("role", "id", row.ID, model.ParseRoleID)
	if err != nil {
		return nil, err
	}
	value := &model.Role{
		ID:              id,
		CreatedAt:       row.CreatedAt.UTC(),
		UpdatedAt:       row.UpdatedAt.UTC(),
		ArchivedAt:      OptionalTimeFromNullTime(row.ArchivedAt),
		Name:            row.Name,
		DisplayName:     row.DisplayName,
		Description:     row.Description,
		Permissions:     append([]string(nil), row.Permissions...),
		BuiltIn:         row.BuiltIn,
		UpdatedByUserID: model.UserID(row.UpdatedBy.String),
	}
	if err := validatePersistedModel("role", value); err != nil {
		return nil, err
	}
	return value, nil
}

var _ store.RoleStore = (*SQLRoleStore)(nil)

// SeedBuiltIn inserts the protected built-in role without audit for conformance
// and integration fixtures. Production creates that role only through
// InstallationStore.Bootstrap; an architecture test forbids production callers.
func (s SQLRoleStore) SeedBuiltIn(ctx context.Context, role *model.Role) (*model.Role, error) {
	if role == nil {
		return nil, store.NewErrInvalidInput("role", "value", nil)
	}
	if !role.BuiltIn {
		return nil, store.NewErrInvalidInput("role", "built_in", nil)
	}
	if !role.ID.IsZero() {
		return nil, store.NewErrInvalidInput("role", "id", role.ID.String())
	}
	candidate := role.Clone()
	candidate.PrepareCreate(model.NewRoleID(), model.NowUTC())
	if err := candidate.Validate(); err != nil {
		return nil, err
	}
	if _, err := insertRole(ctx, s.GetMaster(), candidate); err != nil {
		return nil, err
	}
	return candidate, nil
}

// SeedUpdate is an unaudited fixture write that may also change what the
// audited Update forbids (moving the owner, or editing a bound role); production
// code never calls it, which an architecture test enforces.
func (s SQLRoleStore) SeedUpdate(ctx context.Context, role *model.Role) (*model.Role, error) {
	if role == nil {
		return nil, store.NewErrInvalidInput("role", "value", nil)
	}
	if role.BuiltIn {
		return nil, store.NewErrConflict("role", "roles_built_in_protected", nil)
	}
	expectedUpdatedAt := role.UpdatedAt
	candidate := role.Clone()
	candidate.PrepareUpdate(model.NowUTC())
	if err := candidate.Validate(); err != nil {
		return nil, err
	}
	if err := updateRole(ctx, s.GetMaster(), candidate, expectedUpdatedAt); err != nil {
		return nil, err
	}
	// Update is a legacy model-oriented Store operation. Advancing the caller's
	// snapshot lets a subsequent update carry the new optimistic concurrency
	// token while concurrent clones still compete on the same prior instant.
	*role = *candidate.Clone()
	return candidate, nil
}
