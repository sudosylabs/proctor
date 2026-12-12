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
	"strconv"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLSearchStore ranks each searchable type through the visibility filter
// its own listing uses, so search and listing can never disagree on who sees
// what.
type SQLSearchStore struct {
	*SQLStore
}

func newSQLSearchStore(sqlStore *SQLStore) store.SearchStore {
	return &SQLSearchStore{SQLStore: sqlStore}
}

// searchHitColumns are scanned after a type's own columns.
type searchHitColumns struct {
	Tier    int    `db:"search_tier"`
	Matched string `db:"search_matched"`
}

func (c searchHitColumns) match() store.SearchMatch { return searchHitMatch(c.Tier, c.Matched) }

// rankedSelect adds the rank's columns, condition and order to a selection,
// bounded to the query's limit.
func rankedSelect(selection sq.SelectBuilder, rank searchRank, query store.SearchQuery, order ...string) sq.SelectBuilder {
	if query.IDs != nil {
		return selection.Column(strconv.Itoa(int(store.SearchTierExact)) + " AS search_tier").Column("'' AS search_matched").
			Where(sq.Eq{rank.id: query.IDs}).OrderBy(order...).
			Limit(uint64(query.Limit)) //nolint:gosec // G115: SearchQuery.Validate bounds Limit to 1..20.
	}
	for _, column := range rank.columns(query) {
		selection = selection.Column(column)
	}
	return selection.Where(rank.where(query)).
		OrderBy(append([]string{"search_tier"}, order...)...).
		Limit(uint64(query.Limit)) //nolint:gosec // G115: SearchQuery.Validate bounds Limit to 1..20.
}

func (s SQLSearchStore) SearchUsers(
	ctx context.Context,
	query store.SearchQuery,
	visibility store.UserVisibilityScope,
) ([]store.UserSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	if len(visibility.AcademicUnitRootIDs)+len(visibility.ClassMemberAcademicUnitRootIDs)+len(visibility.ClassIDs) > 768 ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) || !validVisibilityIDs(visibility.ClassMemberAcademicUnitRootIDs) ||
		!validVisibilityIDs(visibility.ClassIDs) {
		return nil, store.NewErrInvalidInput("search", "user_visibility", nil)
	}

	// Email is shown, and so may be matched, only Institution-wide; a scoped
	// search matching it would make a hidden address a lookup oracle.
	rank := searchRank{
		id:     "users.id",
		text:   "users.search_text",
		admit:  []sq.Sqlizer{sq.Expr("users.username = lower(?)", query.Text)},
		labels: []string{"users.display_name", "users.username"},
		fields: []searchField{
			{"display_name", "users.display_name"},
			{"first_name", "users.first_name"},
			{"last_name", "users.last_name"},
			{"username", "users.username"},
		},
	}
	selection := s.getQueryBuilder().Select(userSliceColumns()...).From("users").Where(sq.Eq{"users.archived_at": nil})
	if visibility.InstitutionWide {
		rank.admit = append(rank.admit, sq.Expr("users.email = lower(?)", query.Text))
		rank.fields = append(rank.fields, searchField{"email", "users.email"})
	} else {
		selection = selection.Where(sq.Eq{"users.disabled_at": nil})
	}
	selection, err := filterUserListVisibility(selection, visibility)
	if err != nil {
		return nil, err
	}

	rows, err := listBuilder[struct {
		userRow
		searchHitColumns
	}](ctx, s.GetMaster(), "user", "", rankedSelect(selection, rank, query, "users.disabled_at IS NOT NULL", "users.sort_name", "users.id"))
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
	}
	hits := make([]store.UserSearchHit, 0, len(rows))
	for _, row := range rows {
		user, err := row.model()
		if err != nil {
			return nil, err
		}
		if !visibility.InstitutionWide {
			user.Email = ""
		}
		hits = append(hits, store.UserSearchHit{SearchMatch: row.match(), User: user})
	}
	return hits, nil
}

// academicSearchRank ranks a table with a short name and a display name. The
// short name is also an identifier, so typing a class code as "cs204" ranks
// "CS-204" exactly.
func academicSearchRank(table string) searchRank {
	return searchRank{
		id:   table + ".id",
		text: table + ".search_text",
		exact: []sq.Sqlizer{sq.Expr(
			"replace(proctor_fold("+table+".name), ' ', '') = replace(proctor_fold(?), ' ', '')", nil)},
		labels: []string{table + ".name", table + ".display_name"},
		fields: []searchField{{"name", table + ".name"}, {"display_name", table + ".display_name"}},
	}
}

// withQueryText binds the query text into an academic rank's exact match.
func (r searchRank) withQueryText(text string) searchRank {
	exact := make([]sq.Sqlizer, 0, len(r.exact))
	for _, condition := range r.exact {
		sql, _, _ := condition.ToSql()
		exact = append(exact, sq.Expr(sql, text))
	}
	r.exact = exact
	return r
}

func (s SQLSearchStore) SearchClasses(
	ctx context.Context,
	query store.SearchQuery,
	visibility store.ClassVisibilityScope,
) ([]store.ClassSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	if len(visibility.AcademicUnitRootIDs)+len(visibility.ClassIDs) > 256 ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) || !validVisibilityIDs(visibility.ClassIDs) {
		return nil, store.NewErrInvalidInput("search", "class_visibility", nil)
	}

	selection := filterClassVisibility(s.getQueryBuilder().Select(classSliceColumns()...).
		Column("programmes.display_name AS programme_name").
		Column("programme_levels.display_name AS programme_level_name").
		Column("academic_periods.display_name AS academic_period_name").
		From("classes"), visibility).
		Join("academic_periods ON academic_periods.id = classes.academic_period_id")
	rank := academicSearchRank("classes").withQueryText(query.Text)
	rows, err := listBuilder[struct {
		classRow
		ProgrammeName      string `db:"programme_name"`
		ProgrammeLevelName string `db:"programme_level_name"`
		AcademicPeriodName string `db:"academic_period_name"`
		searchHitColumns
	}](ctx, s.GetMaster(), "class", "", rankedSelect(selection, rank, query, "classes.name", "classes.id"))
	if err != nil {
		return nil, fmt.Errorf("search classes: %w", err)
	}
	hits := make([]store.ClassSearchHit, 0, len(rows))
	for _, row := range rows {
		class, err := row.model()
		if err != nil {
			return nil, err
		}
		hits = append(hits, store.ClassSearchHit{SearchMatch: row.match(), Class: class, ProgrammeName: row.ProgrammeName,
			ProgrammeLevelName: row.ProgrammeLevelName, AcademicPeriodName: row.AcademicPeriodName})
	}
	return hits, nil
}

// filterAcademicSubtree keeps the rows whose academic unit column lies in
// the scope's subtrees. The subtree CTE is the selection's only prefix.
func filterAcademicSubtree(selection sq.SelectBuilder, scope store.AcademicSubtreeScope, unitColumn string) (sq.SelectBuilder, error) {
	if len(scope.AcademicUnitRootIDs) > 256 || !validVisibilityIDs(scope.AcademicUnitRootIDs) {
		return selection, store.NewErrInvalidInput("search", "academic_visibility", nil)
	}
	if scope.InstitutionWide {
		return selection, nil
	}
	if len(scope.AcademicUnitRootIDs) == 0 {
		return selection.Where("FALSE"), nil
	}
	units, roots := academicSubtreeCTE("search_visible_units", scope.AcademicUnitRootIDs)
	return selection.Prefix("WITH RECURSIVE "+units, roots).
		Where(unitColumn + " IN (SELECT id FROM search_visible_units)"), nil
}

func (s SQLSearchStore) SearchAcademicUnits(
	ctx context.Context,
	query store.SearchQuery,
	scope store.AcademicSubtreeScope,
) ([]store.AcademicUnitSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	selection, err := filterAcademicSubtree(s.getQueryBuilder().Select(academicUnitSliceColumns()...).
		Column("COALESCE(parent.display_name, '') AS parent_name").
		From("academic_units").
		LeftJoin("academic_units parent ON parent.id = academic_units.parent_id").
		Where(sq.Eq{"academic_units.archived_at": nil}), scope, "academic_units.id")
	if err != nil {
		return nil, err
	}
	rank := academicSearchRank("academic_units").withQueryText(query.Text)
	rows, err := listBuilder[struct {
		academicUnitRow
		ParentName string `db:"parent_name"`
		searchHitColumns
	}](ctx, s.GetMaster(), "academic_unit", "", rankedSelect(selection, rank, query, "academic_units.name", "academic_units.id"))
	if err != nil {
		return nil, fmt.Errorf("search academic units: %w", err)
	}
	hits := make([]store.AcademicUnitSearchHit, 0, len(rows))
	for _, row := range rows {
		unit, err := row.model()
		if err != nil {
			return nil, err
		}
		hits = append(hits, store.AcademicUnitSearchHit{SearchMatch: row.match(), Unit: unit, ParentName: row.ParentName})
	}
	return hits, nil
}

func (s SQLSearchStore) SearchProgrammes(
	ctx context.Context,
	query store.SearchQuery,
	scope store.AcademicSubtreeScope,
) ([]store.ProgrammeSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	selection, err := filterAcademicSubtree(s.getQueryBuilder().Select(programmeSliceColumns()...).
		Column("academic_units.display_name AS academic_unit_name").
		From("programmes").
		Join("academic_units ON academic_units.id = programmes.academic_unit_id").
		Where(sq.Eq{"programmes.archived_at": nil, "academic_units.archived_at": nil}), scope, "programmes.academic_unit_id")
	if err != nil {
		return nil, err
	}
	rank := academicSearchRank("programmes").withQueryText(query.Text)
	rows, err := listBuilder[struct {
		programmeRow
		AcademicUnitName string `db:"academic_unit_name"`
		searchHitColumns
	}](ctx, s.GetMaster(), "programme", "", rankedSelect(selection, rank, query, "programmes.name", "programmes.id"))
	if err != nil {
		return nil, fmt.Errorf("search programmes: %w", err)
	}
	hits := make([]store.ProgrammeSearchHit, 0, len(rows))
	for _, row := range rows {
		programme, err := row.model()
		if err != nil {
			return nil, err
		}
		hits = append(hits, store.ProgrammeSearchHit{SearchMatch: row.match(), Programme: programme, AcademicUnitName: row.AcademicUnitName})
	}
	return hits, nil
}

func (s SQLSearchStore) SearchProgrammeLevels(
	ctx context.Context,
	query store.SearchQuery,
	scope store.AcademicSubtreeScope,
) ([]store.ProgrammeLevelSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	selection, err := filterAcademicSubtree(s.getQueryBuilder().Select(programmeLevelSliceColumns()...).
		Column("programmes.display_name AS programme_name").
		From("programme_levels").
		Join("programmes ON programmes.id = programme_levels.programme_id").
		Where(sq.Eq{"programme_levels.archived_at": nil, "programmes.archived_at": nil}), scope, "programmes.academic_unit_id")
	if err != nil {
		return nil, err
	}
	rank := academicSearchRank("programme_levels").withQueryText(query.Text)
	rows, err := listBuilder[struct {
		programmeLevelRow
		ProgrammeName string `db:"programme_name"`
		searchHitColumns
	}](ctx, s.GetMaster(), "programme_level", "", rankedSelect(selection, rank, query, "programme_levels.name", "programme_levels.id"))
	if err != nil {
		return nil, fmt.Errorf("search programme levels: %w", err)
	}
	hits := make([]store.ProgrammeLevelSearchHit, 0, len(rows))
	for _, row := range rows {
		level, err := row.model()
		if err != nil {
			return nil, err
		}
		hits = append(hits, store.ProgrammeLevelSearchHit{SearchMatch: row.match(), Level: level, ProgrammeName: row.ProgrammeName})
	}
	return hits, nil
}

func (s SQLSearchStore) SearchAcademicPeriods(
	ctx context.Context,
	query store.SearchQuery,
	visibility store.AcademicPeriodVisibilityScope,
) ([]store.AcademicPeriodSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	if !visibility.InstitutionID.IsValid() || len(visibility.AcademicUnitRootIDs) > 256 || !validVisibilityIDs(visibility.AcademicUnitRootIDs) {
		return nil, store.NewErrInvalidInput("search", "academic_period_visibility", nil)
	}
	selection := filterAcademicPeriodVisibility(s.getQueryBuilder().Select(academicPeriodSliceColumns()...).
		From("academic_periods").Where(sq.Eq{"academic_periods.archived_at": nil}), visibility)
	rank := academicSearchRank("academic_periods").withQueryText(query.Text)
	rows, err := listBuilder[struct {
		academicPeriodRow
		searchHitColumns
	}](ctx, s.GetMaster(), "academic_period", "", rankedSelect(selection, rank, query, "academic_periods.start_at DESC", "academic_periods.id"))
	if err != nil {
		return nil, fmt.Errorf("search academic periods: %w", err)
	}
	hits := make([]store.AcademicPeriodSearchHit, 0, len(rows))
	for _, row := range rows {
		period, err := row.model()
		if err != nil {
			return nil, err
		}
		hits = append(hits, store.AcademicPeriodSearchHit{SearchMatch: row.match(), Period: period})
	}
	return hits, nil
}

func (s SQLSearchStore) SearchRoles(ctx context.Context, query store.SearchQuery) ([]store.RoleSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	selection := s.getQueryBuilder().Select(roleSliceColumns()...).From("roles").Where(sq.Eq{"roles.archived_at": nil})
	rank := searchRank{
		id:     "roles.id",
		text:   "roles.search_text",
		admit:  []sq.Sqlizer{sq.Expr("roles.name = lower(?)", query.Text)},
		labels: []string{"roles.display_name", "roles.name"},
		fields: []searchField{{"display_name", "roles.display_name"}, {"name", "roles.name"}},
	}
	rows, err := listBuilder[struct {
		roleRow
		searchHitColumns
	}](ctx, s.GetMaster(), "role", "", rankedSelect(selection, rank, query, "roles.display_name", "roles.id"))
	if err != nil {
		return nil, fmt.Errorf("search roles: %w", err)
	}
	hits := make([]store.RoleSearchHit, 0, len(rows))
	for _, row := range rows {
		role, err := row.model()
		if err != nil {
			return nil, err
		}
		hits = append(hits, store.RoleSearchHit{SearchMatch: row.match(), Role: role})
	}
	return hits, nil
}

func (s SQLSearchStore) SearchInvitations(
	ctx context.Context,
	query store.SearchQuery,
	visibility store.InvitationVisibilityScope,
) ([]store.InvitationSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	if len(visibility.AcademicUnitRootIDs) > 256 || len(visibility.ClassIDs) > 256 ||
		(!visibility.InstitutionWide && len(visibility.AcademicUnitRootIDs) == 0 && len(visibility.ClassIDs) == 0) ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) || !validVisibilityIDs(visibility.ClassIDs) {
		return nil, store.NewErrInvalidInput("search", "invitation_visibility", nil)
	}
	conditions, args, err := invitationListConditions(ctx, s.GetMaster(), store.InvitationListOptions{Visibility: visibility}, "")
	if err != nil {
		return nil, err
	}
	selection := s.getQueryBuilder().
		Select("id", "purpose", "state", "scope_type", "scope_id", "target_email", "suggested_display_name", "created_at", "expires_at").
		From("invitations").Where(sq.Expr(conditions, args...))
	rank := searchRank{
		id:     "id",
		text:   "search_text",
		admit:  []sq.Sqlizer{sq.Expr("target_email = lower(?)", query.Text)},
		labels: []string{"target_email", "suggested_display_name"},
		fields: []searchField{{"email", "target_email"}, {"display_name", "suggested_display_name"}},
	}
	rows, err := listBuilder[struct {
		ID          string    `db:"id"`
		Purpose     string    `db:"purpose"`
		State       string    `db:"state"`
		ScopeType   string    `db:"scope_type"`
		ScopeID     string    `db:"scope_id"`
		TargetEmail string    `db:"target_email"`
		DisplayName string    `db:"suggested_display_name"`
		CreatedAt   time.Time `db:"created_at"`
		ExpiresAt   time.Time `db:"expires_at"`
		searchHitColumns
	}](ctx, s.GetMaster(), "invitation", "", rankedSelect(selection, rank, query, "created_at DESC", "id"))
	if err != nil {
		return nil, fmt.Errorf("search invitations: %w", err)
	}
	hits := make([]store.InvitationSearchHit, 0, len(rows))
	for _, row := range rows {
		hits = append(hits, store.InvitationSearchHit{SearchMatch: row.match(), ID: model.InvitationID(row.ID),
			Purpose: model.InvitationPurpose(row.Purpose), State: model.InvitationState(row.State),
			ScopeType: model.RoleScopeType(row.ScopeType), ScopeID: row.ScopeID, TargetEmail: row.TargetEmail,
			DisplayName: row.DisplayName, CreatedAt: model.TimeUTC(row.CreatedAt), ExpiresAt: model.TimeUTC(row.ExpiresAt)})
	}
	return hits, nil
}

func (s SQLSearchStore) SearchOnboardingImports(
	ctx context.Context,
	query store.SearchQuery,
	visibility store.OnboardingImportVisibilityScope,
) ([]store.OnboardingImportSearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	if !validOnboardingImportVisibility(visibility) {
		return nil, store.NewErrInvalidInput("search", "onboarding_import_visibility", nil)
	}
	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	// The same rows ListOnboardingImports shows: unexpired, never a
	// progression or a filter preview, here only those with a file.
	conditions := []string{"oi.mode NOT IN ('student_progression', 'academic_administration_filter')", "oi.expires_at > ?", "oi.file_name IS NOT NULL"}
	args := []any{at}
	if !visibility.InstitutionWide {
		condition, scopeArgs := onboardingImportScopeCondition(visibility)
		conditions = append(conditions, condition)
		args = append(args, scopeArgs...)
	}
	selection := s.getQueryBuilder().Select("oi.id", "oi.mode", "oi.state", "oi.file_name", "oi.created_at").
		From("onboarding_imports oi").Where(sq.Expr(strings.Join(conditions, " AND "), args...))
	rank := searchRank{
		id:     "oi.id",
		text:   "oi.search_text",
		exact:  []sq.Sqlizer{sq.Expr("proctor_fold(oi.file_name) = proctor_fold(?)", query.Text)},
		labels: []string{"oi.file_name"},
		fields: []searchField{{"file_name", "oi.file_name"}},
	}
	rows, err := listBuilder[struct {
		ID        string    `db:"id"`
		Mode      string    `db:"mode"`
		State     string    `db:"state"`
		FileName  string    `db:"file_name"`
		CreatedAt time.Time `db:"created_at"`
		searchHitColumns
	}](ctx, s.GetMaster(), "onboarding_import", "", rankedSelect(selection, rank, query, "oi.created_at DESC", "oi.id"))
	if err != nil {
		return nil, fmt.Errorf("search onboarding imports: %w", err)
	}
	hits := make([]store.OnboardingImportSearchHit, 0, len(rows))
	for _, row := range rows {
		hits = append(hits, store.OnboardingImportSearchHit{SearchMatch: row.match(), ID: model.OnboardingImportID(row.ID),
			Mode: model.OnboardingImportMode(row.Mode), State: model.OnboardingImportState(row.State), FileName: row.FileName,
			CreatedAt: model.TimeUTC(row.CreatedAt)})
	}
	return hits, nil
}
