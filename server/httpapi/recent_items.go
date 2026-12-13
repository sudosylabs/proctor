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
	"time"

	"github.com/sudosylabs/proctor/server/app/search"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/store"
)

// recentItemsResponse lists the caller's recent items, newest first, in the
// shape search returns them.
type recentItemsResponse struct {
	Items      []searchItemResponse `json:"items"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

type recentItemHandlers struct {
	app *search.Service
}

// recentItemsResource serves the caller's own recent items. No route takes
// another person's: an administrator reads only their own.
func recentItemsResource(application *search.Service) route.Resource {
	h := recentItemHandlers{app: application}
	return route.NewResource(
		"recent-items",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   "/users/me/recents",
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{"request.invalid", "recent_items.unavailable"},
			Handle: h.list,
		},
		route.Endpoint{
			Method: http.MethodPut,
			Path:   "/users/me/recents/{type:item_type}/{id}",
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{"request.invalid", "recent_items.invalid", "recent_items.unavailable"},
			Handle: h.open,
		},
		route.Endpoint{
			Method: http.MethodDelete,
			Path:   "/users/me/recents",
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{"recent_items.unavailable"},
			Handle: h.clear,
		},
	)
}

// list takes limit as search does. The list is one page, so any cursor is
// rejected rather than silently ignored.
func (h recentItemHandlers) list(request route.Request) (route.Result, error) {
	values := request.HTTP.URL.Query()
	for _, name := range []string{"limit", "cursor"} {
		if entries, present := values[name]; present && len(entries) != 1 {
			return route.Result{}, route.InvalidRequest(errors.New(name + " must be one value"))
		}
	}
	if _, present := values["cursor"]; present {
		return route.Result{}, route.InvalidRequest(errors.New("recent items do not continue; cursor is not accepted"))
	}
	limit := store.RecentItemsKept
	if raw, present := values["limit"]; present {
		parsed, err := strconv.Atoi(raw[0])
		if err != nil || parsed < 1 || parsed > store.RecentItemsKept {
			return route.Result{}, route.InvalidRequest(errors.New("limit must be an integer from 1 to 20"))
		}
		limit = parsed
	}
	hits, err := h.app.Recents(request.Context, request.Invocation())
	if err != nil {
		return route.Result{}, err
	}
	now := time.Now()
	response := recentItemsResponse{Items: make([]searchItemResponse, 0, len(hits))}
	for _, hit := range hits[:min(limit, len(hits))] {
		response.Items = append(response.Items, searchItemResponseFromHit(hit, now))
	}
	return route.JSON(http.StatusOK, response).WithHeaders(http.Header{"Cache-Control": []string{"private, no-store"}}), nil
}

func (h recentItemHandlers) open(request route.Request) (route.Result, error) {
	id, err := route.OpaquePathID(request, "id")
	if err != nil {
		return route.Result{}, err
	}
	if err = h.app.OpenRecent(request.Context, request.Invocation(), search.Type(request.Params["type"]), id); err != nil {
		return route.Result{}, err
	}
	return route.NoContent(), nil
}

func (h recentItemHandlers) clear(request route.Request) (route.Result, error) {
	if err := h.app.ClearRecents(request.Context, request.Invocation()); err != nil {
		return route.Result{}, err
	}
	return route.NoContent(), nil
}
