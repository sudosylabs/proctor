// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type settingsService interface {
	ForgetNode(context.Context, invocation.Invocation, string, string) error
	ExecutionHosts(context.Context, invocation.Invocation) ([]environment.HostStatus, error)
	Schedule(context.Context, invocation.Invocation, config.Category, json.RawMessage, map[string]int64) (configuration.ChangeResult, error)
	CancelPending(context.Context, invocation.Invocation, string) error
	Schema(context.Context, invocation.Invocation) ([]config.SettingsDescription, error)
	List(context.Context, invocation.Invocation) ([]configuration.CategoryView, error)
	Get(context.Context, invocation.Invocation, config.Category) (configuration.CategoryView, error)
	Preview(context.Context, invocation.Invocation, config.Category, json.RawMessage, map[string]int64) (configuration.Preview, error)
	Save(context.Context, invocation.Invocation, config.Category, json.RawMessage, map[string]int64) (configuration.ChangeResult, error)
	TestDraft(context.Context, invocation.Invocation, config.Category, json.RawMessage, map[string]int64, bool) (configuration.DraftTestResult, error)
	HistoryPage(context.Context, invocation.Invocation, config.Category, int64, int) ([]store.SettingsHistory, error)
	Revision(context.Context, invocation.Invocation, config.Category, int64) (configuration.CategoryView, error)
	Rollback(context.Context, invocation.Invocation, config.Category, int64, map[string]int64) (configuration.ChangeResult, error)
	Status(context.Context, invocation.Invocation) (configuration.Status, error)
}

type settingsHandlers struct{ service settingsService }

type settingsDraftRequest struct {
	ApplyWhenIdle bool             `json:"apply_when_idle,omitempty"`
	Value         json.RawMessage  `json:"value"`
	Revisions     map[string]int64 `json:"expected_revisions"`
}

type settingsRollbackRequest struct {
	Revision  int64            `json:"revision"`
	Revisions map[string]int64 `json:"expected_revisions"`
}

type settingsRevisionCursor struct {
	Revision int64 `json:"revision"`
}

type settingsHistoryResponse struct {
	Items      []settingsHistoryItem `json:"items"`
	NextCursor string                `json:"next_cursor,omitempty"`
}

type settingsSchemaResponse struct {
	SchemaVersion int                              `json:"schema_version"`
	Categories    []settingsSchemaResponseCategory `json:"categories"`
}

type settingsSnapshotResponse struct {
	Categories []settingsCategoryResponse `json:"categories"`
	Revisions  map[string]int64           `json:"revisions"`
}

type settingsCategoryResponse struct {
	Category  string          `json:"category"`
	Revision  int64           `json:"revision"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt string          `json:"updated_at"`
}

type settingsHistoryItem struct {
	Category     string                `json:"category"`
	Revision     int64                 `json:"revision"`
	Author       settingsHistoryAuthor `json:"author"`
	ChangedPaths []string              `json:"changed_paths"`
	CreatedAt    string                `json:"created_at"`
}

type settingsHistoryAuthor struct {
	Kind   string       `json:"kind"`
	UserID model.UserID `json:"user_id,omitempty"`
	OSUser string       `json:"os_user,omitempty"`
}

type settingsFieldProblem struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// settingsProblems translates each problem for the caller's language.
func settingsProblems(r *http.Request, problems []configuration.FieldProblem) []settingsFieldProblem {
	out := make([]settingsFieldProblem, 0, len(problems))
	for _, problem := range problems {
		out = append(out, settingsFieldProblem{Path: problem.Path, Code: problem.Key, Message: route.TranslateRequest(r,
			localization.Request{ID: config.ValidationMessageID(problem.Key), TemplateData: problem.Values}, "Check this setting.")})
	}
	return out
}

type settingsPreviewResponse struct {
	LockoutRisk    bool                     `json:"lockout_risk"`
	Errors         []settingsFieldProblem   `json:"errors"`
	Changes        []settingsChangeResponse `json:"changes"`
	AffectsExams   bool                     `json:"affects_exams"`
	Reauthenticate bool                     `json:"reauthenticate"`
	Activity       *systemActivityResponse  `json:"activity,omitempty"`
}

type settingsChangeResponse config.SettingChange

type settingsPendingItem struct {
	ID        string       `json:"id"`
	Category  string       `json:"category"`
	Author    model.UserID `json:"author_id"`
	CreatedAt string       `json:"created_at"`
}

type settingsStatusResponse struct {
	Pending   []settingsPendingItem   `json:"pending"`
	Nodes     []settingsNodeResponse  `json:"nodes"`
	Checklist []settingsChecklistItem `json:"checklist"`
}

type settingsNodeResponse struct {
	State            store.SettingsNodeState    `json:"state"`
	StartedAt        string                     `json:"started_at"`
	LastSeenAt       string                     `json:"last_seen_at"`
	ID               string                     `json:"id"`
	SettingsKeyID    string                     `json:"settings_key_id"`
	Hostname         string                     `json:"hostname"`
	AdvertiseAddress string                     `json:"advertised_address"`
	ApplyErrors      map[string]string          `json:"apply_errors"`
	AppliedRevisions map[string]int64           `json:"applied_revisions"`
	RestartPending   []string                   `json:"pending_restarts"`
	Fallbacks        []settingsFallbackResponse `json:"fallbacks"`
}

type settingsFallbackResponse struct {
	Category        string `json:"category"`
	CurrentRevision int64  `json:"current_revision"`
	AppliedRevision int64  `json:"applied_revision"`
}

type settingsChecklistItem struct {
	Key  string `json:"key"`
	Done bool   `json:"done"`
}

type settingsChangedResponse struct {
	LockoutRisk bool     `json:"lockout_risk"`
	PendingID   string   `json:"pending_id,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	Category    string   `json:"category"`
	Revision    int64    `json:"revision"`
}

type settingsTestResponse struct {
	TestedOn struct {
		ID       string `json:"id"`
		Hostname string `json:"hostname"`
	} `json:"tested_on"`
	Checks []settingsCheckResponse `json:"checks"`
	Errors []settingsFieldProblem  `json:"errors"`
}

type settingsCheckResponse struct {
	Field   string `json:"field,omitempty"`
	Code    string `json:"code"`
	Passed  bool   `json:"passed"`
	Message string `json:"message"`
}

type settingsTestRequest struct {
	Value     json.RawMessage  `json:"value"`
	Revisions map[string]int64 `json:"expected_revisions,omitempty"`
	SendToMe  bool             `json:"send_to_me,omitempty"`
}

type settingsPreviewRequest struct {
	Value     json.RawMessage  `json:"value"`
	Revisions map[string]int64 `json:"expected_revisions,omitempty"`
}

type settingsSchemaField struct {
	config.SettingDescription
	Label string `json:"label"`
	Help  string `json:"help"`
}

type settingsSchemaResponseCategory struct {
	Category          config.Category       `json:"category"`
	LabelKey          string                `json:"label_key"`
	HelpKey           string                `json:"help_key"`
	Label             string                `json:"label"`
	Help              string                `json:"help"`
	Permission        string                `json:"permission"`
	EditableInDesktop bool                  `json:"editable_in_desktop"`
	TestAvailable     bool                  `json:"test_available"`
	Fields            []settingsSchemaField `json:"fields"`
}

func settingsResource(service settingsService) route.Resource {
	h := settingsHandlers{service}
	const category = "/settings/{category:settings_category}"
	common := []string{"authorization.denied", "authorization.request.invalid", "authorization.unavailable", "resource.not_found", "settings.unavailable"}
	byCategory := append(append([]string{}, common...), "settings.not_found")
	draft := append(append([]string{}, byCategory...), "request.invalid", "settings.revision_conflict")
	write := append(append([]string{}, draft...), "settings.editing_unavailable", "settings.invalid", "settings.data_key_conflict",
		"settings.storage_move_conflict", "settings.test.failed", "settings.test.rate_limited",
		"authentication.strong_required", "authentication.reauthentication_required", "audit.unavailable", "audit.internal")
	endpoint := func(method, path string, codes []string, handle route.Operation) route.Endpoint {
		return route.Endpoint{Method: method, Path: path, Auth: route.AuthSessionRequired, Errors: codes, Handle: handle}
	}
	return route.NewResource("settings",
		endpoint(http.MethodGet, "/settings/schema", common, h.schema),
		endpoint(http.MethodDelete, "/settings/pending/{pending_id}", append(append([]string{}, byCategory...), "settings.revision_conflict"), h.cancelPending),
		endpoint(http.MethodGet, "/settings/status", common, h.status),
		route.Endpoint{
			Method:      http.MethodDelete,
			Path:        "/settings/nodes/{hostname:hostname}",
			Auth:        route.AuthStrongRecentSessionRequired,
			Idempotency: route.IdempotencyRequired,
			Errors: append(append([]string{}, byCategory...),
				"settings.node_online", "request.invalid", "audit.unavailable", "audit.internal",
				"idempotency.key_required", "idempotency.key_invalid", "idempotency.conflict", "idempotency.in_progress"),
			Handle: h.forgetNode,
		},
		endpoint(http.MethodGet, "/settings", common, h.list),
		endpoint(http.MethodGet, category, byCategory, h.get),
		endpoint(http.MethodPost, category+"/preview", draft, h.preview),
		endpoint(http.MethodPut, category, write, h.save),
		endpoint(http.MethodPost, category+"/test", append(append([]string{}, draft...), "settings.test.rate_limited", "settings.invalid"), h.test),
		endpoint(http.MethodGet, category+"/history", append(append([]string{}, byCategory...), "request.invalid"), h.history),
		endpoint(http.MethodGet, category+"/history/{revision:sequence}", byCategory, h.revision),
		endpoint(http.MethodPost, category+"/rollback", write, h.rollback),
	)
}

func settingsPresentationError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := apperror.As(err); ok {
		return err
	}
	return apperror.New("settings.unavailable")
}

func settingsLookupError(err error) error {
	if store.IsNotFound(err) {
		return apperror.New("settings.not_found")
	}
	return settingsPresentationError(err)
}

func settingsDraftError(err error) error {
	if _, conflict := errors.AsType[*store.ErrConflict](err); conflict {
		return apperror.New("settings.revision_conflict")
	}
	return settingsLookupError(err)
}

func settingsWriteError(r *http.Request, err error) error {
	// The service refuses an invalid draft with settings.invalid; its fields
	// are the problems in the caller's language.
	if invalid, ok := errors.AsType[*configuration.InvalidDraftError](err); ok {
		if refusal, isApplication := apperror.As(err); isApplication {
			fields := make(map[string]string, len(invalid.Problems))
			for _, problem := range settingsProblems(r, invalid.Problems) {
				fields[problem.Path] = strings.TrimSpace(fields[problem.Path] + "\n" + problem.Message)
			}
			return refusal.WithFields(fields)
		}
	}
	if store.IsSettingsStorageMoveConflict(err) {
		return apperror.New("settings.storage_move_conflict")
	}
	if errors.Is(err, configuration.ErrEditingUnavailable) {
		return apperror.New("settings.editing_unavailable")
	}
	return settingsDraftError(err)
}

func (h settingsHandlers) unavailable() error {
	if h.service == nil {
		return apperror.New("settings.unavailable")
	}
	return nil
}

func settingsCategory(r route.Request) (config.Category, error) {
	category := config.Category(r.Params["category"])
	if !category.IsValid() {
		return "", apperror.New("settings.not_found")
	}
	return category, nil
}

func (h settingsHandlers) schema(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	categories, err := h.service.Schema(r.Context, r.Invocation())
	if err != nil {
		return route.Result{}, settingsPresentationError(err)
	}
	localized := make([]settingsSchemaResponseCategory, 0, len(categories))
	for _, category := range categories {
		fields := make([]settingsSchemaField, 0, len(category.Fields))
		for _, field := range category.Fields {
			fields = append(fields, settingsSchemaField{SettingDescription: field,
				Label: route.Translate(r.HTTP, field.LabelKey, field.Path),
				Help:  route.Translate(r.HTTP, field.HelpKey, "")})
		}
		localized = append(localized, settingsSchemaResponseCategory{
			Category: category.Category, LabelKey: category.LabelKey, HelpKey: category.HelpKey,
			Label:      route.Translate(r.HTTP, category.LabelKey, string(category.Category)),
			Help:       route.Translate(r.HTTP, category.HelpKey, ""),
			Permission: category.Permission, EditableInDesktop: category.EditableInDesktop,
			TestAvailable: category.TestAvailable, Fields: fields,
		})
	}
	return settingsJSON(settingsSchemaResponse{SchemaVersion: config.SchemaVersion, Categories: localized}), nil
}

func (h settingsHandlers) list(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	categories, err := h.service.List(r.Context, r.Invocation())
	if err != nil {
		return route.Result{}, settingsPresentationError(err)
	}
	out := make([]settingsCategoryResponse, 0, len(categories))
	revisions := make(map[string]int64, len(categories))
	for _, category := range categories {
		revisions[category.Category] = category.Revision
		out = append(out, settingsCategoryFromView(category))
	}
	return settingsJSON(settingsSnapshotResponse{Categories: out, Revisions: revisions}), nil
}

func (h settingsHandlers) get(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	category, err := settingsCategory(r)
	if err != nil {
		return route.Result{}, err
	}
	view, err := h.service.Get(r.Context, r.Invocation(), category)
	return settingsView(view), settingsLookupError(err)
}

func (h settingsHandlers) preview(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	category, err := settingsCategory(r)
	if err != nil {
		return route.Result{}, err
	}
	var input settingsPreviewRequest
	if decodeErr := r.DecodeJSON(&input); decodeErr != nil {
		return route.Result{}, route.InvalidRequest(nil)
	}
	result, err := h.service.Preview(r.Context, r.Invocation(), category, input.Value, input.Revisions)
	if err != nil {
		return route.Result{}, settingsDraftError(err)
	}
	out := settingsPreviewResponse{
		Errors:      settingsProblems(r.HTTP, result.Errors),
		Changes:     make([]settingsChangeResponse, 0, len(result.Changes)),
		LockoutRisk: result.LockoutRisk, AffectsExams: result.AffectsExams, Reauthenticate: result.Reauthenticate,
	}
	for _, change := range result.Changes {
		out.Changes = append(out.Changes, settingsChangeResponse(change))
	}
	if result.Activity != nil {
		activity := systemActivityResponse(*result.Activity)
		out.Activity = &activity
	}
	return settingsJSON(out), nil
}

func (h settingsHandlers) save(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	category, err := settingsCategory(r)
	if err != nil {
		return route.Result{}, err
	}
	var input settingsDraftRequest
	if decodeErr := r.DecodeJSON(&input); decodeErr != nil {
		return route.Result{}, route.InvalidRequest(nil)
	}
	if input.ApplyWhenIdle {
		result, scheduleErr := h.service.Schedule(r.Context, r.Invocation(), category, input.Value, input.Revisions)
		return settingsSaved(result), settingsWriteError(r.HTTP, scheduleErr)
	}
	result, err := h.service.Save(r.Context, r.Invocation(), category, input.Value, input.Revisions)
	return settingsSaved(result), settingsWriteError(r.HTTP, err)
}

func (h settingsHandlers) cancelPending(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	if !model.IsValidOpaqueID(r.Params["pending_id"]) {
		return route.Result{}, apperror.New("settings.not_found")
	}
	if err := h.service.CancelPending(r.Context, r.Invocation(), r.Params["pending_id"]); err != nil {
		return route.Result{}, settingsDraftError(err)
	}
	return route.NoContent().WithHeaders(privateNoStoreHeaders()), nil
}

func (h settingsHandlers) test(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	category, err := settingsCategory(r)
	if err != nil {
		return route.Result{}, err
	}
	var input settingsTestRequest
	if decodeErr := r.DecodeJSON(&input); decodeErr != nil {
		return route.Result{}, route.InvalidRequest(nil)
	}
	result, err := h.service.TestDraft(r.Context, r.Invocation(), category, input.Value, input.Revisions, input.SendToMe)
	if err != nil {
		return route.Result{}, settingsDraftError(err)
	}
	out := settingsTestResponse{Checks: make([]settingsCheckResponse, 0, len(result.Checks)), Errors: settingsProblems(r.HTTP, result.Errors)}
	out.TestedOn.ID, out.TestedOn.Hostname = result.TestedOn.ID, result.TestedOn.Hostname
	for _, check := range result.Checks {
		outcome := ".failed"
		if check.Passed {
			outcome = ".passed"
		}
		out.Checks = append(out.Checks, settingsCheckResponse{Field: check.Field, Code: check.Code, Passed: check.Passed,
			Message: route.Translate(r.HTTP, check.Code+outcome, check.Code)})
	}
	return settingsJSON(out), nil
}

func (h settingsHandlers) history(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	category, err := settingsCategory(r)
	if err != nil {
		return route.Result{}, err
	}
	page, err := r.Page()
	if err != nil {
		return route.Result{}, err
	}
	cursor := route.BindCursor(route.CursorSpec[settingsRevisionCursor]{
		Label: "settings history", MaximumEncodedLength: route.DefaultMaximumCursorLength, Members: []string{"revision"},
		Validate: func(value settingsRevisionCursor) error {
			if value.Revision < 1 {
				return errors.New("revision must be positive")
			}
			return nil
		},
	}, r.HTTP)
	var after settingsRevisionCursor
	if page.Cursor != "" {
		after, err = route.DecodeCursor(page.Cursor, cursor)
		if err != nil {
			return route.Result{}, route.InvalidRequest(err)
		}
	}
	rows, err := h.service.HistoryPage(r.Context, r.Invocation(), category, after.Revision, page.Limit+1)
	if err != nil {
		return route.Result{}, settingsPresentationError(err)
	}
	result := settingsHistoryResponse{}
	if len(rows) > page.Limit {
		rows = rows[:page.Limit]
		result.NextCursor, err = route.EncodeCursor(settingsRevisionCursor{rows[page.Limit-1].Revision}, cursor)
		if err != nil {
			return route.Result{}, err
		}
	}
	result.Items = make([]settingsHistoryItem, 0, len(rows))
	for _, row := range rows {
		result.Items = append(result.Items, settingsHistoryItem{
			Category: row.Category, Revision: row.Revision, CreatedAt: model.FormatRFC3339(row.CreatedAt),
			Author:       settingsHistoryAuthor{Kind: string(row.Author.Kind), UserID: row.Author.UserID, OSUser: row.Author.OSUser},
			ChangedPaths: append([]string{}, row.ChangedPaths...),
		})
	}
	return settingsJSON(result), nil
}

func (h settingsHandlers) revision(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	category, err := settingsCategory(r)
	if err != nil {
		return route.Result{}, err
	}
	revision, err := strconv.ParseInt(r.Params["revision"], 10, 64)
	if err != nil || revision < 1 {
		return route.Result{}, apperror.New("settings.not_found")
	}
	view, err := h.service.Revision(r.Context, r.Invocation(), category, revision)
	return settingsView(view), settingsLookupError(err)
}

func (h settingsHandlers) rollback(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	category, err := settingsCategory(r)
	if err != nil {
		return route.Result{}, err
	}
	var input settingsRollbackRequest
	if decodeErr := r.DecodeJSON(&input); decodeErr != nil {
		return route.Result{}, route.InvalidRequest(nil)
	}
	if input.Revision < 1 {
		return route.Result{}, route.InvalidRequest(nil)
	}
	result, err := h.service.Rollback(r.Context, r.Invocation(), category, input.Revision, input.Revisions)
	return settingsSaved(result), settingsWriteError(r.HTTP, err)
}

func (h settingsHandlers) status(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	result, err := h.service.Status(r.Context, r.Invocation())
	if err != nil {
		return route.Result{}, settingsPresentationError(err)
	}
	out := settingsStatusResponse{
		Pending:   make([]settingsPendingItem, 0, len(result.Pending)),
		Nodes:     make([]settingsNodeResponse, 0, len(result.Nodes)),
		Checklist: make([]settingsChecklistItem, 0, len(result.Checklist)),
	}
	for _, pending := range result.Pending {
		out.Pending = append(out.Pending, settingsPendingItem{ID: pending.ID, Category: pending.Category,
			Author: pending.Author, CreatedAt: model.FormatRFC3339(pending.CreatedAt)})
	}
	for _, node := range result.Nodes {
		fallbacks := make([]settingsFallbackResponse, 0, len(node.Fallbacks))
		for _, fallback := range node.Fallbacks {
			fallbacks = append(fallbacks, settingsFallbackResponse(fallback))
		}
		out.Nodes = append(out.Nodes, settingsNodeResponse{
			State: node.State, StartedAt: model.FormatRFC3339(node.StartedAt), LastSeenAt: model.FormatRFC3339(node.LastSeenAt),
			ID: node.NodeID, SettingsKeyID: node.SettingsKeyID, Hostname: node.Hostname,
			AdvertiseAddress: node.AdvertiseAddress, AppliedRevisions: node.AppliedRevisions, ApplyErrors: node.ApplyErrors,
			RestartPending: append([]string{}, node.RestartPending...), Fallbacks: fallbacks,
		})
	}
	for _, item := range result.Checklist {
		out.Checklist = append(out.Checklist, settingsChecklistItem(item))
	}
	return settingsJSON(out), nil
}

func (h settingsHandlers) forgetNode(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	if err := h.service.ForgetNode(r.Context, r.Invocation(), r.Params["hostname"], r.IdempotencyKey); err != nil {
		return route.Result{}, settingsPresentationError(err)
	}
	return route.NoContent(), nil
}

func settingsSaved(result configuration.ChangeResult) route.Result {
	var warnings []string
	for _, check := range result.Warnings {
		warnings = append(warnings, check.Code)
	}
	out := settingsChangedResponse{LockoutRisk: result.LockoutRisk, PendingID: result.PendingID,
		Category: result.Category, Revision: result.Revision, Warnings: warnings}
	if result.PendingID != "" {
		return route.JSON(http.StatusAccepted, out).WithHeaders(privateNoStoreHeaders())
	}
	return settingsWithRevision(out, result.Category, result.Revision)
}

func settingsView(view configuration.CategoryView) route.Result {
	return settingsWithRevision(settingsCategoryFromView(view), view.Category, view.Revision)
}

func settingsCategoryFromView(view configuration.CategoryView) settingsCategoryResponse {
	return settingsCategoryResponse{
		Category: view.Category, Revision: view.Revision, Value: view.Value, UpdatedAt: model.FormatRFC3339(view.UpdatedAt),
	}
}

func settingsWithRevision(payload any, category string, revision int64) route.Result {
	headers := privateNoStoreHeaders()
	headers.Set("ETag", fmt.Sprintf("\"%s-%d\"", category, revision))
	return route.JSON(http.StatusOK, payload).WithHeaders(headers)
}

func settingsJSON(payload any) route.Result {
	return route.JSON(http.StatusOK, payload).WithHeaders(privateNoStoreHeaders())
}
