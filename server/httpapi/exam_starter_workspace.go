// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/sudosylabs/proctor/server/app/people"

	"github.com/sudosylabs/proctor/server/app/exam/workspace"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const examStarterWorkspaceUploadBodyLimit = model.StarterWorkspaceMaximumFileBytes + 64*1024

type examStarterWorkspaceHandlers struct {
	app    *workspace.Service
	people *people.Resolver
}

type createExamStarterWorkspaceDirectoryRequest struct {
	ExpectedDraftRevision int64  `json:"expected_revision"`
	Path                  string `json:"path"`
}
type examStarterWorkspaceFileUploadMetadata struct {
	ExpectedDraftRevision int64  `json:"expected_revision"`
	Path                  string `json:"path"`
	MediaType             string `json:"media_type"`
	Size                  *int64 `json:"size"`
	SHA256                string `json:"sha256"`
}
type examStarterWorkspaceFileReplacementMetadata struct {
	ExpectedDraftRevision  int64  `json:"expected_revision"`
	ExpectedContentVersion string `json:"expected_content_version"`
	MediaType              string `json:"media_type"`
	Size                   *int64 `json:"size"`
	SHA256                 string `json:"sha256"`
}
type moveExamStarterWorkspaceEntryRequest struct {
	ExpectedDraftRevision int64  `json:"expected_revision"`
	Path                  string `json:"path"`
}
type removeExamStarterWorkspaceEntryRequest struct {
	ExpectedDraftRevision int64 `json:"expected_revision"`
	Recursive             bool  `json:"recursive,omitempty"`
}
type moveExamStarterWorkspaceEntriesRequest struct {
	ExpectedDraftRevision int64                                  `json:"expected_revision"`
	Moves                 []examStarterWorkspaceEntryMoveRequest `json:"moves"`
}

type examStarterWorkspaceEntryMoveRequest struct {
	EntryID string `json:"entry_id"`
	Path    string `json:"path"`
}

type examStarterWorkspaceMovesResponse struct {
	DraftRevision int64 `json:"draft_revision"`
}

type examStarterWorkspaceEntryResponse struct {
	ID              string             `json:"id"`
	Kind            string             `json:"kind"`
	Path            string             `json:"path"`
	ContentVersion  string             `json:"content_version,omitempty"`
	MediaType       string             `json:"media_type,omitempty"`
	Size            *int64             `json:"size,omitempty"`
	SHA256          string             `json:"sha256,omitempty"`
	CreatedAt       string             `json:"created_at"`
	UpdatedAt       string             `json:"updated_at"`
	UpdatedByUserID string             `json:"updated_by_user_id"`
	UpdatedBy       *personRefResponse `json:"updated_by,omitempty"`
	DraftRevision   int64              `json:"draft_revision,omitempty"`
}
type examStarterWorkspaceListItemResponse struct {
	ID              string             `json:"id"`
	Kind            string             `json:"kind"`
	Path            string             `json:"path"`
	ContentVersion  string             `json:"content_version,omitempty"`
	MediaType       string             `json:"media_type,omitempty"`
	Size            *int64             `json:"size,omitempty"`
	SHA256          string             `json:"sha256,omitempty"`
	CreatedAt       string             `json:"created_at"`
	UpdatedAt       string             `json:"updated_at"`
	UpdatedByUserID string             `json:"updated_by_user_id"`
	UpdatedBy       *personRefResponse `json:"updated_by,omitempty"`
}

func examStarterWorkspaceResource(app *workspace.Service, resolver *people.Resolver) route.Resource {
	h := examStarterWorkspaceHandlers{app: app, people: resolver}
	collection := "/exams/{exam_id}/draft/starter-workspace"
	directories := "/exams/{exam_id}/draft/starter-workspace/directories"
	files := "/exams/{exam_id}/draft/starter-workspace/files"
	entry := "/exams/{exam_id}/draft/starter-workspace/entries/{starter_workspace_entry_id}"
	moves := "/exams/{exam_id}/draft/starter-workspace/moves"
	fileContent := "/exams/{exam_id}/draft/starter-workspace/files/{starter_workspace_entry_id}/content"
	return route.NewResource("exam-starter-workspace",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   collection,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.unavailable",
			},
			Handle: h.list,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        directories,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.conflict",
				"exam.starter_workspace.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.starter_workspace.path_conflict",
				"exam.starter_workspace.parent_not_found",
				"exam.starter_workspace.entry_limit",
			},
			Handle: h.createDirectory,
		},
		route.Endpoint{
			Method:       http.MethodPost,
			Path:         files,
			Auth:         route.AuthPrincipalRequired,
			Idempotency:  route.IdempotencyRequired,
			MaxBodyBytes: examStarterWorkspaceUploadBodyLimit,
			ProtocolName: "exam-starter-workspace-file-upload",
			ProtocolKind: route.ProtocolStreamingUpload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.conflict",
				"exam.starter_workspace.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.starter_workspace.path_conflict",
				"exam.starter_workspace.parent_not_found",
				"exam.starter_workspace.entry_limit",
				"exam.starter_workspace.total_size_limit",
				"exam.starter_workspace.upload_expired",
				"exam.starter_workspace.object_conflict",
			},
			Protocol: h.createFile,
		},
		route.Endpoint{
			Method:      http.MethodPatch,
			Path:        entry,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.conflict",
				"exam.starter_workspace.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.starter_workspace.path_conflict",
				"exam.starter_workspace.parent_not_found",
				"exam.starter_workspace.no_changes",
				"exam.starter_workspace.move_conflict",
			},
			Handle: h.moveEntry,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        moves,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			// Room for a move of every entry at the longest path.
			MaxBodyBytes: 6 << 20,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.conflict",
				"exam.starter_workspace.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.starter_workspace.path_conflict",
				"exam.starter_workspace.parent_not_found",
				"exam.starter_workspace.no_changes",
				"exam.starter_workspace.move_conflict",
			},
			Handle: h.moveEntries,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        entry + "/restore",
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.conflict",
				"exam.starter_workspace.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.starter_workspace.no_changes",
				"exam.starter_workspace.not_in_revision",
				"exam.starter_workspace.entry_kind",
				"exam.starter_workspace.object_conflict",
				"exam.starter_workspace.total_size_limit",
			},
			Handle: h.restoreFile,
		},
		route.Endpoint{
			Method:       http.MethodPut,
			Path:         fileContent,
			Auth:         route.AuthPrincipalRequired,
			Idempotency:  route.IdempotencyRequired,
			MaxBodyBytes: examStarterWorkspaceUploadBodyLimit,
			ProtocolName: "exam-starter-workspace-file-replacement",
			ProtocolKind: route.ProtocolStreamingUpload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.conflict",
				"exam.starter_workspace.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.starter_workspace.total_size_limit",
				"exam.starter_workspace.upload_expired",
				"exam.starter_workspace.object_conflict",
				"exam.starter_workspace.content_conflict",
				"exam.starter_workspace.entry_kind",
			},
			Protocol: h.replaceFile,
		},
		route.Endpoint{
			Method:      http.MethodDelete,
			Path:        entry,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.conflict",
				"exam.starter_workspace.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.starter_workspace.directory_not_empty",
			},
			Handle: h.removeEntry,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         fileContent,
			Auth:         route.AuthPrincipalRequired,
			ProtocolName: "exam-starter-workspace-protected-content",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.unavailable",
			},
			Protocol: h.openFile,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         collection + "/archive",
			Auth:         route.AuthPrincipalRequired,
			ProtocolName: "exam-starter-workspace-archive",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.starter_workspace.invalid",
				"exam.starter_workspace.unavailable",
			},
			Protocol: h.archive,
		},
	)
}

// archive streams the draft's starter tree, or the directory ?path= names,
// as one ZIP whose members keep their workspace paths.
func (h examStarterWorkspaceHandlers) archive(request route.Request) (route.ProtocolResult, error) {
	examID, err := examStarterWorkspaceExamID(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	archive, err := h.app.ArchiveExamStarterWorkspace(request.Context, request.Invocation(), examID, request.QueryValue("path"))
	if err != nil {
		return route.ProtocolResult{}, err
	}

	members := make([]archiveMember, 0, len(archive.Items))
	for _, item := range archive.Items {
		member := archiveMember{name: starterArchiveName(item.Entry.Path, item.Entry.Kind), modified: item.Entry.UpdatedAt}
		if item.Entry.Kind == model.StarterWorkspaceEntryFile {
			member.size = item.Object.SizeBytes
			member.open = func(ctx context.Context) (io.ReadCloser, error) { return archive.Open(ctx, item) }
		}
		members = append(members, member)
	}
	return zipDownload(request.Context, "starter-workspace.zip", members), nil
}

func (h examStarterWorkspaceHandlers) list(request route.Request) (route.Result, error) {
	examID, err := examStarterWorkspaceExamID(request)
	if err != nil {
		return route.Result{}, err
	}

	items, err := h.app.ListExamStarterWorkspace(request.Context, request.Invocation(), examID)
	if err != nil {
		return route.Result{}, err
	}

	ids := make([]model.UserID, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.Entry.UpdatedByUserID)
	}
	refs, err := namePeople(request, h.people, ids...)
	if err != nil {
		return route.Result{}, err
	}
	// The exam capacity policy bounds the starter workspace, so the complete
	// set is paged in canonical path order.
	response, err := route.BoundedList(
		request,
		"Starter Workspace",
		items,
		func(item store.ExamStarterWorkspaceItem) route.BoundedKey {
			return route.BoundedKey{Name: item.Entry.Path, ID: item.Entry.ID.String()}
		},
		func(item store.ExamStarterWorkspaceItem) examStarterWorkspaceListItemResponse {
			response := examStarterWorkspaceListItem(item)
			response.UpdatedBy = personRef(refs, item.Entry.UpdatedByUserID)
			return response
		},
	)
	if err != nil {
		return route.Result{}, err
	}

	return route.JSON(http.StatusOK, response), nil
}

func (h examStarterWorkspaceHandlers) createDirectory(request route.Request) (route.Result, error) {
	examID, err := examStarterWorkspaceExamID(request)
	if err != nil {
		return route.Result{}, err
	}

	var body createExamStarterWorkspaceDirectoryRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}

	result, err := h.app.CreateExamStarterWorkspaceDirectory(request.Context, request.Invocation(), workspace.CreateDirectoryCommand{
		ExamID:                examID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		Path:                  body.Path,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	response, err := h.result(request, result)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusCreated, response), nil
}

func (h examStarterWorkspaceHandlers) createFile(request route.Request) (route.ProtocolResult, error) {
	examID, err := examStarterWorkspaceExamID(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	var metadata examStarterWorkspaceFileUploadMetadata
	content, err := decodeExamResourceMultipart(request.HTTP, &metadata)
	if err != nil {
		return route.ProtocolResult{}, route.InvalidRequest(err)
	}
	if metadata.Size == nil {
		return route.ProtocolResult{}, route.InvalidRequest(errors.New("metadata size is required"))
	}

	result, err := h.app.CreateExamStarterWorkspaceFile(request.Context, request.Invocation(), workspace.CreateFileCommand{
		ExamID:                examID,
		ExpectedDraftRevision: metadata.ExpectedDraftRevision,
		Path:                  metadata.Path,
		MediaType:             metadata.MediaType,
		ExpectedSHA256:        metadata.SHA256,
		Body:                  content,
		Size:                  *metadata.Size,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.ProtocolResult{}, err
	}

	response, err := h.result(request, result)
	if err != nil {
		return route.ProtocolResult{}, err
	}
	return route.StreamingUpload(http.StatusCreated, response), nil
}

func (h examStarterWorkspaceHandlers) moveEntry(request route.Request) (route.Result, error) {
	examID, entryID, err := examStarterWorkspaceIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body moveExamStarterWorkspaceEntryRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}

	result, err := h.app.MoveExamStarterWorkspaceEntry(request.Context, request.Invocation(), workspace.MoveEntryCommand{
		ExamID:                examID,
		EntryID:               entryID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		Path:                  body.Path,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	response, err := h.result(request, result)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, response), nil
}

func (h examStarterWorkspaceHandlers) moveEntries(request route.Request) (route.Result, error) {
	examID, err := examStarterWorkspaceExamID(request)
	if err != nil {
		return route.Result{}, err
	}

	var body moveExamStarterWorkspaceEntriesRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	moves := make([]workspace.EntryMove, len(body.Moves))
	for i, move := range body.Moves {
		entryID, parseErr := model.ParseStarterWorkspaceEntryID(move.EntryID)
		if parseErr != nil {
			return route.Result{}, route.InvalidRequest(fmt.Errorf("moves[%d].entry_id must be an ID", i))
		}
		moves[i] = workspace.EntryMove{EntryID: entryID, Path: move.Path}
	}

	result, err := h.app.MoveExamStarterWorkspaceEntries(request.Context, request.Invocation(), workspace.MoveEntriesCommand{
		ExamID:                examID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		Moves:                 moves,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, examStarterWorkspaceMovesResponse{DraftRevision: result.DraftRevision}), nil
}

func (h examStarterWorkspaceHandlers) restoreFile(request route.Request) (route.Result, error) {
	examID, entryID, err := examStarterWorkspaceIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body restoreExamDraftFileRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	fromRevisionID, err := model.ParseExamRevisionID(body.FromRevisionID)
	if err != nil {
		return route.Result{}, route.InvalidRequest(errors.New("from_revision_id must be an ID"))
	}

	result, err := h.app.RestoreExamStarterWorkspaceFile(request.Context, request.Invocation(), workspace.RestoreFileCommand{
		ExamID:                examID,
		EntryID:               entryID,
		FromRevisionID:        fromRevisionID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	response, err := h.result(request, result)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, response), nil
}

func (h examStarterWorkspaceHandlers) replaceFile(request route.Request) (route.ProtocolResult, error) {
	examID, entryID, err := examStarterWorkspaceIDs(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	var metadata examStarterWorkspaceFileReplacementMetadata
	content, err := decodeExamResourceMultipart(request.HTTP, &metadata)
	if err != nil {
		return route.ProtocolResult{}, route.InvalidRequest(err)
	}
	if metadata.Size == nil {
		return route.ProtocolResult{}, route.InvalidRequest(errors.New("metadata size is required"))
	}

	expectedContentVersion, err := model.ParseWorkspaceContentVersion(metadata.ExpectedContentVersion)
	if err != nil {
		return route.ProtocolResult{}, route.InvalidRequest(err)
	}

	result, err := h.app.ReplaceExamStarterWorkspaceFile(request.Context, request.Invocation(), workspace.ReplaceFileCommand{
		ExamID:                 examID,
		EntryID:                entryID,
		ExpectedDraftRevision:  metadata.ExpectedDraftRevision,
		ExpectedContentVersion: expectedContentVersion,
		MediaType:              metadata.MediaType,
		ExpectedSHA256:         metadata.SHA256,
		Body:                   content,
		Size:                   *metadata.Size,
		IdempotencyKey:         request.IdempotencyKey,
	})
	if err != nil {
		return route.ProtocolResult{}, err
	}

	response, err := h.result(request, result)
	if err != nil {
		return route.ProtocolResult{}, err
	}
	return route.StreamingUpload(http.StatusOK, response), nil
}

func (h examStarterWorkspaceHandlers) removeEntry(request route.Request) (route.Result, error) {
	examID, entryID, err := examStarterWorkspaceIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body removeExamStarterWorkspaceEntryRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}

	_, err = h.app.RemoveExamStarterWorkspaceEntry(request.Context, request.Invocation(), workspace.RemoveEntryCommand{
		ExamID:                examID,
		EntryID:               entryID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		Recursive:             body.Recursive,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	return route.NoContent(), nil
}

func (h examStarterWorkspaceHandlers) openFile(request route.Request) (route.ProtocolResult, error) {
	examID, entryID, err := examStarterWorkspaceIDs(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	opened, err := h.app.OpenExamStarterWorkspaceFile(request.Context, request.Invocation(), examID, entryID)
	if err != nil {
		return route.ProtocolResult{}, err
	}
	if opened.Body == nil {
		return route.ProtocolResult{}, errors.New("Starter Workspace application returned incomplete content")
	}

	etag := `"` + opened.SHA256 + `"`
	headers := http.Header{"Content-Type": {opened.MediaType}, "Cache-Control": {"private, no-store"}, "ETag": {etag}}
	untrustedWorkspaceContentHeaders(headers)
	if request.HTTP.Header.Get("If-None-Match") == etag {
		_ = opened.Body.Close()
		return route.NotModified(opened.SizeBytes).WithHeaders(headers), nil
	}

	return route.BinaryDownload(opened.Body, opened.SizeBytes).WithHeaders(headers), nil
}

func examStarterWorkspaceExamID(request route.Request) (model.ExamID, error) {
	examID, err := route.PathID[model.ExamID](request, "exam_id")
	if err != nil {
		return "", err
	}
	return examID, nil
}

func examStarterWorkspaceIDs(request route.Request) (model.ExamID, model.StarterWorkspaceEntryID, error) {
	examID, err := examStarterWorkspaceExamID(request)
	if err != nil {
		return "", "", err
	}
	entryID, err := route.PathID[model.StarterWorkspaceEntryID](request, "starter_workspace_entry_id")
	if err != nil {
		return "", "", err
	}
	return examID, entryID, nil
}

// result presents one change with its editor named.
func (h examStarterWorkspaceHandlers) result(request route.Request, result workspace.Result) (examStarterWorkspaceEntryResponse, error) {
	refs, err := namePeople(request, h.people, result.Entry.UpdatedByUserID)
	if err != nil {
		return examStarterWorkspaceEntryResponse{}, err
	}
	response := examStarterWorkspaceResultResponse(result)
	response.UpdatedBy = personRef(refs, result.Entry.UpdatedByUserID)
	return response, nil
}

func examStarterWorkspaceResultResponse(result workspace.Result) examStarterWorkspaceEntryResponse {
	item := examStarterWorkspaceListItem(store.ExamStarterWorkspaceItem{Entry: result.Entry, Object: result.Object})
	return examStarterWorkspaceEntryResponse{
		ID:              item.ID,
		Kind:            item.Kind,
		Path:            item.Path,
		ContentVersion:  item.ContentVersion,
		MediaType:       item.MediaType,
		Size:            item.Size,
		SHA256:          item.SHA256,
		CreatedAt:       item.CreatedAt,
		UpdatedAt:       item.UpdatedAt,
		UpdatedByUserID: item.UpdatedByUserID,
		DraftRevision:   result.DraftRevision,
	}
}

func examStarterWorkspaceListItem(item store.ExamStarterWorkspaceItem) examStarterWorkspaceListItemResponse {
	entry := item.Entry
	response := examStarterWorkspaceListItemResponse{
		ID:              entry.ID.String(),
		Kind:            string(entry.Kind),
		Path:            entry.Path,
		CreatedAt:       model.FormatRFC3339(entry.CreatedAt),
		UpdatedAt:       model.FormatRFC3339(entry.UpdatedAt),
		UpdatedByUserID: entry.UpdatedByUserID.String(),
	}
	if item.Object != nil {
		size := item.Object.SizeBytes
		response.ContentVersion = item.Object.ContentVersion.String()
		response.MediaType = item.Object.MediaType
		response.Size = &size
		response.SHA256 = item.Object.SHA256
	}

	return response
}
