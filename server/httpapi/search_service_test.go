// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/app/search"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// searchFixture is the real search.Service over the real Exam catalog, all
// deciding with one real authorizer. A handler test asserts what each
// searched type asked of its Store.
type searchFixture struct {
	access  *accesstest.Fixture
	exams   *searchExamRecords
	records *searchRecords
	recents *recentItemRecords
	users   *directoryUserStore
	clock   *searchClock
	service *search.Service
}

// searchClock is the search admission clock, moved by hand.
type searchClock struct{ at time.Time }

func (c *searchClock) now() time.Time { return c.at }

// newSearchFixture builds the fixture with the caller's grants.
func newSearchFixture(t *testing.T, grants ...accesstest.Grant) *searchFixture {
	t.Helper()
	fixture := &searchFixture{
		exams:   &searchExamRecords{},
		records: &searchRecords{},
		recents: &recentItemRecords{items: map[model.UserID][]store.RecentItem{}},
		users:   &directoryUserStore{byID: map[model.UserID]*model.User{}},
		clock:   &searchClock{at: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)},
	}
	fixture.access = accesstest.New(t, accesstest.Options{Grants: grants, Users: fixture.users})
	publisher := &realtimetest.Publisher{}

	authoring, err := exam.NewAuthoring(exam.AuthoringDependencies{
		Persistence: fixture.exams, Memberships: searchUnusedMemberships{}, Users: fixture.users,
		Sittings: searchUnusedSittings{}, Mail: searchUnusedManagerMail{},
		Authorizer: fixture.access.Authorizer, Auditor: fixture.access.Auditor, Authorization: publisher, Publisher: publisher,
		Now: time.Now, NewID: model.NewExamID,
	})
	require.NoError(t, err)

	fixture.service = search.New(search.Dependencies{
		Authorizer: fixture.access.Authorizer, Store: fixture.records, Users: fixture.users, Recents: fixture.recents, Exams: authoring, Now: fixture.clock.now,
	})
	return fixture
}

// storeReads is how many reads the searched Stores answered.
func (f *searchFixture) storeReads() int {
	f.records.mu.Lock()
	defer f.records.mu.Unlock()
	return len(f.exams.lists) + len(f.records.searched)
}

// searchExamRecords is the Exam catalog: it answers the Exams a test lists
// and records each listing.
type searchExamRecords struct {
	store.ExamAuthoringStore
	listed []store.ExamSummary
	lists  []store.ExamListOptions
}

func (s *searchExamRecords) CountExamActions(context.Context, store.ExamActionCountOptions) (map[model.ExamID]store.ExamActionCounts, error) {
	return map[model.ExamID]store.ExamActionCounts{}, nil
}

func (s *searchExamRecords) Count(_ context.Context, _ store.ExamListOptions, maximum int) (int, error) {
	return min(len(s.listed), maximum), nil
}

func (s *searchExamRecords) List(_ context.Context, options store.ExamListOptions) ([]store.ExamSummary, error) {
	s.lists = append(s.lists, options)
	return slices.Clone(s.listed), nil
}

// searchRecords answers each type's hits a test sets and records which
// types were searched, with what query and visibility. Types run at once,
// so it locks.
type searchRecords struct {
	store.SearchStore
	mu              sync.Mutex
	searched        []string
	queries         []store.SearchQuery
	userVisibility  []store.UserVisibilityScope
	classVisibility []store.ClassVisibilityScope
	users           []store.UserSearchHit
	classes         []store.ClassSearchHit
	roles           []store.RoleSearchHit
	periods         []store.AcademicPeriodSearchHit
	// slow makes the named type wait for its deadline.
	slow string
}

func (s *searchRecords) record(ctx context.Context, kind string, query store.SearchQuery) error {
	s.mu.Lock()
	s.searched = append(s.searched, kind)
	s.queries = append(s.queries, query)
	slow := s.slow == kind
	s.mu.Unlock()
	if slow {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (s *searchRecords) types() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	types := slices.Clone(s.searched)
	slices.Sort(types)
	return types
}

func (s *searchRecords) SearchUsers(ctx context.Context, query store.SearchQuery, visibility store.UserVisibilityScope) ([]store.UserSearchHit, error) {
	s.mu.Lock()
	s.userVisibility = append(s.userVisibility, visibility)
	s.mu.Unlock()
	return slices.Clone(s.users), s.record(ctx, "user", query)
}

func (s *searchRecords) SearchClasses(ctx context.Context, query store.SearchQuery, visibility store.ClassVisibilityScope) ([]store.ClassSearchHit, error) {
	s.mu.Lock()
	s.classVisibility = append(s.classVisibility, visibility)
	s.mu.Unlock()
	return lookedUp(query, s.classes, func(hit store.ClassSearchHit) string { return hit.Class.ID.String() }), s.record(ctx, "class", query)
}

func (s *searchRecords) SearchAcademicUnits(ctx context.Context, query store.SearchQuery, _ store.AcademicSubtreeScope) ([]store.AcademicUnitSearchHit, error) {
	return nil, s.record(ctx, "academic_unit", query)
}

func (s *searchRecords) SearchProgrammes(ctx context.Context, query store.SearchQuery, _ store.AcademicSubtreeScope) ([]store.ProgrammeSearchHit, error) {
	return nil, s.record(ctx, "programme", query)
}

func (s *searchRecords) SearchProgrammeLevels(ctx context.Context, query store.SearchQuery, _ store.AcademicSubtreeScope) ([]store.ProgrammeLevelSearchHit, error) {
	return nil, s.record(ctx, "programme_level", query)
}

func (s *searchRecords) SearchAcademicPeriods(ctx context.Context, query store.SearchQuery, _ store.AcademicPeriodVisibilityScope) ([]store.AcademicPeriodSearchHit, error) {
	return slices.Clone(s.periods), s.record(ctx, "academic_period", query)
}

func (s *searchRecords) SearchRoles(ctx context.Context, query store.SearchQuery) ([]store.RoleSearchHit, error) {
	return lookedUp(query, s.roles, func(hit store.RoleSearchHit) string { return hit.Role.ID.String() }), s.record(ctx, "role", query)
}

func (s *searchRecords) SearchInvitations(ctx context.Context, query store.SearchQuery, _ store.InvitationVisibilityScope) ([]store.InvitationSearchHit, error) {
	return nil, s.record(ctx, "invitation", query)
}

func (s *searchRecords) SearchOnboardingImports(ctx context.Context, query store.SearchQuery, _ store.OnboardingImportVisibilityScope) ([]store.OnboardingImportSearchHit, error) {
	return nil, s.record(ctx, "onboarding_import", query)
}

// lookedUp answers a search with every hit, and a lookup with the hits it
// names, as the Store's visibility would admit them.
func lookedUp[T any](query store.SearchQuery, hits []T, id func(T) string) []T {
	if query.IDs == nil {
		return slices.Clone(hits)
	}
	found := []T{}
	for _, hit := range hits {
		if slices.Contains(query.IDs, id(hit)) {
			found = append(found, hit)
		}
	}
	return found
}

// recentItemRecords keeps each person's recent items, newest first.
type recentItemRecords struct {
	store.RecentItemStore
	mu     sync.Mutex
	items  map[model.UserID][]store.RecentItem
	opened int
}

func (r *recentItemRecords) Open(_ context.Context, userID model.UserID, itemType, itemID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opened++
	kept := slices.DeleteFunc(slices.Clone(r.items[userID]), func(item store.RecentItem) bool {
		return item.Type == itemType && item.ID == itemID
	})
	opened := store.RecentItem{Type: itemType, ID: itemID, OpenedAt: time.Unix(int64(r.opened), 0).UTC()}
	r.items[userID] = append([]store.RecentItem{opened}, kept[:min(len(kept), store.RecentItemsKept-1)]...)
	return nil
}

func (r *recentItemRecords) List(_ context.Context, userID model.UserID) ([]store.RecentItem, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.items[userID]), nil
}

func (r *recentItemRecords) Forget(_ context.Context, userID model.UserID, items []store.RecentItem) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[userID] = slices.DeleteFunc(r.items[userID], func(item store.RecentItem) bool { return slices.Contains(items, item) })
	return nil
}

func (r *recentItemRecords) Clear(_ context.Context, userID model.UserID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.items, userID)
	return nil
}

func (r *recentItemRecords) ids(userID model.UserID) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := []string{}
	for _, item := range r.items[userID] {
		ids = append(ids, item.ID)
	}
	return ids
}

// The Exam catalog reads none of these when it lists.
type (
	searchUnusedMemberships struct{ store.AcademicUnitMemberStore }
	searchUnusedSittings    struct{ store.ExamSittingStore }
	searchUnusedManagerMail struct{}
)

func (searchUnusedManagerMail) PrepareManagerMail(exam.ManagerMailPreparation) (*store.ExamManagerMail, error) {
	return nil, errors.New("a search prepares no Exam Manager mail")
}
