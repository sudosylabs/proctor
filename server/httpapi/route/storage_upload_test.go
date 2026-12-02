// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
)

func TestStorageMoveRefusalIsRetryable(t *testing.T) {
	writer := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", nil)
	WriteError(writer, request, apperror.New("profile_picture.unavailable").Wrap(model.ErrStorageMoving))
	require.Equal(t, http.StatusServiceUnavailable, writer.Code)
	require.Equal(t, "1", writer.Header().Get("Retry-After"))
	require.Contains(t, writer.Body.String(), "file.storage_moving")
}
