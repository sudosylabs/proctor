// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Structurally adapted from Mattermost's per-model membership and role stores.
// Scope validation, interval overlap protection, and scoped inheritance inputs
// are Proctor-specific.

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLRoleBindingStore implements store.RoleBindingStore on role_bindings,
// validating each scope reference inside the transaction.
type SQLRoleBindingStore struct {
	*SQLStore
	bindingsQuery sq.SelectBuilder
}

type roleBindingMutationResult struct {
	Value *model.RoleBinding
	NoOp  bool
}

type roleBindingCommandOutcome struct {
	ID   string `json:"id"`
	NoOp bool   `json:"no_op,omitempty"`
}

func (roleBindingCommandOutcome) outcomeDocument() {}

// roleBindingRow maps the native PostgreSQL timestamps and nullable lifecycle
// fields onto a validated domain role binding.
type roleBindingRow struct {
	ID                         string              `db:"id"`
	CreatedAt                  time.Time           `db:"created_at"`
	UpdatedAt                  time.Time           `db:"updated_at"`
	ArchivedAt                 sql.NullTime        `db:"archived_at"`
	UserID                     string              `db:"user_id"`
	RoleID                     string              `db:"role_id"`
	OriginInvitationID         sql.NullString      `db:"origin_invitation_id"`
	OriginAcademicUnitMemberID sql.NullString      `db:"origin_academic_unit_member_id"`
	ScopeType                  model.RoleScopeType `db:"scope_type"`
	ScopeID                    string              `db:"scope_id"`
	StartAt                    time.Time           `db:"start_at"`
	EndAt                      sql.NullTime        `db:"end_at"`
	GrantedByUserID            sql.NullString      `db:"granted_by_user_id"`
	GrantedVia                 string              `db:"granted_via"`
}

func roleBindingSliceColumns() []string {
	return []string{
		"role_bindings.id",
		"role_bindings.created_at",
		"role_bindings.updated_at",
		"role_bindings.archived_at",
		"role_bindings.user_id",
		"role_bindings.role_id",
		"role_bindings.origin_invitation_id",
		"role_bindings.origin_academic_unit_member_id",
		"role_bindings.scope_type",
		"role_bindings.scope_id",
		"role_bindings.start_at",
		"role_bindings.end_at",
		"role_bindings.granted_by_user_id",
		"role_bindings.granted_via",
	}
}

func newSQLRoleBindingStore(sqlStore *SQLStore) store.RoleBindingStore {
	s := &SQLRoleBindingStore{SQLStore: sqlStore}
	s.bindingsQuery = s.getQueryBuilder().
		Select(roleBindingSliceColumns()...).
		From("role_bindings")
	return s
}

func (s SQLRoleBindingStore) Save(
	ctx context.Context,
	input *store.RoleBindingCreation,
) (*model.RoleBinding, error) {
	if input == nil ||
		input.Binding == nil ||
		!input.Binding.ID.IsZero() ||
		input.ExpectedRoleUpdatedAt.IsZero() ||
		!validCommandAuthorization(input.Authority) ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() ||
		input.Immediate != input.Binding.StartsAt.IsZero() {
		return nil, store.NewErrInvalidInput("role_binding", "creation", nil)
	}

	candidate := *input.Binding
	at := model.TimeUTC(input.AuditAt)

	// The request's instant is the record's creation time, which the audit
	// and notice share. An explicit start is kept; an immediate grant starts
	// at the audit time only provisionally, until the transaction reads the
	// database's time below.
	candidate.PrepareCreate(model.NewRoleBindingID(), at)
	if err := candidate.Validate(); err != nil {
		return nil, store.NewErrInvalidInput("role_binding", "value", nil).Wrap(err)
	}

	allowedCreated := model.MailTemplateAuthorizationScopedRoleAssigned
	if candidate.ScopeType == model.RoleScopeInstitution {
		allowedCreated = model.MailTemplateAuthorizationInstitutionRoleAssigned
	}

	payloadKeyID := ""
	if input.Notice != nil {
		var err error
		payloadKeyID, err = validateRelationshipTransitionMail(
			"role_binding",
			input.Notice,
			candidate.UserID,
			candidate.CreatedAt,
			allowedCreated,
		)
		if err != nil {
			return nil, err
		}
	}

	execute := func(ctx context.Context, tx *sqlxTxWrapper) (*roleBindingMutationResult, error) {
		// The grantor's authority comes first, as a batch item's does when the
		// command takes its locks; a replay does not reach it.
		if err := lockCommandAuthorization(ctx, tx, input.Authority); err != nil {
			return nil, err
		}
		// The grant tuple may take the class lifecycle lock and the insert takes
		// the attempt admission fence; both follow the user row.
		if err := lockCandidateUser(ctx, tx, candidate.UserID.String()); err != nil {
			return nil, err
		}
		if err := lockExpectedRoleForBinding(ctx, tx, candidate.RoleID, input.ExpectedRoleUpdatedAt, input.ExpectedRolePermissions); err != nil {
			return nil, err
		}
		if err := lockRoleBindingGrantTuple(ctx, tx, &candidate); err != nil {
			return nil, err
		}
		if input.Immediate {
			// After the locks that can wait, as End does for an immediate end:
			// every authorization check reads this clock, so the committed
			// grant applies at once and never starts before it was decided.
			startsAt, err := databaseWallTime(ctx, tx)
			if err != nil {
				return nil, err
			}
			candidate.StartsAt = startsAt
			// An explicit end judged against the provisional start may now
			// fall at or before the real one.
			if candidate.CanceledBeforeStart() {
				return nil, store.NewErrInvalidInput("role_binding", "end_at", nil)
			}
			if err = candidate.Validate(); err != nil {
				return nil, store.NewErrInvalidInput("role_binding", "value", nil).Wrap(err)
			}
		}

		existing, err := findExactRoleBinding(ctx, tx, &candidate)
		if err != nil {
			return nil, err
		}

		if existing != nil && input.Command != nil {
			if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt,
				commandAudit{result: map[string]any{"role_binding_id": existing.ID.String(), "no_op": true}, operation: "administrative no-op"},
			); err != nil {
				return nil, err
			}

			return &roleBindingMutationResult{Value: existing, NoOp: true}, nil
		}

		if input.Notice != nil {
			if err = lockPreparedMailRecipient(
				ctx,
				tx,
				"role_binding",
				candidate.UserID,
				input.Recipient,
				input.Notice,
			); err != nil {
				return nil, err
			}

			if payloadKeyID != "" {
				if err = requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
					return nil, err
				}
			}
		}

		if insertErr := insertRoleBinding(ctx, tx, &candidate); insertErr != nil {
			return nil, insertErr
		}
		if err = insertRoleBindingChangedEvent(ctx, tx, &candidate, candidate.GrantedByUserID, false, at); err != nil {
			return nil, err
		}

		if input.Notice != nil {
			if err = insertRecoveryMail(ctx, tx, input.Notice.Occurrence, input.Notice.Delivery, input.Notice.Job, payloadKeyID); err != nil {
				return nil, fmt.Errorf("insert Role Binding assignment mail: %w", err)
			}
		}

		encoded, appErr := model.EncodeAuditData(candidate.Auditable())
		if appErr != nil {
			return nil, appErr
		}

		if _, err := completeAuditEvent(
			ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt,
		); err != nil {
			return nil, fmt.Errorf("complete role binding creation audit: %w", err)
		}

		return &roleBindingMutationResult{Value: &candidate}, nil
	}
	return s.runRoleBindingMutation(
		ctx,
		"audited role binding save",
		input.Command,
		input.AuditEventID,
		input.AuditAt,
		func(replayed, noOp bool) { input.Replayed, input.NoOp = replayed, noOp },
		execute,
	)
}

// lockExpectedRoleForBinding closes the read-check-write race between the
// application delegation decision and the binding insert. Permission-changing
// role updates take an exclusive lock on the same row; the exact snapshot is
// rechecked while this shared lock is held through commit.
func lockExpectedRoleForBinding(
	ctx context.Context,
	tx *sqlxTxWrapper,
	roleID model.RoleID,
	expectedUpdatedAt time.Time,
	expectedPermissions []string,
) error {
	var row struct {
		UpdatedAt   time.Time      `db:"updated_at"`
		Permissions pq.StringArray `db:"permissions"`
	}
	if err := tx.Get(
		ctx,
		&row,
		`SELECT updated_at, permissions FROM roles WHERE id = ? AND archived_at IS NULL FOR SHARE`,
		roleID.String(),
	); err != nil {
		return translateError("role", roleID.String(), err)
	}
	if !row.UpdatedAt.Equal(model.TimeUTC(expectedUpdatedAt)) || !slices.Equal([]string(row.Permissions), expectedPermissions) {
		return store.NewErrConflict("role_binding", "role_bindings_role_snapshot", nil)
	}
	return nil
}

func insertRoleBinding(ctx context.Context, tx *sqlxTxWrapper, candidate *model.RoleBinding) error {
	if candidate.CanceledBeforeStart() {
		return store.NewErrInvalidInput("role_binding", "end_at", nil)
	}
	if err := lockCandidateUser(ctx, tx, candidate.UserID.String()); err != nil {
		return err
	}
	if err := lockRoleBindingGrantTuple(ctx, tx, candidate); err != nil {
		return err
	}
	if err := guardRoleBindingExamCandidateConflict(ctx, tx, candidate); err != nil {
		return err
	}
	if err := validateRoleBindingReferences(ctx, tx, candidate); err != nil {
		return err
	}
	if err := validateSystemAdministratorScope(ctx, tx, candidate); err != nil {
		return err
	}
	if candidate.ScopeType == model.RoleScopeClass {
		// After the reference checks, so an unknown class is reported as one.
		if err := requireClassUnitMember(ctx, tx, candidate); err != nil {
			return err
		}
	}

	startAt := candidate.StartsAt
	endAt := NullTimeFromOptional(candidate.EndsAt)
	var overlap bool
	if err := tx.Get(
		ctx,
		&overlap,
		`
		SELECT EXISTS (
			SELECT 1 FROM role_bindings
			 WHERE user_id = $1 AND role_id = $2
			   AND scope_type = $3 AND scope_id = $4
			   AND archived_at IS NULL
			   AND ($6::timestamptz IS NULL OR start_at < $6)
			   AND (end_at IS NULL OR (end_at > $5 AND end_at > start_at))
		)`,
		candidate.UserID.String(),
		candidate.RoleID.String(),
		candidate.ScopeType,
		candidate.ScopeID,
		startAt,
		endAt,
	); err != nil {
		return fmt.Errorf("check role binding overlap: %w", err)
	}

	if overlap {
		return store.NewErrConflict(
			"role_binding", "role_bindings_effective_range_key", nil,
		)
	}

	row := newRoleBindingRow(candidate)
	if _, err := tx.NamedExec(ctx, `
		INSERT INTO role_bindings (
			id, created_at, updated_at, archived_at, user_id, role_id, origin_invitation_id, origin_academic_unit_member_id,
			scope_type, scope_id, start_at, end_at, granted_by_user_id, granted_via
		)
		VALUES (
			:id, :created_at, :updated_at, :archived_at, :user_id, :role_id, :origin_invitation_id, :origin_academic_unit_member_id,
			:scope_type, :scope_id, :start_at, :end_at, :granted_by_user_id, :granted_via
		)`, &row); err != nil {
		return fmt.Errorf(
			"save role binding: %w",
			translateError("role_binding", candidate.ID.String(), err),
		)
	}

	return nil
}

// guardRoleBindingExamCandidateConflict closes the grant/admission race on the
// same candidate-scoped lock used by attempt admission and exam management.
// A historical binding that has already ended cannot confer authority and is
// therefore outside the fence.
func guardRoleBindingExamCandidateConflict(ctx context.Context, tx *sqlxTxWrapper, candidate *model.RoleBinding) error {
	lockKey := advisoryLockKey("exam-attempt-admission", candidate.UserID.String())
	if err := lockAdvisory(ctx, tx, lockKey); err != nil {
		return fmt.Errorf("lock Role Binding candidate fence: %w", err)
	}

	conflicts, err := roleBindingGrantsExamManagementOverUnresolvedAttempt(ctx, tx, candidate)
	if err != nil {
		return fmt.Errorf("inspect Role Binding Exam candidate conflict: %w", err)
	}
	if conflicts {
		return store.NewErrConflict("role_binding", "role_binding_candidate_conflict", nil)
	}

	return nil
}

func lockRoleBindingGrantTuple(ctx context.Context, tx *sqlxTxWrapper, candidate *model.RoleBinding) error {
	if candidate.ScopeType == model.RoleScopeClass {
		if err := lockClassLifecycle(ctx, tx); err != nil {
			return err
		}
	}
	lockKey := advisoryLockKey(
		"role-binding-grant",
		candidate.UserID.String(),
		candidate.RoleID.String(),
		string(candidate.ScopeType),
		candidate.ScopeID,
	)
	if err := lockAdvisory(ctx, tx, lockKey); err != nil {
		return fmt.Errorf("lock role binding grant: %w", err)
	}
	return nil
}

// requireClassUnitMember admits a class-scope binding only for a member of the
// class's academic unit at the binding's start. Sharing the membership row
// keeps it from ending before the binding commits.
func requireClassUnitMember(ctx context.Context, tx *sqlxTxWrapper, candidate *model.RoleBinding) error {
	var member bool
	err := tx.Get(ctx, &member, `
		SELECT true
		FROM classes c
		JOIN programme_levels pl ON pl.id = c.programme_level_id
		JOIN programmes p ON p.id = pl.programme_id
		JOIN academic_unit_members m ON m.academic_unit_id = p.academic_unit_id
		WHERE c.id = ?
			AND m.user_id = ?
			AND m.archived_at IS NULL
			AND m.start_at <= ?
			AND (m.end_at IS NULL OR m.end_at > ?)
		LIMIT 1
		FOR SHARE OF m`,
		candidate.ScopeID,
		candidate.UserID.String(),
		candidate.StartsAt,
		candidate.StartsAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return store.NewErrConflict("role_binding", "role_bindings_class_scope_member", nil)
	}
	if err != nil {
		return fmt.Errorf("check class unit membership: %w", err)
	}
	return nil
}

func validateRoleBindingReferences(
	ctx context.Context,
	executor sqlxExecutor,
	binding *model.RoleBinding,
) error {
	checks := []struct {
		table, id, constraint string
	}{
		{"users", binding.UserID.String(), "role_bindings_user_id_fkey"},
		{"roles", binding.RoleID.String(), "role_bindings_role_id_fkey"},
	}
	if binding.OriginInvitationID.IsValid() {
		var originExists bool
		if err := executor.Get(
			ctx,
			&originExists,
			`SELECT EXISTS(SELECT 1 FROM invitations
			WHERE id = $1
				AND ((purpose = 'teacher_academic_unit' AND academic_unit_id = $4) OR
				(purpose IN ('academic_unit_role', 'institution_role') AND role_id = $2 AND scope_type = $3 AND scope_id = $4)))`,
			binding.OriginInvitationID.String(),
			binding.RoleID.String(),
			binding.ScopeType,
			binding.ScopeID,
		); err != nil {
			return fmt.Errorf("validate Role Binding Invitation origin: %w", err)
		}

		if !originExists {
			return store.NewErrReference("role_binding", "role_bindings_origin_invitation_id_fkey", sql.ErrNoRows)
		}
	}

	switch binding.ScopeType {
	case model.RoleScopeInstitution:
		checks = append(checks, struct{ table, id, constraint string }{
			"institutions",
			binding.ScopeID,
			"role_bindings_institution_scope_fkey",
		})
	case model.RoleScopeAcademicUnit:
		checks = append(checks, struct{ table, id, constraint string }{
			"academic_units",
			binding.ScopeID,
			"role_bindings_academic_unit_scope_fkey",
		})
	case model.RoleScopeClass:
		checks = append(checks, struct{ table, id, constraint string }{
			"classes",
			binding.ScopeID,
			"role_bindings_class_scope_fkey",
		})
	}

	for _, check := range checks {
		active, err := holdActiveRow(ctx, executor, check.table, check.id)
		if err != nil {
			return fmt.Errorf("validate role binding reference: %w", err)
		}
		if !active {
			return store.NewErrReference("role_binding", check.constraint, sql.ErrNoRows)
		}
	}

	return nil
}

func validateSystemAdministratorScope(
	ctx context.Context,
	executor sqlxExecutor,
	binding *model.RoleBinding,
) error {
	var roleName string
	if err := executor.Get(
		ctx,
		&roleName,
		`SELECT name FROM roles WHERE id = ? AND archived_at IS NULL`,
		binding.RoleID.String(),
	); err != nil {
		return translateError("role", binding.RoleID.String(), err)
	}
	if roleName == model.SystemAdministratorRoleName &&
		binding.ScopeType != model.RoleScopeInstitution {
		return store.NewErrConflict(
			"role_binding",
			"role_bindings_system_admin_institution_scope",
			nil,
		)
	}
	return nil
}

// Get returns the unarchived role binding with id, or a not-found error.
func (s SQLRoleBindingStore) Get(ctx context.Context, id model.RoleBindingID) (*model.RoleBinding, error) {

	query := s.bindingsQuery.Where(sq.Eq{
		"role_bindings.id":          id,
		"role_bindings.archived_at": nil,
	})
	row, readErr := getOneBuilder[roleBindingRow](ctx, s.GetMaster(), "role_binding", id.String(), query)
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// ListByUser returns every unarchived role binding of userID, ended or not,
// ordered by start.
func (s SQLRoleBindingStore) ListByUser(ctx context.Context, userID model.UserID) ([]*model.RoleBinding, error) {
	return s.selectBindings(ctx, s.bindingsQuery.
		Where(sq.Eq{"role_bindings.user_id": userID, "role_bindings.archived_at": nil}).
		OrderBy("role_bindings.start_at", "role_bindings.id"), "list role bindings by user")
}

// ListVisibleByUser returns the unarchived role bindings of userID whose scope
// lies within visibility: everything when InstitutionWide, otherwise bindings
// on the listed academic unit subtrees or classes.
func (s SQLRoleBindingStore) ListVisibleByUser(
	ctx context.Context,
	userID model.UserID,
	visibility store.UserVisibilityScope,
) ([]*model.RoleBinding, error) {
	if !userID.IsValid() ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) ||
		!validVisibilityIDs(visibility.ClassIDs) {
		return nil, store.NewErrInvalidInput("role_binding", "visibility", nil)
	}
	query := s.bindingsQuery.Where(sq.Eq{
		"role_bindings.user_id":     userID,
		"role_bindings.archived_at": nil,
	})
	if !visibility.InstitutionWide {
		units, unitArgs, predicate, predicateArgs := roleBindingVisibilityPredicate(visibility)
		if units != "" {
			query = query.Prefix("WITH RECURSIVE "+units, unitArgs...)
		}
		query = query.Where(predicate, predicateArgs...)
	}
	return s.selectBindings(ctx, query.OrderBy("role_bindings.start_at", "role_bindings.id"), "list visible role bindings by user")
}

// roleBindingVisibilityPredicate restricts role_bindings rows to the scopes a
// non-institution-wide visibility reaches: bindings on its academic unit
// subtrees, on its classes, and on classes inside those subtrees. units is the
// allowed_units CTE the predicate reads, empty with a predicate that matches
// nothing when the visibility lists no scope.
func roleBindingVisibilityPredicate(
	visibility store.UserVisibilityScope,
) (units string, unitArgs []any, predicate string, predicateArgs []any) {
	if len(visibility.AcademicUnitRootIDs) == 0 && len(visibility.ClassIDs) == 0 {
		return "", nil, "FALSE", nil
	}
	return `allowed_units AS (
		SELECT id FROM academic_units WHERE id = ANY(?)
		UNION ALL SELECT child.id FROM academic_units child
		JOIN allowed_units parent ON child.parent_id = parent.id
	)`, []any{pq.Array(idStrings(visibility.AcademicUnitRootIDs))}, `(
		(role_bindings.scope_type = 'academic_unit' AND role_bindings.scope_id IN (SELECT id FROM allowed_units))
		OR (role_bindings.scope_type = 'class' AND (
			role_bindings.scope_id = ANY(?) OR EXISTS (
				SELECT 1 FROM classes c
				JOIN programme_levels pl ON pl.id = c.programme_level_id
				JOIN programmes p ON p.id = pl.programme_id
				WHERE c.id = role_bindings.scope_id
					AND p.academic_unit_id IN (SELECT id FROM allowed_units)
			)
		))
	)`, []any{pq.Array(idStrings(visibility.ClassIDs))}
}

// ListVisibleSummariesByUsers returns, for each listed user with any, the
// current role bindings inside visibility, at most Limit each, with their
// role and scope display names and the count of further visible bindings.
func (s SQLRoleBindingStore) ListVisibleSummariesByUsers(
	ctx context.Context,
	options store.RoleBindingSummaryOptions,
) ([]store.UserRoleBindingSummary, error) {
	visibility := options.Visibility
	if !validSummaryUserIDs(options.UserIDs) ||
		options.Limit < 1 ||
		options.Limit > 10 ||
		visibility.ActiveAt.IsZero() ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) ||
		!validVisibilityIDs(visibility.ClassIDs) ||
		(options.ScopeType != "" || options.ScopeID != "") && (!options.ScopeType.IsValid() || !model.IsValidOpaqueID(options.ScopeID)) {
		return nil, store.NewErrInvalidInput("role_binding", "summary_options", nil)
	}

	if len(options.UserIDs) == 0 {
		return []store.UserRoleBindingSummary{}, nil
	}

	activeAt := model.TimeUTC(visibility.ActiveAt)
	units, unitArgs, predicate, predicateArgs := "", []any(nil), "TRUE", []any(nil)
	if !visibility.InstitutionWide {
		units, unitArgs, predicate, predicateArgs = roleBindingVisibilityPredicate(visibility)
	}

	prefix := "WITH RECURSIVE "
	if units != "" {
		prefix += units + ", "
	}

	args := append([]any(nil), unitArgs...)
	args = append(args, pq.Array(idStrings(options.UserIDs)), activeAt, activeAt)
	args = append(args, predicateArgs...)
	args = append(args, string(options.ScopeType), string(options.ScopeType), options.ScopeID, options.Limit)
	type summaryRow struct {
		UserID      string `db:"user_id"`
		RoleID      string `db:"role_id"`
		DisplayName string `db:"display_name"`
		ScopeType   string `db:"scope_type"`
		ScopeID     string `db:"scope_id"`
		ScopeName   string `db:"scope_name"`
		Total       int    `db:"total"`
	}
	rows, readErr := list[summaryRow](ctx, s.GetMaster(), "role_binding", "", prefix+`visible_bindings AS (
		SELECT role_bindings.user_id, role_bindings.role_id, roles.display_name,
			role_bindings.scope_type, role_bindings.scope_id,
			COALESCE(scope_institution.display_name, scope_unit.display_name, scope_class.display_name) AS scope_name,
			row_number() OVER (PARTITION BY role_bindings.user_id ORDER BY role_bindings.start_at, role_bindings.id) AS position,
			count(*) OVER (PARTITION BY role_bindings.user_id) AS total
		FROM role_bindings
		JOIN roles ON roles.id = role_bindings.role_id AND roles.archived_at IS NULL
		LEFT JOIN institutions scope_institution ON role_bindings.scope_type = 'institution'
			AND scope_institution.id = role_bindings.scope_id
			AND scope_institution.archived_at IS NULL
		LEFT JOIN academic_units scope_unit ON role_bindings.scope_type = 'academic_unit'
			AND scope_unit.id = role_bindings.scope_id
			AND scope_unit.archived_at IS NULL
		LEFT JOIN classes scope_class ON role_bindings.scope_type = 'class'
			AND scope_class.id = role_bindings.scope_id
			AND scope_class.archived_at IS NULL
		WHERE role_bindings.user_id = ANY(?)
			AND role_bindings.archived_at IS NULL
			AND role_bindings.start_at <= ?
			AND (role_bindings.end_at IS NULL OR role_bindings.end_at > ?)
			AND COALESCE(scope_institution.id, scope_unit.id, scope_class.id) IS NOT NULL
			AND `+predicate+`
		AND (?::text = '' OR (role_bindings.scope_type = ? AND role_bindings.scope_id = ?))
	)
	SELECT user_id, role_id, display_name, scope_type, scope_id, scope_name, total
	FROM visible_bindings WHERE position <= ? ORDER BY user_id, position`, args...)
	if readErr != nil {
		return nil, fmt.Errorf("list visible role binding summaries: %w", readErr)
	}

	summaries := []store.UserRoleBindingSummary{}
	for _, row := range rows {
		userID, err := model.ParseUserID(row.UserID)
		if err != nil {
			return nil, invalidPersistedState("role_binding", "user_id", err)
		}

		roleID, err := model.ParseRoleID(row.RoleID)
		if err != nil {
			return nil, invalidPersistedState("role_binding", "role_id", err)
		}

		scopeType := model.RoleScopeType(row.ScopeType)
		if !scopeType.IsValid() || !model.IsValidOpaqueID(row.ScopeID) {
			return nil, invalidPersistedState("role_binding", "scope", errors.New("invalid Role Binding scope"))
		}
		if len(summaries) == 0 || summaries[len(summaries)-1].UserID != userID {
			summaries = append(summaries, store.UserRoleBindingSummary{UserID: userID, More: max(row.Total-options.Limit, 0)})
		}

		last := &summaries[len(summaries)-1]
		last.Bindings = append(last.Bindings, store.RoleBindingSummary{
			RoleID:      roleID,
			DisplayName: row.DisplayName,
			ScopeType:   scopeType,
			ScopeID:     row.ScopeID,
			ScopeName:   row.ScopeName,
		})
	}

	return summaries, nil
}

func (s SQLRoleBindingStore) ListByScope(
	ctx context.Context,
	scopeType model.RoleScopeType,
	scopeID string,
) ([]*model.RoleBinding, error) {
	return s.selectBindings(ctx, s.bindingsQuery.
		Where(sq.Eq{
			"role_bindings.scope_type":  scopeType,
			"role_bindings.scope_id":    scopeID,
			"role_bindings.archived_at": nil,
		}).
		OrderBy("role_bindings.start_at", "role_bindings.id"), "list role bindings by scope")
}

// ListTeachersByClasses names, for each listed class with any, the first
// Limit distinct current holders of a teaching role bound at that class, and counts
// the rest, in one statement for the whole page.
func (s SQLRoleBindingStore) ListTeachersByClasses(
	ctx context.Context,
	options store.ClassTeacherOptions,
) ([]store.ClassTeachers, error) {
	if len(options.ClassIDs) > store.MaximumClassTeacherClasses ||
		!validVisibilityIDs(options.ClassIDs) ||
		options.Limit < 1 ||
		options.Limit > 10 ||
		options.ActiveAt.IsZero() {
		return nil, store.NewErrInvalidInput("role_binding", "class_teacher_options", nil)
	}
	if len(options.ClassIDs) == 0 {
		return []store.ClassTeachers{}, nil
	}

	activeAt := model.TimeUTC(options.ActiveAt)
	type teacherRow struct {
		ClassID string `db:"class_id"`
		UserID  string `db:"user_id"`
		Total   int    `db:"total"`
	}

	// One person holding two roles at a class is one teacher, so holders are
	// made distinct before they are ranked and counted.
	rows, readErr := list[teacherRow](ctx, s.GetMaster(), "role_binding", "", `
	WITH holders AS (
		SELECT DISTINCT role_bindings.scope_id AS class_id, role_bindings.user_id, users.sort_name
		FROM role_bindings
		JOIN roles ON roles.id = role_bindings.role_id AND roles.archived_at IS NULL
		JOIN users ON users.id = role_bindings.user_id AND users.archived_at IS NULL
		WHERE role_bindings.scope_type = 'class'
			AND roles.permissions && ?::text[]
			AND role_bindings.scope_id = ANY(?)
			AND role_bindings.archived_at IS NULL
			AND role_bindings.start_at <= ?
			AND (role_bindings.end_at IS NULL OR role_bindings.end_at > ?)
	), ranked AS (
		SELECT class_id, user_id,
			row_number() OVER (PARTITION BY class_id ORDER BY sort_name, user_id) AS position,
			count(*) OVER (PARTITION BY class_id) AS total
		FROM holders
	)
	SELECT class_id, user_id, total FROM ranked WHERE position <= ? ORDER BY class_id, position`, pq.Array([]string{
		string(model.ActionExamManage),
		string(model.ActionExamManageOverride),
		string(model.ActionSubmissionReview),
		string(model.ActionSubmissionReviewOverride),
	}), pq.Array(idStrings(options.ClassIDs)), activeAt, activeAt, options.Limit)
	if readErr != nil {
		return nil, fmt.Errorf("list class teachers: %w", readErr)
	}

	result := []store.ClassTeachers{}
	for _, row := range rows {
		classID, err := model.ParseClassID(row.ClassID)
		if err != nil {
			return nil, invalidPersistedState("role_binding", "scope_id", err)
		}
		userID, err := model.ParseUserID(row.UserID)
		if err != nil {
			return nil, invalidPersistedState("role_binding", "user_id", err)
		}
		if len(result) == 0 || result[len(result)-1].ClassID != classID {
			result = append(result, store.ClassTeachers{ClassID: classID, More: max(row.Total-options.Limit, 0)})
		}
		last := &result[len(result)-1]
		last.UserIDs = append(last.UserIDs, userID)
	}
	return result, nil
}

// maximumHolderCountRoles bounds the roles one CountHoldersByRoles reads: one
// page of the role collection.
const maximumHolderCountRoles = 200

// currentRoleBindingScopePredicate keeps role_bindings rows whose scope is an
// unarchived institution, academic unit or class, as a current binding's
// scope must be.
const currentRoleBindingScopePredicate = `(
	(role_bindings.scope_type = 'institution' AND EXISTS (
		SELECT 1 FROM institutions scope_institution
		WHERE scope_institution.id = role_bindings.scope_id AND scope_institution.archived_at IS NULL))
	OR (role_bindings.scope_type = 'academic_unit' AND EXISTS (
		SELECT 1 FROM academic_units scope_unit
		WHERE scope_unit.id = role_bindings.scope_id AND scope_unit.archived_at IS NULL))
	OR (role_bindings.scope_type = 'class' AND EXISTS (
		SELECT 1 FROM classes scope_class
		WHERE scope_class.id = role_bindings.scope_id AND scope_class.archived_at IS NULL))
)`

// validRoleBindingRoleVisibility reports whether a role read names canonical
// roles, carries its instant, and bounds its visibility as ListVisibleByUser
// does.
func validRoleBindingRoleVisibility(roleIDs []model.RoleID, visibility store.UserVisibilityScope) bool {
	return validVisibilityIDs(roleIDs) &&
		!visibility.ActiveAt.IsZero() &&
		validVisibilityIDs(visibility.AcademicUnitRootIDs) &&
		validVisibilityIDs(visibility.ClassIDs)
}

// validRoleBindingRoleListOptions reports whether a role listing names one to
// MaximumRoleBindingListRoles roles, a coherent keyset, and a probe size.
func validRoleBindingRoleListOptions(options store.RoleBindingRoleListOptions) bool {
	return len(options.RoleIDs) > 0 &&
		len(options.RoleIDs) <= store.MaximumRoleBindingListRoles &&
		validRoleBindingRoleVisibility(options.RoleIDs, options.Visibility) &&
		options.BeforeCreatedAt.IsZero() == options.BeforeID.IsZero() &&
		(options.BeforeID.IsZero() || options.BeforeID.IsValid()) &&
		options.Limit >= 1 && options.Limit <= 201
}

// currentRoleBindingsByRoles selects columns from the bindings of roleIDs
// current at the visibility's instant, with an unarchived role and scope,
// whose scope lies within the visibility. The listing and its count share it,
// so a total always counts the listed rows.
func (s SQLRoleBindingStore) currentRoleBindingsByRoles(
	columns []string,
	roleIDs []model.RoleID,
	visibility store.UserVisibilityScope,
) sq.SelectBuilder {
	activeAt := model.TimeUTC(visibility.ActiveAt)
	query := s.getQueryBuilder().Select(columns...).From("role_bindings").
		Join("roles ON roles.id = role_bindings.role_id AND roles.archived_at IS NULL").
		Where("role_bindings.role_id = ANY(?)", pq.Array(idStrings(roleIDs))).
		Where(sq.Eq{"role_bindings.archived_at": nil}).
		Where(sq.LtOrEq{"role_bindings.start_at": activeAt}).
		Where(sq.Or{sq.Eq{"role_bindings.end_at": nil}, sq.Gt{"role_bindings.end_at": activeAt}}).
		Where(currentRoleBindingScopePredicate)
	if !visibility.InstitutionWide {
		units, unitArgs, predicate, predicateArgs := roleBindingVisibilityPredicate(visibility)
		if units != "" {
			query = query.Prefix("WITH RECURSIVE "+units, unitArgs...)
		}
		query = query.Where(predicate, predicateArgs...)
	}
	return query
}

// ListCurrentByRoles returns one page, newest first by creation then ID, of
// the visible current bindings of the listed roles.
func (s SQLRoleBindingStore) ListCurrentByRoles(
	ctx context.Context,
	options store.RoleBindingRoleListOptions,
) ([]*model.RoleBinding, error) {
	if !validRoleBindingRoleListOptions(options) {
		return nil, store.NewErrInvalidInput("role_binding", "role_list_options", nil)
	}
	query := s.currentRoleBindingsByRoles(roleBindingSliceColumns(), options.RoleIDs, options.Visibility)
	order := keysetOrder{
		first: "role_bindings.created_at", second: "role_bindings.id", descending: true,
	}
	if !options.BeforeID.IsZero() {
		query = query.Where(order.predicate(),
			model.TimeUTC(options.BeforeCreatedAt), options.BeforeID.String())
	}
	return s.selectBindings(ctx, query.
		OrderBy(order.orderColumns()...).
		Limit(uint64(options.Limit)), "list current role bindings by roles") //nolint:gosec // G115: validRoleBindingRoleListOptions bounds Limit to 1..201.
}

// CountCurrentByRoles counts the bindings ListCurrentByRoles pages, without
// its keyset or limit, reading at most one row past maximum.
func (s SQLRoleBindingStore) CountCurrentByRoles(
	ctx context.Context,
	options store.RoleBindingRoleListOptions,
	maximum int,
) (int, error) {
	if !store.ValidCountMaximum(maximum) {
		return 0, store.NewErrInvalidInput("role_binding", "count_maximum", maximum)
	}
	if !validRoleBindingRoleListOptions(options) {
		return 0, store.NewErrInvalidInput("role_binding", "role_list_options", nil)
	}
	query := s.currentRoleBindingsByRoles([]string{"role_bindings.id"}, options.RoleIDs, options.Visibility)
	return countBounded(ctx, s.GetMaster(), query, maximum, "current role bindings by roles")
}

// CountHoldersByRoles counts, per listed role, the visible current bindings,
// their distinct users and their distinct scopes. Each role reads at most
// maximum bindings, so one page of roles bounds the statement's work.
func (s SQLRoleBindingStore) CountHoldersByRoles(
	ctx context.Context,
	options store.RoleHolderCountOptions,
) ([]store.RoleHolderCount, error) {
	if len(options.RoleIDs) > maximumHolderCountRoles ||
		!validRoleBindingRoleVisibility(options.RoleIDs, options.Visibility) ||
		!store.ValidCountMaximum(options.Maximum) {
		return nil, store.NewErrInvalidInput("role_binding", "holder_count_options", nil)
	}
	if len(options.RoleIDs) == 0 {
		return []store.RoleHolderCount{}, nil
	}

	bindings := s.currentRoleBindingsByRoles(
		[]string{"role_bindings.user_id", "role_bindings.scope_type", "role_bindings.scope_id"},
		options.RoleIDs,
		options.Visibility,
	).Where("role_bindings.role_id = requested.role_id").Limit(uint64(options.Maximum)) //nolint:gosec // G115: Maximum is 1..MaximumListCount.
	counted, countedArgs, err := bindings.PlaceholderFormat(sq.Question).ToSql()
	if err != nil {
		return nil, fmt.Errorf("build role holder count: %w", err)
	}

	type holderRow struct {
		RoleID   string `db:"role_id"`
		Bindings int    `db:"bindings"`
		Users    int    `db:"users"`
		Scopes   int    `db:"scopes"`
	}

	args := append([]any{pq.Array(idStrings(options.RoleIDs))}, countedArgs...)
	rows, readErr := list[holderRow](ctx, s.GetMaster(), "role_binding", "", `SELECT requested.role_id,
			count(*) AS bindings,
			count(DISTINCT counted.user_id) AS users,
			count(DISTINCT (counted.scope_type, counted.scope_id)) AS scopes
		FROM (SELECT DISTINCT role_id FROM unnest(?::text[]) AS listed(role_id)) requested
		CROSS JOIN LATERAL (`+counted+`) counted
		GROUP BY requested.role_id
		ORDER BY requested.role_id`, args...)
	if readErr != nil {
		return nil, fmt.Errorf("count role holders: %w", readErr)
	}

	counts := make([]store.RoleHolderCount, 0, len(rows))
	for _, row := range rows {
		roleID, err := model.ParseRoleID(row.RoleID)
		if err != nil {
			return nil, invalidPersistedState("role_binding", "role_id", err)
		}
		counts = append(counts, store.RoleHolderCount{RoleID: roleID, Bindings: row.Bindings, Users: row.Users, Scopes: row.Scopes})
	}
	return counts, nil
}

// ListCurrentGrants filters before paging. The same SQL statement reads
// the database clock and the grant rows, independent of the calling node.
func (s SQLRoleBindingStore) ListCurrentGrants(
	ctx context.Context,
	userID model.UserID,
	options store.RoleGrantQuery,
) ([]*model.RoleBinding, error) {
	if !userID.IsValid() || len(options.Actions) == 0 || (options.AfterID != "" && !options.AfterID.IsValid()) {
		return nil, store.NewErrInvalidInput("role_binding", "grant_query", nil)
	}
	query := s.bindingsQuery.
		Join("roles r ON r.id = role_bindings.role_id AND r.archived_at IS NULL").
		CrossJoin("(SELECT "+sqlClockNow+" AS at) decision", s.GetMaster().clock().offsetMicroseconds()).
		Where(sq.Eq{"role_bindings.user_id": userID, "role_bindings.archived_at": nil}).
		Where("role_bindings.start_at <= decision.at AND (role_bindings.end_at IS NULL OR role_bindings.end_at > decision.at)").
		Where("r.permissions && ?::text[]", pq.Array(options.Actions)).
		OrderBy("role_bindings.id").Limit(store.RoleGrantPageSize)
	if options.AfterID != "" {
		query = query.Where(sq.Gt{"role_bindings.id": options.AfterID.String()})
	}
	return s.selectBindings(ctx, query, "list current role grants")
}

// ListActiveByUser returns the unarchived role bindings of userID active at at.
func (s SQLRoleBindingStore) ListActiveByUser(ctx context.Context, userID model.UserID, at time.Time) ([]*model.RoleBinding, error) {
	at = model.TimeUTC(at)
	return s.selectBindings(
		ctx,
		s.bindingsQuery.
			Where(sq.Eq{"role_bindings.user_id": userID, "role_bindings.archived_at": nil}).
			Where(sq.LtOrEq{"role_bindings.start_at": at}).
			Where(sq.Or{sq.Eq{"role_bindings.end_at": nil}, sq.Gt{"role_bindings.end_at": at}}).
			OrderBy("role_bindings.scope_type", "role_bindings.scope_id", "role_bindings.id"),
		"list active role bindings by user",
	)
}

func (s SQLRoleBindingStore) selectBindings(
	ctx context.Context,
	query sq.SelectBuilder,
	operation string,
) ([]*model.RoleBinding, error) {
	rows, err := listBuilder[roleBindingRow](ctx, s.GetMaster(), "role_binding", "", query)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	bindings := make([]*model.RoleBinding, 0, len(rows))
	for _, row := range rows {
		binding, err := row.model()
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, binding)
	}
	return bindings, nil
}

func (s SQLRoleBindingStore) End(
	ctx context.Context,
	input *store.RoleBindingEnd,
) (*model.RoleBinding, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		input.EndAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() ||
		!validAccessDeploymentCapabilities(input.Capabilities) {
		return nil, store.NewErrInvalidInput("role_binding", "end", nil)
	}

	execute := func(ctx context.Context, tx *sqlxTxWrapper) (*roleBindingMutationResult, error) {
		current, err := getRoleBindingInTransaction(ctx, tx, input.ID.String())
		if err != nil {
			return nil, err
		}

		if err = lockSystemAdministratorAuthenticationPaths(ctx, tx); err != nil {
			return nil, err
		}
		if input.Notice != nil {
			if err = lockPreparedMailRecipient(
				ctx,
				tx,
				"role_binding",
				current.UserID,
				input.Recipient,
				input.Notice,
			); err != nil {
				return nil, err
			}

		}
		endAt := model.TimeUTC(input.EndAt)
		if input.Immediate {
			var currentEnd sql.NullTime
			if err = tx.Get(ctx, &currentEnd, `SELECT end_at FROM role_bindings
				WHERE id = ? AND archived_at IS NULL FOR UPDATE`, input.ID.String()); err != nil {
				return nil, translateError("role_binding", input.ID.String(), err)
			}
			current.EndsAt = OptionalTimeFromNullTime(currentEnd)
			endAt, err = databaseWallTime(ctx, tx)
			if err != nil {
				return nil, err
			}
		}

		if current.CanceledBeforeStart() || (current.EndsAt.Valid && !current.EndsAt.Time.After(endAt)) {
			if input.Command == nil {
				return nil, store.NewErrConflict("role_binding", "end_at", nil)
			}

			if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt,
				commandAudit{result: map[string]any{"role_binding_id": current.ID.String(), "no_op": true}, operation: "administrative no-op"},
			); err != nil {
				return nil, err
			}

			return &roleBindingMutationResult{Value: current, NoOp: true}, nil
		}

		payloadKeyID := ""
		if input.Notice != nil {
			allowedEnded := model.MailTemplateAuthorizationScopedRoleEnded
			if current.ScopeType == model.RoleScopeInstitution {
				allowedEnded = model.MailTemplateAuthorizationInstitutionRoleEnded
			}

			payloadKeyID, err = validateRelationshipTransitionMail(
				"role_binding",
				input.Notice,
				current.UserID,
				model.TimeUTC(input.EndAt),
				allowedEnded,
			)
			if err != nil {
				return nil, err
			}

			if payloadKeyID != "" {
				if err = requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
					return nil, err
				}
			}
		}

		ended, err := endRoleBinding(ctx, tx, input.ID.String(), endAt, input.Capabilities)
		if err != nil {
			return nil, err
		}
		if err = insertRoleBindingChangedEvent(ctx, tx, ended, input.ActorUserID, true, endAt); err != nil {
			return nil, err
		}

		if input.Notice != nil {
			if err = insertRecoveryMail(ctx, tx, input.Notice.Occurrence, input.Notice.Delivery, input.Notice.Job, payloadKeyID); err != nil {
				return nil, fmt.Errorf("insert Role Binding ended mail: %w", err)
			}
		}

		encoded, appErr := model.EncodeAuditData(ended.Auditable())
		if appErr != nil {
			return nil, appErr
		}

		if _, err := completeAuditEvent(
			ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt,
		); err != nil {
			return nil, fmt.Errorf("complete role binding end audit: %w", err)
		}

		return &roleBindingMutationResult{Value: ended}, nil
	}
	command := input.Command
	if command != nil {
		withLock := *command
		withLock.LockAdministratorAuthenticationPaths = true
		command = &withLock
	}
	return s.runRoleBindingMutation(
		ctx,
		"audited role binding end",
		command,
		input.AuditEventID,
		input.AuditAt,
		func(replayed, noOp bool) { input.Replayed, input.NoOp = replayed, noOp },
		execute,
	)
}

func (s SQLRoleBindingStore) runRoleBindingMutation(
	ctx context.Context,
	operation string,
	command *store.CommandIdempotency,
	auditID model.AuditEventID,
	auditAt time.Time,
	setOutput func(bool, bool),
	execute func(context.Context, *sqlxTxWrapper) (*roleBindingMutationResult, error),
) (*model.RoleBinding, error) {
	if command == nil {
		result, err := runSQLTransaction(ctx, s.GetMaster().Begin, operation, execute)
		if err != nil {
			return nil, err
		}

		setOutput(false, result.NoOp)
		return result.Value, nil
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, "idempotent "+operation, idempotentMutation[*roleBindingMutationResult]{
		command:      command,
		auditEventID: auditID,
		execute:      execute,
		encode:       encodeRoleBindingMutationOutcome,
		decode:       decodeRoleBindingMutationOutcome,
		onboardingOutcome: func(value *roleBindingMutationResult) (onboardingImportCommandResult, error) {
			return administrativeOnboardingOutcome(value.Value.ID.String(), value.NoOp)
		},
		hydrateReplay: func(ctx context.Context, tx *sqlxTxWrapper, value *roleBindingMutationResult) (*roleBindingMutationResult, error) {
			hydrated, hydrateErr := getRoleBindingInTransaction(ctx, tx, value.Value.ID.String())
			if hydrateErr != nil {
				return nil, hydrateErr
			}

			value.Value = hydrated
			return value, nil
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, value *roleBindingMutationResult, original string) error {
			return completeCommandAudit(ctx, tx, auditID, auditAt,
				administrativeReplayAudit("role_binding_id", value.Value.ID.String(), value.NoOp, original),
			)
		},
	})
	if err != nil {
		return nil, err
	}

	setOutput(result.Replayed, result.Value.NoOp)
	return result.Value.Value, nil
}

func findExactRoleBinding(ctx context.Context, tx sqlxExecutor, candidate *model.RoleBinding) (*model.RoleBinding, error) {
	var endAt any
	if candidate.EndsAt.Valid {
		endAt = candidate.EndsAt.Time
	}

	var row roleBindingRow
	err := tx.Get(
		ctx,
		&row,
		`SELECT id, created_at, updated_at, archived_at, user_id, role_id, origin_invitation_id,
			origin_academic_unit_member_id, scope_type, scope_id, start_at, end_at, granted_by_user_id, granted_via
		FROM role_bindings
		WHERE user_id = ?
			AND role_id = ?
			AND scope_type = ?
			AND scope_id = ?
			AND start_at = ?
			AND end_at IS NOT DISTINCT FROM ?
			AND archived_at IS NULL
		ORDER BY id
		LIMIT 1`,
		candidate.UserID.String(),
		candidate.RoleID.String(),
		candidate.ScopeType,
		candidate.ScopeID,
		candidate.StartsAt,
		endAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find exact role binding: %w", err)
	}

	return row.model()
}

func encodeRoleBindingMutationOutcome(value *roleBindingMutationResult) ([]byte, error) {
	if value == nil || value.Value == nil || !value.Value.ID.IsValid() {
		return nil, store.NewErrInvalidInput("role_binding", "command_outcome", nil)
	}
	return encodeOutcome(roleBindingCommandOutcome{ID: value.Value.ID.String(), NoOp: value.NoOp})
}
func decodeRoleBindingMutationOutcome(data []byte) (*roleBindingMutationResult, error) {
	var outcome roleBindingCommandOutcome
	if err := decodeOutcome(data, &outcome); err != nil {
		return nil, err
	}
	id, err := model.ParseRoleBindingID(outcome.ID)
	if err != nil {
		return nil, invalidPersistedState("command_outcome", "role_binding_id", err)
	}
	return &roleBindingMutationResult{Value: &model.RoleBinding{ID: id}, NoOp: outcome.NoOp}, nil
}

func getRoleBindingInTransaction(ctx context.Context, tx sqlxExecutor, id string) (*model.RoleBinding, error) {
	row, err := getOne[roleBindingRow](ctx, tx, "role_binding", id,
		`SELECT id, created_at, updated_at, archived_at, user_id, role_id, origin_invitation_id,
			origin_academic_unit_member_id, scope_type, scope_id, start_at, end_at, granted_by_user_id, granted_via
		FROM role_bindings
		WHERE id = ?
			AND archived_at IS NULL`,
		id,
	)
	if err != nil {
		return nil, err
	}
	return row.model()
}

func endRoleBinding(
	ctx context.Context,
	tx *sqlxTxWrapper,
	id string,
	endAt time.Time,
	capabilities store.AccessDeploymentCapabilities,
) (*model.RoleBinding, error) {
	at := model.TimeUTC(endAt)
	if err := lockSystemAdministratorAuthenticationPaths(ctx, tx); err != nil {
		return nil, err
	}
	var current struct {
		roleBindingRow
		RoleName string `db:"role_name"`
	}
	if err := tx.Get(ctx, &current, `
		SELECT rb.id, rb.created_at, rb.updated_at, rb.archived_at, rb.user_id,
		       rb.role_id, rb.scope_type, rb.scope_id, rb.start_at, rb.end_at,
		       rb.origin_invitation_id, rb.origin_academic_unit_member_id, rb.granted_by_user_id, rb.granted_via,
		       r.name AS role_name
		  FROM role_bindings rb
		  JOIN roles r ON r.id = rb.role_id AND r.archived_at IS NULL
		 WHERE rb.id = $1 AND rb.archived_at IS NULL
		   AND (rb.end_at IS NULL OR (rb.end_at > $2 AND rb.end_at > rb.start_at))
		 FOR UPDATE OF rb`, id, at); err != nil {
		return nil, translateError("role_binding", id, err)
	}
	effectiveEnd := at
	if !current.StartAt.Before(at) {
		databaseNow, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if databaseNow.After(current.StartAt) {
			return nil, store.NewErrConflict("role_binding", "end_at", nil)
		}
		effectiveEnd = current.StartAt
	}
	if current.RoleName == model.SystemAdministratorRoleName {
		policy, err := getAccessPolicy(ctx, tx, "FOR SHARE")
		if err != nil {
			return nil, err
		}
		remaining, err := hasUsableSystemAdministratorAuthenticationPath(
			ctx,
			tx,
			policy.Settings(),
			capabilities,
			at,
			systemAdministratorAuthenticationPathScope{ExcludedRoleBindingID: current.ID},
		)
		if err != nil {
			return nil, err
		}
		if !remaining {
			return nil, store.NewErrConflict(
				"role_binding",
				"role_bindings_last_system_admin",
				nil,
			)
		}
	}

	var row roleBindingRow
	if err := tx.Get(ctx, &row, `
		UPDATE role_bindings
		   SET updated_at = GREATEST(updated_at, $1), end_at = $2
         WHERE id = $3
		RETURNING id, created_at, updated_at, archived_at, user_id, role_id, origin_invitation_id, origin_academic_unit_member_id,
		          scope_type, scope_id, start_at, end_at, granted_by_user_id, granted_via`, at, effectiveEnd, id); err != nil {
		return nil, translateError("role_binding", id, err)
	}
	return row.model()
}

func newRoleBindingRow(binding *model.RoleBinding) roleBindingRow {
	return roleBindingRow{
		ID:                         binding.ID.String(),
		CreatedAt:                  UTCTime(binding.CreatedAt),
		UpdatedAt:                  UTCTime(binding.UpdatedAt),
		ArchivedAt:                 NullTimeFromOptional(binding.ArchivedAt),
		UserID:                     binding.UserID.String(),
		RoleID:                     binding.RoleID.String(),
		OriginInvitationID:         nullableID(binding.OriginInvitationID.String()),
		OriginAcademicUnitMemberID: nullableID(binding.OriginAcademicUnitMemberID.String()),
		ScopeType:                  binding.ScopeType,
		ScopeID:                    binding.ScopeID,
		StartAt:                    UTCTime(binding.StartsAt),
		EndAt:                      NullTimeFromOptional(binding.EndsAt),
		GrantedByUserID:            nullableID(binding.GrantedByUserID.String()),
		GrantedVia:                 string(binding.GrantedVia),
	}
}

func (row roleBindingRow) model() (*model.RoleBinding, error) {
	id, err := parsePersistedID("role_binding", "id", row.ID, model.ParseRoleBindingID)
	if err != nil {
		return nil, err
	}

	userID, err := parsePersistedID("role_binding", "user_id", row.UserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	roleID, err := parsePersistedID("role_binding", "role_id", row.RoleID, model.ParseRoleID)
	if err != nil {
		return nil, err
	}
	if err := validatePersistedScopeID("role_binding", row.ScopeType, row.ScopeID); err != nil {
		return nil, err
	}

	value := &model.RoleBinding{
		ID:                         id,
		CreatedAt:                  row.CreatedAt.UTC(),
		UpdatedAt:                  row.UpdatedAt.UTC(),
		ArchivedAt:                 OptionalTimeFromNullTime(row.ArchivedAt),
		UserID:                     userID,
		RoleID:                     roleID,
		OriginInvitationID:         model.InvitationID(row.OriginInvitationID.String),
		OriginAcademicUnitMemberID: model.AcademicUnitMemberID(row.OriginAcademicUnitMemberID.String),
		ScopeType:                  row.ScopeType,
		ScopeID:                    row.ScopeID,
		StartsAt:                   row.StartAt.UTC(),
		EndsAt:                     OptionalTimeFromNullTime(row.EndAt),
		GrantedByUserID:            model.UserID(row.GrantedByUserID.String),
		GrantedVia:                 model.RoleBindingGrantedVia(row.GrantedVia),
	}
	if err := validatePersistedModel("role_binding", value); err != nil {
		return nil, err
	}

	return value, nil
}

func validatePersistedScopeID(entity string, scopeType model.RoleScopeType, raw string) error {
	var err error
	switch scopeType {
	case model.RoleScopeInstitution:
		_, err = model.ParseInstitutionID(raw)
	case model.RoleScopeAcademicUnit:
		_, err = model.ParseAcademicUnitID(raw)
	case model.RoleScopeClass:
		_, err = model.ParseClassID(raw)
	default:
		return nil
	}
	if err != nil {
		return invalidPersistedState(entity, "scope_id", err)
	}
	return nil
}

var _ store.RoleBindingStore = (*SQLRoleBindingStore)(nil)

// insertRoleBindingChangedEvent records a binding created or ended, and by
// whom, so its user can be told when someone else did it.
func insertRoleBindingChangedEvent(
	ctx context.Context,
	tx *sqlxTxWrapper,
	binding *model.RoleBinding,
	actor model.UserID,
	ended bool,
	at time.Time,
) error {
	return insertDomainEventAt(ctx, tx, model.DomainEventTopicRoleBindingChanged, at, model.RoleBindingChanged{
		BindingID: binding.ID, UserID: binding.UserID, RoleID: binding.RoleID, Ended: ended, ActorUserID: actor,
	})
}
