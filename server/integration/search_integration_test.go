//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integration_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/search"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
	"github.com/sudosylabs/proctor/server/testlib"
)

// TestSearchIntegrationScopesEveryTypeToTheCaller proves that one search
// returns only the items the caller may already list, that
// a type outside the caller's authority contributes nothing, and that a caller
// with no authority for any requested type is denied.
func TestSearchIntegrationScopesEveryTypeToTheCaller(t *testing.T) {
	dataSource := os.Getenv("PROCTOR_TEST_DATABASE_URL")
	require.NotEmpty(t, dataSource, "PROCTOR_TEST_DATABASE_URL is not set")
	persistence := openAuthenticationStore(t, dataSource)
	helper := testlib.Setup(t, testlib.WithStore(persistence))
	ctx := context.Background()
	password := "correct horse battery staple"
	bootstrap, appErr := helper.App.Identity.BootstrapInstallation(ctx, invocation.Invocation{}, identity.BootstrapInstallationCommand{
		InstitutionName: "northbridge", InstitutionDisplayName: "Northbridge University",
		AdministratorUsername: "search-admin", AdministratorEmail: "search-admin@example.edu",
		AdministratorDisplayName: "Search Administrator", AdministratorLocale: "en", AdministratorTimezone: "UTC",
		Password: password, BootstrapSecret: testlib.BootstrapSecret, Source: "203.0.113.10",
	})
	require.NoError(t, appErr)
	institutionID := bootstrap.Institution.ID
	startedAt := model.TimeFromMillis(model.GetMillis() - 1_000)
	period, err := storetest.SaveAcademicPeriod(ctx, persistence, &model.AcademicPeriod{
		Owner: model.NewInstitutionAcademicPeriodOwner(institutionID), Name: "search-period", DisplayName: "Search Period",
		StartsAt: model.TimeFromMillis(1_800_000_000_000), EndsAt: model.TimeFromMillis(1_830_000_000_000),
	})
	require.NoError(t, err)
	role, err := storetest.SaveRole(ctx, persistence, &model.Role{Name: "search-teacher", DisplayName: "Search Teacher", Permissions: []string{
		string(model.ActionExamCreate), string(model.ActionExamView), string(model.ActionExamManage),
		string(model.ActionClassView), string(model.ActionUserView),
	}})
	require.NoError(t, err)
	classViewer, err := storetest.SaveRole(ctx, persistence, &model.Role{Name: "search-class-viewer", DisplayName: "Search Class Viewer", Permissions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)

	type department struct {
		unit  *model.AcademicUnit
		class *model.Class
	}
	newDepartment := func(name string) department {
		unit, saveErr := storetest.SaveAcademicUnit(ctx, persistence, &model.AcademicUnit{InstitutionID: institutionID, Name: name, DisplayName: name})
		require.NoError(t, saveErr)
		programme, saveErr := storetest.SaveProgramme(ctx, persistence, &model.Programme{AcademicUnitID: unit.ID, Name: name + "-programme", DisplayName: name + " Programme"})
		require.NoError(t, saveErr)
		level, saveErr := storetest.SaveProgrammeLevel(ctx, persistence, &model.ProgrammeLevel{ProgrammeID: programme.ID, Name: name + "-level", DisplayName: name + " Level"})
		require.NoError(t, saveErr)
		class, saveErr := storetest.SaveClass(ctx, persistence, &model.Class{ProgrammeLevelID: level.ID, AcademicPeriodID: period.ID, Name: "orbit-" + name, DisplayName: "Orbit " + name})
		require.NoError(t, saveErr)
		return department{unit: unit, class: class}
	}
	physics, chemistry := newDepartment("physics"), newDepartment("chemistry")

	newCaller := func(username string) (*model.User, invocation.Invocation) {
		user, callerErr := helper.App.Identity.CreateLocalUser(ctx, identity.CreateLocalUserCommand{User: &model.User{
			Username: username, Email: username + "@example.edu", DisplayName: username,
		}, Password: password})
		require.NoError(t, callerErr)
		login := loginIntegrationUser(t, helper.Handler(), username, password, model.SessionClientCLI, username+"-cli")
		principal, callerErr := helper.App.Identity.AuthenticateAccess(ctx, login.Tokens.AccessToken)
		require.NoError(t, callerErr)
		return user, invocation.New(*principal, model.RequestMetadata{RequestID: username + "-search"})
	}
	teach := func(user *model.User, unit *model.AcademicUnit) {
		_, saveErr := persistence.SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{AcademicUnitID: unit.ID, UserID: user.ID, StartsAt: startedAt})
		require.NoError(t, saveErr)
		_, saveErr = storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeAcademicUnit, ScopeID: unit.ID.String(), StartsAt: startedAt})
		require.NoError(t, saveErr)
	}
	physicist, physicistCall := newCaller("orbit-physicist")
	teach(physicist, physics.unit)
	chemist, chemistCall := newCaller("orbit-chemist")
	teach(chemist, chemistry.unit)
	physicsExam, appErr := helper.App.ExamAuthoring.CreateExam(ctx, physicistCall, exam.CreateCommand{AcademicUnitID: physics.unit.ID, Title: "Orbit mechanics", IdempotencyKey: "search-physics-exam"})
	require.NoError(t, appErr)
	_, appErr = helper.App.ExamAuthoring.CreateExam(ctx, chemistCall, exam.CreateCommand{AcademicUnitID: chemistry.unit.ID, Title: "Orbital chemistry", IdempotencyKey: "search-chemistry-exam"})
	require.NoError(t, appErr)

	// ids groups a result's items by type.
	ids := func(result search.Result) map[search.Type][]string {
		grouped := map[search.Type][]string{}
		for _, hit := range result.Items {
			var id string
			switch hit.Type {
			case search.TypeExam:
				id = hit.Exam.ID.String()
			case search.TypeClass:
				id = hit.Class.Class.ID.String()
			case search.TypeUser:
				id = hit.User.User.ID.String()
				require.Empty(t, hit.User.User.Email, "scoped search exposes email")
			default:
				t.Fatalf("unexpected %s hit for %q", hit.Type, "orbit")
			}
			grouped[hit.Type] = append(grouped[hit.Type], id)
		}
		return grouped
	}

	result, appErr := helper.App.Search.Search(ctx, physicistCall, search.Query{Query: "  ORBIT  ",
		Types: []search.Type{search.TypeExam, search.TypeClass, search.TypeUser}})
	require.NoError(t, appErr)
	require.Equal(t, map[search.Type][]string{
		search.TypeExam:  {physicsExam.Exam.ID.String()},
		search.TypeClass: {physics.class.ID.String()},
		search.TypeUser:  {physicist.ID.String()},
	}, ids(result))
	require.False(t, result.Partial)

	// Exams are searched only when asked for by name.
	everyType, appErr := helper.App.Search.Search(ctx, physicistCall, search.Query{Query: "orbit"})
	require.NoError(t, appErr)
	require.Equal(t, map[search.Type][]string{
		search.TypeClass: {physics.class.ID.String()},
		search.TypeUser:  {physicist.ID.String()},
	}, ids(everyType))

	limited, appErr := helper.App.Search.Search(ctx, physicistCall, search.Query{Query: "orbit", Types: []search.Type{search.TypeClass}, Limit: 1})
	require.NoError(t, appErr)
	require.Equal(t, map[search.Type][]string{search.TypeClass: {physics.class.ID.String()}}, ids(limited))

	// A caller holding only class.view at another Academic Unit sees that
	// unit's Classes; the types it may not list add nothing.
	classOnly, classOnlyCall := newCaller("search-class-only")
	_, err = storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{UserID: classOnly.ID, RoleID: classViewer.ID, ScopeType: model.RoleScopeAcademicUnit, ScopeID: chemistry.unit.ID.String(), StartsAt: startedAt})
	require.NoError(t, err)
	partial, appErr := helper.App.Search.Search(ctx, classOnlyCall, search.Query{Query: "orbit"})
	require.NoError(t, appErr)
	require.Equal(t, map[search.Type][]string{search.TypeClass: {chemistry.class.ID.String()}}, ids(partial))
	_, appErr = helper.App.Search.Search(ctx, classOnlyCall, search.Query{Query: "orbit", Types: []search.Type{search.TypeExam, search.TypeUser}})
	require.True(t, apperror.Is(appErr, "authorization.denied"), "unauthorized types error = %v", appErr)

	_, outsiderCall := newCaller("search-outsider")
	_, appErr = helper.App.Search.Search(ctx, outsiderCall, search.Query{Query: "orbit"})
	require.True(t, apperror.Is(appErr, "authorization.denied"), "outsider error = %v", appErr)

	for _, query := range []search.Query{
		{Query: " o "},
		{Query: strings.Repeat("a", 101)},
		{Query: "orbit", Limit: 21},
		{Query: "orbit", Types: []search.Type{"exam", "exam"}},
		{Query: "orbit", Types: []search.Type{"sitting"}},
	} {
		_, appErr = helper.App.Search.Search(ctx, physicistCall, query)
		require.True(t, apperror.Is(appErr, "search.query.invalid"), "query %#v error = %v", query, appErr)
	}

	// Recent items are read again through the same visibility: the class
	// the physicist cannot see is left out and forgotten.
	require.NoError(t, helper.App.Search.OpenRecent(ctx, physicistCall, search.TypeClass, physics.class.ID.String()))
	require.NoError(t, helper.App.Search.OpenRecent(ctx, physicistCall, search.TypeClass, chemistry.class.ID.String()))
	require.NoError(t, helper.App.Search.OpenRecent(ctx, physicistCall, search.TypeUser, physicist.ID.String()))
	recents, appErr := helper.App.Search.Recents(ctx, physicistCall)
	require.NoError(t, appErr)
	require.Equal(t, map[search.Type][]string{
		search.TypeClass: {physics.class.ID.String()},
		search.TypeUser:  {physicist.ID.String()},
	}, ids(search.Result{Items: recents}))
	require.Equal(t, search.TypeUser, recents[0].Type, "newest first")
	stored, err := persistence.RecentItem().List(ctx, physicist.ID)
	require.NoError(t, err)
	require.Len(t, stored, 2, "the hidden class is forgotten")
	chemistRecents, appErr := helper.App.Search.Recents(ctx, chemistCall)
	require.NoError(t, appErr)
	require.Empty(t, chemistRecents, "recent items are each person's own")
}
