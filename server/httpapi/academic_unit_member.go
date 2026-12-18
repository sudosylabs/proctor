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

	"github.com/sudosylabs/proctor/server/app/academic"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/people"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

type academicUnitMemberResponse struct {
	ID             string `json:"id"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	ArchivedAt     string `json:"archived_at,omitempty"`
	AcademicUnitID string `json:"academic_unit_id"`
	UserID         string `json:"user_id"`
	StartAt        string `json:"start_at"`
	EndAt          string `json:"end_at,omitempty"`
}

// academicUnitMemberListItemResponse is one listed membership with who the
// member is and, for a caller holding role_binding.view on the unit, the
// member's current role bindings scoped exactly to it.
type academicUnitMemberListItemResponse struct {
	academicUnitMemberResponse
	User       personRefResponse `json:"user"`
	Email      string            `json:"email,omitempty"`
	DisabledAt string            `json:"disabled_at,omitempty"`
	*academicUnitMemberRolesHereResponse
}

type academicUnitMemberRolesHereResponse struct {
	RolesHere     []academicUnitMemberRoleResponse `json:"roles_here"`
	RolesHereMore int                              `json:"roles_here_more"`
}

type academicUnitMemberRoleResponse struct {
	RoleID      string `json:"role_id"`
	DisplayName string `json:"display_name"`
}

type createAcademicUnitMemberRequest struct {
	UserID  string `json:"user_id"`
	StartAt string `json:"start_at,omitempty"`
}

type academicUnitMemberHandlers struct {
	app    *academic.Service
	people *people.Resolver
}

func academicUnitMemberResource(app *academic.Service, resolver *people.Resolver) route.Resource {
	h := academicUnitMemberHandlers{app: app, people: resolver}
	return route.NewResource(
		"academic-unit-members",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   "/academic-units/{academic_unit_id}/members",
			Auth:   route.AuthPrincipalRequired,
			Errors: academicRelationshipReadErrorCodes(),
			Handle: h.list,
		},
		route.Endpoint{
			Method: http.MethodPost,
			Path:   "/academic-units/{academic_unit_id}/members",
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.denied",
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"academic_unit_member.invalid",
				"academic_unit_member.conflict",
				"administration.unavailable",
				"mail.unavailable",
			},
			Handle: h.create,
		},
		route.Endpoint{
			Method: http.MethodDelete,
			Path:   "/academic-unit-members/{academic_unit_member_id}",
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.denied",
				"authorization.request.invalid",
				"authorization.unavailable",
				"audit.unavailable",
				"request.invalid",
				"resource.not_found",
				"academic_unit_member.conflict",
				"administration.unavailable",
				"mail.unavailable",
			},
			Handle: h.end,
		},
	)
}

func (h academicUnitMemberHandlers) list(request route.Request) (route.Result, error) {
	unitID, err := route.PathID[model.AcademicUnitID](request, "academic_unit_id")
	if err != nil {
		return route.Result{}, err
	}

	scope := model.Resource{Type: model.ResourceAcademicUnit, ID: unitID.String()}
	query, order, after, err := membershipPageQuery(request.HTTP, scope)
	if err != nil {
		return route.Result{}, err
	}

	var affiliations []model.AffiliationKind
	for _, raw := range request.HTTP.URL.Query()["affiliation"] {
		kind := model.AffiliationKind(raw)
		if !kind.IsValid() || slices.Contains(affiliations, kind) {
			return route.Result{}, apperror.Invalid("request.invalid", "affiliation")
		}
		affiliations = append(affiliations, kind)
	}

	afterStartAt, afterUserID := after.after()
	page, err := h.app.ListAcademicUnitMembersPage(request.Context, request.Invocation(), academic.ListAcademicUnitMembersPageQuery{
		AcademicUnitID:      unitID,
		Affiliations:        affiliations,
		MembershipPageQuery: query,
		AfterStartAt:        afterStartAt,
		AfterUserID:         afterUserID,
		AfterID:             model.AcademicUnitMemberID(after.AfterID),
	})
	if err != nil {
		return route.Result{}, err
	}

	ids := make([]model.UserID, 0, len(page.Members))
	for _, member := range page.Members {
		if member == nil || !member.UserID.IsValid() {
			return route.Result{}, route.ErrUnpresentable
		}
		ids = append(ids, member.UserID)
	}
	refs, err := namePeople(request, h.people, ids...)
	if err != nil {
		return route.Result{}, err
	}
	present := func(member *model.AcademicUnitMember) academicUnitMemberListItemResponse {
		return academicUnitMemberListItemResponseFromPage(page, member, refs)
	}
	return membershipListResult(
		scope,
		page.ActiveAt,
		order,
		page.Members,
		page.HasMore,
		page.Total,
		after.AfterID != "",
		present,
		func(member *model.AcademicUnitMember) membershipPageKey {
			return membershipPageKey{ID: member.ID.String(), UserID: member.UserID, StartAt: member.StartsAt}
		},
	)
}

func (h academicUnitMemberHandlers) create(request route.Request) (route.Result, error) {
	unitID, err := route.PathID[model.AcademicUnitID](request, "academic_unit_id")
	if err != nil {
		return route.Result{}, err
	}

	var body createAcademicUnitMemberRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}

	startAt, err := route.WireTimeMillis("start_at", body.StartAt)
	if err != nil {
		return route.Result{}, err
	}

	saved, err := h.app.CreateAcademicUnitMember(request.Context, request.Invocation(), academic.CreateAcademicUnitMemberCommand{
		AcademicUnitID: unitID,
		UserID:         model.UserID(body.UserID),
		StartAt:        startAt,
	})
	if err != nil {
		return route.Result{}, err
	}

	return route.JSON(http.StatusCreated, academicUnitMemberResponseFromModel(saved)), nil
}

func (h academicUnitMemberHandlers) end(request route.Request) (route.Result, error) {
	id, err := route.PathID[model.AcademicUnitMemberID](request, "academic_unit_member_id")
	if err != nil {
		return route.Result{}, err
	}
	ended, err := h.app.EndAcademicUnitMember(request.Context, request.Invocation(), academic.EndAcademicUnitMemberCommand{ID: id})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, academicUnitMemberResponseFromModel(ended)), nil
}

func academicUnitMemberResponseFromModel(member *model.AcademicUnitMember) academicUnitMemberResponse {
	if member == nil {
		return academicUnitMemberResponse{}
	}
	return academicUnitMemberResponse{
		ID:             member.ID.String(),
		CreatedAt:      model.FormatRFC3339(member.CreatedAt),
		UpdatedAt:      model.FormatRFC3339(member.UpdatedAt),
		ArchivedAt:     member.ArchivedAt.FormatRFC3339(),
		AcademicUnitID: member.AcademicUnitID.String(),
		UserID:         member.UserID.String(),
		StartAt:        model.FormatRFC3339(member.StartsAt),
		EndAt:          member.EndsAt.FormatRFC3339(),
	}
}

func academicUnitMemberListItemResponseFromPage(
	page *academic.AcademicUnitMemberPage,
	member *model.AcademicUnitMember,
	refs people.Refs,
) academicUnitMemberListItemResponse {
	identity := page.Users[member.UserID]
	item := academicUnitMemberListItemResponse{
		academicUnitMemberResponse: academicUnitMemberResponseFromModel(member),
		User:                       *personRef(refs, member.UserID),
		Email:                      identity.Email,
		DisabledAt:                 identity.DisabledAt.FormatRFC3339(),
	}
	if page.RolesHere == nil {
		return item
	}

	roles := page.RolesHere[member.UserID]
	item.academicUnitMemberRolesHereResponse = &academicUnitMemberRolesHereResponse{
		RolesHere:     make([]academicUnitMemberRoleResponse, 0, len(roles.Bindings)),
		RolesHereMore: roles.More,
	}
	for _, binding := range roles.Bindings {
		item.RolesHere = append(item.RolesHere, academicUnitMemberRoleResponse{RoleID: binding.RoleID.String(), DisplayName: binding.DisplayName})
	}

	return item
}
