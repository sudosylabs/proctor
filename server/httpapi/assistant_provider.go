// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"net/http"

	"github.com/sudosylabs/proctor/server/app/administration"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/httpapi/route"
)

type assistantProviderResponse struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Kind        string `json:"kind"`
}

type assistantModelResponse struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type assistantProviderHandlers struct {
	app *administration.Service
}

var assistantProviderReadErrors = []string{
	"authorization.denied",
	"authorization.request.invalid",
	"authorization.unavailable",
	"assistant_profile.unavailable",
	"request.invalid",
	"resource.not_found",
}

func assistantProviderResource(app *administration.Service) route.Resource {
	h := assistantProviderHandlers{app: app}
	return route.NewResource(
		"assistant-providers",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   "/assistant-providers",
			Auth:   route.AuthPrincipalRequired,
			Errors: assistantProviderReadErrors,
			Handle: h.list,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   "/assistant-providers/{provider_name}/models",
			Auth:   route.AuthPrincipalRequired,
			Errors: append(append([]string(nil), assistantProviderReadErrors...),
				"assistant_provider.not_found", "assistant_provider.unavailable"),
			Handle: h.models,
		},
	)
}

// list pages the configured providers by name.
func (h assistantProviderHandlers) list(request route.Request) (route.Result, error) {
	providers, err := h.app.ListAssistantProviders(request.Context, request.Invocation())
	if err != nil {
		return route.Result{}, err
	}
	response, err := route.BoundedList(request, "assistant_provider", providers,
		func(provider assistant.Provider) route.BoundedKey {
			return route.BoundedKey{Name: provider.Name, ID: provider.Name}
		},
		func(provider assistant.Provider) assistantProviderResponse {
			return assistantProviderResponse{Name: provider.Name, DisplayName: provider.DisplayName, Kind: provider.Kind}
		},
	)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, response).WithHeaders(privateNoStoreHeaders()), nil
}

// models pages what one provider says it serves, by ID.
func (h assistantProviderHandlers) models(request route.Request) (route.Result, error) {
	provider := request.Params["provider_name"]
	if provider == "" || len(provider) > 63 {
		return route.Result{}, route.InvalidRequest(nil)
	}
	models, err := h.app.ListAssistantModels(request.Context, request.Invocation(), provider)
	if err != nil {
		return route.Result{}, err
	}
	response, err := route.BoundedList(request, "assistant_model", models,
		func(model assistant.Model) route.BoundedKey { return route.BoundedKey{Name: model.ID, ID: model.ID} },
		func(model assistant.Model) assistantModelResponse {
			return assistantModelResponse{ID: model.ID, DisplayName: model.DisplayName}
		},
	)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, response).WithHeaders(privateNoStoreHeaders()), nil
}
