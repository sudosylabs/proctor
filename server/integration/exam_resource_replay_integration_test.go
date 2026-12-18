//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/vfs"
)

type resourceReceipt struct {
	ExamID     string `json:"exam_id"`
	ResourceID string `json:"resource_id"`
	Revision   int64  `json:"revision"`
	Changed    bool   `json:"changed"`
}

// upload sends text as a resource's content, as a client does: metadata first,
// then the bytes.
func (f *draftEditing) upload(t *testing.T, method, path, key string, revision int64, extra, text string) *httptest.ResponseRecorder {
	t.Helper()
	content := []byte(text)
	metadata := fmt.Sprintf(`{"expected_revision":%d,%s"media_type":"text/plain","size":%d,"sha256":"%x"}`,
		revision, extra, len(content), sha256.Sum256(content))
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormField("metadata")
	require.NoError(t, err)
	_, err = part.Write([]byte(metadata))
	require.NoError(t, err)
	part, err = writer.CreateFormFile("content", "notes.txt")
	require.NoError(t, err)
	_, err = part.Write(content)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	request := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/exams/"+f.examID+path, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+f.token)
	request.Header.Set("Idempotency-Key", key)
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func readResourceReceipt(t *testing.T, response *httptest.ResponseRecorder, status int) resourceReceipt {
	t.Helper()
	require.Equal(t, status, response.Code, response.Body.String())
	var receipt resourceReceipt
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &receipt))
	return receipt
}

// fileRevisions counts the exam resource file revisions ever reserved, visible
// or not. A retry that uploaded its bytes again would add one, under the
// resource's entry for a replacement or under a new entry for a create.
func (f *draftEditing) fileRevisions(t *testing.T) int {
	t.Helper()
	var count int
	require.NoError(t, f.persistence.GetMaster().Get(context.Background(), &count, `
		SELECT count(*) FROM file_revisions v
		JOIN file_entries e ON e.id = v.file_entry_id
		WHERE e.purpose = 'exam_resource'`))
	return count
}

// A teacher replaces a resource's content and loses the reply; another
// submission then removes the resource. The retry of the replacement must
// return the original receipt rather than fail on the missing resource, and
// must neither change the draft nor upload the bytes again.
func TestResourceReplacementRetryAfterRemovalReturnsTheOriginalReceipt(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	ctx := context.Background()

	added := readResourceReceipt(t, f.upload(t, http.MethodPost, "/draft/resources", "add", 1, `"display_name":"Notes",`, "first"), http.StatusCreated)
	require.Equal(t, resourceReceipt{ExamID: f.examID, ResourceID: added.ResourceID, Revision: 2, Changed: true}, added)
	content := "/draft/resources/" + added.ResourceID + "/content"

	// An ordinary replacement, to compare the retry with.
	replaced := readResourceReceipt(t, f.upload(t, http.MethodPut, content, "replace-1", 2, "", "second"), http.StatusOK)
	require.Equal(t, resourceReceipt{ExamID: f.examID, ResourceID: added.ResourceID, Revision: 3, Changed: true}, replaced)

	f.uploads.lose.Store(true)
	lost := f.upload(t, http.MethodPut, content, "replace-2", 3, "", "third")
	f.uploads.lose.Store(false)
	require.Equal(t, http.StatusServiceUnavailable, lost.Code, lost.Body.String())
	require.Equal(t, int64(4), f.draft(t).Revision, "the lost replacement committed")
	revisions := f.fileRevisions(t)

	removed := f.send(t, http.MethodDelete, "/api/v1/exams/"+f.examID+"/draft/resources/"+added.ResourceID, "remove", `{"expected_revision":4}`)
	require.Equal(t, http.StatusOK, removed.Code, removed.Body.String())
	require.Equal(t, int64(5), f.draft(t).Revision)
	hints := f.hints(t)

	retried := readResourceReceipt(t, f.upload(t, http.MethodPut, content, "replace-2", 3, "", "third"), http.StatusOK)
	require.Equal(t, resourceReceipt{ExamID: f.examID, ResourceID: added.ResourceID, Revision: 4, Changed: true}, retried,
		"the retry returns what the lost replacement did")
	require.Equal(t, int64(5), f.draft(t).Revision, "the retry changed the draft")
	require.Equal(t, revisions, f.fileRevisions(t), "the retry reserved or stored its bytes again")
	require.Equal(t, hints, f.hints(t), "the retry announced a change")
	var archived bool
	require.NoError(t, f.persistence.GetMaster().Get(ctx, &archived,
		`SELECT archived_at IS NOT NULL FROM exam_resources WHERE id = ?`, added.ResourceID))
	require.True(t, archived, "the retry brought the removed resource back")

	audits := f.audits(t)
	replay := audits[len(audits)-1]
	require.Equal(t, "success", replay.Status)
	require.Equal(t, "replace_content", replay.Operation)
	require.Equal(t, true, replay.Result["idempotency_replayed"])
	require.Equal(t, float64(4), replay.Result["draft_revision"])

	// The same key with a different request is refused before any upload.
	conflicting := f.upload(t, http.MethodPut, content, "replace-2", 3, "", "fourth")
	require.Equal(t, http.StatusConflict, conflicting.Code, conflicting.Body.String())
	require.Contains(t, conflicting.Body.String(), "idempotency.conflict")
	require.Equal(t, revisions, f.fileRevisions(t), "the conflicting request stored its bytes")
	audits = f.audits(t)
	refused := audits[len(audits)-1]
	require.Equal(t, draftEditAudit{Status: "fail", ErrorCode: "idempotency.conflict", Operation: "replace_content"}, refused,
		"the refused request is audited like any other refused change")

	// A new command against the removed resource still finds nothing.
	fresh := f.upload(t, http.MethodPut, content, "replace-3", 5, "", "fifth")
	require.Equal(t, http.StatusNotFound, fresh.Code, fresh.Body.String())
	require.Equal(t, int64(5), f.draft(t).Revision)

	// Authority to repeat a command ends with the authority to make it.
	f.persistence.GetMaster().DB().MustExec(`UPDATE role_bindings SET end_at = clock_timestamp() WHERE user_id = $1`, f.teacher.String())
	unauthorized := f.upload(t, http.MethodPut, content, "replace-2", 3, "", "third")
	require.Equal(t, http.StatusNotFound, unauthorized.Code, unauthorized.Body.String())
	require.NotContains(t, unauthorized.Body.String(), `"revision"`)
}

// Retrying a lost create returns the resource the first submission made,
// without uploading its bytes again or adding a second resource.
func TestResourceCreateRetryReturnsTheOriginalReceiptWithoutUploadingAgain(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)

	f.uploads.lose.Store(true)
	lost := f.upload(t, http.MethodPost, "/draft/resources", "add", 1, `"display_name":"Notes",`, "first")
	f.uploads.lose.Store(false)
	require.Equal(t, http.StatusServiceUnavailable, lost.Code, lost.Body.String())

	var resourceID string
	require.NoError(t, f.persistence.GetMaster().Get(context.Background(), &resourceID,
		`SELECT id FROM exam_resources WHERE exam_id = ?`, f.examID))
	revisions := f.fileRevisions(t)
	hints := f.hints(t)

	retried := readResourceReceipt(t, f.upload(t, http.MethodPost, "/draft/resources", "add", 1, `"display_name":"Notes",`, "first"), http.StatusCreated)
	require.Equal(t, resourceReceipt{ExamID: f.examID, ResourceID: resourceID, Revision: 2, Changed: true}, retried)
	require.Equal(t, revisions, f.fileRevisions(t), "the retry reserved or stored its bytes again")
	var resources int
	require.NoError(t, f.persistence.GetMaster().Get(context.Background(), &resources,
		`SELECT count(*) FROM exam_resources WHERE exam_id = ?`, f.examID))
	require.Equal(t, 1, resources)
	require.Equal(t, hints, f.hints(t), "the retry announced a change")
}

// Submissions of the same create that race each other all upload, because
// none has committed when they ask; the first to finalize commits and the rest
// return its receipt.
func TestTheSameResourceCreateSubmittedTogetherCommitsOnce(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	// All four have stored their bytes before any finalizes, so the three
	// that lose find the winner's outcome only when they finalize.
	f.uploads.meet(4)
	responses := make([]*httptest.ResponseRecorder, 4)
	var group sync.WaitGroup
	for i := range responses {
		group.Go(func() {
			responses[i] = f.upload(t, http.MethodPost, "/draft/resources", "add", 1, `"display_name":"Notes",`, "first")
		})
	}
	group.Wait()
	first := readResourceReceipt(t, responses[0], http.StatusCreated)
	for _, response := range responses[1:] {
		require.Equal(t, first, readResourceReceipt(t, response, http.StatusCreated))
	}
	var resources int
	require.NoError(t, f.persistence.GetMaster().Get(context.Background(), &resources,
		`SELECT count(*) FROM exam_resources WHERE exam_id = ?`, f.examID))
	require.Equal(t, 1, resources)
	require.Equal(t, int64(2), f.draft(t).Revision)
	require.Equal(t, []int64{2}, f.hints(t))
	require.Equal(t, int32(3), f.uploads.replayed.Load(), "the uploads did not finalize together")
	require.Equal(t, 1, f.storedResourceFiles(t), "the bytes of the uploads that lost were kept")
}

// storedResourceFiles counts the stored bytes of resource uploads.
func (f *draftEditing) storedResourceFiles(t *testing.T) int {
	t.Helper()
	page, err := f.files.List(context.Background(), vfs.ListOptions{Limit: 1000})
	require.NoError(t, err)
	count := 0
	for _, entry := range page.Entries {
		if strings.HasSuffix(entry.Path, ".resource") {
			count++
		}
	}
	return count
}
