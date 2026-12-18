// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/allowedaction"
	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
)

func TestAllowedActionsAnswersEveryItemInOrder(t *testing.T) {
	t.Parallel()
	logger, _ := routetest.NewLogger(t)
	principal := academicCaller()
	target := &model.User{ID: model.NewUserID(), Username: "ada.example", DisplayName: "Ada Example", Revision: 1}
	users := &directoryUserStore{byID: map[model.UserID]*model.User{}}
	users.add(target)
	fixture := accesstest.New(t, accesstest.Options{
		Grants: []accesstest.Grant{institutionWide(principal.UserID, model.ActionUserView, model.ActionUserManage)}, Users: users,
	})
	service := allowedaction.New(allowedaction.Dependencies{Authorizer: fixture.Authorizer, Users: users, MFAEnabled: func() bool { return false }})
	httpAPI := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal}, allowedActionResource(service))
	serve := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/allowed-actions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer credential")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		httpAPI.ServeHTTP(response, request)
		return response
	}

	unknownClass := model.NewClassID().String()
	answered := serve(`{"items":[{"type":"user","id":"` + target.ID.String() + `"},{"type":"class","id":"` + unknownClass + `"}]}`)
	require.Equal(t, http.StatusOK, answered.Code, answered.Body.String())
	require.JSONEq(t, `{"items":[`+
		`{"type":"user","id":"`+target.ID.String()+`","actions":["user.disable"]},`+
		`{"type":"class","id":"`+unknownClass+`","actions":[]}]}`, answered.Body.String())
	require.Empty(t, fixture.Audits.Events(), "allowed actions wrote audit")

	for body, code := range map[string]string{
		`{"items":[]}`:                         "allowed_actions.invalid",
		`{"items":[{"type":"exam","id":"x"}]}`: "allowed_actions.invalid",
		`{"items":[{"type":"user"}],"x":1}`:    "request.invalid",
		`not json`:                             "request.invalid",
	} {
		rejected := serve(body)
		require.Equal(t, http.StatusBadRequest, rejected.Code, "%s: %s", body, rejected.Body.String())
		require.Contains(t, rejected.Body.String(), `"`+code+`"`, body)
	}
}
