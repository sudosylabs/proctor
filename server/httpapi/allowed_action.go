// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"net/http"

	"github.com/sudosylabs/proctor/server/app/allowedaction"
	"github.com/sudosylabs/proctor/server/httpapi/route"
)

type allowedActionsRequest struct {
	Items []allowedActionItemRequest `json:"items"`
}

type allowedActionItemRequest struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// allowedActionsResponse answers every requested item, in request order.
type allowedActionsResponse struct {
	Items []allowedActionItemResponse `json:"items"`
}

type allowedActionItemResponse struct {
	Type    string   `json:"type"`
	ID      string   `json:"id"`
	Actions []string `json:"actions"`
}

type allowedActionHandlers struct {
	app *allowedaction.Service
}

func allowedActionResource(application *allowedaction.Service) route.Resource {
	h := allowedActionHandlers{app: application}
	return route.NewResource(
		"allowed-actions",
		route.Endpoint{
			Method: http.MethodPost,
			Path:   "/allowed-actions",
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"allowed_actions.invalid",
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"resource.not_found",
			},
			Handle: h.allowed,
		},
	)
}

// allowed is a read sent as POST so up to 20 items fit in a body; it changes
// nothing and records nothing.
func (h allowedActionHandlers) allowed(request route.Request) (route.Result, error) {
	var body allowedActionsRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	items := make([]allowedaction.Item, 0, len(body.Items))
	for _, item := range body.Items {
		items = append(items, allowedaction.Item{Type: allowedaction.ItemType(item.Type), ID: item.ID})
	}
	answers, err := h.app.Allowed(request.Context, request.Invocation(), items)
	if err != nil {
		return route.Result{}, err
	}
	response := allowedActionsResponse{Items: make([]allowedActionItemResponse, 0, len(answers))}
	for _, answer := range answers {
		actions := make([]string, 0, len(answer.Actions))
		for _, action := range answer.Actions {
			actions = append(actions, string(action))
		}
		response.Items = append(response.Items, allowedActionItemResponse{Type: string(answer.Item.Type), ID: answer.Item.ID, Actions: actions})
	}
	return route.JSON(http.StatusOK, response), nil
}
