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
	"mime/multipart"
	"net/http"

	"github.com/sudosylabs/proctor/server/app/people"

	"github.com/sudosylabs/proctor/server/app/exam/resource"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const examResourceUploadBodyLimit = model.ExamResourceMaximumBytes + 64*1024
const examResourceMetadataLimit = 32 * 1024

// examResourceHandlers serves the files attached to an exam draft.
type examResourceHandlers struct {
	app    *resource.Service
	people *people.Resolver
}
type examResourceUploadMetadata struct {
	ExpectedDraftRevision int64  `json:"expected_revision"`
	DisplayName           string `json:"display_name"`
	DescriptionMarkdown   string `json:"description_markdown,omitempty"`
	MediaType             string `json:"media_type"`
	Size                  *int64 `json:"size"`
	SHA256                string `json:"sha256"`
}
type examResourceContentReplacementMetadata struct {
	ExpectedDraftRevision int64  `json:"expected_revision"`
	MediaType             string `json:"media_type"`
	Size                  *int64 `json:"size"`
	SHA256                string `json:"sha256"`
}
type editExamResourceMetadataRequest struct {
	ExpectedDraftRevision int64   `json:"expected_revision"`
	DisplayName           *string `json:"display_name"`
	DescriptionMarkdown   *string `json:"description_markdown"`
}
type restoreExamDraftFileRequest struct {
	ExpectedDraftRevision int64  `json:"expected_revision"`
	FromRevisionID        string `json:"from_revision_id"`
}
type reorderExamResourcesRequest struct {
	ExpectedDraftRevision int64    `json:"expected_revision"`
	ResourceIDs           []string `json:"resource_ids"`
}
type removeExamResourceRequest struct {
	ExpectedDraftRevision int64 `json:"expected_revision"`
}
type examResourceResponse struct {
	ID                  string             `json:"id"`
	DisplayName         string             `json:"display_name"`
	DescriptionMarkdown string             `json:"description_markdown"`
	Position            int                `json:"position"`
	ContentRevisionID   string             `json:"content_revision_id"`
	MediaType           string             `json:"media_type"`
	Size                int64              `json:"size"`
	SHA256              string             `json:"sha256"`
	UpdatedAt           string             `json:"updated_at"`
	UpdatedByUserID     string             `json:"updated_by_user_id"`
	UpdatedBy           *personRefResponse `json:"updated_by,omitempty"`
	DraftRevision       int64              `json:"draft_revision"`
}

// examResourceReceiptResponse is what a command did to the draft's resources:
// the draft revision it left, which is the expected revision of the next
// change, and whether it changed anything. A repeated request gets the receipt
// of the first, even after later changes; read the resources for what they are
// now.
type examResourceReceiptResponse struct {
	ExamID     string `json:"exam_id"`
	ResourceID string `json:"resource_id,omitempty"`
	Revision   int64  `json:"revision"`
	Changed    bool   `json:"changed"`
}

func examResourceReceiptFrom(examID model.ExamID, receipt store.ExamResourceReceipt) examResourceReceiptResponse {
	response := examResourceReceiptResponse{ExamID: examID.String(), Revision: receipt.DraftRevision, Changed: receipt.Changed}
	if receipt.ResourceID.IsValid() {
		response.ResourceID = receipt.ResourceID.String()
	}
	return response
}

// examResourceResource is the HTTP resource of the exam resource entity, hence
// the doubled word; examResource is the exam's.
func examResourceResource(app *resource.Service, resolver *people.Resolver) route.Resource {
	h := examResourceHandlers{app: app, people: resolver}
	collection := "/exams/{exam_id}/draft/resources"
	member := "/exams/{exam_id}/draft/resources/{exam_resource_id}"
	order := "/exams/{exam_id}/draft/resources/order"
	content := "/exams/{exam_id}/draft/resources/{exam_resource_id}/content"
	return route.NewResource(
		"exam-resources",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   collection,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.resource.invalid",
				"exam.resource.unavailable",
			},
			Handle: h.list,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         collection + "/archive",
			Auth:         route.AuthPrincipalRequired,
			ProtocolName: "exam-resources-archive",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.resource.invalid",
				"exam.resource.unavailable",
			},
			Protocol: h.archive,
		},
		route.Endpoint{
			Method:       http.MethodPost,
			Path:         collection,
			Auth:         route.AuthPrincipalRequired,
			Idempotency:  route.IdempotencyRequired,
			MaxBodyBytes: examResourceUploadBodyLimit,
			ProtocolName: "exam-resource-upload",
			ProtocolKind: route.ProtocolStreamingUpload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.resource.invalid",
				"exam.resource.conflict",
				"exam.resource.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"service.busy",
				"exam.resource.content_invalid",
				"exam.resource.limit",
				"exam.resource.upload_invalid",
				"exam.resource.revision_conflict",
			},
			Protocol: h.create,
		},
		route.Endpoint{
			Method:      http.MethodPatch,
			Path:        member,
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
				"exam.resource.invalid",
				"exam.resource.conflict",
				"exam.resource.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.resource.revision_conflict",
			},
			Handle: h.editMetadata,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        member + "/restore",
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
				"exam.resource.invalid",
				"exam.resource.conflict",
				"exam.resource.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.resource.not_in_revision",
				"exam.resource.limit",
				"exam.resource.revision_conflict",
			},
			Handle: h.restoreContent,
		},
		route.Endpoint{
			Method:      http.MethodPut,
			Path:        order,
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
				"exam.resource.invalid",
				"exam.resource.conflict",
				"exam.resource.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.resource.order_invalid",
			},
			Handle: h.reorder,
		},
		route.Endpoint{
			Method:       http.MethodPut,
			Path:         content,
			Auth:         route.AuthPrincipalRequired,
			Idempotency:  route.IdempotencyRequired,
			MaxBodyBytes: examResourceUploadBodyLimit,
			ProtocolName: "exam-resource-content-replacement",
			ProtocolKind: route.ProtocolStreamingUpload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.archived",
				"exam.draft.revision_conflict",
				"exam.resource.invalid",
				"exam.resource.conflict",
				"exam.resource.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"service.busy",
				"exam.resource.content_invalid",
				"exam.resource.upload_invalid",
				"exam.resource.revision_conflict",
			},
			Protocol: h.replaceContent,
		},
		route.Endpoint{
			Method:      http.MethodDelete,
			Path:        member,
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
				"exam.resource.invalid",
				"exam.resource.conflict",
				"exam.resource.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.resource.revision_conflict",
			},
			Handle: h.remove,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         content,
			Auth:         route.AuthPrincipalRequired,
			ProtocolName: "exam-resource-protected-content",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.resource.invalid",
				"exam.resource.unavailable",
			},
			Protocol: h.open,
		},
	)
}

// archive streams every draft resource as one ZIP, named by position and
// display name.
func (h examResourceHandlers) archive(request route.Request) (route.ProtocolResult, error) {
	examID, err := examResourceExamID(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	archive, err := h.app.ArchiveExamResources(request.Context, request.Invocation(), examID)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	members := make([]archiveMember, 0, len(archive.Records))
	for _, record := range archive.Records {
		members = append(members, archiveMember{
			name:     resourceArchiveName(record.Resource.Position, record.Resource.DisplayName, model.ExamResourceMediaType(record.Rendition.MediaType)),
			size:     record.Rendition.Size,
			modified: record.Resource.UpdatedAt,
			open:     func(ctx context.Context) (io.ReadCloser, error) { return archive.Open(ctx, record) },
		})
	}
	return zipDownload(request.Context, "resources.zip", members), nil
}

func (h examResourceHandlers) list(request route.Request) (route.Result, error) {
	examID, err := examResourceExamID(request)
	if err != nil {
		return route.Result{}, err
	}

	items, err := h.app.ListExamResources(request.Context, request.Invocation(), examID)
	if err != nil {
		return route.Result{}, err
	}

	present, err := h.present(request, items...)
	if err != nil {
		return route.Result{}, err
	}
	// The exam capacity policy bounds the draft's resources, so the complete
	// ordered set is paged by position.
	response, err := route.BoundedList(
		request,
		"Exam Resource",
		items,
		func(item store.ExamResourceRecord) route.BoundedKey {
			return route.BoundedKey{Name: fmt.Sprintf("%08d", item.Resource.Position), ID: item.Resource.ID.String()}
		},
		present,
	)
	if err != nil {
		return route.Result{}, err
	}

	return route.JSON(http.StatusOK, response), nil
}
func (h examResourceHandlers) create(request route.Request) (route.ProtocolResult, error) {
	examID, err := examResourceExamID(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	var metadata examResourceUploadMetadata
	content, err := decodeExamResourceMultipart(request.HTTP, &metadata)
	if err != nil {
		return route.ProtocolResult{}, route.InvalidRequest(err)
	}
	if metadata.Size == nil {
		return route.ProtocolResult{}, route.InvalidRequest(errors.New("size is required"))
	}

	result, err := h.app.CreateExamResource(request.Context, request.Invocation(), resource.CreateCommand{
		ExamID:                examID,
		ExpectedDraftRevision: metadata.ExpectedDraftRevision,
		DisplayName:           metadata.DisplayName,
		DescriptionMarkdown:   metadata.DescriptionMarkdown,
		MediaType:             model.ExamResourceMediaType(metadata.MediaType),
		Body:                  content,
		Size:                  *metadata.Size,
		ExpectedSHA256:        metadata.SHA256,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.ProtocolResult{}, err
	}

	return route.StreamingUpload(http.StatusCreated, examResourceReceiptFrom(examID, result)), nil
}
func (h examResourceHandlers) replaceContent(request route.Request) (route.ProtocolResult, error) {
	examID, resourceID, err := examResourceIDs(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	var metadata examResourceContentReplacementMetadata
	content, err := decodeExamResourceMultipart(request.HTTP, &metadata)
	if err != nil {
		return route.ProtocolResult{}, route.InvalidRequest(err)
	}
	if metadata.Size == nil {
		return route.ProtocolResult{}, route.InvalidRequest(errors.New("size is required"))
	}

	result, err := h.app.ReplaceExamResourceContent(request.Context, request.Invocation(), resource.ReplaceContentCommand{
		ExamID:                examID,
		ResourceID:            resourceID,
		ExpectedDraftRevision: metadata.ExpectedDraftRevision,
		MediaType:             model.ExamResourceMediaType(metadata.MediaType),
		Body:                  content,
		Size:                  *metadata.Size,
		ExpectedSHA256:        metadata.SHA256,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.ProtocolResult{}, err
	}

	return route.StreamingUpload(http.StatusOK, examResourceReceiptFrom(examID, result)), nil
}
func (h examResourceHandlers) editMetadata(request route.Request) (route.Result, error) {
	examID, resourceID, err := examResourceIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body editExamResourceMetadataRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	if body.DisplayName == nil && body.DescriptionMarkdown == nil {
		return route.Result{}, route.InvalidRequest(errors.New("at least one metadata field is required"))
	}

	result, err := h.app.EditExamResourceMetadata(request.Context, request.Invocation(), resource.EditMetadataCommand{
		ExamID:                examID,
		ResourceID:            resourceID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		DisplayName:           body.DisplayName,
		DescriptionMarkdown:   body.DescriptionMarkdown,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	return route.JSON(http.StatusOK, examResourceReceiptFrom(examID, result)), nil
}
func (h examResourceHandlers) restoreContent(request route.Request) (route.Result, error) {
	examID, resourceID, err := examResourceIDs(request)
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

	result, err := h.app.RestoreExamResourceContent(request.Context, request.Invocation(), resource.RestoreContentCommand{
		ExamID:                examID,
		ResourceID:            resourceID,
		FromRevisionID:        fromRevisionID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	return route.JSON(http.StatusOK, examResourceReceiptFrom(examID, result)), nil
}

func (h examResourceHandlers) reorder(request route.Request) (route.Result, error) {
	examID, err := examResourceExamID(request)
	if err != nil {
		return route.Result{}, err
	}

	var body reorderExamResourcesRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}

	ids := make([]model.ExamResourceID, len(body.ResourceIDs))
	for i, raw := range body.ResourceIDs {
		id, parseErr := model.ParseExamResourceID(raw)
		if parseErr != nil {
			return route.Result{}, route.InvalidRequest(parseErr)
		}

		ids[i] = id
	}

	result, err := h.app.ReorderExamResources(request.Context, request.Invocation(), resource.ReorderCommand{
		ExamID:                examID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		ResourceIDs:           ids,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, examResourceReceiptFrom(examID, result)), nil
}
func (h examResourceHandlers) remove(request route.Request) (route.Result, error) {
	examID, resourceID, err := examResourceIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body removeExamResourceRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}

	result, err := h.app.RemoveExamResource(request.Context, request.Invocation(), resource.RemoveCommand{
		ExamID:                examID,
		ResourceID:            resourceID,
		ExpectedDraftRevision: body.ExpectedDraftRevision,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	return route.JSON(http.StatusOK, examResourceReceiptFrom(examID, result)), nil
}
func (h examResourceHandlers) open(request route.Request) (route.ProtocolResult, error) {
	examID, resourceID, err := examResourceIDs(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}

	opened, err := h.app.OpenExamResource(request.Context, request.Invocation(), examID, resourceID)
	if err != nil {
		return route.ProtocolResult{}, err
	}
	if opened.Body == nil || opened.Record.Resource == nil || opened.Record.Rendition == nil {
		return route.ProtocolResult{}, errors.New("exam resource application returned incomplete content")
	}

	etag := `"` + opened.Record.Rendition.SHA256 + `"`
	headers := http.Header{"Content-Type": {opened.Record.Rendition.MediaType}, "Cache-Control": {"private, max-age=300"}, "ETag": {etag}}
	if request.HTTP.Header.Get("If-None-Match") == etag {
		_ = opened.Body.Close()
		return route.NotModified(opened.Record.Rendition.Size).WithHeaders(headers), nil
	}

	return route.BinaryDownload(opened.Body, opened.Record.Rendition.Size).WithHeaders(headers), nil
}

func examResourceExamID(request route.Request) (model.ExamID, error) {
	id, err := route.PathID[model.ExamID](request, "exam_id")
	if err != nil {
		return "", err
	}
	return id, nil
}
func examResourceIDs(request route.Request) (model.ExamID, model.ExamResourceID, error) {
	examID, err := examResourceExamID(request)
	if err != nil {
		return "", "", err
	}
	resourceID, err := route.PathID[model.ExamResourceID](request, "exam_resource_id")
	if err != nil {
		return "", "", err
	}
	return examID, resourceID, nil
}

// present names the editors of records and returns their presenter.
func (h examResourceHandlers) present(request route.Request, records ...store.ExamResourceRecord) (func(store.ExamResourceRecord) examResourceResponse, error) {
	ids := make([]model.UserID, 0, len(records))
	for _, record := range records {
		if record.Resource != nil {
			ids = append(ids, record.Resource.UpdatedByUserID)
		}
	}
	refs, err := namePeople(request, h.people, ids...)
	if err != nil {
		return nil, err
	}
	return func(record store.ExamResourceRecord) examResourceResponse {
		response := examResourceResponseFromRecord(record)
		if record.Resource != nil {
			response.UpdatedBy = personRef(refs, record.Resource.UpdatedByUserID)
		}
		return response
	}, nil
}

func examResourceResponseFromRecord(record store.ExamResourceRecord) examResourceResponse {
	r, x := record.Resource, record.Rendition
	if r == nil || x == nil {
		return examResourceResponse{}
	}

	return examResourceResponse{
		ID:                  r.ID.String(),
		DisplayName:         r.DisplayName,
		DescriptionMarkdown: r.DescriptionMarkdown,
		Position:            r.Position,
		ContentRevisionID:   r.SelectedFileRevisionID.String(),
		MediaType:           x.MediaType,
		Size:                x.Size,
		SHA256:              x.SHA256,
		UpdatedAt:           model.TimeUTC(r.UpdatedAt).Format("2006-01-02T15:04:05.999999999Z07:00"),
		UpdatedByUserID:     r.UpdatedByUserID.String(),
		DraftRevision:       record.DraftRevision,
	}
}

func decodeExamResourceMultipart[T any](request *http.Request, target *T) (io.Reader, error) {
	if request == nil || target == nil {
		return nil, errors.New("request is required")
	}

	reader, err := request.MultipartReader()
	if err != nil {
		return nil, errors.New("multipart/form-data is required")
	}

	metadata, err := reader.NextPart()
	if err != nil {
		return nil, errors.New("metadata part is required")
	}

	defer metadata.Close()
	if metadata.FormName() != "metadata" || metadata.FileName() != "" {
		return nil, errors.New("metadata must be the first non-file part")
	}

	raw, err := io.ReadAll(io.LimitReader(metadata, examResourceMetadataLimit+1))
	if err != nil || len(raw) > examResourceMetadataLimit {
		return nil, errors.New("metadata is invalid")
	}
	if err = route.DecodeJSONObject(raw, target); err != nil {
		return nil, errors.New("metadata is invalid")
	}

	content, err := reader.NextPart()
	if err != nil {
		return nil, errors.New("content part is required")
	}

	if content.FormName() != "content" {
		_ = content.Close()
		return nil, errors.New("content must be the second part")
	}

	return &exactMultipartContent{part: content, reader: reader}, nil
}

type exactMultipartContent struct {
	part   *multipart.Part
	reader *multipart.Reader
	done   bool
}

func (r *exactMultipartContent) Read(buffer []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	n, err := r.part.Read(buffer)
	if !errors.Is(err, io.EOF) {
		return n, err
	}
	_ = r.part.Close()
	next, nextErr := r.reader.NextPart()
	if nextErr == nil {
		_ = next.Close()
		r.done = true
		return n, errors.New("unexpected multipart part")
	}
	if !errors.Is(nextErr, io.EOF) {
		r.done = true
		return n, nextErr
	}
	r.done = true
	return n, io.EOF
}
