// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// readZip returns each member's content by name; a directory reads as "".
func readZip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	members := make(map[string]string, len(archive.File))
	for _, file := range archive.File {
		body, openErr := file.Open()
		require.NoError(t, openErr)
		content, readErr := io.ReadAll(body)
		require.NoError(t, readErr)
		require.NoError(t, body.Close())
		members[file.Name] = string(content)
	}
	return members
}

func TestExamStarterWorkspaceHTTPArchiveStreamsTheTreeOrOneDirectory(t *testing.T) {
	t.Parallel()
	f, api := newStarterWorkspaceAPI(t)
	at := f.file.Entry.CreatedAt
	directory, err := model.NewStarterWorkspaceDirectory(model.NewStarterWorkspaceEntryID(), f.examID, "src", at)
	require.NoError(t, err)
	util := []byte("package src")
	object := *f.file.Object
	object.ID, object.SizeBytes, object.SHA256 = model.NewStarterWorkspaceObjectID(), int64(len(util)), digestOf(util)
	nested, err := model.NewStarterWorkspaceFile(model.NewStarterWorkspaceEntryID(), f.examID, "src/util.go", object.ID, at)
	require.NoError(t, err)
	f.workspaceObjects.content[object.ID] = util
	f.workspaceStore.items = append(f.workspaceStore.items,
		store.ExamStarterWorkspaceItem{Entry: *directory}, store.ExamStarterWorkspaceItem{Entry: *nested, Object: &object})

	get := func(query string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
			"/api/v1/exams/"+f.examID.String()+"/draft/starter-workspace/archive"+query, nil)
		request.Header.Set("Authorization", "Bearer credential")
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}

	whole := get("")
	require.Equal(t, http.StatusOK, whole.Code, "body=%s", whole.Body.String())
	require.Equal(t, "application/zip", whole.Header().Get("Content-Type"))
	require.Equal(t, "private, no-store", whole.Header().Get("Cache-Control"))
	require.Equal(t, `attachment; filename="starter-workspace.zip"`, whole.Header().Get("Content-Disposition"))
	require.Equal(t, map[string]string{"main.go": "protected code", "src/": "", "src/util.go": "package src"}, readZip(t, whole.Body.Bytes()))

	folder := get("?path=src")
	require.Equal(t, http.StatusOK, folder.Code, "body=%s", folder.Body.String())
	require.Equal(t, map[string]string{"src/": "", "src/util.go": "package src"}, readZip(t, folder.Body.Bytes()))

	require.Equal(t, http.StatusBadRequest, get("?path=main.go").Code, "a file is not a directory to archive")
	require.Equal(t, http.StatusBadRequest, get("?path=../src").Code)
	require.Equal(t, http.StatusNotFound, get("?path=missing").Code)
}

func TestExamStarterWorkspaceHTTPArchiveCutsTheConnectionWhenAFileFails(t *testing.T) {
	t.Parallel()
	f, api := newStarterWorkspaceAPI(t)
	delete(f.workspaceObjects.content, f.file.Object.ID)
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		server.URL+"/api/v1/exams/"+f.examID.String()+"/draft/starter-workspace/archive", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer credential")
	response, err := server.Client().Do(request)
	if err == nil {
		_, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
	}
	require.Error(t, err, "a ZIP missing a file must not arrive as a whole one")
}

func TestExamResourceHTTPArchiveNamesEachResourceByPosition(t *testing.T) {
	t.Parallel()
	f, api := newExamResourceAPI(t)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/exams/"+f.examID.String()+"/draft/resources/archive", nil)
	request.Header.Set("Authorization", "Bearer credential")
	response := httptest.NewRecorder()
	api.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, "body=%s", response.Body.String())
	require.Equal(t, map[string]string{"01 Reference.txt": "protected"}, readZip(t, response.Body.Bytes()))
}

func TestResourceArchiveNamesStaySafeAndDistinct(t *testing.T) {
	t.Parallel()
	require.Equal(t, "01 Formula sheet.pdf", resourceArchiveName(0, "Formula sheet", model.ExamResourceMediaPDF))
	require.Equal(t, "02 Notes.PDF", resourceArchiveName(1, "Notes.PDF", model.ExamResourceMediaPDF), "an extension already there is kept")
	require.Equal(t, "03 a b c.txt", resourceArchiveName(2, "a/b\\c\n", model.ExamResourceMediaText), "no member climbs out of the archive root")
}
