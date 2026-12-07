// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

func getSystemCatalog(t *testing.T, path string, authorized bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/system/"+path, nil)
	if authorized {
		request.Header.Set("Authorization", "Bearer credential")
	}
	response := httptest.NewRecorder()
	systemPluginsAPI(t, nil).ServeHTTP(response, request)
	return response
}

func TestSystemLocalesListsTheLanguagesProfilesAccept(t *testing.T) {
	t.Parallel()

	response := getSystemCatalog(t, "locales", true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "private, max-age=3600", response.Header().Get("Cache-Control"))
	require.JSONEq(t, `{"items":[{"tag":"en"}]}`, response.Body.String())
}

func TestSystemTimezonesPagesEveryAcceptedZoneByName(t *testing.T) {
	t.Parallel()

	var names []string
	cursor := ""
	for page := 0; ; page++ {
		require.Less(t, page, 10, "the list should end")
		query := "timezones?limit=200"
		if cursor != "" {
			query += "&cursor=" + cursor
		}
		response := getSystemCatalog(t, query, true)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var list route.List[timezoneResponse]
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &list))
		for _, item := range list.Items {
			names = append(names, item.Name)
		}
		if list.NextCursor == "" {
			break
		}
		cursor = list.NextCursor
	}
	require.ElementsMatch(t, model.Timezones(), names)
	require.IsNonDecreasing(t, names)
}

func TestSystemCatalogsRequireASignedInCaller(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"locales", "timezones"} {
		response := getSystemCatalog(t, path, false)
		require.Equal(t, http.StatusUnauthorized, response.Code, path)
	}
}
