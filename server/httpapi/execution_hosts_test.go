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

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
)

type executionHostInventoryStub []environment.HostStatus

func (s executionHostInventoryStub) Inventory(context.Context) []environment.HostStatus { return s }

func TestExecutionHostsResponse(t *testing.T) {
	t.Parallel()
	logger, _ := routetest.NewLogger(t)
	principal := operatorTestPrincipal()
	fixture := accesstest.New(t, accesstest.Options{Grants: []accesstest.Grant{
		{UserID: principal.UserID, Actions: []model.Action{model.ActionSettingsView}},
	}})
	service := configuration.New(nil, nil, fixture.Authorizer, time.Now)
	service.EnableAPI(configuration.Reads{ExecutionHosts: executionHostInventoryStub{
		{HostReport: environment.HostReport{Name: "exec-b", Revision: 17}},
		{Reachable: true, HostReport: environment.HostReport{
			Name: "exec-a", Revision: 17, Usable: true,
			Images:   []string{"python-3.13", "node-22"},
			Networks: []model.EnvironmentNetwork{model.EnvironmentNetworkNone, model.EnvironmentNetworkAllowlist},
			Free:     model.EnvironmentResources{CPUMillis: 12000, MemoryBytes: 34359738368, DiskBytes: 107374182400},
			GrantMax: model.EnvironmentResources{CPUMillis: 4000, MemoryBytes: 8589934592},
		}},
	}}, nil)
	api := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, executionHostsResource(service))
	const path = "/api/v1/execution-hosts"
	response := serveOperatorRequest(t, api, http.MethodGet, path, "", true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "private, no-store", response.Header().Get("Cache-Control"))
	assertNoForbiddenJSONTerms(t, response.Body.Bytes(), "address", "server_name", "ca", "token", "revision")
	require.JSONEq(t, `{"items":[{
		"name":"exec-a","reachable":true,"usable":true,"images":["node-22","python-3.13"],"networks":["allowlist","none"],
		"free":{"cpu_millis":12000,"memory_bytes":34359738368,"disk_bytes":107374182400},
		"grant_max":{"cpu_millis":4000,"memory_bytes":8589934592,"disk_bytes":0}
	},{
		"name":"exec-b","reachable":false,"usable":false,"images":[],"networks":[],
		"free":{"cpu_millis":0,"memory_bytes":0,"disk_bytes":0},
		"grant_max":{"cpu_millis":0,"memory_bytes":0,"disk_bytes":0}
	}]}`, response.Body.String())

	first := serveOperatorRequest(t, api, http.MethodGet, path+"?limit=1", "", true)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	var page route.List[executionHostResponse]
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	require.Equal(t, "exec-a", page.Items[0].Name)
	require.NotEmpty(t, page.NextCursor)
	second := serveOperatorRequest(t, api, http.MethodGet, path+"?limit=1&cursor="+url.QueryEscape(page.NextCursor), "", true)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	page = route.List[executionHostResponse]{}
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	require.Equal(t, "exec-b", page.Items[0].Name)
	require.Empty(t, page.NextCursor)

	token := principal
	token.CredentialType, token.SessionID = model.CredentialPersonalAccessToken, ""
	api = newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: token}, executionHostsResource(service))
	response = serveOperatorRequest(t, api, http.MethodGet, path, "", true)
	require.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
	require.Len(t, fixture.Audits.Decisions(), 3)
}
