// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"
)

// publishedOperation checks requests and the bytes served by the real HTTP
// handler against the same compiled operation a client receives.
func publishedOperation(t *testing.T, method, path string) httpContract {
	t.Helper()
	document, err := openapi3.NewLoader().LoadFromFile(openAPIDocumentPath(t))
	require.NoError(t, err)
	item := document.Paths.Value(path)
	require.NotNil(t, item, path)
	op := item.GetOperation(method)
	require.NotNil(t, op, method+" "+path)
	return httpContract{op}
}

type httpContract struct{ op *openapi3.Operation }

func (c httpContract) requestError(t *testing.T, body string) error {
	t.Helper()
	require.NotNil(t, c.op.RequestBody)
	var payload any
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	return c.op.RequestBody.Value.Content.Get("application/json").Schema.Value.VisitJSON(payload)
}

func (c httpContract) checkResponse(t *testing.T, response *httptest.ResponseRecorder, status int, problemCode string) {
	t.Helper()
	require.Equal(t, status, response.Code, response.Body.String())
	published := c.op.Responses.Status(status)
	require.NotNil(t, published, "undocumented status")
	for name, header := range published.Value.Headers {
		if header.Value.Required {
			require.NotEmpty(t, response.Header().Get(name), name)
		}
	}
	if len(published.Value.Content) == 0 {
		require.Empty(t, response.Body.Bytes())
		return
	}
	mediaType, _, _ := strings.Cut(response.Header().Get("Content-Type"), ";")
	content := published.Value.Content.Get(mediaType)
	require.NotNil(t, content, mediaType)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.NoError(t, content.Schema.Value.VisitJSON(payload))
	if problemCode != "" {
		require.Equal(t, "application/problem+json", mediaType)
		require.Equal(t, problemCode, payload["code"])
		require.Equal(t, float64(status), payload["status"])
		require.Contains(t, c.op.Extensions["x-proctor-error-codes"], problemCode)
	}
}
