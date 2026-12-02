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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type settingsCommandSpy struct {
	settingsService
	category  config.Category
	draft     json.RawMessage
	revisions map[string]int64
	actor     model.UserID
}

func (s *settingsCommandSpy) Save(_ context.Context, inv invocation.Invocation, category config.Category,
	draft json.RawMessage, revisions map[string]int64,
) (store.SettingsCategory, error) {
	s.category, s.draft, s.revisions, s.actor = category, draft, revisions, inv.Principal().UserID
	return store.SettingsCategory{Category: string(category), Revision: 8, Value: []byte(`"sealed-document-never-sent"`)}, nil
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
	require.JSONEq(t, `{"category":"Log","revision":8}`, response.Body.String())
}
