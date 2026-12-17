// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

// examDraftEditResponse is where an edit left the draft. Changed is false when
// the draft already said what was submitted.
type examDraftEditResponse struct {
	ExamID    string `json:"exam_id"`
	Revision  int64  `json:"revision"`
	Changed   bool   `json:"changed"`
	UpdatedAt string `json:"updated_at"`
}

// draftEditEndpoint declares one way to edit a draft. extraErrors are the
// failures only that edit can have.
func draftEditEndpoint(method, path string, handle func(route.Request) (route.Result, error), extraErrors ...string) route.Endpoint {
	return route.Endpoint{
		Method:      method,
		Path:        path,
		Auth:        route.AuthPrincipalRequired,
		Idempotency: route.IdempotencyRequired,
		Errors: append([]string{
			"authorization.request.invalid",
			"authorization.unavailable",
			"audit.unavailable",
			"request.invalid",
			"resource.not_found",
			"exam.invalid",
			"exam.archived",
			"exam.draft.revision_conflict",
			"exam.unavailable",
			"idempotency.key_required",
			"idempotency.key_invalid",
			"idempotency.conflict",
			"idempotency.in_progress",
		}, extraErrors...),
		Handle: handle,
	}
}

// editDraft makes the change a draft edit route decoded.
func (h examHandlers) editDraft(request route.Request, expectedRevision int64, change model.ExamDraftChange) (route.Result, error) {
	examID, err := route.PathID[model.ExamID](request, "exam_id")
	if err != nil {
		return route.Result{}, err
	}
	if expectedRevision < 1 {
		return route.Result{}, route.InvalidRequest(errors.New("expected_revision must be positive"))
	}
	edited, err := h.app.EditDraft(request.Context, request.Invocation(), exam.EditDraftCommand{
		ExamID:                examID,
		ExpectedDraftRevision: expectedRevision,
		Change:                change,
		IdempotencyKey:        request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, examDraftEditResponse{
		ExamID:    edited.ExamID.String(),
		Revision:  edited.Revision,
		Changed:   edited.Changed,
		UpdatedAt: model.FormatRFC3339(edited.UpdatedAt),
	}), nil
}

type editExamDraftTextRequest struct {
	ExpectedDraftRevision int64                  `json:"expected_revision"`
	Title                 route.Optional[string] `json:"title"`
	InstructionsMarkdown  route.Optional[string] `json:"instructions_markdown"`
}

func (h examHandlers) editDraftText(request route.Request) (route.Result, error) {
	var body editExamDraftTextRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	title, instructions := body.Title.ValuePointer(), body.InstructionsMarkdown.ValuePointer()
	if title == nil && instructions == nil {
		return route.Result{}, route.InvalidRequest(errors.New("title or instructions_markdown is required"))
	}
	return h.editDraft(request, body.ExpectedDraftRevision, model.NewExamDraftText(title, instructions))
}

type configureExamDraftFocusLossRequest struct {
	ExpectedDraftRevision       int64  `json:"expected_revision"`
	Enabled                     bool   `json:"enabled"`
	MinimumDurationMilliseconds int64  `json:"minimum_duration_milliseconds"`
	IncidentCount               int    `json:"incident_count"`
	WindowMilliseconds          int64  `json:"window_milliseconds"`
	Outcome                     string `json:"outcome"`
}

func (r *configureExamDraftFocusLossRequest) UnmarshalJSON(data []byte) error {
	type wire configureExamDraftFocusLossRequest
	var decoded wire
	if err := route.DecodeJSONObject(data, &decoded); err != nil {
		return err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	enabled, ok := members["enabled"]
	if !ok || bytes.Equal(bytes.TrimSpace(enabled), []byte("null")) {
		return errors.New("enabled must be provided and non-null")
	}
	*r = configureExamDraftFocusLossRequest(decoded)
	return nil
}

func (h examHandlers) configureDraftFocusLoss(request route.Request) (route.Result, error) {
	var body configureExamDraftFocusLossRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	minimumDuration, err := durationFromMilliseconds(body.MinimumDurationMilliseconds)
	if err != nil {
		return route.Result{}, route.InvalidRequest(err)
	}
	window, err := durationFromMilliseconds(body.WindowMilliseconds)
	if err != nil {
		return route.Result{}, route.InvalidRequest(err)
	}
	return h.editDraft(request, body.ExpectedDraftRevision, model.FocusLossPolicy{
		Enabled:         body.Enabled,
		MinimumDuration: minimumDuration,
		IncidentCount:   body.IncidentCount,
		Window:          window,
		Outcome:         model.IntegrityOutcome(body.Outcome),
	})
}

// durationFromMilliseconds refuses a value too large for a Duration, which
// would otherwise wrap around and could land on an acceptable one.
func durationFromMilliseconds(milliseconds int64) (time.Duration, error) {
	duration := time.Duration(milliseconds) * time.Millisecond
	if duration.Milliseconds() != milliseconds {
		return 0, errors.New("a duration in milliseconds is out of range")
	}
	return duration, nil
}

type configureExamDraftHelpRequest struct {
	ExpectedDraftRevision int64                  `json:"expected_revision"`
	Help                  examHelpPolicyDocument `json:"help"`
}

// UnmarshalJSON requires every member, so a missing help or field never
// reads as a disabled policy.
func (r *configureExamDraftHelpRequest) UnmarshalJSON(data []byte) error {
	type wire configureExamDraftHelpRequest
	var decoded wire
	if err := route.DecodeJSONObject(data, &decoded); err != nil {
		return err
	}
	var members struct {
		Help *struct {
			Enabled  *bool `json:"enabled"`
			Requests *int  `json:"requests"`
		} `json:"help"`
	}
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	if members.Help == nil || members.Help.Enabled == nil || members.Help.Requests == nil {
		return errors.New("help.enabled and help.requests must be provided and non-null")
	}
	*r = configureExamDraftHelpRequest(decoded)
	return nil
}

func (h examHandlers) configureDraftHelp(request route.Request) (route.Result, error) {
	var body configureExamDraftHelpRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	return h.editDraft(request, body.ExpectedDraftRevision, model.HelpPolicy{Enabled: body.Help.Enabled, Requests: body.Help.Requests})
}

type configureExamDraftExecutionRequest struct {
	ExpectedDraftRevision int64                       `json:"expected_revision"`
	Execution             examExecutionPolicyDocument `json:"execution"`
}

func (h examHandlers) configureDraftExecution(request route.Request) (route.Result, error) {
	var body configureExamDraftExecutionRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	var profile model.EnvironmentProfileID
	if body.Execution.ProfileID != "" {
		var err error
		if profile, err = model.ParseEnvironmentProfileID(body.Execution.ProfileID); err != nil {
			return route.Result{}, route.InvalidRequest(err)
		}
	}
	return h.editDraft(request, body.ExpectedDraftRevision, model.ExecutionPolicy{
		Enabled:     body.Execution.Enabled,
		Profile:     profile,
		RecordInput: body.Execution.RecordInput,
		Terminals:   body.Execution.Terminals,
		Preview:     body.Execution.Preview,
	})
}

// The assistant policy is a model-owned canonical document.
type configureExamDraftAssistantRequest struct {
	ExpectedDraftRevision int64                 `json:"expected_revision"`
	Assistant             model.AssistantPolicy `json:"assistant"`
}

func (h examHandlers) configureDraftAssistant(request route.Request) (route.Result, error) {
	var body configureExamDraftAssistantRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	return h.editDraft(request, body.ExpectedDraftRevision, body.Assistant)
}

type configureExamDraftNativePolicyRequest struct {
	ExpectedDraftRevision int64                      `json:"expected_revision"`
	Native                model.NativeSecurityPolicy `json:"native"`
}

func (r *configureExamDraftNativePolicyRequest) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	if len(members) != 2 {
		return errors.New("native policy request requires exactly expected_revision and native")
	}
	for _, name := range []string{"expected_revision", "native"} {
		value, exists := members[name]
		if !exists || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("native policy request member is missing or null")
		}
	}
	type wire configureExamDraftNativePolicyRequest
	var decoded wire
	if err := route.DecodeJSONObject(data, &decoded); err != nil {
		return err
	}
	*r = configureExamDraftNativePolicyRequest(decoded)
	return nil
}

func (h examHandlers) configureDraftNativePolicy(request route.Request) (route.Result, error) {
	var body configureExamDraftNativePolicyRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	return h.editDraft(request, body.ExpectedDraftRevision, body.Native)
}

type configureExamDraftBrowserPolicyRequest struct {
	ExpectedDraftRevision int64                 `json:"expected_revision"`
	BrowserPolicy         browserPolicyDocument `json:"browser_policy"`
}

func (h examHandlers) configureDraftBrowserPolicy(request route.Request) (route.Result, error) {
	var body configureExamDraftBrowserPolicyRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	policy, err := body.BrowserPolicy.model()
	if err != nil {
		return route.Result{}, route.InvalidRequest(err)
	}
	return h.editDraft(request, body.ExpectedDraftRevision, policy)
}
