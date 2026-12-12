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

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// recentServer serves the recent items resource to principal over fixture.
func recentServer(t *testing.T, fixture *searchFixture, principal model.Principal) func(method, target string) *httptest.ResponseRecorder {
	t.Helper()
	logger, _ := routetest.NewLogger(t)
	httpAPI := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, recentItemsResource(fixture.service))
	return func(method, target string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(context.Background(), method, target, nil)
		request.Header.Set("Authorization", "Bearer credential")
		response := httptest.NewRecorder()
		httpAPI.ServeHTTP(response, request)
		return response
	}
}

func decodeRecents(t *testing.T, response *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "private, no-store", response.Header().Get("Cache-Control"))
	var body struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	return body.Items
}

func recentFixture(t *testing.T, principal model.Principal, actions ...model.Action) (*searchFixture, *model.Class, *model.Role) {
	t.Helper()
	fixture := newSearchFixture(t, institutionWide(principal.UserID, actions...))
	class := &model.Class{ID: model.ClassID(model.NewID()), ProgrammeLevelID: model.ProgrammeLevelID(model.NewID()),
		AcademicPeriodID: model.AcademicPeriodID(model.NewID()), Name: "algo-a", DisplayName: "Algorithms A"}
	role := &model.Role{ID: model.RoleID(model.NewID()), Name: "marker", DisplayName: "Marker"}
	fixture.records.classes = []store.ClassSearchHit{{Class: class, ProgrammeName: "BSc Computing", ProgrammeLevelName: "Year 2",
		AcademicPeriodName: "2026-2027"}}
	fixture.records.roles = []store.RoleSearchHit{{Role: role}}
	return fixture, class, role
}

func TestRecentItemsComeBackNewestFirstInTheShapeSearchReturns(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture, class, role := recentFixture(t, principal, model.ActionClassView, model.ActionRoleView)
	serve := recentServer(t, fixture, principal)
	gone := model.NewID()
	for _, path := range []string{"class/" + class.ID.String(), "class/" + gone, "role/" + role.ID.String()} {
		response := serve(http.MethodPut, "/api/v1/users/me/recents/"+path)
		require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	}

	items := decodeRecents(t, serve(http.MethodGet, "/api/v1/users/me/recents"))
	require.Len(t, items, 2)
	require.Equal(t, map[string]any{"type": "role", "id": role.ID.String(), "name": "marker", "display_name": "Marker",
		"built_in": false, "grantable_scope_types": []any{"institution", "academic_unit", "class"}}, items[0])
	require.Equal(t, "class", items[1]["type"])
	require.Equal(t, "Algorithms A", items[1]["display_name"])
	require.NotContains(t, items[1], "matched", "a recent item matched nothing")
	require.Equal(t, []string{role.ID.String(), class.ID.String()}, fixture.recents.ids(principal.UserID),
		"an item no longer visible is forgotten")
	for _, query := range fixture.records.queries {
		require.Empty(t, query.Text, "recent items are looked up by identifier")
		require.NotEmpty(t, query.IDs)
	}
	require.Empty(t, fixture.access.Audits.Decisions(), "recent items record no decision")
	require.Empty(t, fixture.access.Audits.Events(), "recent items write no audit")

	limited := decodeRecents(t, serve(http.MethodGet, "/api/v1/users/me/recents?limit=1"))
	require.Len(t, limited, 1)
	require.Equal(t, "role", limited[0]["type"])
}

func TestRecentItemsKeepWhatCouldNotBeReadAndForgetWhatIsHidden(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture, class, role := recentFixture(t, principal, model.ActionClassView)
	serve := recentServer(t, fixture, principal)
	require.Equal(t, http.StatusNoContent, serve(http.MethodPut, "/api/v1/users/me/recents/class/"+class.ID.String()).Code)
	require.Equal(t, http.StatusNoContent, serve(http.MethodPut, "/api/v1/users/me/recents/role/"+role.ID.String()).Code)
	fixture.records.slow = "class"

	require.Empty(t, decodeRecents(t, serve(http.MethodGet, "/api/v1/users/me/recents")))
	require.Equal(t, []string{class.ID.String()}, fixture.recents.ids(principal.UserID),
		"a class that took too long is kept; a role the caller may not list is forgotten")
}

func TestRecentItemsAreEachPersonsOwn(t *testing.T) {
	t.Parallel()
	owner, other := academicCaller(), academicCaller()
	fixture, class, _ := recentFixture(t, owner, model.ActionClassView)
	require.Equal(t, http.StatusNoContent, recentServer(t, fixture, owner)(http.MethodPut, "/api/v1/users/me/recents/class/"+class.ID.String()).Code)
	serveOther := recentServer(t, fixture, other)
	require.Equal(t, http.StatusNoContent, serveOther(http.MethodPut, "/api/v1/users/me/recents/class/"+model.NewID()).Code)

	require.Empty(t, decodeRecents(t, serveOther(http.MethodGet, "/api/v1/users/me/recents")))
	require.Equal(t, http.StatusNoContent, serveOther(http.MethodDelete, "/api/v1/users/me/recents").Code)
	require.Empty(t, fixture.recents.ids(other.UserID))
	require.Equal(t, []string{class.ID.String()}, fixture.recents.ids(owner.UserID), "clearing keeps another person's items")
}

func TestRecentItemsRejectAMalformedRequest(t *testing.T) {
	t.Parallel()
	principal := academicCaller()
	fixture, _, _ := recentFixture(t, principal)
	serve := recentServer(t, fixture, principal)

	for name, tc := range map[string]struct{ method, target, code string }{
		"an exam":         {http.MethodPut, "/api/v1/users/me/recents/exam/" + model.NewID(), "recent_items.invalid"},
		"an unknown type": {http.MethodPut, "/api/v1/users/me/recents/sitting/" + model.NewID(), "recent_items.invalid"},
		"a malformed ID":  {http.MethodPut, "/api/v1/users/me/recents/class/not-an-id", "route.not_found"},
		"a cursor":        {http.MethodGet, "/api/v1/users/me/recents?cursor=abc", "request.invalid"},
		"a zero limit":    {http.MethodGet, "/api/v1/users/me/recents?limit=0", "request.invalid"},
		"a large limit":   {http.MethodGet, "/api/v1/users/me/recents?limit=21", "request.invalid"},
	} {
		response := serve(tc.method, tc.target)
		if tc.code == "route.not_found" {
			require.Equal(t, http.StatusNotFound, response.Code, name)
		} else {
			require.Equal(t, http.StatusBadRequest, response.Code, name)
		}
		require.Contains(t, response.Body.String(), `"`+tc.code+`"`, name)
	}
	require.Empty(t, fixture.recents.ids(principal.UserID))
}
