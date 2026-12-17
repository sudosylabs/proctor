// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const onboardingImportRetention = 7 * 24 * time.Hour

type onboardingImportRow struct {
	ID                        string         `db:"id"`
	Mode                      string         `db:"mode"`
	State                     string         `db:"state"`
	ScopeType                 string         `db:"scope_type"`
	ScopeID                   string         `db:"scope_id"`
	RoleID                    sql.NullString `db:"role_id"`
	SourcePeriodID            sql.NullString `db:"source_period_id"`
	SourceClassID             sql.NullString `db:"source_class_id"`
	DestinationPeriodID       sql.NullString `db:"destination_period_id"`
	DestinationClassID        sql.NullString `db:"destination_class_id"`
	SourcePeriodRevision      int64          `db:"source_period_revision"`
	SourceClassRevision       int64          `db:"source_class_revision"`
	DestinationPeriodRevision int64          `db:"destination_period_revision"`
	DestinationClassRevision  int64          `db:"destination_class_revision"`
	EffectiveAt               sql.NullTime   `db:"effective_at"`
	ActorUserID               string         `db:"actor_user_id"`
	Principal                 []byte         `db:"principal"`
	PreviewDigest             string         `db:"preview_digest"`
	IgnoredHeaders            pq.StringArray `db:"ignored_headers"`
	TotalRows                 int            `db:"total_rows"`
	ValidRows                 int            `db:"valid_rows"`
	InvalidRows               int            `db:"invalid_rows"`
	SucceededRows             int            `db:"succeeded_rows"`
	NoOpRows                  int            `db:"no_op_rows"`
	FailedRows                int            `db:"failed_rows"`
	SkippedRows               int            `db:"skipped_rows"`
	ToProcessRows             int            `db:"to_process_rows"`
	ProcessedRows             int            `db:"processed_rows"`
	CommitPolicy              sql.NullString `db:"commit_policy"`
	CommitExpectedRevision    sql.NullInt64  `db:"commit_expected_revision"`
	CommitAt                  sql.NullTime   `db:"commit_at"`
	CommitKey                 []byte         `db:"commit_key_digest"`
	ParseJobID                string         `db:"parse_job_id"`
	ExecutionJobID            sql.NullString `db:"execution_job_id"`
	FailureCode               string         `db:"failure_code"`
	FileName                  sql.NullString `db:"file_name"`
	Filter                    []byte         `db:"filter"`
	PreviewExpiresAt          sql.NullTime   `db:"preview_expires_at"`
	CreatedAt                 time.Time      `db:"created_at"`
	UpdatedAt                 time.Time      `db:"updated_at"`
	ExpiresAt                 time.Time      `db:"expires_at"`
	FinishedAt                sql.NullTime   `db:"finished_at"`
	Revision                  int64          `db:"revision"`
}

const onboardingImportColumns = `id, mode, state, scope_type, scope_id, role_id, source_period_id,
		source_class_id, destination_period_id, destination_class_id, source_period_revision,
		source_class_revision, destination_period_revision, destination_class_revision,
		effective_at, actor_user_id, principal, preview_digest, ignored_headers, total_rows,
		valid_rows, invalid_rows, succeeded_rows, no_op_rows, failed_rows, skipped_rows,
		to_process_rows, processed_rows, commit_policy, commit_expected_revision, commit_at, commit_key_digest, parse_job_id,
		execution_job_id, failure_code, file_name, filter, preview_expires_at, created_at, updated_at,
		expires_at, finished_at, revision`

type onboardingImportDetailRow struct {
	ImportID                        string                          `db:"import_id"`
	RowNumber                       int                             `db:"row_number"`
	Reference                       string                          `db:"reference"`
	Operation                       string                          `db:"operation"`
	ScopeType                       model.RoleScopeType             `db:"scope_type"`
	ScopeID                         string                          `db:"scope_id"`
	TargetRevision                  int64                           `db:"target_revision"`
	RoleID                          sql.NullString                  `db:"role_id"`
	RoleRevision                    int64                           `db:"role_revision"`
	Email                           string                          `db:"target_email"`
	UserID                          sql.NullString                  `db:"user_id"`
	RelationshipID                  sql.NullString                  `db:"relationship_ref"`
	RelationshipRevision            int64                           `db:"relationship_revision"`
	DestinationRelationshipID       sql.NullString                  `db:"destination_relationship_ref"`
	DestinationRelationshipRevision int64                           `db:"destination_relationship_revision"`
	AffiliationKind                 string                          `db:"affiliation_kind"`
	Username                        string                          `db:"suggested_username"`
	DisplayName                     string                          `db:"suggested_display_name"`
	FirstName                       string                          `db:"suggested_first_name"`
	LastName                        string                          `db:"suggested_last_name"`
	Locale                          string                          `db:"suggested_locale"`
	Timezone                        string                          `db:"suggested_timezone"`
	StartsAt                        sql.NullTime                    `db:"intended_start_at"`
	EndsAt                          sql.NullTime                    `db:"intended_end_at"`
	PreviewStatus                   model.OnboardingImportRowStatus `db:"preview_status"`
	PreviewCode                     string                          `db:"preview_code"`
	Status                          model.OnboardingImportRowStatus `db:"status"`
	PublicCode                      string                          `db:"public_code"`
	InvitationID                    sql.NullString                  `db:"invitation_id"`
	ResourceID                      sql.NullString                  `db:"result_ref"`
	UpdatedAt                       time.Time                       `db:"updated_at"`
}

const onboardingImportDetailColumns = `import_id, row_number, reference, operation, scope_type,
		scope_id, target_revision, role_id, role_revision, target_email, user_id, relationship_ref,
		relationship_revision, destination_relationship_ref, destination_relationship_revision,
		affiliation_kind, suggested_username, suggested_display_name, suggested_first_name,
		suggested_last_name, suggested_locale, suggested_timezone, intended_start_at,
		intended_end_at, preview_status, preview_code, status, public_code, invitation_id,
		result_ref, updated_at`

func (s SQLInvitationStore) CreateOnboardingImport(
	ctx context.Context,
	input *store.OnboardingImportCreation,
) (*store.OnboardingImport, error) {
	if input == nil ||
		input.Import == nil ||
		input.ParseJob == nil ||
		input.Import.State != model.OnboardingImportParsing ||
		input.Import.ParseJobID != input.ParseJob.ID ||
		input.ParseJob.Type != onboardingImportPreviewJobType(input.Import.Mode) ||
		!input.AuditEventID.IsValid() ||
		!validOnboardingImportSourceAudit(input.Import.Mode, input.AuditEventID, input.SourceAuditEventID) ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("onboarding_import", "creation", nil)
	}

	if err := validateOnboardingImport(input.Import); err != nil {
		return nil, err
	}

	principal, err := json.Marshal(input.Import.Principal)
	if err != nil || len(principal) > store.CommandOutcomeMaxBytes {
		return nil, store.NewErrInvalidInput("onboarding_import", "principal", err)
	}

	value := *input.Import
	var effectiveAt any
	if !value.EffectiveAt.IsZero() {
		effectiveAt = value.EffectiveAt
	}
	filter, err := encodeAcademicAdministrationFilter(value.Filter)
	if err != nil {
		return nil, err
	}

	auditData, err := model.EncodeAuditData(map[string]any{
		"onboarding_import_id": value.ID.String(),
		"mode":                 value.Mode,
		"scope_type":           value.ScopeType,
		"scope_id":             value.ScopeID,
		"parse_job_id":         value.ParseJobID.String(),
		"state":                value.State,
	})
	if err != nil {
		return nil, err
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "onboarding import creation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.OnboardingImport, error) {
		if value.Mode != model.OnboardingImportStudentProgression && value.Mode != model.OnboardingImportAcademicAdministrationFilter {
			if err := guardStorageUpload(ctx, tx); err != nil {
				return nil, err
			}
			upload := store.OnboardingUpload{ID: value.ID, ParseJobID: value.ParseJobID}
			if err := consumeOnboardingUpload(ctx, tx, upload); err != nil {
				return nil, err
			}
		}
		if err := requireOnboardingImportValueAuthority(ctx, tx, &value); err != nil {
			return nil, err
		}
		if err := validateStudentProgressionTargets(ctx, tx, &value); err != nil {
			return nil, err
		}
		if _, err := insertQueuedJob(ctx, tx, input.ParseJob, false); err != nil {
			return nil, translateError("job", input.ParseJob.ID.String(), err)
		}

		_, err := tx.Exec(
			ctx,
			`INSERT INTO onboarding_imports (`+onboardingImportColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '{}', 0, 0, 0, 0, 0, 0, 0, 0, 0,
				NULL, NULL, NULL, NULL, ?, NULL, '', ?, ?, NULL, ?, ?, ?, NULL, 1)`,
			value.ID.String(),
			string(value.Mode),
			string(value.State),
			string(value.ScopeType),
			value.ScopeID,
			nullableID(value.RoleID.String()),
			nullableID(value.SourcePeriodID.String()),
			nullableID(value.SourceClassID.String()),
			nullableID(value.DestinationPeriodID.String()),
			nullableID(value.DestinationClassID.String()),
			value.SourcePeriodRevision,
			value.SourceClassRevision,
			value.DestinationPeriodRevision,
			value.DestinationClassRevision,
			effectiveAt,
			value.ActorUserID.String(),
			principal,
			"",
			value.ParseJobID.String(),
			sql.NullString{String: value.FileName, Valid: value.FileName != ""},
			filter,
			value.CreatedAt,
			value.UpdatedAt,
			value.ExpiresAt,
		)
		if err != nil {
			return nil, translateError("onboarding_import", value.ID.String(), err)
		}
		if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", auditData, input.AuditAt); err != nil {
			return nil, fmt.Errorf("complete onboarding import creation audit: %w", err)
		}

		if input.SourceAuditEventID != "" {
			sourceData, encodeErr := model.EncodeAuditData(map[string]any{
				"onboarding_import_id": value.ID.String(),
				"mode":                 value.Mode,
				"scope_type":           model.RoleScopeClass,
				"scope_id":             value.SourceClassID.String(),
				"parse_job_id":         value.ParseJobID.String(),
				"state":                value.State,
			})
			if encodeErr != nil {
				return nil, encodeErr
			}
			if _, err = completeAuditEvent(ctx, tx, input.SourceAuditEventID, model.AuditStatusSuccess, "", sourceData, input.AuditAt); err != nil {
				return nil, fmt.Errorf("complete source onboarding import creation audit: %w", err)
			}
		}

		return &value, nil
	})
}

func validateOnboardingImport(value *store.OnboardingImport) error {
	if !value.ID.IsValid() || !value.ActorUserID.IsValid() || value.Principal.Validate() != nil ||
		!value.ParseJobID.IsValid() || value.CreatedAt.IsZero() || !value.UpdatedAt.Equal(value.CreatedAt) || value.Revision != 1 {
		return store.NewErrInvalidInput("onboarding_import", "creation", nil)
	}
	if err := model.ValidateOnboardingImportScope(value.Mode, value.ScopeType, value.ScopeID); err != nil {
		return store.NewErrInvalidInput("onboarding_import", "scope", nil).Wrap(err)
	}
	if !value.ExpiresAt.Equal(value.CreatedAt.Add(onboardingImportRetention)) {
		return store.NewErrInvalidInput("onboarding_import", "expires_at", nil)
	}
	if value.Mode == model.OnboardingImportTeacherAcademicUnit && !value.RoleID.IsValid() ||
		value.Mode != model.OnboardingImportTeacherAcademicUnit && !value.RoleID.IsZero() {
		return store.NewErrInvalidInput("onboarding_import", "role_id", nil)
	}
	if !validOnboardingImportProgressionPackage(value) {
		return store.NewErrInvalidInput("onboarding_import", "progression", nil)
	}
	if value.FileName != "" && (value.Mode == model.OnboardingImportStudentProgression || !model.ValidOnboardingImportFileName(value.FileName)) {
		return store.NewErrInvalidInput("onboarding_import", "file_name", nil)
	}
	if !validOnboardingImportFilterPackage(value) {
		return store.NewErrInvalidInput("onboarding_import", "filter", nil)
	}
	return nil
}

// onboardingImportPreviewJobType is the job type that turns an import of the
// mode into its preview: the progression preview, the filter resolution, or
// the CSV parse.
func onboardingImportPreviewJobType(mode model.OnboardingImportMode) model.JobType {
	switch mode {
	case model.OnboardingImportStudentProgression:
		return model.JobTypeStudentProgressionPreview
	case model.OnboardingImportAcademicAdministrationFilter:
		return model.JobTypeAcademicAdministrationPreviewResolve
	default:
		return model.JobTypeOnboardingImportParse
	}
}

// validOnboardingImportFilterPackage reports whether exactly the academic
// administration filter mode carries a filter, no file name and no ready
// deadline at creation.
func validOnboardingImportFilterPackage(value *store.OnboardingImport) bool {
	if value.Mode != model.OnboardingImportAcademicAdministrationFilter {
		return value.Filter == nil && !value.PreviewExpiresAt.Valid
	}
	return value.FileName == "" && !value.PreviewExpiresAt.Valid && validAcademicAdministrationFilter(value.ScopeType, value.Filter)
}

func validOnboardingImportProgressionPackage(value *store.OnboardingImport) bool {
	if value.Mode == model.OnboardingImportStudentProgression {
		return validStudentProgressionImport(value)
	}
	return value.SourcePeriodID.IsZero() &&
		value.SourceClassID.IsZero() &&
		value.DestinationPeriodID.IsZero() &&
		value.DestinationClassID.IsZero() &&
		value.SourcePeriodRevision == 0 &&
		value.SourceClassRevision == 0 &&
		value.DestinationPeriodRevision == 0 &&
		value.DestinationClassRevision == 0 &&
		value.EffectiveAt.IsZero()
}

func validStudentProgressionImport(value *store.OnboardingImport) bool {
	return value.SourcePeriodID.IsValid() &&
		value.SourceClassID.IsValid() &&
		value.DestinationPeriodID.IsValid() &&
		value.DestinationClassID.IsValid() &&
		value.SourceClassID != value.DestinationClassID &&
		value.ScopeType == model.RoleScopeClass &&
		value.ScopeID == value.DestinationClassID.String() &&
		value.SourcePeriodRevision > 0 &&
		value.SourceClassRevision > 0 &&
		value.DestinationPeriodRevision > 0 &&
		value.DestinationClassRevision > 0 &&
		!value.EffectiveAt.IsZero()
}

func (s SQLInvitationStore) GetOnboardingImport(ctx context.Context, id model.OnboardingImportID) (*store.OnboardingImport, error) {
	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	row, readErr := getOne[onboardingImportRow](
		ctx, s.GetMaster(), "onboarding_import", id.String(),
		`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ? AND expires_at > ?`,
		id.String(), at,
	)
	if readErr != nil {
		return nil, readErr
	}
	return row.value()
}

// ListOnboardingImports returns one keyset page of unexpired imports, newest
// first. Its scope predicate must match the single-import onboarding_batch.view
// decision.
func (s SQLInvitationStore) ListOnboardingImports(
	ctx context.Context,
	options store.OnboardingImportListOptions,
) ([]*store.OnboardingImport, error) {
	visibility := options.Visibility
	states := make([]string, 0, len(options.States))
	for _, state := range options.States {
		states = append(states, string(state))
	}

	if options.Limit < 1 ||
		options.Limit > store.OnboardingImportListMaximum ||
		len(states) > 8 ||
		!validOnboardingImportVisibility(visibility) ||
		(options.BeforeID.IsValid() != !options.BeforeCreatedAt.IsZero()) ||
		(!options.BeforeID.IsZero() && !options.BeforeID.IsValid()) {
		return nil, store.NewErrInvalidInput("onboarding_import", "list_options", nil)
	}

	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	conditions := []string{"oi.mode NOT IN ('student_progression', 'academic_administration_filter')", "oi.expires_at > ?"}
	args := []any{at}
	if !visibility.InstitutionWide {
		condition, scopeArgs := onboardingImportScopeCondition(visibility)
		conditions = append(conditions, condition)
		args = append(args, scopeArgs...)
	}

	if len(states) > 0 {
		conditions = append(conditions, "oi.state = ANY(?)")
		args = append(args, pq.Array(states))
	}

	order := keysetOrder{first: "oi.created_at", second: "oi.id", descending: !options.Ascending}
	var cursor *keysetCursor
	if options.BeforeID.IsValid() {
		cursor = &keysetCursor{model.TimeUTC(options.BeforeCreatedAt), options.BeforeID.String()}
	}
	query, args := order.appendPage(`SELECT `+onboardingImportColumns+` FROM onboarding_imports oi WHERE `+
		strings.Join(conditions, " AND "), args, cursor, options.Limit)
	rows, err := list[onboardingImportRow](ctx, s.GetMaster(), "onboarding_import", "", query, args...)
	if err != nil {
		return nil, fmt.Errorf("list onboarding imports: %w", err)
	}

	values := make([]*store.OnboardingImport, 0, len(rows))
	for _, row := range rows {
		value, err := row.value()
		if err != nil {
			return nil, err
		}

		values = append(values, value)
	}

	return values, nil
}

// onboardingImportScopeCondition limits imports (aliased oi) to the
// academic unit subtrees and classes of a scoped visibility. An
// institution-wide visibility needs no condition.
func onboardingImportScopeCondition(visibility store.OnboardingImportVisibilityScope) (string, []any) {
	args := []any{}
	parts := []string{}
	if len(visibility.AcademicUnitRootIDs) > 0 {
		parts = append(parts, `(
				oi.scope_type IN ('academic_unit', 'class')
				AND EXISTS (
					WITH RECURSIVE descendants AS (
						SELECT id
						FROM academic_units
						WHERE id = ANY(?)
						UNION ALL
						SELECT child.id
						FROM academic_units child
						JOIN descendants parent ON child.parent_id = parent.id
					)
					SELECT 1
					FROM descendants d
					WHERE (oi.scope_type = 'academic_unit' AND d.id = oi.scope_id)
						OR (
							oi.scope_type = 'class'
							AND d.id = (
								SELECT p.academic_unit_id
								FROM classes c
								JOIN programme_levels pl ON pl.id = c.programme_level_id
								JOIN programmes p ON p.id = pl.programme_id
								WHERE c.id = oi.scope_id
							)
						)
				)
			)`)
		args = append(args, pq.Array(idStrings(visibility.AcademicUnitRootIDs)))
	}

	if len(visibility.ClassIDs) > 0 {
		parts = append(parts, `(oi.scope_type = 'class' AND oi.scope_id = ANY(?))`)
		args = append(args, pq.Array(idStrings(visibility.ClassIDs)))
	}

	return "(" + strings.Join(parts, " OR ") + ")", args
}

// validOnboardingImportVisibility reports whether a scope is bounded, well
// formed and not empty.
func validOnboardingImportVisibility(visibility store.OnboardingImportVisibilityScope) bool {
	return (visibility.InstitutionWide || len(visibility.AcademicUnitRootIDs) > 0 || len(visibility.ClassIDs) > 0) &&
		validVisibilityIDs(visibility.AcademicUnitRootIDs) &&
		validVisibilityIDs(visibility.ClassIDs)
}

// CountOpenOnboardingImports counts unexpired, non-terminal administrative
// imports within the visibility, never a filter preview, reading at most one row past maximum. The
// expiry test matches GetOnboardingImport, so a counted import can be read.
func (s SQLInvitationStore) CountOpenOnboardingImports(
	ctx context.Context,
	visibility store.OnboardingImportVisibilityScope,
	maximum int,
) (int, error) {
	if !store.ValidCountMaximum(maximum) ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) ||
		!validVisibilityIDs(visibility.ClassIDs) {
		return 0, store.NewErrInvalidInput("onboarding_import", "count", nil)
	}

	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return 0, err
	}
	conditions := []string{
		`mode NOT IN ('student_progression', 'academic_administration_filter')`,
		`state IN ('uploading', 'parsing', 'preview_ready', 'executing')`,
		`expires_at > ?`,
	}
	args := []any{at}
	if !visibility.InstitutionWide {
		parts := []string{"FALSE"}
		if len(visibility.AcademicUnitRootIDs) > 0 {
			parts = append(parts, `(
					scope_type = 'academic_unit'
					AND EXISTS (
						WITH RECURSIVE descendants AS (
							SELECT id
							FROM academic_units
							WHERE id = ANY(?)
							UNION ALL
							SELECT child.id
							FROM academic_units child
							JOIN descendants parent ON child.parent_id = parent.id
						)
						SELECT 1
						FROM descendants
						WHERE id = scope_id
					)
				)`, `(
						scope_type = 'class'
						AND EXISTS (
							WITH RECURSIVE descendants AS (
								SELECT id
								FROM academic_units
								WHERE id = ANY(?)
								UNION ALL
								SELECT child.id
								FROM academic_units child
								JOIN descendants parent ON child.parent_id = parent.id
							)
							SELECT 1
							FROM classes c
							JOIN programme_levels pl ON pl.id = c.programme_level_id
							JOIN programmes p ON p.id = pl.programme_id
							WHERE c.id = scope_id
								AND p.academic_unit_id IN (SELECT id FROM descendants)
						)
					)`)
			roots := pq.Array(idStrings(visibility.AcademicUnitRootIDs))
			args = append(args, roots, roots)
		}

		if len(visibility.ClassIDs) > 0 {
			parts = append(parts, `(scope_type = 'class' AND scope_id = ANY(?))`)
			args = append(args, pq.Array(idStrings(visibility.ClassIDs)))
		}

		conditions = append(conditions, "("+strings.Join(parts, " OR ")+")")
	}

	return countBoundedSQL(
		ctx,
		s.GetMaster(),
		`SELECT 1 FROM onboarding_imports WHERE `+strings.Join(conditions, " AND "),
		args,
		maximum,
		"onboarding imports",
	)
}

func (s SQLInvitationStore) ListStudentProgressionRoster(
	ctx context.Context,
	input store.StudentProgressionRosterQuery,
) ([]store.StudentProgressionMember, error) {
	if !input.ClassID.IsValid() || !input.DestinationPeriodID.IsValid() || input.RosterAt.IsZero() || input.EffectiveAt.IsZero() ||
		input.Limit < 1 || input.Limit > store.OnboardingImportMaximumRows+1 {
		return nil, store.NewErrInvalidInput("student_progression", "roster", nil)
	}
	type rosterRow struct {
		classMemberRow
		UserActive          bool           `db:"user_active"`
		OpenStudent         bool           `db:"open_student"`
		DestinationID       sql.NullString `db:"destination_id"`
		DestinationClassID  sql.NullString `db:"destination_class_id"`
		DestinationRevision sql.NullInt64  `db:"destination_revision"`
	}
	effectiveAt := model.TimeUTC(input.EffectiveAt)
	rows, err := list[rosterRow](ctx, s.GetMaster(), "student_progression", input.ClassID.String(),
		`SELECT source.*, (u.disabled_at IS NULL AND u.archived_at IS NULL) AS user_active,
			EXISTS (SELECT 1 FROM affiliations a WHERE a.user_id=source.user_id AND a.kind='student'
				AND a.archived_at IS NULL AND a.start_at <= ? AND a.end_at IS NULL) AS open_student,
			dest.id AS destination_id, dest.class_id AS destination_class_id, dest.revision AS destination_revision
		FROM (
			SELECT `+strings.Join(classMemberColumns(), ",")+` FROM class_members
			WHERE class_id=? AND archived_at IS NULL AND start_at<=? AND (end_at IS NULL OR end_at>?)
			ORDER BY user_id, id LIMIT ?
		) source
		JOIN users u ON u.id=source.user_id
		LEFT JOIN LATERAL (
			SELECT id, class_id, revision FROM class_members
			WHERE user_id=source.user_id AND academic_period_id=? AND archived_at IS NULL
				AND start_at<=? AND (end_at IS NULL OR end_at>?)
			ORDER BY id LIMIT 1
		) dest ON true
		ORDER BY source.user_id, source.id`, effectiveAt, input.ClassID.String(), input.RosterAt, input.RosterAt,
		input.Limit, input.DestinationPeriodID.String(), effectiveAt, effectiveAt)
	if err != nil {
		return nil, fmt.Errorf("list bounded student progression roster: %w", err)
	}
	members := make([]store.StudentProgressionMember, 0, len(rows))
	for _, row := range rows {
		member, err := row.model()
		if err != nil {
			return nil, err
		}
		members = append(members, store.StudentProgressionMember{
			Member: member, UserActive: row.UserActive, OpenStudentAffiliation: row.OpenStudent,
			DestinationID: model.ClassMemberID(row.DestinationID.String), DestinationClassID: model.ClassID(row.DestinationClassID.String),
			DestinationRevision: row.DestinationRevision.Int64,
		})
	}
	return members, nil
}

func (row onboardingImportRow) value() (*store.OnboardingImport, error) {
	var principal model.Principal
	if err := json.Unmarshal(row.Principal, &principal); err != nil || principal.Validate() != nil {
		return nil, fmt.Errorf("decode onboarding import principal: %w", err)
	}

	value := &store.OnboardingImport{
		ID:             model.OnboardingImportID(row.ID),
		Mode:           model.OnboardingImportMode(row.Mode),
		State:          model.OnboardingImportState(row.State),
		ScopeType:      model.RoleScopeType(row.ScopeType),
		ScopeID:        row.ScopeID,
		ActorUserID:    model.UserID(row.ActorUserID),
		Principal:      principal,
		PreviewDigest:  row.PreviewDigest,
		IgnoredHeaders: append([]string(nil), row.IgnoredHeaders...),
		TotalRows:      row.TotalRows,
		ValidRows:      row.ValidRows,
		InvalidRows:    row.InvalidRows,
		SucceededRows:  row.SucceededRows,
		NoOpRows:       row.NoOpRows,
		FailedRows:     row.FailedRows,
		SkippedRows:    row.SkippedRows,
		ToProcessRows:  row.ToProcessRows,
		ProcessedRows:  row.ProcessedRows,
		ParseJobID:     model.JobID(row.ParseJobID),
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
		ExpiresAt:      row.ExpiresAt,
		Revision:       row.Revision,
		FailureCode:    row.FailureCode,
	}
	if row.RoleID.Valid {
		value.RoleID = model.RoleID(row.RoleID.String)
	}
	if row.SourcePeriodID.Valid {
		value.SourcePeriodID = model.AcademicPeriodID(row.SourcePeriodID.String)
	}
	if row.SourceClassID.Valid {
		value.SourceClassID = model.ClassID(row.SourceClassID.String)
	}
	if row.DestinationPeriodID.Valid {
		value.DestinationPeriodID = model.AcademicPeriodID(row.DestinationPeriodID.String)
	}
	if row.DestinationClassID.Valid {
		value.DestinationClassID = model.ClassID(row.DestinationClassID.String)
	}

	value.SourcePeriodRevision, value.SourceClassRevision = row.SourcePeriodRevision, row.SourceClassRevision
	value.DestinationPeriodRevision, value.DestinationClassRevision = row.DestinationPeriodRevision, row.DestinationClassRevision
	if row.EffectiveAt.Valid {
		value.EffectiveAt = row.EffectiveAt.Time
	}
	if row.CommitPolicy.Valid {
		value.CommitPolicy = model.OnboardingImportCommitPolicy(row.CommitPolicy.String)
	}
	if row.ExecutionJobID.Valid {
		value.ExecutionJobID = model.JobID(row.ExecutionJobID.String)
	}
	if row.FileName.Valid {
		value.FileName = row.FileName.String
	}
	if row.Filter != nil {
		filter, err := decodeAcademicAdministrationFilter(model.RoleScopeType(row.ScopeType), row.Filter)
		if err != nil {
			return nil, err
		}
		value.Filter = filter
	}
	value.PreviewExpiresAt = OptionalTimeFromNullTime(row.PreviewExpiresAt)
	value.CommittedAt = OptionalTimeFromNullTime(row.CommitAt)
	value.FinishedAt = OptionalTimeFromNullTime(row.FinishedAt)

	return value, nil
}

func (s SQLInvitationStore) CompleteOnboardingImportPreview(
	ctx context.Context,
	input *store.OnboardingImportPreviewCompletion,
) (*store.OnboardingImport, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		input.ExpectedRevision < 1 ||
		len(input.Digest) != sha256.Size*2 ||
		input.At.IsZero() {
		return nil, store.NewErrInvalidInput("onboarding_import", "preview", nil)
	}

	if len(input.Rows) > store.OnboardingImportMaximumRows {
		return nil, store.NewErrInvalidInput("onboarding_import", "rows", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "complete onboarding import preview", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.OnboardingImport, error) {
		var projected onboardingImportRow
		if err := tx.Get(
			ctx,
			&projected,
			`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ?`,
			input.ID.String(),
		); err != nil {
			return nil, translateError("onboarding_import", input.ID.String(), err)
		}

		projectedValue, err := projected.value()
		if err != nil {
			return nil, err
		}
		if err = requireOnboardingImportValueAuthority(ctx, tx, projectedValue); err != nil {
			return nil, err
		}
		if err = validateStudentProgressionTargets(ctx, tx, projectedValue); err != nil {
			return nil, err
		}

		var current onboardingImportRow
		if err = tx.Get(
			ctx,
			&current,
			`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ? FOR UPDATE`,
			input.ID.String(),
		); err != nil {
			return nil, translateError("onboarding_import", input.ID.String(), err)
		}

		if current.State != string(model.OnboardingImportParsing) || current.Revision != input.ExpectedRevision {
			return nil, store.NewErrConflict("onboarding_import", "preview_changed", nil)
		}
		if projectedValue.Mode == model.OnboardingImportAcademicAdministrationFilter &&
			!validAcademicAdministrationFilterRows(projectedValue, input.Rows) {
			return nil, store.NewErrInvalidInput("academic_administration_preview_row", "preview", nil)
		}

		valid, invalid := 0, 0
		for index := range input.Rows {
			row := input.Rows[index]
			if row.ImportID != input.ID ||
				row.RowNumber != index+1 ||
				row.Reference == "" ||
				!row.PreviewStatus.IsValid() ||
				(row.PreviewStatus == model.OnboardingImportRowValid && row.TargetRevision < 1) ||
				row.TargetRevision < 0 {
				return nil, store.NewErrInvalidInput("onboarding_import_row", "preview", nil)
			}

			if current.Mode == string(model.OnboardingImportStudentProgression) &&
				(!row.UserID.IsValid() ||
					!model.IsValidOpaqueID(row.RelationshipID) ||
					row.RelationshipRevision < 1 ||
					row.ScopeType != model.RoleScopeClass ||
					row.ScopeID != current.DestinationClassID.String ||
					(row.Operation != "class.enroll" && row.Operation != "class.transfer") ||
					(model.IsValidOpaqueID(row.DestinationRelationshipID) != (row.DestinationRelationshipRevision > 0))) {
				return nil, store.NewErrInvalidInput("student_progression_row", "preview", nil)
			}

			status := row.PreviewStatus
			if status == model.OnboardingImportRowValid {
				valid++
			} else {
				invalid++
			}

			if _, err := tx.Exec(
				ctx,
				`INSERT INTO onboarding_import_rows (`+onboardingImportDetailColumns+`)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
					?, ?, ?, NULL, NULL, ?)`,
				input.ID.String(),
				row.RowNumber,
				row.Reference,
				row.Operation,
				string(row.ScopeType),
				row.ScopeID,
				row.TargetRevision,
				nullableID(row.RoleID.String()),
				row.RoleRevision,
				row.Email,
				nullableID(row.UserID.String()),
				nullableID(row.RelationshipID),
				row.RelationshipRevision,
				nullableID(row.DestinationRelationshipID),
				row.DestinationRelationshipRevision,
				string(row.AffiliationKind),
				row.Username,
				row.DisplayName,
				row.FirstName,
				row.LastName,
				row.Locale,
				row.Timezone,
				NullTimeFromOptional(row.StartsAt),
				NullTimeFromOptional(row.EndsAt),
				string(row.PreviewStatus),
				row.PreviewCode,
				string(status),
				"",
				input.At,
			); err != nil {
				return nil, translateError("onboarding_import_row", fmt.Sprintf("%s/%d", input.ID, row.RowNumber), err)
			}
		}

		updatedAt := input.At
		var previewExpiresAt *time.Time
		if current.Mode == string(model.OnboardingImportAcademicAdministrationFilter) {
			at, clockErr := databaseWallTime(ctx, tx)
			if clockErr != nil {
				return nil, clockErr
			}
			updatedAt = latestTime(current.UpdatedAt, at)
			previewExpiresAt = new(at.Add(store.AcademicAdministrationPreviewLifetime))
		}
		var updated onboardingImportRow
		if err := tx.Get(
			ctx,
			&updated,
			`UPDATE onboarding_imports
			SET state = 'preview_ready', preview_digest = ?, ignored_headers = ?, total_rows = ?,
				valid_rows = ?, invalid_rows = ?, updated_at = ?, revision = revision+1,
				preview_expires_at = ?
			WHERE id = ?
				AND revision = ?
			RETURNING `+onboardingImportColumns,
			input.Digest,
			pq.Array(append([]string{}, input.IgnoredHeaders...)),
			len(input.Rows),
			valid,
			invalid,
			updatedAt,
			previewExpiresAt,
			input.ID.String(),
			input.ExpectedRevision,
		); err != nil {
			return nil, translateError("onboarding_import", input.ID.String(), err)
		}

		return updated.value()
	})
}

func (s SQLInvitationStore) CommitOnboardingImport(
	ctx context.Context,
	input *store.OnboardingImportCommit,
) (*store.OnboardingImport, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		!input.ActorUserID.IsValid() ||
		input.Principal.Validate() != nil ||
		input.Principal.UserID != input.ActorUserID ||
		input.ExpectedRevision < 1 ||
		len(input.PreviewDigest) != sha256.Size*2 ||
		!input.Policy.IsValid() ||
		input.IdempotencyKey == ([sha256.Size]byte{}) ||
		input.ExecutionJob == nil ||
		input.ExecutionJob.Type != model.JobTypeOnboardingImportExecute ||
		input.At.IsZero() ||
		!input.AuditEventID.IsValid() ||
		(input.SourceAuditEventID != "" && !input.SourceAuditEventID.IsValid()) ||
		input.SourceAuditEventID == input.AuditEventID ||
		input.AuditAt.IsZero() ||
		(input.BatchAuditEvent != nil &&
			(!input.BatchAuditEvent.ID.IsZero() || input.BatchAuditEvent.Status != model.AuditStatusAttempt)) {
		return nil, store.NewErrInvalidInput("onboarding_import", "commit", nil)
	}

	principal, err := json.Marshal(input.Principal)
	if err != nil || len(principal) > store.CommandOutcomeMaxBytes {
		return nil, store.NewErrInvalidInput("onboarding_import", "principal", err)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "commit onboarding import", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.OnboardingImport, error) {
		var current onboardingImportRow
		if err := tx.Get(
			ctx,
			&current,
			`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ?`,
			input.ID.String(),
		); err != nil {
			return nil, translateError("onboarding_import", input.ID.String(), err)
		}

		value, err := current.value()
		if err != nil {
			return nil, err
		}

		authorizationValue := *value
		authorizationValue.Principal = input.Principal
		if err = requireOnboardingImportValueAuthority(ctx, tx, &authorizationValue); err != nil {
			return nil, err
		}
		if err = validateStudentProgressionTargets(ctx, tx, value); err != nil {
			return nil, err
		}
		if !validOnboardingImportSourceAudit(value.Mode, input.AuditEventID, input.SourceAuditEventID) ||
			(value.Mode == model.OnboardingImportAcademicAdministrationFilter) != (input.BatchAuditEvent != nil) {
			return nil, store.NewErrInvalidInput("onboarding_import", "commit_audit", nil)
		}

		if err = tx.Get(
			ctx,
			&current,
			`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ? FOR UPDATE`,
			input.ID.String(),
		); err != nil {
			return nil, translateError("onboarding_import", input.ID.String(), err)
		}

		if current.ExecutionJobID.Valid {
			if current.ActorUserID == input.ActorUserID.String() &&
				current.PreviewDigest == input.PreviewDigest &&
				current.CommitPolicy.String == string(input.Policy) &&
				bytes.Equal(current.CommitKey, input.IdempotencyKey[:]) &&
				current.CommitExpectedRevision.Valid &&
				current.CommitExpectedRevision.Int64 == input.ExpectedRevision &&
				current.State != string(model.OnboardingImportPreviewReady) {
				noOpRows, countErr := countOnboardingImportNoChangeRows(ctx, tx, input.ID)
				if countErr != nil {
					return nil, countErr
				}

				committed, snapshotErr := onboardingImportCommittedSnapshot(current, noOpRows)
				if snapshotErr != nil {
					return nil, snapshotErr
				}

				auditData, encodeErr := onboardingImportAuditData(committed)
				if encodeErr != nil {
					return nil, encodeErr
				}

				if _, completeErr := completeAuditEvent(
					ctx,
					tx,
					input.AuditEventID,
					model.AuditStatusSuccess,
					"",
					auditData,
					input.AuditAt,
				); completeErr != nil {
					return nil, fmt.Errorf("complete onboarding import commit replay audit: %w", completeErr)
				}

				if completeErr := recordOnboardingImportSourceAudit(ctx, tx, committed, input.SourceAuditEventID, input.AuditAt); completeErr != nil {
					return nil, completeErr
				}

				return committed.value()
			}

			return nil, store.NewErrConflict("onboarding_import", "commit_changed", nil)
		}

		if current.State != string(model.OnboardingImportPreviewReady) ||
			current.Revision != input.ExpectedRevision ||
			current.PreviewDigest != input.PreviewDigest {
			return nil, store.NewErrConflict("onboarding_import", "preview_changed", nil)
		}

		if current.ActorUserID != input.ActorUserID.String() {
			return nil, store.NewErrConflict("onboarding_import", "actor_changed", nil)
		}
		if input.Policy == model.OnboardingImportRequireAllValid && current.InvalidRows != 0 {
			return nil, store.NewErrConflict("onboarding_import", "invalid_rows", nil)
		}
		filterMode := current.Mode == string(model.OnboardingImportAcademicAdministrationFilter)
		commitAt := input.At
		if filterMode {
			at, clockErr := databaseWallTime(ctx, tx)
			if clockErr != nil {
				return nil, clockErr
			}
			if !current.PreviewExpiresAt.Valid || !at.Before(current.PreviewExpiresAt.Time) {
				return nil, store.NewErrConflict("onboarding_import", "preview_expired", nil)
			}
			commitAt = latestTime(current.UpdatedAt, at)
		}
		if _, insertErr := insertQueuedJob(ctx, tx, input.ExecutionJob, false); insertErr != nil {
			return nil, translateError("job", input.ExecutionJob.ID.String(), insertErr)
		}

		// A filter preview row whose change already holds is recorded as a
		// no-op rather than executed; every other row not admitted to
		// execution is skipped.
		if _, execErr := tx.Exec(
			ctx,
			`UPDATE onboarding_import_rows
			SET status = CASE
					WHEN preview_status = 'valid' THEN 'pending'
					WHEN ? AND preview_code = ? THEN 'no_op'
					ELSE 'skipped'
				END,
				updated_at = ?
			WHERE import_id = ?`,
			filterMode,
			store.AcademicAdministrationPreviewNoChange,
			commitAt,
			input.ID.String(),
		); execErr != nil {
			return nil, execErr
		}

		noOpRows, err := countOnboardingImportNoChangeRows(ctx, tx, input.ID)
		if err != nil {
			return nil, err
		}

		var updated onboardingImportRow
		if getErr := tx.Get(
			ctx,
			&updated,
			`UPDATE onboarding_imports
			SET state = 'executing', principal = ?, commit_policy = ?, commit_expected_revision = ?,
				commit_at = ?, commit_key_digest = ?, execution_job_id = ?,
				no_op_rows = ?, skipped_rows = invalid_rows - ?,
				to_process_rows = (SELECT count(*) FROM onboarding_import_rows WHERE import_id = onboarding_imports.id AND status = 'pending'),
				processed_rows = 0, updated_at = ?, revision = revision+1
			WHERE id = ?
			RETURNING `+onboardingImportColumns,
			principal,
			string(input.Policy),
			input.ExpectedRevision,
			commitAt,
			input.IdempotencyKey[:],
			input.ExecutionJob.ID.String(),
			noOpRows,
			noOpRows,
			commitAt,
			input.ID.String(),
		); getErr != nil {
			return nil, translateError("onboarding_import", input.ID.String(), getErr)
		}

		auditData, err := onboardingImportAuditData(updated)
		if err != nil {
			return nil, err
		}
		if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", auditData, input.AuditAt); err != nil {
			return nil, fmt.Errorf("complete onboarding import commit audit: %w", err)
		}
		if input.BatchAuditEvent != nil {
			batchAudit, insertErr := insertAuditEventAt(ctx, tx, input.BatchAuditEvent, input.AuditAt)
			if insertErr != nil {
				return nil, insertErr
			}
			if _, err = completeAuditEvent(ctx, tx, batchAudit.ID, model.AuditStatusSuccess, "", auditData, input.AuditAt); err != nil {
				return nil, fmt.Errorf("complete academic administration preview batch audit: %w", err)
			}
		}
		if err = recordOnboardingImportSourceAudit(ctx, tx, updated, input.SourceAuditEventID, input.AuditAt); err != nil {
			return nil, err
		}

		return updated.value()
	})
}

func (s SQLInvitationStore) ListOnboardingImportRows(
	ctx context.Context,
	id model.OnboardingImportID,
	after, limit int,
) (*store.OnboardingImportPage, error) {
	if !id.IsValid() || after < 0 || limit < 1 || limit > store.OnboardingImportPageSize {
		return nil, store.NewErrInvalidInput("onboarding_import", "rows", nil)
	}
	order := keysetOrder{first: "row_number"}
	cursor := keysetCursor{after}
	query, args := order.appendPage(`SELECT `+onboardingImportDetailColumns+` FROM onboarding_import_rows WHERE import_id = ?`,
		[]any{id.String()}, &cursor, lookaheadLimit(limit))
	rows, err := list[onboardingImportDetailRow](ctx, s.GetMaster(), "onboarding_import", id.String(), query, args...)
	if err != nil {
		return nil, err
	}
	rows, more := trimLookahead(rows, limit)
	page := &store.OnboardingImportPage{Rows: make([]store.OnboardingImportRow, 0, len(rows)), More: more}
	for _, row := range rows {
		page.Rows = append(page.Rows, row.value())
	}
	return page, nil
}

func (row onboardingImportDetailRow) value() store.OnboardingImportRow {
	value := store.OnboardingImportRow{
		ImportID:                        model.OnboardingImportID(row.ImportID),
		RowNumber:                       row.RowNumber,
		Reference:                       row.Reference,
		Operation:                       row.Operation,
		ScopeType:                       row.ScopeType,
		ScopeID:                         row.ScopeID,
		TargetRevision:                  row.TargetRevision,
		RoleRevision:                    row.RoleRevision,
		Email:                           row.Email,
		AffiliationKind:                 model.AffiliationKind(row.AffiliationKind),
		RelationshipRevision:            row.RelationshipRevision,
		DestinationRelationshipRevision: row.DestinationRelationshipRevision,
		Username:                        row.Username,
		DisplayName:                     row.DisplayName,
		FirstName:                       row.FirstName,
		LastName:                        row.LastName,
		Locale:                          row.Locale,
		Timezone:                        row.Timezone,
		StartsAt:                        OptionalTimeFromNullTime(row.StartsAt),
		EndsAt:                          OptionalTimeFromNullTime(row.EndsAt),
		PreviewStatus:                   row.PreviewStatus,
		PreviewCode:                     row.PreviewCode,
		Status:                          row.Status,
		PublicCode:                      row.PublicCode,
		UpdatedAt:                       row.UpdatedAt,
	}
	if row.RoleID.Valid {
		value.RoleID = model.RoleID(row.RoleID.String)
	}
	if row.UserID.Valid {
		value.UserID = model.UserID(row.UserID.String)
	}
	if row.RelationshipID.Valid {
		value.RelationshipID = row.RelationshipID.String
	}
	if row.DestinationRelationshipID.Valid {
		value.DestinationRelationshipID = row.DestinationRelationshipID.String
	}
	if row.InvitationID.Valid {
		value.InvitationID = model.InvitationID(row.InvitationID.String)
	}
	if row.ResourceID.Valid {
		value.ResourceID = row.ResourceID.String
	}

	return value
}

func (s SQLInvitationStore) CompleteOnboardingImportRow(
	ctx context.Context,
	input *store.OnboardingImportRowCompletion,
) (*store.OnboardingImport, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		input.RowNumber < 1 ||
		input.At.IsZero() ||
		(input.Status != model.OnboardingImportRowSucceeded &&
			input.Status != model.OnboardingImportRowNoOp &&
			input.Status != model.OnboardingImportRowFailed) ||
		((input.Status == model.OnboardingImportRowFailed) != (input.PublicCode != "")) ||
		(input.Status == model.OnboardingImportRowSucceeded && !input.InvitationID.IsValid() && !model.IsValidOpaqueID(input.ResourceID)) {
		return nil, store.NewErrInvalidInput("onboarding_import_row", "completion", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "complete onboarding import row", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.OnboardingImport, error) {
		var aggregate onboardingImportRow
		if err := tx.Get(ctx, &aggregate, `SELECT `+onboardingImportColumns+`
			FROM onboarding_imports
			WHERE id = ?
			FOR UPDATE`, input.ID.String()); err != nil {
			return nil, translateError("onboarding_import", input.ID.String(), err)
		}

		var currentStatus model.OnboardingImportRowStatus
		if err := tx.Get(
			ctx,
			&currentStatus,
			`SELECT status
			FROM onboarding_import_rows
			WHERE import_id = ?
				AND row_number = ?
			FOR UPDATE`,
			input.ID.String(),
			input.RowNumber,
		); err != nil {
			return nil, translateError("onboarding_import_row", fmt.Sprintf("%s/%d", input.ID, input.RowNumber), err)
		}

		if currentStatus == model.OnboardingImportRowPending {
			if aggregate.State != string(model.OnboardingImportExecuting) {
				return nil, store.NewErrConflict("onboarding_import", "state", nil)
			}
			if _, err := tx.Exec(
				ctx,
				`UPDATE onboarding_import_rows
				SET status = ?, public_code = ?, invitation_id = ?, result_ref = ?, updated_at = ?
				WHERE import_id = ?
					AND row_number = ?`,
				string(input.Status),
				input.PublicCode,
				nullableID(input.InvitationID.String()),
				nullableID(input.ResourceID),
				input.At,
				input.ID.String(),
				input.RowNumber,
			); err != nil {
				return nil, err
			}
			return recordOnboardingImportProgress(ctx, tx, input.ID, input.Status, input.At)
		}
		if currentStatus != input.Status {
			return nil, store.NewErrConflict("onboarding_import_row", "row_changed", nil)
		}
		return aggregate.value()
	})
}

// Each caller holds the import lock and has changed one pending row in
// this transaction. Replays never enter here. Only the last row needs
// to reconcile the counters against the complete set of outcomes.
func recordOnboardingImportProgress(
	ctx context.Context,
	tx *sqlxTxWrapper,
	id model.OnboardingImportID,
	status model.OnboardingImportRowStatus,
	at time.Time,
) (*store.OnboardingImport, error) {
	var updated onboardingImportRow
	err := tx.Get(ctx, &updated, `UPDATE onboarding_imports
		SET processed_rows=processed_rows+1,
			succeeded_rows=succeeded_rows+CASE WHEN ? THEN 1 ELSE 0 END,
			no_op_rows=no_op_rows+CASE WHEN ? THEN 1 ELSE 0 END,
			failed_rows=failed_rows+CASE WHEN ? THEN 1 ELSE 0 END,
			updated_at=GREATEST(updated_at, ?), revision=revision+1
		WHERE id=? AND state='executing' AND processed_rows+1<to_process_rows
		RETURNING `+onboardingImportColumns,
		status == model.OnboardingImportRowSucceeded, status == model.OnboardingImportRowNoOp,
		status == model.OnboardingImportRowFailed, at, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return finishOnboardingImportRows(ctx, tx, id, at)
	}
	if err != nil {
		return nil, translateError("onboarding_import", id.String(), err)
	}
	return updated.value()
}

// The final count includes no-op filter rows that were never admitted to
// execution. Only valid preview rows count toward processed_rows.
func finishOnboardingImportRows(ctx context.Context, tx *sqlxTxWrapper, id model.OnboardingImportID, at time.Time) (*store.OnboardingImport, error) {
	var updated onboardingImportRow
	err := tx.Get(ctx, &updated, `WITH outcomes AS (
			SELECT count(*) FILTER (WHERE status='succeeded') AS succeeded,
				count(*) FILTER (WHERE status='failed') AS failed,
				count(*) FILTER (WHERE status='no_op') AS no_op,
				count(*) FILTER (WHERE status='skipped') AS skipped,
				count(*) FILTER (WHERE preview_status='valid' AND status IN ('succeeded','failed','no_op')) AS processed
			FROM onboarding_import_rows WHERE import_id=?
		)
		UPDATE onboarding_imports
		SET state=CASE WHEN failed>0 THEN 'completed_with_errors' ELSE 'completed' END,
			processed_rows=processed, succeeded_rows=succeeded, failed_rows=failed, no_op_rows=no_op, skipped_rows=skipped,
			finished_at=GREATEST(updated_at, ?), updated_at=GREATEST(updated_at, ?), revision=revision+1
		FROM outcomes
		WHERE id=? AND state='executing' AND processed=to_process_rows
			AND succeeded+failed+no_op+skipped=total_rows
		RETURNING `+onboardingImportColumns, id.String(), at, at, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.NewErrConflict("onboarding_import", "rows_pending", nil)
	}
	if err != nil {
		return nil, err
	}
	value, err := updated.value()
	if err != nil {
		return nil, err
	}
	return value, insertOnboardingImportFinishedEvent(ctx, tx, value, value.UpdatedAt)
}

// FinishOnboardingImport marks an executing onboarding import finished at the input instant.
func (s SQLInvitationStore) FinishOnboardingImport(
	ctx context.Context,
	input *store.OnboardingImportFinish,
) (*store.OnboardingImport, error) {
	id := input.ID
	at := input.At
	if !id.IsValid() || at.IsZero() {
		return nil, store.NewErrInvalidInput("onboarding_import", "finish", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "finish onboarding import", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.OnboardingImport, error) {
		var current onboardingImportRow
		if err := tx.Get(
			ctx,
			&current,
			`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ? FOR UPDATE`,
			id.String(),
		); err != nil {
			return nil, translateError("onboarding_import", id.String(), err)
		}

		if current.State == string(model.OnboardingImportCompleted) ||
			current.State == string(model.OnboardingImportCompletedWithErrors) ||
			current.State == string(model.OnboardingImportCanceled) ||
			current.State == string(model.OnboardingImportFailed) {
			return current.value()
		}

		if current.State != string(model.OnboardingImportExecuting) {
			return nil, store.NewErrConflict("onboarding_import", "state", nil)
		}

		// Usually the last row finished the import. Empty admitted sets
		// have no row to do so and recoveries can resume from saved outcomes.
		return finishOnboardingImportRows(ctx, tx, id, at)
	})
}

func lockOnboardingImportCommand(ctx context.Context, tx *sqlxTxWrapper, command *store.CommandIdempotency) error {
	if command == nil || (command.OnboardingImportID.IsZero() && command.OnboardingImportRowNumber == 0) {
		return nil
	}
	if !command.OnboardingImportID.IsValid() || command.OnboardingImportRowNumber < 1 {
		return store.NewErrInvalidInput("onboarding_import_row", "command", nil)
	}

	var projected onboardingImportRow
	if err := tx.Get(
		ctx,
		&projected,
		`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ?`,
		command.OnboardingImportID.String(),
	); err != nil {
		return translateError("onboarding_import", command.OnboardingImportID.String(), err)
	}

	value, err := projected.value()
	if err != nil {
		return err
	}

	authority, err := lockAuthority(ctx, tx, value.Principal)
	if err != nil {
		return err
	}

	var projectedRow onboardingImportDetailRow
	if err = tx.Get(
		ctx,
		&projectedRow,
		`SELECT `+onboardingImportDetailColumns+` FROM onboarding_import_rows WHERE import_id = ? AND row_number = ?`,
		command.OnboardingImportID.String(),
		command.OnboardingImportRowNumber,
	); err != nil {
		return translateError("onboarding_import_row", fmt.Sprintf("%s/%d", command.OnboardingImportID, command.OnboardingImportRowNumber), err)
	}

	if value.Mode == model.OnboardingImportStudentProgression &&
		projectedRow.UserID.Valid &&
		projectedRow.UserID.String != value.Principal.UserID.String() {
		var lockedUserID string
		if err = tx.Get(
			ctx,
			&lockedUserID,
			`SELECT id
			FROM users
			WHERE id = ?
				AND archived_at IS NULL
				AND disabled_at IS NULL
			FOR SHARE`,
			projectedRow.UserID.String,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.NewErrConflict("student_progression", "target_ineligible", nil)
			}
			return translateError("user", projectedRow.UserID.String, err)
		}
	}

	if err = authority.lockOnboardingImport(ctx, tx, value); err != nil {
		return err
	}
	if err = validateStudentProgressionTargets(ctx, tx, value); err != nil {
		return err
	}

	var aggregate onboardingImportRow
	if err = tx.Get(
		ctx,
		&aggregate,
		`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ? FOR UPDATE`,
		command.OnboardingImportID.String(),
	); err != nil {
		return translateError("onboarding_import", command.OnboardingImportID.String(), err)
	}

	value, err = aggregate.value()
	if err != nil {
		return err
	}

	var row onboardingImportDetailRow
	if err = tx.Get(
		ctx,
		&row,
		`SELECT `+onboardingImportDetailColumns+` FROM onboarding_import_rows WHERE import_id = ? AND row_number = ? FOR UPDATE`,
		command.OnboardingImportID.String(),
		command.OnboardingImportRowNumber,
	); err != nil {
		return translateError("onboarding_import_row", fmt.Sprintf("%s/%d", command.OnboardingImportID, command.OnboardingImportRowNumber), err)
	}

	if value.Mode == model.OnboardingImportStudentProgression {
		if err = validateStudentProgressionFrozenState(ctx, tx, value, row); err != nil {
			return err
		}
	}

	at, err := authority.requireNow(ctx, tx)
	if err != nil {
		return err
	}

	switch row.Status {
	case model.OnboardingImportRowPending:
		if value.State != model.OnboardingImportExecuting {
			return store.NewErrConflict("onboarding_import", "canceled", nil)
		}
		if value.Mode == model.OnboardingImportAcademicAdministrationFilter {
			if err = requireAcademicAdministrationFilterRowTarget(ctx, tx, value.Principal, row, at); err != nil {
				return err
			}
		}
		if err = validateOnboardingImportFrozenTarget(ctx, tx, row); err != nil {
			return err
		}

		return requireAcademicAdministrationImportRowAuthority(ctx, tx, value.Principal, row)
	case model.OnboardingImportRowSucceeded, model.OnboardingImportRowNoOp:
		return nil
	default:
		return store.NewErrConflict("onboarding_import_row", "row_changed", nil)
	}
}

func validateStudentProgressionFrozenState(
	ctx context.Context,
	tx *sqlxTxWrapper,
	value *store.OnboardingImport,
	row onboardingImportDetailRow,
) error {
	checks := []struct {
		query    string
		id       string
		revision int64
	}{
		{
			`SELECT revision
			FROM academic_periods
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`,
			value.SourcePeriodID.String(),
			value.SourcePeriodRevision,
		},
		{`SELECT revision
			FROM classes
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`, value.SourceClassID.String(), value.SourceClassRevision},
		{
			`SELECT revision
			FROM academic_periods
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`,
			value.DestinationPeriodID.String(),
			value.DestinationPeriodRevision,
		},
		{
			`SELECT revision FROM classes WHERE id = ? AND archived_at IS NULL FOR SHARE`,
			value.DestinationClassID.String(),
			value.DestinationClassRevision,
		},
	}
	for _, check := range checks {
		var revision int64
		if err := tx.Get(ctx, &revision, check.query, check.id); errors.Is(err, sql.ErrNoRows) || err == nil && revision != check.revision {
			return store.NewErrConflict("student_progression", "target_changed", nil)
		} else if err != nil {
			return err
		}
	}

	if row.RelationshipRevision > 0 {
		var relationship struct {
			Revision int64  `db:"revision"`
			UserID   string `db:"user_id"`
		}
		if err := tx.Get(
			ctx,
			&relationship,
			`SELECT revision, user_id
			FROM class_members
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`,
			row.RelationshipID.String,
		); errors.Is(err, sql.ErrNoRows) ||
			err == nil && (relationship.Revision != row.RelationshipRevision || relationship.UserID != row.UserID.String) {
			return store.NewErrConflict("student_progression", "relationship_changed", nil)
		} else if err != nil {
			return err
		}
	}

	if row.DestinationRelationshipRevision > 0 {
		var relationship struct {
			Revision int64        `db:"revision"`
			UserID   string       `db:"user_id"`
			ClassID  string       `db:"class_id"`
			StartsAt time.Time    `db:"start_at"`
			EndsAt   sql.NullTime `db:"end_at"`
		}
		if err := tx.Get(
			ctx,
			&relationship,
			`SELECT revision, user_id, class_id, start_at, end_at
			FROM class_members
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`,
			row.DestinationRelationshipID.String,
		); errors.Is(err, sql.ErrNoRows) ||
			err == nil &&
				(relationship.Revision != row.DestinationRelationshipRevision ||
					relationship.UserID != row.UserID.String ||
					relationship.ClassID != value.DestinationClassID.String() ||
					relationship.StartsAt.After(value.EffectiveAt) ||
					(relationship.EndsAt.Valid && !relationship.EndsAt.Time.After(value.EffectiveAt))) {
			return store.NewErrConflict("student_progression", "destination_changed", nil)
		} else if err != nil {
			return err
		}
	}

	return nil
}

func validateStudentProgressionTargets(ctx context.Context, tx *sqlxTxWrapper, value *store.OnboardingImport) error {
	if value == nil || value.Mode != model.OnboardingImportStudentProgression {
		return nil
	}

	// Progression later enters the ordinary class-member aggregate. Acquire its
	// prerequisite lifecycle fences before freezing target rows so class or
	// enrollment mutations cannot form a row-lock/advisory-lock cycle.
	for _, lock := range []func(context.Context, sqlxExecutor) error{
		lockAffiliationLifecycle,
		lockProgrammeLifecycle,
		lockProgrammeLevelLifecycle,
		lockAcademicPeriodLifecycle,
		lockClassLifecycle,
	} {
		if err := lock(ctx, tx); err != nil {
			return err
		}
	}

	type periodSnapshot struct {
		ID       string    `db:"id"`
		Revision int64     `db:"revision"`
		StartsAt time.Time `db:"start_at"`
		EndsAt   time.Time `db:"end_at"`
	}
	periods := make(map[string]periodSnapshot, 2)
	for _, expected := range []struct {
		id       model.AcademicPeriodID
		revision int64
	}{{value.SourcePeriodID, value.SourcePeriodRevision}, {value.DestinationPeriodID, value.DestinationPeriodRevision}} {
		if _, exists := periods[expected.id.String()]; exists {
			continue
		}

		var snapshot periodSnapshot
		if err := tx.Get(
			ctx,
			&snapshot,
			`SELECT id, revision, start_at, end_at
			FROM academic_periods
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`,
			expected.id.String(),
		); errors.Is(err, sql.ErrNoRows) {
			return store.NewErrConflict("student_progression", "target_changed", nil)
		} else if err != nil {
			return err
		}

		periods[snapshot.ID] = snapshot
	}

	if periods[value.SourcePeriodID.String()].Revision != value.SourcePeriodRevision ||
		periods[value.DestinationPeriodID.String()].Revision != value.DestinationPeriodRevision {
		return store.NewErrConflict("student_progression", "target_changed", nil)
	}

	destinationPeriod := periods[value.DestinationPeriodID.String()]
	if value.EffectiveAt.Before(destinationPeriod.StartsAt) || !value.EffectiveAt.Before(destinationPeriod.EndsAt) {
		return store.NewErrConflict("student_progression", "effective_date_changed", nil)
	}

	type classSnapshot struct {
		ID               string `db:"id"`
		Revision         int64  `db:"revision"`
		AcademicPeriodID string `db:"academic_period_id"`
		ProgrammeID      string `db:"programme_id"`
	}
	classes := make(map[string]classSnapshot, 2)
	for _, classID := range []model.ClassID{value.SourceClassID, value.DestinationClassID} {
		var snapshot classSnapshot
		if err := tx.Get(ctx, &snapshot, `SELECT c.id, c.revision, c.academic_period_id,
				pl.programme_id
			FROM classes c
			JOIN programme_levels pl ON pl.id = c.programme_level_id
				AND pl.archived_at IS NULL
			JOIN programmes p ON p.id = pl.programme_id
				AND p.archived_at IS NULL
			WHERE c.id = ?
				AND c.archived_at IS NULL
			FOR SHARE OF c, pl, p`, classID.String()); errors.Is(err, sql.ErrNoRows) {
			return store.NewErrConflict("student_progression", "target_changed", nil)
		} else if err != nil {
			return err
		}

		classes[snapshot.ID] = snapshot
	}

	sourceClass, destinationClass := classes[value.SourceClassID.String()], classes[value.DestinationClassID.String()]
	if sourceClass.Revision != value.SourceClassRevision ||
		destinationClass.Revision != value.DestinationClassRevision ||
		sourceClass.AcademicPeriodID != value.SourcePeriodID.String() ||
		destinationClass.AcademicPeriodID != value.DestinationPeriodID.String() ||
		sourceClass.ProgrammeID != destinationClass.ProgrammeID {
		return store.NewErrConflict("student_progression", "target_changed", nil)
	}

	return nil
}

func requireAcademicAdministrationImportRowAuthority(
	ctx context.Context,
	tx *sqlxTxWrapper,
	principal model.Principal,
	row onboardingImportDetailRow,
) error {
	var action model.Action
	switch row.Operation {
	case "affiliation.add", "affiliation.end", "user.enable", "user.disable":
		action = model.ActionUserManage
	case "academic_unit_member.add", "academic_unit_member.end":
		action = model.ActionAcademicUnitMembersManage
	case "class.enroll", "class.end", "class.transfer":
		action = model.ActionClassMembersManage
	case "role_binding.create", "role_binding.end":
		action = model.ActionRoleBindingManage
	case "user_sessions.revoke":
		action = model.ActionSessionManage
	default:
		// Invitation row aggregates own their purpose-specific terminal authority.
		return nil
	}

	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}

	if err = requirePrincipalActionAtScope(ctx, tx, principal, action, row.ScopeType, row.ScopeID, at, false); err != nil {
		if !store.IsConflict(err) {
			return err
		}
		return store.NewErrConflict("onboarding_import_row", "authority", nil)
	}

	if row.Operation != "role_binding.create" || !row.RoleID.Valid {
		return nil
	}

	var permissions pq.StringArray
	if err = tx.Get(
		ctx,
		&permissions,
		`SELECT permissions FROM roles WHERE id = ? AND archived_at IS NULL FOR SHARE`,
		row.RoleID.String,
	); err != nil {
		return translateError("role", row.RoleID.String, err)
	}

	for _, permission := range permissions {
		delegated := model.Action(permission)
		if _, known := model.DefinitionForAction(delegated); !known {
			return store.NewErrConflict("onboarding_import_row", "role_changed", nil)
		}

		if err = requirePrincipalActionAtScope(ctx, tx, principal, delegated, row.ScopeType, row.ScopeID, at, true); err != nil {
			if !store.IsConflict(err) {
				return err
			}
			return store.NewErrConflict("onboarding_import_row", "delegation", nil)
		}
	}

	return nil
}

func validateOnboardingImportFrozenTarget(ctx context.Context, tx *sqlxTxWrapper, row onboardingImportDetailRow) error {
	var revision int64
	var err error
	switch row.Operation {
	case "student_class.create":
		err = tx.Get(ctx, &revision, `SELECT revision
			FROM classes
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`, row.ScopeID)
	case "teacher_academic_unit.create", "academic_unit_role.create":
		err = tx.Get(ctx, &revision, `SELECT revision
			FROM academic_units
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`, row.ScopeID)
	case "institution_role.create":
		err = tx.Get(ctx, &revision, `SELECT revision
			FROM institutions
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`, row.ScopeID)
	case "affiliation.add",
		"affiliation.end",
		"role_binding.create",
		"role_binding.end",
		"user.enable",
		"user.disable",
		"user_sessions.revoke":
		if row.ScopeType == model.RoleScopeInstitution {
			err = tx.Get(ctx, &revision, `SELECT revision
				FROM institutions
				WHERE id = ?
					AND archived_at IS NULL
				FOR SHARE`, row.ScopeID)
		} else if row.ScopeType == model.RoleScopeAcademicUnit {
			err = tx.Get(ctx, &revision, `SELECT revision
				FROM academic_units
				WHERE id = ?
					AND archived_at IS NULL
				FOR SHARE`, row.ScopeID)
		} else {
			return store.NewErrConflict("onboarding_import_row", "scope", nil)
		}
	case "academic_unit_member.add", "academic_unit_member.end":
		err = tx.Get(ctx, &revision, `SELECT revision
			FROM academic_units
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`, row.ScopeID)
	case "class.enroll", "class.end", "class.transfer":
		err = tx.Get(ctx, &revision, `SELECT revision
			FROM classes
			WHERE id = ?
				AND archived_at IS NULL
			FOR SHARE`, row.ScopeID)
	default:
		return store.NewErrConflict("onboarding_import_row", "operation", nil)
	}

	if errors.Is(err, sql.ErrNoRows) || err == nil && revision != row.TargetRevision {
		return store.NewErrConflict("onboarding_import_row", "target_changed", nil)
	}
	if err != nil {
		return err
	}

	if row.RoleID.Valid {
		var updatedAt time.Time
		if err = tx.Get(
			ctx,
			&updatedAt,
			`SELECT updated_at FROM roles WHERE id = ? AND archived_at IS NULL FOR SHARE`,
			row.RoleID.String,
		); errors.Is(err, sql.ErrNoRows) || err == nil && updatedAt.UnixMicro() != row.RoleRevision {
			return store.NewErrConflict("onboarding_import_row", "role_changed", nil)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

type onboardingImportCommandResult struct {
	Status       model.OnboardingImportRowStatus
	InvitationID model.InvitationID
	ResourceID   string
}

func administrativeOnboardingOutcome(resourceID string, noOp bool) (onboardingImportCommandResult, error) {
	if !model.IsValidOpaqueID(resourceID) {
		return onboardingImportCommandResult{}, store.NewErrInvalidInput("onboarding_import_row", "resource_outcome", nil)
	}
	status := model.OnboardingImportRowSucceeded
	if noOp {
		status = model.OnboardingImportRowNoOp
	}
	return onboardingImportCommandResult{Status: status, ResourceID: resourceID}, nil
}

func completeOnboardingImportCommand[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	command *store.CommandIdempotency,
	value T,
	resolve func(T) (onboardingImportCommandResult, error),
) error {
	if command == nil || command.OnboardingImportID.IsZero() {
		return nil
	}
	if resolve == nil {
		return store.NewErrInvalidInput("onboarding_import_row", "outcome", nil)
	}

	outcome, err := resolve(value)
	if err != nil {
		return err
	}

	if (outcome.Status != model.OnboardingImportRowSucceeded && outcome.Status != model.OnboardingImportRowNoOp) ||
		(outcome.Status == model.OnboardingImportRowSucceeded && !outcome.InvitationID.IsValid() && !model.IsValidOpaqueID(outcome.ResourceID)) {
		return store.NewErrInvalidInput("onboarding_import_row", "outcome", nil)
	}

	var current struct {
		Status       model.OnboardingImportRowStatus `db:"status"`
		InvitationID sql.NullString                  `db:"invitation_id"`
		ResourceID   sql.NullString                  `db:"result_ref"`
	}
	if err = tx.Get(
		ctx,
		&current,
		`SELECT status, invitation_id, result_ref
		FROM onboarding_import_rows
		WHERE import_id = ?
			AND row_number = ?
		FOR UPDATE`,
		command.OnboardingImportID.String(),
		command.OnboardingImportRowNumber,
	); err != nil {
		return translateError("onboarding_import_row", fmt.Sprintf("%s/%d", command.OnboardingImportID, command.OnboardingImportRowNumber), err)
	}

	if current.Status != model.OnboardingImportRowPending {
		if current.Status == outcome.Status &&
			current.InvitationID.String == outcome.InvitationID.String() &&
			current.ResourceID.String == outcome.ResourceID {
			return nil
		}

		return store.NewErrConflict("onboarding_import_row", "row_changed", nil)
	}

	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}

	// at is PostgreSQL time while the import and its rows carry node clocks;
	// the recorded modification never moves before them.
	if _, err = tx.Exec(
		ctx,
		`UPDATE onboarding_import_rows
		SET status = ?, public_code = '', invitation_id = ?, result_ref = ?,
			updated_at = GREATEST(updated_at, ?)
		WHERE import_id = ?
			AND row_number = ?`,
		string(outcome.Status),
		nullableID(outcome.InvitationID.String()),
		nullableID(outcome.ResourceID),
		at,
		command.OnboardingImportID.String(),
		command.OnboardingImportRowNumber,
	); err != nil {
		return err
	}

	_, err = recordOnboardingImportProgress(ctx, tx, command.OnboardingImportID, outcome.Status, at)
	return err
}

func (s SQLInvitationStore) CancelOnboardingImport(
	ctx context.Context,
	input *store.OnboardingImportCancellation,
) (*store.OnboardingImport, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		!input.ActorUserID.IsValid() ||
		input.Principal.Validate() != nil ||
		input.Principal.UserID != input.ActorUserID ||
		input.At.IsZero() ||
		!input.AuditEventID.IsValid() ||
		(input.SourceAuditEventID != "" && !input.SourceAuditEventID.IsValid()) ||
		input.SourceAuditEventID == input.AuditEventID ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("onboarding_import", "cancel", nil)
	}

	id, actor, at := input.ID, input.ActorUserID, input.At
	return runSQLTransaction(ctx, s.GetMaster().Begin, "cancel onboarding import", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.OnboardingImport, error) {
		var current onboardingImportRow
		if err := tx.Get(ctx, &current, `SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ?`, id.String()); err != nil {
			return nil, translateError("onboarding_import", id.String(), err)
		}

		value, err := current.value()
		if err != nil {
			return nil, err
		}

		authorizationValue := *value
		authorizationValue.Principal = input.Principal
		if err = requireOnboardingImportValueAuthority(ctx, tx, &authorizationValue); err != nil {
			return nil, err
		}
		if !validOnboardingImportSourceAudit(value.Mode, input.AuditEventID, input.SourceAuditEventID) {
			return nil, store.NewErrInvalidInput("onboarding_import", "cancel_audit", nil)
		}

		if err = tx.Get(
			ctx,
			&current,
			`SELECT `+onboardingImportColumns+` FROM onboarding_imports WHERE id = ? FOR UPDATE`,
			id.String(),
		); err != nil {
			return nil, translateError("onboarding_import", id.String(), err)
		}

		if current.ActorUserID != actor.String() {
			return nil, store.NewErrConflict("onboarding_import", "actor_changed", nil)
		}

		if current.State == string(model.OnboardingImportCanceled) {
			auditData, encodeErr := onboardingImportAuditData(current)
			if encodeErr != nil {
				return nil, encodeErr
			}

			if _, completeErr := completeAuditEvent(
				ctx,
				tx,
				input.AuditEventID,
				model.AuditStatusSuccess,
				"",
				auditData,
				input.AuditAt,
			); completeErr != nil {
				return nil, fmt.Errorf("complete onboarding import cancel replay audit: %w", completeErr)
			}

			if completeErr := recordOnboardingImportSourceAudit(ctx, tx, current, input.SourceAuditEventID, input.AuditAt); completeErr != nil {
				return nil, completeErr
			}

			return current.value()
		}

		if current.State == string(model.OnboardingImportCompleted) ||
			current.State == string(model.OnboardingImportCompletedWithErrors) ||
			current.State == string(model.OnboardingImportFailed) {
			return nil, store.NewErrConflict("onboarding_import", "terminal", nil)
		}

		jobID := current.ParseJobID
		if current.ExecutionJobID.Valid {
			jobID = current.ExecutionJobID.String
		}

		if _, execErr := tx.Exec(
			ctx,
			`UPDATE jobs
			SET status = CASE WHEN status = 'queued' THEN 'canceled' WHEN status = 'running' THEN 'cancel_requested' ELSE status END,
				completed_at = CASE WHEN status = 'queued' THEN ? ELSE completed_at END,
				public_error_code = CASE WHEN status = 'queued' THEN 'job.canceled' ELSE public_error_code END,
				updated_at = ?, revision = revision+1
			WHERE id = ?
				AND status IN ('queued', 'running')`,
			at,
			at,
			jobID,
		); execErr != nil {
			return nil, execErr
		}

		if _, execErr := tx.Exec(
			ctx,
			`UPDATE onboarding_import_rows
			SET status = 'canceled', updated_at = ?
			WHERE import_id = ?
				AND status = 'pending'`,
			at,
			id.String(),
		); execErr != nil {
			return nil, execErr
		}

		var updated onboardingImportRow
		if getErr := tx.Get(
			ctx,
			&updated,
			`UPDATE onboarding_imports
			SET state = 'canceled',
				skipped_rows = (
					SELECT count(*)
					FROM onboarding_import_rows
					WHERE import_id = ?
						AND status IN ('skipped', 'canceled')
				),
				processed_rows = GREATEST(0, to_process_rows - (
					SELECT count(*)
					FROM onboarding_import_rows
					WHERE import_id = ?
						AND status IN ('pending', 'canceled')
				)),
				finished_at = GREATEST(created_at, ?), updated_at = ?, revision = revision+1
			WHERE id = ?
			RETURNING `+onboardingImportColumns,
			id.String(),
			id.String(),
			at,
			at,
			id.String(),
		); getErr != nil {
			return nil, getErr
		}

		auditData, err := onboardingImportAuditData(updated)
		if err != nil {
			return nil, err
		}
		if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", auditData, input.AuditAt); err != nil {
			return nil, fmt.Errorf("complete onboarding import cancel audit: %w", err)
		}
		if err = recordOnboardingImportSourceAudit(ctx, tx, updated, input.SourceAuditEventID, input.AuditAt); err != nil {
			return nil, err
		}

		return updated.value()
	})
}

// FailOnboardingImport marks an onboarding import failed with the input public code at the input instant.
func (s SQLInvitationStore) FailOnboardingImport(
	ctx context.Context,
	input *store.OnboardingImportFailure,
) (*store.OnboardingImport, error) {
	id := input.ID
	code := input.Code
	at := input.At
	if !id.IsValid() || !onboardingImportPublicCode.MatchString(code) || at.IsZero() {
		return nil, store.NewErrInvalidInput("onboarding_import", "failure", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "fail onboarding import", func(ctx context.Context, tx *sqlxTxWrapper) (*store.OnboardingImport, error) {
		row, err := getOne[onboardingImportRow](ctx, tx, "onboarding_import", id.String(), `UPDATE onboarding_imports
			SET state = 'failed', failure_code = ?, finished_at = GREATEST(created_at, ?), updated_at = ?, revision = revision+1
			WHERE id = ?
				AND state IN ('uploading', 'parsing', 'executing')
			RETURNING `+onboardingImportColumns, code, at, at, id.String())
		if err != nil {
			return nil, err
		}
		failed, err := row.value()
		if err != nil {
			return nil, err
		}
		return failed, insertOnboardingImportFinishedEvent(ctx, tx, failed, at)
	})
}

// insertOnboardingImportFinishedEvent tells the import's owner that it
// failed or left rows behind; a clean finish is shown on the import page.
func insertOnboardingImportFinishedEvent(ctx context.Context, tx *sqlxTxWrapper, finished *store.OnboardingImport, at time.Time) error {
	if finished.State != model.OnboardingImportFailed && finished.State != model.OnboardingImportCompletedWithErrors {
		return nil
	}
	return insertDomainEventAt(ctx, tx, model.DomainEventTopicOnboardingImportFinished, at, model.OnboardingImportFinished{
		ImportID: finished.ID, UserID: finished.ActorUserID, State: finished.State, FailedRows: finished.FailedRows,
	})
}

func (s SQLInvitationStore) ListExpiredOnboardingImports(ctx context.Context, limit int, at time.Time) ([]model.OnboardingImportID, error) {
	if limit < 1 || limit > 500 || at.IsZero() {
		return nil, store.NewErrInvalidInput("onboarding_import", "retention", nil)
	}
	rows, err := list[string](
		ctx, s.GetMaster(), "onboarding_import", "",
		`SELECT id
		FROM onboarding_imports
		WHERE expires_at <= ?
		ORDER BY expires_at, id
		LIMIT ?`,
		at,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list expired onboarding imports: %w", err)
	}
	result := make([]model.OnboardingImportID, 0, len(rows))
	for _, id := range rows {
		result = append(result, model.OnboardingImportID(id))
	}
	return result, nil
}

// PurgeOnboardingImport removes an expired onboarding import and its rows at the input instant.
func (s SQLInvitationStore) PurgeOnboardingImport(ctx context.Context, input *store.OnboardingImportPurge) (bool, error) {
	id := input.ID
	at := input.At
	if !id.IsValid() || at.IsZero() {
		return false, store.NewErrInvalidInput("onboarding_import", "retention", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "onboarding import purge", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (bool, error) {
		var lockedID string
		err := tx.Get(ctx, &lockedID, `SELECT id FROM onboarding_imports
			WHERE id = ? AND expires_at <= ?
			FOR UPDATE`, id.String(), at)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("lock expired onboarding import: %w", err)
		}

		if _, err = tx.Exec(ctx, `DELETE FROM onboarding_import_rows WHERE import_id = ?`, lockedID); err != nil {
			return false, fmt.Errorf("purge expired onboarding import rows: %w", err)
		}
		result, err := tx.Exec(ctx, `DELETE FROM onboarding_imports WHERE id = ?`, lockedID)
		if err != nil {
			return false, fmt.Errorf("purge expired onboarding import: %w", err)
		}
		count, err := result.RowsAffected()
		return count == 1, err
	})
}

func onboardingImportAuditData(value onboardingImportRow) ([]byte, error) {
	return model.EncodeAuditData(map[string]any{
		"onboarding_import_id": value.ID,
		"mode":                 value.Mode,
		"scope_type":           value.ScopeType,
		"scope_id":             value.ScopeID,
		"state":                value.State,
		"total_rows":           value.TotalRows,
		"valid_rows":           value.ValidRows,
		"invalid_rows":         value.InvalidRows,
		"succeeded_rows":       value.SucceededRows,
		"no_op_rows":           value.NoOpRows,
		"failed_rows":          value.FailedRows,
		"skipped_rows":         value.SkippedRows,
	})
}

func validOnboardingImportSourceAudit(mode model.OnboardingImportMode, destinationID, sourceID model.AuditEventID) bool {
	if mode == model.OnboardingImportStudentProgression {
		return sourceID.IsValid() && sourceID != destinationID
	}
	return sourceID == ""
}

func recordOnboardingImportSourceAudit(
	ctx context.Context,
	tx *sqlxTxWrapper,
	value onboardingImportRow,
	auditID model.AuditEventID,
	at time.Time,
) error {
	if auditID == "" {
		return nil
	}
	return completeCommandAudit(ctx, tx, auditID, at, commandAudit{
		operation: "source onboarding import",
		result: map[string]any{
			"onboarding_import_id": value.ID,
			"mode":                 value.Mode,
			"scope_type":           model.RoleScopeClass,
			"scope_id":             value.SourceClassID,
			"state":                value.State,
			"total_rows":           value.TotalRows,
			"valid_rows":           value.ValidRows,
			"invalid_rows":         value.InvalidRows,
			"succeeded_rows":       value.SucceededRows,
			"no_op_rows":           value.NoOpRows,
			"failed_rows":          value.FailedRows,
			"skipped_rows":         value.SkippedRows,
		},
	})
}

// onboardingImportCommittedSnapshot is the import as its first commit
// returned it; noOpRows is the count of rows that commit recorded as no-ops.
func onboardingImportCommittedSnapshot(current onboardingImportRow, noOpRows int) (onboardingImportRow, error) {
	if !current.CommitExpectedRevision.Valid || !current.CommitAt.Valid || !current.ExecutionJobID.Valid ||
		noOpRows < 0 || noOpRows > current.InvalidRows {
		return onboardingImportRow{}, store.NewErrInvalidInput("onboarding_import", "commit_snapshot", nil)
	}
	committed := current
	committed.State = string(model.OnboardingImportExecuting)
	committed.SucceededRows, committed.NoOpRows, committed.FailedRows = 0, noOpRows, 0
	committed.SkippedRows = committed.InvalidRows - noOpRows
	committed.ProcessedRows, committed.FinishedAt = 0, sql.NullTime{}
	committed.FailureCode = ""
	committed.UpdatedAt = committed.CommitAt.Time
	committed.Revision = committed.CommitExpectedRevision.Int64 + 1
	return committed, nil
}

func requireOnboardingImportValueAuthority(ctx context.Context, tx *sqlxTxWrapper, value *store.OnboardingImport) error {
	if value == nil {
		return store.NewErrInvalidInput("onboarding_import", "authority", nil)
	}
	authority, err := lockAuthority(ctx, tx, value.Principal)
	if err != nil {
		return err
	}
	if err = authority.lockOnboardingImport(ctx, tx, value); err != nil {
		return err
	}
	_, err = authority.requireNow(ctx, tx)
	return err
}

// lockOnboardingImport adds what an import rests on: managing batches in its
// scope or, for a student progression, managing progression and members in both
// its classes.
func (a *lockedAuthority) lockOnboardingImport(ctx context.Context, tx *sqlxTxWrapper, value *store.OnboardingImport) error {
	scopeType, scopes, actions := value.ScopeType, []string{value.ScopeID}, []model.Action{model.ActionOnboardingBatchManage}
	if value.Mode == model.OnboardingImportStudentProgression {
		if !value.SourceClassID.IsValid() || !value.DestinationClassID.IsValid() {
			return store.NewErrInvalidInput("student_progression", "authority", nil)
		}
		scopeType, scopes = model.RoleScopeClass, []string{value.SourceClassID.String(), value.DestinationClassID.String()}
		actions = []model.Action{model.ActionAcademicProgressionManage, model.ActionClassMembersManage}
	}

	if scopeType == model.RoleScopeAcademicUnit || scopeType == model.RoleScopeClass {
		if err := lockAcademicUnitHierarchy(ctx, tx); err != nil {
			return err
		}
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	for _, scopeID := range scopes {
		for _, action := range actions {
			if err := a.lockAction(ctx, tx, value.Principal, action, scopeType, scopeID, at, false); err != nil {
				return err
			}
		}
	}
	return nil
}

var onboardingImportPublicCode = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,127}$`)
