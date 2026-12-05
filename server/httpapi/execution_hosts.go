// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"net/http"
	"slices"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

type executionHostResponse struct {
	Name      string                     `json:"name"`
	Reachable bool                       `json:"reachable"`
	Usable    bool                       `json:"usable"`
	Images    []string                   `json:"images"`
	Networks  []model.EnvironmentNetwork `json:"networks"`
	Free      executionHostResources     `json:"free"`
	GrantMax  executionHostResources     `json:"grant_max"`
}

type executionHostResources struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
	DiskBytes   int64 `json:"disk_bytes"`
}

func executionHostsResource(service settingsService) route.Resource {
	h := settingsHandlers{service}
	return route.NewResource("execution-hosts", route.Endpoint{
		Method: http.MethodGet,
		Path:   "/execution-hosts",
		Auth:   route.AuthSessionRequired,
		Errors: []string{"authorization.denied", "authorization.request.invalid", "authorization.unavailable",
			"request.invalid", "resource.not_found", "settings.unavailable"},
		Handle: h.executionHosts,
	})
}

func (h settingsHandlers) executionHosts(request route.Request) (route.Result, error) {
	if err := h.unavailable(); err != nil {
		return route.Result{}, err
	}
	hosts, err := h.service.ExecutionHosts(request.Context, request.Invocation())
	if err != nil {
		return route.Result{}, settingsPresentationError(err)
	}
	response, err := route.BoundedList(request, "execution_host", hosts,
		func(host environment.HostStatus) route.BoundedKey {
			return route.BoundedKey{Name: host.Name, ID: host.Name}
		},
		executionHostResponseFrom)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, response).WithHeaders(privateNoStoreHeaders()), nil
}

func executionHostResponseFrom(host environment.HostStatus) executionHostResponse {
	if !host.Reachable {
		return executionHostResponse{Name: host.Name, Images: []string{}, Networks: []model.EnvironmentNetwork{}}
	}
	images := append([]string{}, host.Images...)
	networks := append([]model.EnvironmentNetwork{}, host.Networks...)
	slices.Sort(images)
	slices.Sort(networks)
	return executionHostResponse{
		Name: host.Name, Reachable: host.Reachable, Usable: host.Usable,
		Images: images, Networks: networks,
		Free: executionHostResources(host.Free), GrantMax: executionHostResources(host.GrantMax),
	}
}
