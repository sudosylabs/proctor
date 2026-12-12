// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package search

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Type names one kind of result a search can return.
type Type string

// The searchable types, as the API names them.
const (
	TypeUser             Type = "user"
	TypeClass            Type = "class"
	TypeAcademicUnit     Type = "academic_unit"
	TypeProgramme        Type = "programme"
	TypeProgrammeLevel   Type = "programme_level"
	TypeAcademicPeriod   Type = "academic_period"
	TypeRole             Type = "role"
	TypeInvitation       Type = "invitation"
	TypeOnboardingImport Type = "onboarding_import"
	// TypeExam matches exams by their current draft title through the exam
	// list itself, which records its own decision and does not rank. It is
	// searched only when asked for.
	TypeExam Type = "exam"
)

// defaultTypes are searched when a query names none, in the order ties
// between types are broken.
var defaultTypes = []Type{
	TypeUser, TypeClass, TypeAcademicUnit, TypeProgramme, TypeProgrammeLevel,
	TypeAcademicPeriod, TypeRole, TypeInvitation, TypeOnboardingImport,
}

const (
	queryMinimumLength = 2
	defaultLimit       = 5
	// maximumItems bounds the merged list.
	maximumItems = 40
	// typeTimeout bounds one type's read; a slower type is left out and the
	// result says so.
	typeTimeout = 500 * time.Millisecond
)

// Query is one cross-type search. Query is trimmed and holds 2 to 100
// characters and at most 8 words. Types defaults to every type but exam and
// may not repeat a type. Limit bounds each type: 1 to 20, default 5.
type Query struct {
	Query string
	Types []Type
	Limit int
}

// Hit is one result. Exactly one of the type fields is set, matching Type.
type Hit struct {
	Type  Type
	Match store.SearchMatch

	User             *store.UserSearchHit
	UserSummary      store.UserDirectorySummary
	Class            *store.ClassSearchHit
	AcademicUnit     *store.AcademicUnitSearchHit
	Programme        *store.ProgrammeSearchHit
	ProgrammeLevel   *store.ProgrammeLevelSearchHit
	AcademicPeriod   *store.AcademicPeriodSearchHit
	Role             *store.RoleSearchHit
	Invitation       *store.InvitationSearchHit
	OnboardingImport *store.OnboardingImportSearchHit
	Exam             *store.ExamSummary

	label string
}

// Result is one ranked list across types, best tier first, at most 40 hits.
// Partial reports a type that took too long and was left out.
type Result struct {
	Items   []Hit
	Partial bool
}

// Dependencies are the collaborators of Service.
type Dependencies struct {
	Authorizer *access.Authorizer
	Store      store.SearchStore
	Users      store.UserStore
	Recents    store.RecentItemStore
	Exams      *exam.Authoring
	Now        func() time.Time
}

// Service searches across types within the caller's own visibility for each.
type Service struct {
	deps      Dependencies
	admission admission
}

// New builds a Service from deps.
func New(deps Dependencies) *Service {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Service{deps: deps}
}

// errNotVisible marks a type the caller may see nothing of.
var errNotVisible = errors.New("search type not visible")

// Search ranks each requested type within the visibility its own listing
// applies, computed without recording a decision; one search decision is
// recorded per person per minute on each node instead, never with the
// query. A type the caller may see nothing of contributes nothing, and the
// search is denied only when that is every type. The query text never
// enters logs, traces or audit.
func (s *Service) Search(ctx context.Context, inv invocation.Invocation, query Query) (Result, error) {
	text, types, limit, err := validateQuery(query)
	if err != nil {
		return Result{}, err
	}
	principal := inv.Principal()
	admitted, record := s.admission.admit(principal.UserID, s.deps.Now())
	if !admitted {
		return Result{}, apperror.New("search.rate_limited")
	}
	storeQuery := store.NewSearchQuery(text, limit)

	type outcome struct {
		hits     []Hit
		err      error
		timedOut bool
	}
	outcomes := make([]outcome, len(types))
	var wait sync.WaitGroup
	for index, kind := range types {
		wait.Go(func() {
			typeCtx, cancel := context.WithTimeout(ctx, typeTimeout)
			defer cancel()
			hits, searchErr := s.searchType(typeCtx, inv, kind, storeQuery)
			outcomes[index] = outcome{hits: hits, err: searchErr,
				timedOut: searchErr != nil && ctx.Err() == nil && errors.Is(typeCtx.Err(), context.DeadlineExceeded)}
		})
	}
	wait.Wait()

	result := Result{Items: []Hit{}}
	visible := 0
	for _, outcome := range outcomes {
		switch {
		case errors.Is(outcome.err, errNotVisible) || apperror.Is(outcome.err, "authorization.denied"):
		case outcome.timedOut:
			visible++
			result.Partial = true
		case outcome.err != nil:
			return Result{}, outcome.err
		default:
			visible++
			result.Items = append(result.Items, outcome.hits...)
		}
	}

	if record {
		if err = s.recordSearch(ctx, inv, visible > 0); err != nil {
			return Result{}, err
		}
	}
	if visible == 0 {
		return Result{}, access.DeniedError()
	}

	order := map[Type]int{}
	for index, kind := range append(slices.Clone(defaultTypes), TypeExam) {
		order[kind] = index
	}
	slices.SortStableFunc(result.Items, func(a, b Hit) int {
		return cmp.Or(
			cmp.Compare(a.Match.Tier, b.Match.Tier),
			cmp.Compare(strings.ToLower(a.label), strings.ToLower(b.label)),
			cmp.Compare(order[a.Type], order[b.Type]),
		)
	})
	if len(result.Items) > maximumItems {
		result.Items = result.Items[:maximumItems]
	}
	return result, nil
}

// recordSearch records that the person searched, at the institution, with
// no query and no result.
func (s *Service) recordSearch(ctx context.Context, inv invocation.Invocation, allowed bool) error {
	institution, err := s.deps.Authorizer.Institution(ctx)
	if err != nil {
		return access.ResourceError("institution", err)
	}
	return s.deps.Authorizer.RecordAuthorizationDecision(ctx, inv.Principal(), model.ActionSearch,
		model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
		model.RoleScopeInstitution, institution.ID.String(), inv.RequestMetadata(), allowed)
}

func (s *Service) searchType(ctx context.Context, inv invocation.Invocation, kind Type, query store.SearchQuery) ([]Hit, error) {
	switch kind {
	case TypeUser:
		return s.searchUsers(ctx, inv, query)
	case TypeClass:
		return s.searchClasses(ctx, inv, query)
	case TypeAcademicUnit, TypeProgramme, TypeProgrammeLevel:
		return s.searchAcademicStructure(ctx, inv, kind, query)
	case TypeAcademicPeriod:
		return s.searchAcademicPeriods(ctx, inv, query)
	case TypeRole:
		return s.searchRoles(ctx, inv, query)
	case TypeInvitation:
		return s.searchInvitations(ctx, inv, query)
	case TypeOnboardingImport:
		return s.searchOnboardingImports(ctx, inv, query)
	case TypeExam:
		return s.searchExams(ctx, inv, query)
	}
	return nil, apperror.Invalid("search.query.invalid", "types")
}

// grantedScopes reads the scopes of a list action without recording.
func (s *Service) grantedScopes(ctx context.Context, inv invocation.Invocation, action model.Action) (access.AuthorizedScopeConstraint, error) {
	definition, known := model.DefinitionForAction(action)
	if !known {
		return access.AuthorizedScopeConstraint{}, apperror.New("authorization.request.invalid")
	}
	constraint, err := s.deps.Authorizer.GrantedScopes(ctx, inv.Principal(), action, definition.ResourceType)
	if err != nil {
		return access.AuthorizedScopeConstraint{}, err
	}
	if !constraint.InstitutionWide && len(constraint.AcademicUnitRootIDs) == 0 && len(constraint.ClassIDs) == 0 {
		return access.AuthorizedScopeConstraint{}, errNotVisible
	}
	return constraint, nil
}

func (s *Service) searchUsers(ctx context.Context, inv invocation.Invocation, query store.SearchQuery) ([]Hit, error) {
	visibility, err := s.deps.Authorizer.GrantedUserVisibility(ctx, inv.Principal())
	if err != nil {
		return nil, err
	}
	if !visibility.InstitutionWide && !visibility.ClassMemberInstitutionWide && len(visibility.AcademicUnitRootIDs) == 0 &&
		len(visibility.ClassMemberAcademicUnitRootIDs) == 0 && len(visibility.ClassIDs) == 0 {
		return nil, errNotVisible
	}
	found, err := s.deps.Store.SearchUsers(ctx, query, visibility)
	if err != nil {
		return nil, searchStoreErrors.Translate(err)
	}
	ids := make([]model.UserID, 0, len(found))
	for _, hit := range found {
		ids = append(ids, hit.User.ID)
	}
	summaries := map[model.UserID]store.UserDirectorySummary{}
	if len(ids) > 0 {
		// The same summary the directory row shows, through the same
		// visibility.
		listed, summaryErr := s.deps.Users.ListDirectorySummaries(ctx, store.UserDirectorySummaryOptions{
			UserIDs: ids, Visibility: visibility, AffiliationLimit: 3, AcademicUnitLimit: 2})
		if summaryErr != nil {
			return nil, searchStoreErrors.Translate(summaryErr)
		}
		for _, summary := range listed {
			summaries[summary.UserID] = summary
		}
	}
	hits := make([]Hit, 0, len(found))
	for index := range found {
		hit := &found[index]
		label := hit.User.DisplayName
		if label == "" {
			label = hit.User.Username
		}
		hits = append(hits, Hit{Type: TypeUser, Match: hit.SearchMatch, User: hit, UserSummary: summaries[hit.User.ID], label: label})
	}
	return hits, nil
}

func (s *Service) searchClasses(ctx context.Context, inv invocation.Invocation, query store.SearchQuery) ([]Hit, error) {
	constraint, err := s.grantedScopes(ctx, inv, model.ActionClassView)
	if err != nil {
		return nil, err
	}
	found, err := s.deps.Store.SearchClasses(ctx, query, store.ClassVisibilityScope{InstitutionWide: constraint.InstitutionWide,
		AcademicUnitRootIDs: constraint.AcademicUnitRootIDs, ClassIDs: constraint.ClassIDs})
	if err != nil {
		return nil, searchStoreErrors.Translate(err)
	}
	hits := make([]Hit, 0, len(found))
	for index := range found {
		hit := &found[index]
		hits = append(hits, Hit{Type: TypeClass, Match: hit.SearchMatch, Class: hit, label: hit.Class.DisplayName})
	}
	return hits, nil
}

// searchAcademicStructure searches units, programmes or levels, each within
// the subtrees its own view action reaches.
func (s *Service) searchAcademicStructure(ctx context.Context, inv invocation.Invocation, kind Type, query store.SearchQuery) ([]Hit, error) {
	action := map[Type]model.Action{
		TypeAcademicUnit:   model.ActionAcademicUnitView,
		TypeProgramme:      model.ActionProgrammeView,
		TypeProgrammeLevel: model.ActionProgrammeLevelView,
	}[kind]
	constraint, err := s.grantedScopes(ctx, inv, action)
	if err != nil {
		return nil, err
	}
	scope := store.AcademicSubtreeScope{InstitutionWide: constraint.InstitutionWide, AcademicUnitRootIDs: constraint.AcademicUnitRootIDs}
	if !scope.InstitutionWide && len(scope.AcademicUnitRootIDs) == 0 {
		return nil, errNotVisible
	}

	hits := []Hit{}
	switch kind {
	case TypeAcademicUnit:
		found, searchErr := s.deps.Store.SearchAcademicUnits(ctx, query, scope)
		if searchErr != nil {
			return nil, searchStoreErrors.Translate(searchErr)
		}
		for index := range found {
			hit := &found[index]
			hits = append(hits, Hit{Type: kind, Match: hit.SearchMatch, AcademicUnit: hit, label: hit.Unit.DisplayName})
		}
	case TypeProgramme:
		found, searchErr := s.deps.Store.SearchProgrammes(ctx, query, scope)
		if searchErr != nil {
			return nil, searchStoreErrors.Translate(searchErr)
		}
		for index := range found {
			hit := &found[index]
			hits = append(hits, Hit{Type: kind, Match: hit.SearchMatch, Programme: hit, label: hit.Programme.DisplayName})
		}
	default:
		found, searchErr := s.deps.Store.SearchProgrammeLevels(ctx, query, scope)
		if searchErr != nil {
			return nil, searchStoreErrors.Translate(searchErr)
		}
		for index := range found {
			hit := &found[index]
			hits = append(hits, Hit{Type: kind, Match: hit.SearchMatch, ProgrammeLevel: hit, label: hit.Level.DisplayName})
		}
	}
	return hits, nil
}

func (s *Service) searchAcademicPeriods(ctx context.Context, inv invocation.Invocation, query store.SearchQuery) ([]Hit, error) {
	constraint, err := s.grantedScopes(ctx, inv, model.ActionAcademicPeriodView)
	if err != nil {
		return nil, err
	}
	institution, err := s.deps.Authorizer.Institution(ctx)
	if err != nil {
		return nil, access.ResourceError("institution", err)
	}
	found, err := s.deps.Store.SearchAcademicPeriods(ctx, query, store.AcademicPeriodVisibilityScope{InstitutionID: institution.ID,
		InstitutionWide: constraint.InstitutionWide, AcademicUnitRootIDs: constraint.AcademicUnitRootIDs})
	if err != nil {
		return nil, searchStoreErrors.Translate(err)
	}
	hits := make([]Hit, 0, len(found))
	for index := range found {
		hit := &found[index]
		hits = append(hits, Hit{Type: TypeAcademicPeriod, Match: hit.SearchMatch, AcademicPeriod: hit, label: hit.Period.DisplayName})
	}
	return hits, nil
}

// searchRoles needs Institution-wide role.view, as the role list does.
func (s *Service) searchRoles(ctx context.Context, inv invocation.Invocation, query store.SearchQuery) ([]Hit, error) {
	visible, err := s.deps.Authorizer.CanViewRoles(ctx, inv)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, errNotVisible
	}
	found, err := s.deps.Store.SearchRoles(ctx, query)
	if err != nil {
		return nil, searchStoreErrors.Translate(err)
	}
	hits := make([]Hit, 0, len(found))
	for index := range found {
		hit := &found[index]
		hits = append(hits, Hit{Type: TypeRole, Match: hit.SearchMatch, Role: hit, label: hit.Role.DisplayName})
	}
	return hits, nil
}

func (s *Service) searchInvitations(ctx context.Context, inv invocation.Invocation, query store.SearchQuery) ([]Hit, error) {
	constraint, err := s.grantedScopes(ctx, inv, model.ActionInvitationView)
	if err != nil {
		return nil, err
	}
	found, err := s.deps.Store.SearchInvitations(ctx, query, store.InvitationVisibilityScope{InstitutionWide: constraint.InstitutionWide,
		AcademicUnitRootIDs: constraint.AcademicUnitRootIDs, ClassIDs: constraint.ClassIDs})
	if err != nil {
		return nil, searchStoreErrors.Translate(err)
	}
	hits := make([]Hit, 0, len(found))
	for index := range found {
		hit := &found[index]
		hits = append(hits, Hit{Type: TypeInvitation, Match: hit.SearchMatch, Invitation: hit, label: hit.TargetEmail})
	}
	return hits, nil
}

func (s *Service) searchOnboardingImports(ctx context.Context, inv invocation.Invocation, query store.SearchQuery) ([]Hit, error) {
	constraint, err := s.grantedScopes(ctx, inv, model.ActionOnboardingBatchView)
	if err != nil {
		return nil, err
	}
	found, err := s.deps.Store.SearchOnboardingImports(ctx, query, store.OnboardingImportVisibilityScope{InstitutionWide: constraint.InstitutionWide,
		AcademicUnitRootIDs: constraint.AcademicUnitRootIDs, ClassIDs: constraint.ClassIDs})
	if err != nil {
		return nil, searchStoreErrors.Translate(err)
	}
	hits := make([]Hit, 0, len(found))
	for index := range found {
		hit := &found[index]
		hits = append(hits, Hit{Type: TypeOnboardingImport, Match: hit.SearchMatch, OnboardingImport: hit, label: hit.FileName})
	}
	return hits, nil
}

// searchExams runs the exam list as it is; its matches rank as contains.
func (s *Service) searchExams(ctx context.Context, inv invocation.Invocation, query store.SearchQuery) ([]Hit, error) {
	page, err := s.deps.Exams.ListExams(ctx, inv, exam.ListQuery{Query: query.Text, Limit: query.Limit})
	if err != nil {
		return nil, err
	}
	hits := make([]Hit, 0, len(page.Items))
	for index := range page.Items {
		summary := &page.Items[index]
		hits = append(hits, Hit{Type: TypeExam, Match: store.SearchMatch{Tier: store.SearchTierContains, Matched: "title"},
			Exam: summary, label: summary.Title})
	}
	return hits, nil
}

// searchStoreErrors maps every search store failure to unavailable: a search
// reads no single item whose absence or conflict a caller could act on.
var searchStoreErrors = apperror.StoreTable{Unavailable: "administration.unavailable"}

func validateQuery(query Query) (string, []Type, int, error) {
	text := strings.TrimSpace(query.Query)
	if length := utf8.RuneCountInString(text); length < queryMinimumLength || length > store.SearchMaximumRunes {
		return "", nil, 0, apperror.Invalid("search.query.invalid", "q")
	}
	if words := len(store.NewSearchQuery(text, 1).Words); words == 0 || words > store.SearchMaximumWords {
		return "", nil, 0, apperror.Invalid("search.query.invalid", "q")
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultLimit
	}
	if limit < 1 || limit > store.SearchMaximumLimit {
		return "", nil, 0, apperror.Invalid("search.query.invalid", "limit")
	}
	types := query.Types
	if len(types) == 0 {
		types = defaultTypes
	}
	seen := make(map[Type]struct{}, len(types))
	for _, kind := range types {
		_, repeated := seen[kind]
		if repeated || (kind != TypeExam && !slices.Contains(defaultTypes, kind)) {
			return "", nil, 0, apperror.Invalid("search.query.invalid", "types")
		}
		seen[kind] = struct{}{}
	}
	return text, types, limit, nil
}
