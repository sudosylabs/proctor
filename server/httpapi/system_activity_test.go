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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type systemActivityFixture struct{}

func (systemActivityFixture) Read(context.Context) (store.SystemActivityCounts, error) {
	return store.SystemActivityCounts{OpenSittings: 2, ActiveAttempts: 23, LiveEnvironments: 12}, nil
}

func TestSystemActivityReturnsCurrentCounts(t *testing.T) {
	t.Parallel()
	principal := operatorTestPrincipal()
	fixture := newIdentityFixture(t, identityOptions{
		Stores:        identityStores{SystemActivity: systemActivityFixture{}},
		Grants:        []accesstest.Grant{institutionWide(principal.UserID, model.ActionSystemActivityView)},
		DesktopBuilds: desktopPingBuilds(),
	})
	logger, _ := routetest.NewLogger(t)
	api := newFocusedResourceAPI(t, logger, routetest.Authenticator{Principal: principal},
		systemResourceWithApplication(readyHealth(t, true), BuildInfo{}, nil, fixture.service, time.Now))
	response := serveOperatorRequest(t, api, http.MethodGet, "/api/v1/system/activity", "", true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "private, no-store", response.Header().Get("Cache-Control"))
	require.JSONEq(t, `{"open_sittings":2,"active_attempts":23,"live_environments":12}`, response.Body.String())
}
