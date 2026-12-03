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
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings/drafttest"
	"github.com/sudosylabs/proctor/server/store"
)

type settingsCommandSpy struct {
	pendingID string
	settingsService
	category  config.Category
	draft     json.RawMessage
	revisions map[string]int64
	actor     model.UserID
	revision  int64
	limit     int
}

func (s *settingsCommandSpy) Save(_ context.Context, inv invocation.Invocation, category config.Category,
	draft json.RawMessage, revisions map[string]int64,
) (configuration.ChangeResult, error) {
	s.category, s.draft, s.revisions, s.actor = category, draft, revisions, inv.Principal().UserID
	return configuration.ChangeResult{SettingsCategory: store.SettingsCategory{Category: string(category), Revision: 8, Value: []byte(`"sealed-document-never-sent"`)}}, nil
}

func TestSettingsPutPassesDraftAndEveryRevisionToService(t *testing.T) {
	t.Parallel()
	logger, _ := routetest.NewLogger(t)
	principal := operatorTestPrincipal()
	spy := &settingsCommandSpy{}
	api := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, settingsResource(spy))
	path := "/api/v1/settings/Log"
	input := `{"value":{"MaxFieldBytes":4000},"expected_revisions":{"Log":7,"Mail":5}}`
	response := serveOperatorRequest(t, api, http.MethodPut, path, input, false)
	require.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
	require.Empty(t, spy.category)
	response = serveOperatorRequest(t, api, http.MethodPut, path, input, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, principal.UserID, spy.actor)
	require.Equal(t, config.Category("Log"), spy.category)
	require.JSONEq(t, `{"MaxFieldBytes":4000}`, string(spy.draft))
	require.Equal(t, map[string]int64{"Log": 7, "Mail": 5}, spy.revisions)
	require.Equal(t, `"Log-8"`, response.Header().Get("ETag"))
	require.JSONEq(t, `{"category":"Log","revision":8,"lockout_risk":false}`, response.Body.String())
}

func (s *settingsCommandSpy) Preview(_ context.Context, inv invocation.Invocation, category config.Category,
	draft json.RawMessage, revisions map[string]int64,
) (configuration.Preview, error) {
	s.category, s.draft, s.revisions, s.actor = category, draft, revisions, inv.Principal().UserID
	return configuration.Preview{}, nil
}

func (s *settingsCommandSpy) Rollback(_ context.Context, inv invocation.Invocation, category config.Category, revision int64,
	revisions map[string]int64,
) (configuration.ChangeResult, error) {
	s.category, s.revision, s.revisions, s.actor = category, revision, revisions, inv.Principal().UserID
	return configuration.ChangeResult{SettingsCategory: store.SettingsCategory{Category: string(category), Revision: 8}}, nil
}

func (s *settingsCommandSpy) HistoryPage(_ context.Context, inv invocation.Invocation, category config.Category,
	before int64, limit int,
) ([]store.SettingsHistory, error) {
	s.category, s.revision, s.limit, s.actor = category, before, limit, inv.Principal().UserID
	stamp := settingsWireTestTime()
	if before != 0 {
		return []store.SettingsHistory{{Category: string(category), Revision: before - 1, CreatedAt: stamp}}, nil
	}
	return []store.SettingsHistory{
		{Category: string(category), Revision: 7, CreatedAt: stamp},
		{Category: string(category), Revision: 6, CreatedAt: stamp},
	}, nil
}

func (s *settingsCommandSpy) Revision(_ context.Context, inv invocation.Invocation, category config.Category,
	revision int64,
) (configuration.CategoryView, error) {
	s.category, s.revision, s.actor = category, revision, inv.Principal().UserID
	return configuration.CategoryView{
		Category: string(category), Revision: revision, UpdatedAt: settingsWireTestTime(), Value: json.RawMessage(`{"MaxFieldBytes":4000}`),
	}, nil
}

func settingsWireTestTime() time.Time {
	return time.Date(2026, 12, 2, 12, 0, 0, 123456789, time.FixedZone("fixture", 3600))
}

func TestSettingsHandlersPassDraftAndHistoryParameters(t *testing.T) {
	t.Parallel()
	logger, _ := routetest.NewLogger(t)
	principal := operatorTestPrincipal()
	spy := &settingsCommandSpy{}
	api := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, settingsResource(spy))
	path := "/api/v1/settings/Log"
	input := `{"value":{"MaxFieldBytes":4000},"expected_revisions":{"Log":7,"Mail":5}}`
	response := serveOperatorRequest(t, api, http.MethodPost, path+"/preview", input, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, principal.UserID, spy.actor)
	require.Equal(t, config.Category("Log"), spy.category)
	require.JSONEq(t, `{"MaxFieldBytes":4000}`, string(spy.draft))
	require.Equal(t, map[string]int64{"Log": 7, "Mail": 5}, spy.revisions)

	response = serveOperatorRequest(t, api, http.MethodPost, path+"/rollback", `{"revision":3,"expected_revisions":{"Log":7}}`, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, principal.UserID, spy.actor)
	require.Equal(t, config.Category("Log"), spy.category)
	require.Equal(t, int64(3), spy.revision)
	require.Equal(t, map[string]int64{"Log": 7}, spy.revisions)

	response = serveOperatorRequest(t, api, http.MethodGet, path+"/history?limit=1", "", true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, principal.UserID, spy.actor)
	require.Equal(t, config.Category("Log"), spy.category)
	require.Zero(t, spy.revision)
	require.Equal(t, 2, spy.limit)
	var history struct {
		Items []struct {
			CreatedAt string `json:"created_at"`
		} `json:"items"`
		Cursor string `json:"next_cursor"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &history))
	require.Len(t, history.Items, 1)
	require.NotEmpty(t, history.Cursor)

	response = serveOperatorRequest(t, api, http.MethodGet, path+"/history?limit=2&cursor="+url.QueryEscape(history.Cursor), "", true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, config.Category("Log"), spy.category)
	require.Equal(t, int64(7), spy.revision)
	require.Equal(t, 3, spy.limit)

	response = serveOperatorRequest(t, api, http.MethodGet, path+"/history/3", "", true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, principal.UserID, spy.actor)
	require.Equal(t, config.Category("Log"), spy.category)
	require.Equal(t, int64(3), spy.revision)
	const canonical = "2026-12-02T11:00:00.123456Z"
	require.Equal(t, canonical, history.Items[0].CreatedAt)
	require.JSONEq(t, `{"category":"Log","revision":3,"value":{"MaxFieldBytes":4000},"updated_at":"`+canonical+`"}`, response.Body.String())
}

func (s *settingsCommandSpy) TestDraft(_ context.Context, inv invocation.Invocation, category config.Category,
	draft json.RawMessage, revisions map[string]int64, _ bool,
) (configuration.DraftTestResult, error) {
	s.category, s.draft, s.revisions, s.actor = category, draft, revisions, inv.Principal().UserID
	return configuration.DraftTestResult{
		TestedOn: configuration.TestNode{ID: "node", Hostname: "example"},
		Checks:   []drafttest.Check{{Code: "settings.check.smtp", Passed: false}},
	}, nil
}

func TestSettingsDraftEndpointReportsNodeAndChecks(t *testing.T) {
	logger, _ := routetest.NewLogger(t)
	principal := operatorTestPrincipal()
	spy := &settingsCommandSpy{}
	api := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, settingsResource(spy))
	response := serveOperatorRequest(t, api, http.MethodPost, "/api/v1/settings/Mail/test",
		`{"value":{"SMTP":{"Password":"test-fixture"}},"expected_revisions":{"Mail":5}}`, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, config.Category("Mail"), spy.category)
	require.Equal(t, principal.UserID, spy.actor)
	require.Equal(t, int64(5), spy.revisions["Mail"])
	require.JSONEq(t, `{"SMTP":{"Password":"test-fixture"}}`, string(spy.draft))
	require.NotContains(t, response.Body.String(), "test-fixture")
	var result settingsTestResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Equal(t, "node", result.TestedOn.ID)
	require.Equal(t, "example", result.TestedOn.Hostname)
	require.Len(t, result.Checks, 1)
	require.Equal(t, "settings.check.smtp", result.Checks[0].Code)
	require.False(t, result.Checks[0].Passed)
	require.NotEmpty(t, result.Checks[0].Message)
}

func (s *settingsCommandSpy) Schedule(_ context.Context, inv invocation.Invocation, category config.Category,
	draft json.RawMessage, revisions map[string]int64,
) (configuration.ChangeResult, error) {
	s.category, s.draft, s.revisions, s.actor = category, draft, revisions, inv.Principal().UserID
	return configuration.ChangeResult{SettingsCategory: store.SettingsCategory{Category: string(category), Revision: revisions[string(category)]}, PendingID: s.pendingID}, nil
}

func (s *settingsCommandSpy) CancelPending(_ context.Context, inv invocation.Invocation, id string) error {
	s.actor, s.pendingID = inv.Principal().UserID, id
	return nil
}

func TestSettingsScheduleAndCancel(t *testing.T) {
	t.Parallel()
	logger, _ := routetest.NewLogger(t)
	principal := operatorTestPrincipal()
	id := model.NewID()
	spy := &settingsCommandSpy{pendingID: id}
	api := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, settingsResource(spy))
	response := serveOperatorRequest(t, api, http.MethodPut, "/api/v1/settings/Authentication", `{"value":{},"expected_revisions":{"Authentication":3},"apply_when_idle":true}`, true)
	require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())
	require.JSONEq(t, `{"category":"Authentication","revision":3,"lockout_risk":false,"pending_id":"`+id+`"}`, response.Body.String())
	require.Equal(t, principal.UserID, spy.actor)
	spy.pendingID = ""
	response = serveOperatorRequest(t, api, http.MethodDelete, "/api/v1/settings/pending/"+id, "", true)
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	require.Equal(t, id, spy.pendingID)
}
