// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/people"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// requestScreenClipRequest asks for a range of the candidate's recorded
// screen: from_session_start with an end, or a start and an end.
type requestScreenClipRequest struct {
	FromSessionStart *bool  `json:"from_session_start"`
	Start            string `json:"start,omitempty"`
	End              string `json:"end"`
	Reason           string `json:"reason"`
}

type screenClipRangeResponse struct {
	FromSessionStart bool   `json:"from_session_start"`
	Start            string `json:"start,omitempty"`
	End              string `json:"end"`
}

// screenClipResponse is a clip without its private reason.
type screenClipResponse struct {
	ID            string                  `json:"id"`
	ExamAttemptID string                  `json:"exam_attempt_id"`
	Source        string                  `json:"source"`
	State         string                  `json:"state"`
	Failure       string                  `json:"failure,omitempty"`
	Range         screenClipRangeResponse `json:"range"`
	RequestedAt   string                  `json:"requested_at"`
	UpdatedAt     string                  `json:"updated_at"`
	Revision      int64                   `json:"revision"`
}

// managedScreenClipResponse is a clip as its attempt's managers and reviewers
// list it. An incident clip names its Flag; a manager clip names who asked
// for it and, to the sitting's managers only, why.
type managedScreenClipResponse struct {
	ID              string                  `json:"id"`
	ExamAttemptID   string                  `json:"exam_attempt_id"`
	Source          string                  `json:"source"`
	State           string                  `json:"state"`
	Failure         string                  `json:"failure,omitempty"`
	Range           screenClipRangeResponse `json:"range"`
	RequestedAt     string                  `json:"requested_at"`
	UpdatedAt       string                  `json:"updated_at"`
	Revision        int64                   `json:"revision"`
	IntegrityFlagID string                  `json:"integrity_flag_id,omitempty"`
	RequestedBy     *personRefResponse      `json:"requested_by,omitempty"`
	Reason          string                  `json:"reason,omitempty"`
}

func managedScreenClipResponseFrom(clip store.ExamAttemptManagedScreenClip, refs people.Refs) managedScreenClipResponse {
	view := screenClipResponseFromView(clip.ExamAttemptScreenClipView)
	return managedScreenClipResponse{
		ID: view.ID, ExamAttemptID: view.ExamAttemptID, Source: view.Source, State: view.State, Failure: view.Failure,
		Range: view.Range, RequestedAt: view.RequestedAt, UpdatedAt: view.UpdatedAt, Revision: view.Revision,
		IntegrityFlagID: clip.FlagID.String(),
		RequestedBy:     personRef(refs, clip.RequestedByUserID),
		Reason:          clip.PrivateReason,
	}
}

func screenClipResponseFromView(clip store.ExamAttemptScreenClipView) screenClipResponse {
	response := screenClipResponse{
		ID: clip.ID.String(), ExamAttemptID: clip.AttemptID.String(), Source: string(clip.Source),
		State: string(clip.State), Failure: string(clip.Failure),
		Range:       screenClipRangeResponse{FromSessionStart: clip.Range.FromSessionStart, End: model.FormatRFC3339(clip.Range.End)},
		RequestedAt: model.FormatRFC3339(clip.RequestedAt), UpdatedAt: model.FormatRFC3339(clip.UpdatedAt),
		Revision: clip.Revision,
	}
	if !clip.Range.Start.IsZero() {
		response.Range.Start = model.FormatRFC3339(clip.Range.Start)
	}
	return response
}

func (h examAttemptHandlers) requestScreenClip(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}
	var body requestScreenClipRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	clipRange, err := body.screenClipRange()
	if err != nil {
		return route.Result{}, route.InvalidRequest(err)
	}

	result, err := h.integrity.RequestScreenClip(request.Context, request.Invocation(), integrity.RequestScreenClipCommand{
		ExamID: examID, SittingID: sittingID, AttemptID: attemptID,
		Range: clipRange, PrivateReason: body.Reason, IdempotencyKey: request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	return route.JSON(status, screenClipResponseFromView(result.Clip)).WithHeaders(noStoreHeaders()), nil
}

func (b requestScreenClipRequest) screenClipRange() (model.ScreenClipRange, error) {
	end, err := model.ParseRFC3339(b.End)
	if err != nil {
		return model.ScreenClipRange{}, errors.New("end must be an RFC 3339 instant")
	}
	switch {
	case b.FromSessionStart == nil:
		return model.ScreenClipRange{}, errors.New("from_session_start is required")
	case *b.FromSessionStart && b.Start == "":
		return model.ScreenClipRange{FromSessionStart: true, End: end}, nil
	case !*b.FromSessionStart && b.Start != "":
		begin, parseErr := model.ParseRFC3339(b.Start)
		if parseErr != nil {
			return model.ScreenClipRange{}, errors.New("start must be an RFC 3339 instant")
		}
		return model.ScreenClipRange{Start: begin, End: end}, nil
	default:
		return model.ScreenClipRange{}, errors.New("give either from_session_start or start")
	}
}

func (h examAttemptHandlers) pendingScreenClips(request route.Request) (route.Result, error) {
	access, err := candidateAccess(request)
	if err != nil {
		return route.Result{}, err
	}
	clips, err := h.integrity.PendingScreenClips(request.Context, request.Invocation(), access)
	if err != nil {
		return route.Result{}, err
	}
	response, err := route.BoundedList(
		request,
		"screen_clip_request",
		clips,
		screenClipListKey,
		screenClipResponseFromView,
	)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, response).WithHeaders(privateNoStoreHeaders()), nil
}

func (h examAttemptHandlers) takeScreenClip(request route.Request) (route.Result, error) {
	access, err := candidateAccess(request)
	if err != nil {
		return route.Result{}, err
	}
	clipID, err := route.PathID[model.ScreenClipID](request, "screen_clip_id")
	if err != nil {
		return route.Result{}, err
	}
	clip, err := h.integrity.TakeScreenClip(request.Context, request.Invocation(), access, clipID)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, screenClipResponseFromView(clip)).WithHeaders(privateNoStoreHeaders()), nil
}

// beginScreenClipUploadRequest declares the clip Desktop is about to upload.
type beginScreenClipUploadRequest struct {
	MediaType   string   `json:"media_type"`
	SizeBytes   int64    `json:"size_bytes"`
	ChunkSHA256 []string `json:"chunk_sha256"`
}

// screenClipUploadResponse is where an upload stands. Chunks are numbered
// from 1; received_chunks lists the ones that arrived, in order.
type screenClipUploadResponse struct {
	Clip           screenClipResponse `json:"clip"`
	ChunkBytes     int64              `json:"chunk_bytes"`
	ChunkCount     int                `json:"chunk_count"`
	ReceivedChunks []int              `json:"received_chunks"`
	ContentDigest  string             `json:"content_digest"`
}

// completeScreenClipUploadRequest finishes an upload with the installation
// key's signature over the clip's content digest.
type completeScreenClipUploadRequest struct {
	ContentDigest string `json:"content_digest"`
	Signature     string `json:"signature"`
}

type screenClipChunkResponse struct {
	Chunk int `json:"chunk"`
}

func (h examAttemptHandlers) beginScreenClipUpload(request route.Request) (route.Result, error) {
	access, err := screenClipUploadAccess(request)
	if err != nil {
		return route.Result{}, err
	}
	clipID, err := route.PathID[model.ScreenClipID](request, "screen_clip_id")
	if err != nil {
		return route.Result{}, err
	}
	var body beginScreenClipUploadRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	clip, err := h.integrity.BeginScreenClipUpload(request.Context, request.Invocation(), integrity.BeginScreenClipUploadCommand{
		Access: access, ClipID: clipID,
		Upload: model.ScreenClipUpload{MediaType: body.MediaType, SizeBytes: body.SizeBytes, ChunkSHA256: body.ChunkSHA256},
	})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, screenClipUploadResponseFrom(store.ExamAttemptScreenClipUploadStatus{
		Clip: clip, Received: []int{},
	})).WithHeaders(privateNoStoreHeaders()), nil
}

func (h examAttemptHandlers) screenClipUploadStatus(request route.Request) (route.Result, error) {
	access, err := screenClipUploadAccess(request)
	if err != nil {
		return route.Result{}, err
	}
	clipID, err := route.PathID[model.ScreenClipID](request, "screen_clip_id")
	if err != nil {
		return route.Result{}, err
	}
	status, err := h.integrity.ScreenClipUploadStatus(request.Context, request.Invocation(), access, clipID)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, screenClipUploadResponseFrom(status)).WithHeaders(privateNoStoreHeaders()), nil
}

func (h examAttemptHandlers) uploadScreenClipChunk(request route.Request) (route.ProtocolResult, error) {
	access, err := screenClipUploadAccess(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}
	clipID, err := route.PathID[model.ScreenClipID](request, "screen_clip_id")
	if err != nil {
		return route.ProtocolResult{}, err
	}
	number, err := strconv.Atoi(request.Params["chunk"])
	if err != nil || request.HTTP == nil || request.HTTP.Body == nil ||
		request.HTTP.ContentLength < 1 || request.HTTP.ContentLength > model.ScreenClipChunkBytes {
		return route.ProtocolResult{}, route.InvalidRequest(errors.New("a chunk number and its exact Content-Length are required"))
	}
	if err = h.integrity.UploadScreenClipChunk(request.Context, request.Invocation(), integrity.UploadScreenClipChunkCommand{
		Access: access, ClipID: clipID, Index: number - 1, Body: request.HTTP.Body, Size: request.HTTP.ContentLength,
	}); err != nil {
		return route.ProtocolResult{}, err
	}
	return route.StreamingUpload(http.StatusOK, screenClipChunkResponse{Chunk: number}).WithHeaders(privateNoStoreHeaders()), nil
}

func (h examAttemptHandlers) completeScreenClipUpload(request route.Request) (route.Result, error) {
	access, err := screenClipUploadAccess(request)
	if err != nil {
		return route.Result{}, err
	}
	clipID, err := route.PathID[model.ScreenClipID](request, "screen_clip_id")
	if err != nil {
		return route.Result{}, err
	}
	var body completeScreenClipUploadRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	clip, err := h.integrity.CompleteScreenClipUpload(request.Context, request.Invocation(), integrity.CompleteScreenClipUploadCommand{
		Access: access, ClipID: clipID, ContentDigest: body.ContentDigest, Signature: body.Signature,
	})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, screenClipResponseFromView(clip)).WithHeaders(privateNoStoreHeaders()), nil
}

func screenClipUploadResponseFrom(status store.ExamAttemptScreenClipUploadStatus) screenClipUploadResponse {
	upload := status.Clip.Upload
	response := screenClipUploadResponse{
		Clip: screenClipResponseFromView(status.Clip), ChunkBytes: model.ScreenClipChunkBytes,
		ChunkCount: upload.ChunkCount(), ReceivedChunks: make([]int, 0, len(status.Received)),
		ContentDigest: upload.Digest(),
	}
	for _, index := range status.Received {
		response.ReceivedChunks = append(response.ReceivedChunks, index+1)
	}
	return response
}

func (h examAttemptHandlers) listScreenClips(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}
	clips, err := h.integrity.ListScreenClips(request.Context, request.Invocation(), examID, sittingID, attemptID)
	if err != nil {
		return route.Result{}, err
	}
	requesters := make([]model.UserID, 0, len(clips))
	for _, clip := range clips {
		requesters = append(requesters, clip.RequestedByUserID)
	}
	refs, err := namePeople(request, h.people, requesters...)
	if err != nil {
		return route.Result{}, err
	}
	response, err := route.BoundedList(
		request,
		"screen_clip",
		clips,
		func(clip store.ExamAttemptManagedScreenClip) route.BoundedKey {
			return screenClipListKey(clip.ExamAttemptScreenClipView)
		},
		func(clip store.ExamAttemptManagedScreenClip) managedScreenClipResponse {
			return managedScreenClipResponseFrom(clip, refs)
		},
	)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

// playScreenClip serves a ready clip, whole or by one byte range, so a
// player can seek without downloading the clip first.
func (h examAttemptHandlers) playScreenClip(request route.Request) (route.ProtocolResult, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.ProtocolResult{}, err
	}
	clipID, err := route.PathID[model.ScreenClipID](request, "screen_clip_id")
	if err != nil {
		return route.ProtocolResult{}, err
	}
	clip, err := h.integrity.PlayScreenClip(request.Context, request.Invocation(), integrity.ScreenClipQuery{
		ExamID: examID, SittingID: sittingID, AttemptID: attemptID, ClipID: clipID,
	})
	if err != nil {
		return route.ProtocolResult{}, err
	}
	byteRange, partial, err := route.ParseByteRange(request.HTTP.Header.Get("Range"), clip.SizeBytes)
	if err != nil {
		return route.ProtocolResult{}, route.InvalidRequest(err)
	}
	body, err := clip.Open(byteRange.Start, byteRange.Length)
	if err != nil {
		return route.ProtocolResult{}, err
	}
	headers := http.Header{
		"Content-Type":  {clip.MediaType},
		"Cache-Control": {"private, no-store"},
		"Accept-Ranges": {"bytes"},
	}
	if partial {
		return route.PartialDownload(body, byteRange.Start, byteRange.Length, clip.SizeBytes).WithHeaders(headers), nil
	}
	return route.BinaryDownload(body, byteRange.Length).WithHeaders(headers), nil
}

// screenClipUploadAccess reads the candidate access of an upload. The attempt
// credential and connection headers come together while the participation
// that took the clip is live; after it closes they are omitted, and the store
// decides from the recorded closure whether the upload may continue.
func screenClipUploadAccess(request route.Request) (participation.CandidateAccess, error) {
	attemptID, err := route.PathID[model.ExamAttemptID](request, "exam_attempt_id")
	if err != nil {
		return participation.CandidateAccess{}, err
	}
	access := participation.CandidateAccess{AttemptID: attemptID}
	if len(request.HTTP.Header.Values(candidateAttemptCredentialHeader)) > 0 ||
		len(request.HTTP.Header.Values(candidateAttemptConnectionHeader)) > 0 {
		headers, headerErr := candidateAttemptAccessHeaders(request.HTTP)
		if headerErr != nil {
			return access, route.InvalidRequest(headerErr)
		}
		access.ConnectionID, access.ContinuityCredential = headers.ConnectionID, headers.ContinuityCredential
	}
	return access, nil
}

// screenClipListKey orders clips by when they were requested.
func screenClipListKey(clip store.ExamAttemptScreenClipView) route.BoundedKey {
	return route.BoundedKey{At: clip.RequestedAt, ID: clip.ID.String()}
}
