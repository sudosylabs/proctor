// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/sudosylabs/proctor/server/app/search"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

// searchResponse is one ranked list across types. Search never continues,
// so next_cursor is always omitted; it is declared only so the response keeps
// the one collection envelope. Partial reports a type left out because it
// took too long.
type searchResponse struct {
	Items      []searchItemResponse `json:"items"`
	Partial    bool                 `json:"partial"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

// searchItemResponse is a closed union discriminated by type; variant is
// exactly one of the search*ItemResponse types.
type searchItemResponse struct {
	variant any
}

func (i searchItemResponse) MarshalJSON() ([]byte, error) {
	if i.variant == nil {
		return nil, errors.New("search item has no variant")
	}
	return json.Marshal(i.variant)
}

// searchItemHeadResponse leads every variant. A recent item matched
// nothing, so it has no matched.
type searchItemHeadResponse struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Matched string `json:"matched,omitempty"`
}

// searchUserItemResponse names the user and what the directory row shows of
// them. The email address is never included, even when it matched.
type searchUserItemResponse struct {
	searchItemHeadResponse
	Username          string                              `json:"username"`
	DisplayName       string                              `json:"display_name"`
	Disabled          bool                                `json:"disabled"`
	Affiliations      []string                            `json:"affiliations"`
	AffiliationsMore  int                                 `json:"affiliations_more"`
	AcademicUnits     []userDirectoryAcademicUnitResponse `json:"academic_units"`
	AcademicUnitsMore int                                 `json:"academic_units_more"`
}

type searchClassItemResponse struct {
	searchItemHeadResponse
	Name               string `json:"name"`
	DisplayName        string `json:"display_name"`
	ProgrammeLevelID   string `json:"programme_level_id"`
	ProgrammeName      string `json:"programme_name"`
	ProgrammeLevelName string `json:"programme_level_name"`
	AcademicPeriodID   string `json:"academic_period_id"`
	AcademicPeriodName string `json:"academic_period_name"`
}

type searchAcademicUnitItemResponse struct {
	searchItemHeadResponse
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	ParentID    string `json:"parent_id,omitempty"`
	ParentName  string `json:"parent_name,omitempty"`
}

type searchProgrammeItemResponse struct {
	searchItemHeadResponse
	Name             string `json:"name"`
	DisplayName      string `json:"display_name"`
	AcademicUnitID   string `json:"academic_unit_id"`
	AcademicUnitName string `json:"academic_unit_name"`
}

type searchProgrammeLevelItemResponse struct {
	searchItemHeadResponse
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	ProgrammeID   string `json:"programme_id"`
	ProgrammeName string `json:"programme_name"`
}

// searchAcademicPeriodItemResponse is current when the request falls inside
// it.
type searchAcademicPeriodItemResponse struct {
	searchItemHeadResponse
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	StartAt     string `json:"start_at"`
	EndAt       string `json:"end_at"`
	Current     bool   `json:"current"`
}

type searchRoleItemResponse struct {
	searchItemHeadResponse
	Name                string                `json:"name"`
	DisplayName         string                `json:"display_name"`
	BuiltIn             bool                  `json:"built_in"`
	GrantableScopeTypes []model.RoleScopeType `json:"grantable_scope_types"`
}

type searchInvitationItemResponse struct {
	searchItemHeadResponse
	Purpose     string           `json:"purpose"`
	State       string           `json:"state"`
	Email       string           `json:"email"`
	DisplayName string           `json:"display_name,omitempty"`
	Scope       scopeRefResponse `json:"scope"`
	CreatedAt   string           `json:"created_at"`
	ExpiresAt   string           `json:"expires_at"`
}

type searchOnboardingImportItemResponse struct {
	searchItemHeadResponse
	Mode      string `json:"mode"`
	State     string `json:"state"`
	FileName  string `json:"file_name"`
	CreatedAt string `json:"created_at"`
}

type searchExamItemResponse struct {
	searchItemHeadResponse
	Title          string `json:"title"`
	AcademicUnitID string `json:"academic_unit_id"`
}

type searchHandlers struct {
	app *search.Service
}

func searchResource(application *search.Service) route.Resource {
	h := searchHandlers{app: application}
	return route.NewResource(
		"search",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   "/search",
			Auth:   route.AuthPrincipalRequired,
			Errors: []string{
				"authorization.denied",
				"authorization.request.invalid",
				"authorization.unavailable",
				"request.invalid",
				"search.query.invalid",
				"search.rate_limited",
				"exam.invalid",
				"exam.unavailable",
				"administration.unavailable",
				"resource.not_found",
			},
			Handle: h.find,
		},
	)
}

// find decodes the search parameters. q, limit and cursor take one value;
// types repeats. Search answers one bounded page per type, so any cursor is
// rejected rather than silently ignored.
func (h searchHandlers) find(request route.Request) (route.Result, error) {
	values := request.HTTP.URL.Query()
	for _, name := range []string{"q", "limit", "cursor"} {
		if entries, present := values[name]; present && len(entries) != 1 {
			return route.Result{}, route.InvalidRequest(errors.New(name + " must be one value"))
		}
	}
	if _, present := values["cursor"]; present {
		return route.Result{}, route.InvalidRequest(errors.New("search does not continue; cursor is not accepted"))
	}
	query := search.Query{Query: values.Get("q")}
	if raw, present := values["limit"]; present {
		limit, err := strconv.Atoi(raw[0])
		if err != nil || limit < 1 {
			return route.Result{}, route.InvalidRequest(errors.New("limit must be a positive integer"))
		}
		query.Limit = limit
	}
	for _, raw := range values["types"] {
		query.Types = append(query.Types, search.Type(raw))
	}
	result, err := h.app.Search(request.Context, request.Invocation(), query)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, searchResponseFromResult(result, time.Now())), nil
}

func searchResponseFromResult(result search.Result, now time.Time) searchResponse {
	response := searchResponse{Items: make([]searchItemResponse, 0, len(result.Items)), Partial: result.Partial}
	for _, hit := range result.Items {
		response.Items = append(response.Items, searchItemResponseFromHit(hit, now))
	}
	return response
}

func searchItemResponseFromHit(hit search.Hit, now time.Time) searchItemResponse {
	head := searchItemHeadResponse{Type: string(hit.Type), Matched: hit.Match.Matched}
	var item searchItemResponse
	switch hit.Type {
	case search.TypeUser:
		head.ID = hit.User.User.ID.String()
		detail := searchUserItemResponse{searchItemHeadResponse: head, Username: hit.User.User.Username, DisplayName: hit.User.User.DisplayName,
			Disabled:     !hit.User.User.DisabledAt.IsZero(),
			Affiliations: make([]string, 0, len(hit.UserSummary.Affiliations)), AffiliationsMore: hit.UserSummary.AffiliationsMore,
			AcademicUnits:     make([]userDirectoryAcademicUnitResponse, 0, len(hit.UserSummary.AcademicUnits)),
			AcademicUnitsMore: hit.UserSummary.AcademicUnitsMore}
		for _, kind := range hit.UserSummary.Affiliations {
			detail.Affiliations = append(detail.Affiliations, string(kind))
		}
		for _, unit := range hit.UserSummary.AcademicUnits {
			detail.AcademicUnits = append(detail.AcademicUnits, userDirectoryAcademicUnitResponse{ID: unit.ID.String(), Name: unit.DisplayName})
		}
		item.variant = detail
	case search.TypeClass:
		class := hit.Class.Class
		head.ID = class.ID.String()
		item.variant = searchClassItemResponse{searchItemHeadResponse: head, Name: class.Name, DisplayName: class.DisplayName,
			ProgrammeLevelID: class.ProgrammeLevelID.String(), ProgrammeName: hit.Class.ProgrammeName,
			ProgrammeLevelName: hit.Class.ProgrammeLevelName, AcademicPeriodID: class.AcademicPeriodID.String(),
			AcademicPeriodName: hit.Class.AcademicPeriodName}
	case search.TypeAcademicUnit:
		unit := hit.AcademicUnit.Unit
		head.ID = unit.ID.String()
		item.variant = searchAcademicUnitItemResponse{searchItemHeadResponse: head, Name: unit.Name, DisplayName: unit.DisplayName,
			ParentID: unit.ParentID.String(), ParentName: hit.AcademicUnit.ParentName}
	case search.TypeProgramme:
		programme := hit.Programme.Programme
		head.ID = programme.ID.String()
		item.variant = searchProgrammeItemResponse{searchItemHeadResponse: head, Name: programme.Name, DisplayName: programme.DisplayName,
			AcademicUnitID: programme.AcademicUnitID.String(), AcademicUnitName: hit.Programme.AcademicUnitName}
	case search.TypeProgrammeLevel:
		level := hit.ProgrammeLevel.Level
		head.ID = level.ID.String()
		item.variant = searchProgrammeLevelItemResponse{searchItemHeadResponse: head, Name: level.Name, DisplayName: level.DisplayName,
			ProgrammeID: level.ProgrammeID.String(), ProgrammeName: hit.ProgrammeLevel.ProgrammeName}
	case search.TypeAcademicPeriod:
		period := hit.AcademicPeriod.Period
		head.ID = period.ID.String()
		item.variant = searchAcademicPeriodItemResponse{searchItemHeadResponse: head, Name: period.Name, DisplayName: period.DisplayName,
			StartAt: model.FormatRFC3339(period.StartsAt), EndAt: model.FormatRFC3339(period.EndsAt),
			Current: !now.Before(period.StartsAt) && now.Before(period.EndsAt)}
	case search.TypeRole:
		role := hit.Role.Role
		head.ID = role.ID.String()
		item.variant = searchRoleItemResponse{searchItemHeadResponse: head, Name: role.Name, DisplayName: role.DisplayName, BuiltIn: role.BuiltIn,
			GrantableScopeTypes: role.GrantableScopeTypes()}
	case search.TypeInvitation:
		invitation := hit.Invitation
		head.ID = invitation.ID.String()
		item.variant = searchInvitationItemResponse{searchItemHeadResponse: head, Purpose: string(invitation.Purpose), State: string(invitation.State),
			Email: invitation.TargetEmail, DisplayName: invitation.DisplayName,
			Scope:     scopeRefResponse{Type: invitation.ScopeType, ID: invitation.ScopeID},
			CreatedAt: model.FormatRFC3339(invitation.CreatedAt), ExpiresAt: model.FormatRFC3339(invitation.ExpiresAt)}
	case search.TypeOnboardingImport:
		onboardingImport := hit.OnboardingImport
		head.ID = onboardingImport.ID.String()
		item.variant = searchOnboardingImportItemResponse{searchItemHeadResponse: head, Mode: string(onboardingImport.Mode), State: string(onboardingImport.State),
			FileName: onboardingImport.FileName, CreatedAt: model.FormatRFC3339(onboardingImport.CreatedAt)}
	case search.TypeExam:
		head.ID = hit.Exam.ID.String()
		item.variant = searchExamItemResponse{searchItemHeadResponse: head, Title: hit.Exam.Title, AcademicUnitID: hit.Exam.AcademicUnitID.String()}
	}
	return item
}
