// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// searchServer serves the search resource to principal over fixture.
func searchServer(t *testing.T, fixture *searchFixture, principal model.Principal) func(string) *httptest.ResponseRecorder {
	t.Helper()
	logger, _ := routetest.NewLogger(t)
	httpAPI := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, searchResource(fixture.service))
	return func(target string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer credential")
		response := httptest.NewRecorder()
		httpAPI.ServeHTTP(response, request)
		return response
	}
}

type searchBody struct {
	Items   []map[string]any `json:"items"`
	Partial bool             `json:"partial"`
}

func decodeSearch(t *testing.T, response *httptest.ResponseRecorder) searchBody {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), "next_cursor")
	require.NotContains(t, response.Body.String(), "@example.invalid", "search returns no email address")
	var body searchBody
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	return body
}

// searchDecisions are the search decisions recorded so far.
func searchDecisions(fixture *searchFixture) []*model.AuditEvent {
	decisions := []*model.AuditEvent{}
	for _, event := range fixture.access.Audits.Decisions() {
		if event.Action == string(model.ActionSearch) {
			decisions = append(decisions, event)
		}
	}
	return decisions
}

func TestSearchRanksEveryVisibleTypeInOneList(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture := newSearchFixture(t, institutionWide(principal.UserID,
		model.ActionClassView, model.ActionUserView, model.ActionRoleView, model.ActionAcademicPeriodView, model.ActionExamView))
	unitID := model.AcademicUnitID(model.NewID())
	user := &model.User{ID: model.NewUserID(), Username: "ada.example", DisplayName: "Ada Example", Email: "ada@example.invalid"}
	class := &model.Class{ID: model.ClassID(model.NewID()), ProgrammeLevelID: model.ProgrammeLevelID(model.NewID()),
		AcademicPeriodID: model.AcademicPeriodID(model.NewID()), Name: "algo-a", DisplayName: "Algorithms A"}
	role := &model.Role{ID: model.RoleID(model.NewID()), Name: "algorithms-marker", DisplayName: "Algorithms marker", BuiltIn: false}
	period := &model.AcademicPeriod{ID: model.AcademicPeriodID(model.NewID()), Name: "algo-term", DisplayName: "Term of algorithms",
		StartsAt: time.Now().Add(-time.Hour), EndsAt: time.Now().Add(time.Hour)}
	fixture.records.users = []store.UserSearchHit{{SearchMatch: store.SearchMatch{Tier: store.SearchTierWordPrefix, Matched: "email"}, User: user}}
	fixture.records.classes = []store.ClassSearchHit{{SearchMatch: store.SearchMatch{Tier: store.SearchTierExact, Matched: "name"}, Class: class,
		ProgrammeName: "BSc Computing", ProgrammeLevelName: "Year 2", AcademicPeriodName: "2026-2027"}}
	fixture.records.roles = []store.RoleSearchHit{{SearchMatch: store.SearchMatch{Tier: store.SearchTierWordPrefix, Matched: "display_name"}, Role: role}}
	fixture.records.periods = []store.AcademicPeriodSearchHit{{SearchMatch: store.SearchMatch{Tier: store.SearchTierContains, Matched: "display_name"}, Period: period}}
	fixture.users.summaries = []store.UserDirectorySummary{{UserID: user.ID, Affiliations: []model.AffiliationKind{model.AffiliationStudent},
		AcademicUnits: []store.UserDirectoryAcademicUnit{{ID: unitID, DisplayName: "Computing"}}, AcademicUnitsMore: 1}}
	serve := searchServer(t, fixture, principal)

	body := decodeSearch(t, serve("/api/v1/search?q=algo&limit=7"))
	require.False(t, body.Partial)
	require.Equal(t, []string{"academic_period", "class", "role", "user"}, fixture.records.types(),
		"every type the caller may list, and no other, was searched")
	for _, query := range fixture.records.queries {
		require.Equal(t, "algo", query.Text)
		require.Equal(t, 7, query.Limit)
	}
	require.True(t, fixture.records.classVisibility[0].InstitutionWide)
	require.True(t, fixture.records.userVisibility[0].InstitutionWide)
	require.Empty(t, fixture.exams.lists, "exams are searched only when asked for")

	// Best tier first; within a tier by label.
	require.Len(t, body.Items, 4)
	require.Equal(t, map[string]any{"type": "class", "id": class.ID.String(), "matched": "name", "name": "algo-a",
		"display_name": "Algorithms A", "programme_level_id": class.ProgrammeLevelID.String(), "programme_name": "BSc Computing",
		"programme_level_name": "Year 2", "academic_period_id": class.AcademicPeriodID.String(), "academic_period_name": "2026-2027"}, body.Items[0])
	require.Equal(t, map[string]any{"type": "user", "id": user.ID.String(), "matched": "email", "username": "ada.example",
		"display_name": "Ada Example", "disabled": false, "affiliations": []any{"student"},
		"affiliations_more": float64(0), "academic_units": []any{map[string]any{"id": unitID.String(), "name": "Computing"}},
		"academic_units_more": float64(1)}, body.Items[1])
	require.Equal(t, map[string]any{"type": "role", "id": role.ID.String(), "matched": "display_name", "name": "algorithms-marker",
		"display_name": "Algorithms marker", "built_in": false, "grantable_scope_types": []any{"institution", "academic_unit", "class"}}, body.Items[2])
	require.Equal(t, "academic_period", body.Items[3]["type"])
	require.Equal(t, true, body.Items[3]["current"])

	// Asked for by name, exams come through the exam list itself.
	fixture.records.searched = nil
	body = decodeSearch(t, serve("/api/v1/search?q=algo&types=exam&types=user"))
	require.Equal(t, []string{"user"}, fixture.records.types())
	require.Len(t, fixture.exams.lists, 1)
	require.Equal(t, "algo", fixture.exams.lists[0].Query)
}

func TestSearchRecordsOneDecisionAMinuteWithoutTheQuery(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture := newSearchFixture(t, institutionWide(principal.UserID, model.ActionClassView))
	serve := searchServer(t, fixture, principal)

	decodeSearch(t, serve("/api/v1/search?q=secret+term"))
	decodeSearch(t, serve("/api/v1/search?q=another"))
	decisions := searchDecisions(fixture)
	require.Len(t, decisions, 1, "a second search within the minute records nothing")
	require.Equal(t, model.AuditStatusSuccess, decisions[0].Status)
	for _, event := range fixture.access.Audits.Events() {
		recorded, err := json.Marshal(event)
		require.NoError(t, err)
		require.NotContains(t, string(recorded), "secret", "the query reached audit")
	}

	fixture.clock.at = fixture.clock.at.Add(time.Minute)
	decodeSearch(t, serve("/api/v1/search?q=again"))
	require.Len(t, searchDecisions(fixture), 2, "a minute later the next search is recorded")
}

func TestSearchDeniesOnlyWhenNoTypeIsVisible(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture := newSearchFixture(t)
	serve := searchServer(t, fixture, principal)

	denied := serve("/api/v1/search?q=algo")
	require.Equal(t, http.StatusForbidden, denied.Code, denied.Body.String())
	require.Contains(t, denied.Body.String(), `"authorization.denied"`)
	require.Empty(t, fixture.records.types())
	decisions := searchDecisions(fixture)
	require.Len(t, decisions, 1)
	require.Equal(t, model.AuditStatusFail, decisions[0].Status)
}

func TestSearchLeavesOutATypeThatTakesTooLong(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture := newSearchFixture(t, institutionWide(principal.UserID, model.ActionClassView, model.ActionRoleView))
	role := &model.Role{ID: model.RoleID(model.NewID()), Name: "marker", DisplayName: "Marker"}
	fixture.records.roles = []store.RoleSearchHit{{SearchMatch: store.SearchMatch{Tier: store.SearchTierPrefix, Matched: "name"}, Role: role}}
	fixture.records.slow = "class"
	serve := searchServer(t, fixture, principal)

	body := decodeSearch(t, serve("/api/v1/search?q=mark"))
	require.True(t, body.Partial)
	require.Len(t, body.Items, 1)
	require.Equal(t, "role", body.Items[0]["type"])
}

func TestSearchRateLimitsEachPerson(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture := newSearchFixture(t, institutionWide(principal.UserID, model.ActionClassView))
	serve := searchServer(t, fixture, principal)

	for range 20 {
		decodeSearch(t, serve("/api/v1/search?q=algo"))
	}
	reads, decisions := fixture.storeReads(), len(fixture.access.Audits.Decisions())
	limited := serve("/api/v1/search?q=algo")
	require.Equal(t, http.StatusTooManyRequests, limited.Code, limited.Body.String())
	require.Contains(t, limited.Body.String(), `"search.rate_limited"`)
	require.Equal(t, "1", limited.Header().Get("Retry-After"))
	require.Equal(t, reads, fixture.storeReads(), "a refused search reads nothing")
	require.Len(t, fixture.access.Audits.Decisions(), decisions, "a refused search records nothing")

	fixture.clock.at = fixture.clock.at.Add(100 * time.Millisecond)
	decodeSearch(t, serve("/api/v1/search?q=algo"))
}

func TestSearchRejectsAMalformedQueryBeforeAnyRead(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture := newSearchFixture(t, institutionWide(principal.UserID, model.ActionClassView))
	serve := searchServer(t, fixture, principal)
	for target, code := range map[string]string{
		"/api/v1/search?q=algo&cursor=abc":            "request.invalid",
		"/api/v1/search?q=algo&limit=0":               "request.invalid",
		"/api/v1/search?q=algo&limit=many":            "request.invalid",
		"/api/v1/search?q=algo&limit=1&limit=2":       "request.invalid",
		"/api/v1/search?q=algo&q=other":               "request.invalid",
		"/api/v1/search?q=a":                          "search.query.invalid",
		"/api/v1/search?q=a+b+c+d+e+f+g+h+i":          "search.query.invalid",
		"/api/v1/search?q=algo&limit=21":              "search.query.invalid",
		"/api/v1/search?q=algo&types=sitting":         "search.query.invalid",
		"/api/v1/search?q=algo&types=user&types=user": "search.query.invalid",
	} {
		rejected := serve(target)
		require.Equal(t, http.StatusBadRequest, rejected.Code, "%s: %s", target, rejected.Body.String())
		require.Contains(t, rejected.Body.String(), `"`+code+`"`, target)
	}
	require.Zero(t, fixture.storeReads(), "rejected requests reached a Store")
	require.Empty(t, searchDecisions(fixture), "rejected requests recorded a decision")
}

func TestSearchKeepsTheQueryOutOfLogs(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture := newSearchFixture(t, institutionWide(principal.UserID, model.ActionClassView))
	logger, logs := routetest.NewLogger(t)
	httpAPI := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, searchResource(fixture.service))
	fixture.records.slow = "class"
	for _, target := range []string{"/api/v1/search?q=mensah+confidential", "/api/v1/search?q=mensah+confidential&limit=99"} {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer credential")
		httpAPI.ServeHTTP(httptest.NewRecorder(), request)
	}
	require.Contains(t, logs.String(), "/api/v1/search", "the requests were logged")
	require.NotContains(t, logs.String(), "mensah")
	require.NotContains(t, logs.String(), "confidential")
}

func TestSearchOpenAPIDocument(t *testing.T) {
	t.Parallel()

	document := readOpenAPIDocument(t)
	var operation openAPIOperation
	require.NoError(t, json.Unmarshal(document.Paths[model.APIURLSuffix+"/search"]["get"], &operation))
	require.Equal(t, []string{"cursor", "limit", "q", "types"}, academicStructureQueryParameterNames(operation.Parameters), "search query parameters")
	response := document.Components.Schemas["SearchResponse"]
	require.Equal(t, []string{"items", "partial"}, response.Required, "partial is always present")
	var items struct {
		Items openAPIReference `json:"items"`
	}
	require.NoError(t, json.Unmarshal(response.Properties["items"], &items))
	require.Equal(t, "#/components/schemas/SearchItem", items.Items.Ref)
	for _, variant := range []string{"SearchUserItem", "SearchClassItem", "SearchAcademicUnitItem", "SearchProgrammeItem",
		"SearchProgrammeLevelItem", "SearchAcademicPeriodItem", "SearchRoleItem", "SearchOnboardingImportItem", "SearchExamItem"} {
		_, exposesEmail := document.Components.Schemas[variant].Properties["email"]
		require.False(t, exposesEmail, "%s exposes email", variant)
	}
}
