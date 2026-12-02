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

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/store"
)

type settingsService interface {
	Schema(context.Context, invocation.Invocation) ([]config.SettingsDescription, error)
	List(context.Context, invocation.Invocation) ([]configuration.CategoryView, error)
	Get(context.Context, invocation.Invocation, config.Category) (configuration.CategoryView, error)
	Preview(context.Context, invocation.Invocation, config.Category, json.RawMessage, map[string]int64) (configuration.Preview, error)
	Save(context.Context, invocation.Invocation, config.Category, json.RawMessage, map[string]int64) (store.SettingsCategory, error)
	TestAvailable(context.Context, invocation.Invocation, config.Category) (bool, error)
	HistoryPage(context.Context, invocation.Invocation, config.Category, int64, int) ([]store.SettingsHistory, error)
	Revision(context.Context, invocation.Invocation, config.Category, int64) (configuration.CategoryView, error)
	Rollback(context.Context, invocation.Invocation, config.Category, int64, map[string]int64) (store.SettingsCategory, error)
	Status(context.Context, invocation.Invocation) (configuration.Status, error)
}

type settingsHandlers struct{ service settingsService }

type settingsDraftRequest struct {
	Value     json.RawMessage  `json:"value"`
	Revisions map[string]int64 `json:"expected_revisions"`
}

type settingsRollbackRequest struct {
	Revision  int64            `json:"revision"`
	Revisions map[string]int64 `json:"expected_revisions"`
}

type settingsRevisionCursor struct {
	Revision int64 `json:"revision"`
}

type settingsHistoryResponse struct {
	Items      []store.SettingsHistory `json:"items"`
	NextCursor string                  `json:"next_cursor,omitempty"`
}

type settingsSchemaResponse struct {
	SchemaVersion int                              `json:"schema_version"`
	Categories    []settingsSchemaResponseCategory `json:"categories"`
}

type settingsSnapshotResponse struct {
	Categories []configuration.CategoryView `json:"categories"`
	Revisions  map[string]int64             `json:"revisions"`
}

type settingsChangedResponse struct {
	Category string `json:"category"`
	Revision int64  `json:"revision"`
}

type settingsTestResponse struct {
	Available bool `json:"available"`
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
		"authentication.strong_required", "authentication.reauthentication_required", "audit.unavailable", "audit.internal")
	endpoint := func(method, path string, codes []string, handle route.Operation) route.Endpoint {
		return route.Endpoint{Method: method, Path: path, Auth: route.AuthSessionRequired, Errors: codes, Handle: handle}
	}
	return route.NewResource("settings",
		endpoint(http.MethodGet, "/settings/schema", common, h.schema),
		endpoint(http.MethodGet, "/settings/status", common, h.status),
		endpoint(http.MethodGet, "/settings", common, h.list),
		endpoint(http.MethodGet, category, byCategory, h.get),
		endpoint(http.MethodPost, category+"/preview", draft, h.preview),
		endpoint(http.MethodPut, category, write, h.save),
		endpoint(http.MethodPost, category+"/test", append(append([]string{}, byCategory...), "request.invalid"), h.test),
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

func settingsWriteError(err error) error {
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
	revisions := make(map[string]int64, len(categories))
	for _, category := range categories {
		revisions[category.Category] = category.Revision
	}
	return settingsJSON(settingsSnapshotResponse{Categories: categories, Revisions: revisions}), settingsPresentationError(err)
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
	return settingsJSON(result), settingsDraftError(err)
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
	result, err := h.service.Save(r.Context, r.Invocation(), category, input.Value, input.Revisions)
	return settingsSaved(result), settingsWriteError(err)
}

func (h settingsHandlers) test(r route.Request) (route.Result, error) {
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
	available, err := h.service.TestAvailable(r.Context, r.Invocation(), category)
	return settingsJSON(settingsTestResponse{Available: available}), settingsPresentationError(err)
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
	result := settingsHistoryResponse{Items: rows}
	if len(rows) > page.Limit {
		result.Items = rows[:page.Limit]
		result.NextCursor, err = route.EncodeCursor(settingsRevisionCursor{rows[page.Limit-1].Revision}, cursor)
		if err != nil {
			return route.Result{}, err
		}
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
	return settingsSaved(result), settingsWriteError(err)
}

func (h settingsHandlers) status(r route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	result, err := h.service.Status(r.Context, r.Invocation())
	return settingsJSON(result), settingsPresentationError(err)
}

func settingsSaved(result store.SettingsCategory) route.Result {
	return settingsWithRevision(settingsChangedResponse{Category: result.Category, Revision: result.Revision},
		result.Category, result.Revision)
}

func settingsView(view configuration.CategoryView) route.Result {
	return settingsWithRevision(view, view.Category, view.Revision)
}

func settingsWithRevision(payload any, category string, revision int64) route.Result {
	headers := privateNoStoreHeaders()
	headers.Set("ETag", fmt.Sprintf("\"%s-%d\"", category, revision))
	return route.JSON(http.StatusOK, payload).WithHeaders(headers)
}

func settingsJSON(payload any) route.Result {
	return route.JSON(http.StatusOK, payload).WithHeaders(privateNoStoreHeaders())
}
