// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/workspace"
	"github.com/sudosylabs/proctor/server/app/people"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

const (
	candidateAttemptCredentialHeader = "X-Proctor-Attempt-Credential"
	candidateAttemptConnectionHeader = "X-Proctor-Attempt-Connection-ID"
	sittingCandidateStatusCursorKind = "sitting_candidate_status"
)

type candidateAttemptHeaderAccess struct {
	ConnectionID         model.AttemptConnectionID
	ContinuityCredential string
}

// candidateAttemptAccessHeaders reads the continuity credential only from its
// header, never from the URL, and the value must never be echoed, logged or
// put in a problem. Every bad value fails the same way so a client cannot tell
// which selector was wrong.
func candidateAttemptAccessHeaders(request *http.Request) (candidateAttemptHeaderAccess, error) {
	if request == nil {
		return candidateAttemptHeaderAccess{}, errors.New("candidate Attempt headers are required")
	}
	credentials := request.Header.Values(candidateAttemptCredentialHeader)
	connections := request.Header.Values(candidateAttemptConnectionHeader)
	if len(credentials) != 1 || len(connections) != 1 || !model.IsValidCredentialToken(credentials[0]) {
		return candidateAttemptHeaderAccess{}, errors.New("one canonical candidate Attempt credential and Connection ID are required")
	}
	connectionID, err := model.ParseAttemptConnectionID(connections[0])
	if err != nil {
		return candidateAttemptHeaderAccess{}, errors.New("one canonical candidate Attempt credential and Connection ID are required")
	}
	return candidateAttemptHeaderAccess{ConnectionID: connectionID, ContinuityCredential: credentials[0]}, nil
}

type examAttemptHandlers struct {
	views          *attempt.Service
	participations *participation.Service
	integrity      *integrity.Service
	submissions    *submission.Service
	workspaces     *workspace.Service
	people         *people.Resolver
}

func examAttemptResource(
	views *attempt.Service,
	participations *participation.Service,
	integrity *integrity.Service,
	submissions *submission.Service,
	workspaces *workspace.Service,
	resolver *people.Resolver,
) route.Resource {
	h := examAttemptHandlers{
		views: views, participations: participations, integrity: integrity,
		submissions: submissions, workspaces: workspaces, people: resolver,
	}
	managerCollection := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts"
	managerMember := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}"
	managerBrowserActivity := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/browser-activity"
	managerEnd := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/end"
	candidateStatuses := "/exams/{exam_id}/sittings/{exam_sitting_id}/candidate-statuses"
	presentation := "/exam-attempts/{exam_attempt_id}/presentation"
	workspace := "/exam-attempts/{exam_attempt_id}/workspace"
	workspaceChanges := "/exam-attempts/{exam_attempt_id}/workspace/changes"
	workspaceBatches := "/exam-attempts/{exam_attempt_id}/workspace/batches"
	resourceContent := "/exam-attempts/{exam_attempt_id}/resources/{exam_resource_id}/content"
	workspaceContent := "/exam-attempts/{exam_attempt_id}/workspace/files/{attempt_workspace_entry_id}/content"
	candidateSubmissions := "/exam-attempts/{exam_attempt_id}/submissions"
	correctionAcknowledgement := "/exam-attempts/{exam_attempt_id}/corrections/{exam_revision_id}/acknowledgement"
	managerSubmission := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/submissions/{submission_id}"
	managerSubmissionManifest := managerSubmission + "/manifest"
	managerSubmissionContent := managerSubmission + "/files/{attempt_workspace_entry_id}/content"
	reallow := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/reallow"
	suspend := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/suspend"
	replaceEnvironment := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/environment/replace"
	screenClips := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/screen-clips"
	screenClipRequests := "/exam-attempts/{exam_attempt_id}/screen-clip-requests"
	helpRequests := "/exam-attempts/{exam_attempt_id}/help-requests"
	helpRequest := "/exams/{exam_id}/sittings/{exam_sitting_id}/attempts/{exam_attempt_id}/help-requests/{help_request_id}"
	return route.NewResource("exam-attempts",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   managerCollection,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.listManaged,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   candidateStatuses,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.listCandidateStatuses,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   managerMember,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"audit.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.getManaged,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   managerBrowserActivity,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"audit.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.listBrowserActivity,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        managerEnd,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.revision_conflict",
				"exam.attempt.state_conflict",
				"exam.attempt.sitting_not_open",
				"exam.attempt.management_authority_conflict",
				"exam.attempt.conflict",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.endByManager,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        reallow,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.revision_conflict",
				"exam.attempt.suspension_conflict",
				"exam.attempt.state_conflict",
				"exam.attempt.sitting_not_open",
				"exam.attempt.conflict",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.reallow,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        suspend,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.revision_conflict",
				"exam.attempt.state_conflict",
				"exam.attempt.sitting_not_open",
				"exam.attempt.connection_lost",
				"exam.attempt.conflict",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.suspend,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        replaceEnvironment,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.environment_changed",
				"exam.attempt.environment_ended",
				"exam.attempt.sitting_not_open",
				"exam.attempt.conflict",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.replaceEnvironment,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        screenClips,
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.state_conflict",
				"exam.attempt.screen_recording_off",
				"exam.attempt.screen_clip_limit_reached",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.requestScreenClip,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   screenClips,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.listScreenClips,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         screenClips + "/{screen_clip_id}/content",
			Auth:         route.AuthPrincipalRequired,
			ProtocolName: "exam-attempt-screen-clip-content",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Protocol: h.playScreenClip,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   screenClipRequests,
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.pendingScreenClips,
		},
		route.Endpoint{
			Method: http.MethodPost,
			Path:   screenClipRequests + "/{screen_clip_id}/take",
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.takeScreenClip,
		},
		route.Endpoint{
			Method: http.MethodPost,
			Path:   screenClipRequests + "/{screen_clip_id}/upload",
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
				"exam.attempt.screen_clip_too_large",
			},
			Handle: h.beginScreenClipUpload,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   screenClipRequests + "/{screen_clip_id}/upload",
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.screenClipUploadStatus,
		},
		route.Endpoint{
			Method:       http.MethodPut,
			Path:         screenClipRequests + "/{screen_clip_id}/upload/chunks/{chunk:sequence}",
			Auth:         route.AuthSessionRequired,
			MaxBodyBytes: model.ScreenClipChunkBytes,
			ProtocolName: "candidate-screen-clip-chunk-upload",
			ProtocolKind: route.ProtocolStreamingUpload,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Protocol: h.uploadScreenClipChunk,
		},
		route.Endpoint{
			Method: http.MethodPost,
			Path:   screenClipRequests + "/{screen_clip_id}/upload/complete",
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
				"exam.attempt.screen_clip_incomplete",
			},
			Handle: h.completeScreenClipUpload,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   presentation,
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.sitting_not_open",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.presentation,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   workspace,
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.sitting_not_open",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.workspace,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   workspaceChanges,
			Auth:   route.AuthSessionRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.sitting_not_open",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.workspaceChanges,
		},
		route.Endpoint{
			Method:       http.MethodPost,
			Path:         workspaceBatches,
			Auth:         route.AuthSessionRequired,
			Idempotency:  route.IdempotencyRequired,
			MaxBodyBytes: model.AttemptWorkspaceBatchMaximumRequestBytes,
			ProtocolName: "candidate-exam-workspace-batch",
			ProtocolKind: route.ProtocolStreamingUpload,
			Errors: []string{
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.sitting_not_open",
				"exam.attempt.state_conflict",
				"exam.attempt.connection_closed",
				"exam.attempt.conflict",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.attempt.workspace.path_conflict",
				"exam.attempt.workspace.entry_conflict",
				"exam.attempt.workspace.content_conflict",
				"exam.attempt.workspace.directory_not_empty",
				"exam.attempt.workspace.cursor_conflict",
				"exam.attempt.workspace.entry_limit",
				"exam.attempt.workspace.size_limit",
				"exam.attempt.workspace.object_conflict",
				"exam.attempt.workspace.rate_limited",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Protocol: h.applyWorkspaceBatch,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         resourceContent,
			Auth:         route.AuthSessionRequired,
			ProtocolName: "candidate-exam-resource-content",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.sitting_not_open",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Protocol: h.openResource,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         workspaceContent,
			Auth:         route.AuthSessionRequired,
			ProtocolName: "candidate-exam-workspace-content",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.sitting_not_open",
				"exam.attempt.state_conflict",
				"exam.attempt.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Protocol: h.openWorkspaceFile,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        candidateSubmissions,
			Auth:        route.AuthSessionRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.sitting_not_open",
				"exam.attempt.state_conflict",
				"exam.attempt.connection_closed",
				"exam.attempt.conflict",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"exam.attempt.workspace.cursor_conflict",
				"exam.attempt.focus_loss_conflict",
				"exam.attempt.revision_conflict",
				"exam.attempt.correction_conflict",
				"exam.attempt.browser_activity_conflict",
				"exam.attempt.connection_lost",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.submit,
		},
		route.Endpoint{
			Method:      http.MethodPut,
			Path:        correctionAcknowledgement,
			Auth:        route.AuthSessionRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.revision_conflict",
				"exam.attempt.correction_conflict",
				"exam.attempt.state_conflict",
				"exam.attempt.sitting_not_open",
				"exam.attempt.connection_closed",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"authorization.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.acknowledgeCorrection,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        helpRequests,
			Auth:        route.AuthSessionRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: []string{
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.help_disabled",
				"exam.attempt.help_limit_reached",
				"exam.attempt.help_request_waiting",
				"exam.attempt.state_conflict",
				"exam.attempt.sitting_not_open",
				"exam.attempt.connection_closed",
				"exam.attempt.unavailable",
				"idempotency.key_required",
				"idempotency.key_invalid",
				"idempotency.conflict",
				"idempotency.in_progress",
				"authorization.unavailable",
				"exam.attempt.registered_desktop_required",
				"exam.delivery.metadata_capacity",
			},
			Handle: h.requestHelp,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        helpRequest + "/acknowledge",
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors:      helpAnswerErrors,
			Handle:      h.acknowledgeHelp,
		},
		route.Endpoint{
			Method:      http.MethodPost,
			Path:        helpRequest + "/disregard",
			Auth:        route.AuthPrincipalRequired,
			Idempotency: route.IdempotencyRequired,
			Errors:      helpAnswerErrors,
			Handle:      h.disregardHelp,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   managerSubmission,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.getSubmission,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   managerSubmissionManifest,
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Handle: h.listSubmissionManifest,
		},
		route.Endpoint{
			Method:       http.MethodGet,
			Path:         managerSubmissionContent,
			Auth:         route.AuthPrincipalRequired,
			ProtocolName: "exam-submission-file-content",
			ProtocolKind: route.ProtocolBinaryDownload,
			Errors: []string{
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
				"exam.attempt.invalid",
				"exam.attempt.unavailable",
				"exam.delivery.metadata_capacity",
				"exam.sitting.invalid",
				"exam.sitting.unavailable",
			},
			Protocol: h.openSubmissionFile,
		},
	)
}

func candidateAttemptContentResult(
	request route.Request,
	body io.ReadCloser,
	sizeBytes int64,
	mediaType string,
	etag string,
	untrusted func(http.Header),
) (route.ProtocolResult, error) {
	if body == nil || sizeBytes < 0 || strings.TrimSpace(mediaType) == "" || etag == `""` {
		return route.ProtocolResult{}, errors.New("Exam Attempt application returned incomplete content")
	}

	headers := privateNoStoreHeaders()
	headers.Set("Content-Type", mediaType)
	if untrusted != nil {
		untrusted(headers)
	}

	headers.Set("ETag", etag)
	if etagMatches(request.HTTP.Header.Get("If-None-Match"), etag) {
		_ = body.Close()
		return route.NotModified(sizeBytes).WithHeaders(headers), nil
	}

	return route.BinaryDownload(body, sizeBytes).WithHeaders(headers), nil
}

func candidateAccess(request route.Request) (participation.CandidateAccess, error) {
	attemptID, err := route.PathID[model.ExamAttemptID](request, "exam_attempt_id")
	if err != nil {
		return participation.CandidateAccess{}, err
	}

	headers, err := candidateAttemptAccessHeaders(request.HTTP)
	if err != nil {
		return participation.CandidateAccess{}, route.InvalidRequest(err)
	}

	return participation.CandidateAccess{
		AttemptID:            attemptID,
		ConnectionID:         headers.ConnectionID,
		ContinuityCredential: headers.ContinuityCredential,
	}, nil
}

func privateNoStoreHeaders() http.Header { return http.Header{"Cache-Control": {"private, no-store"}} }
