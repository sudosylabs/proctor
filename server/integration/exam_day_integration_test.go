// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

//go:build integration

package integration_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
	"github.com/sudosylabs/proctor/server/store/storetest"
	"github.com/sudosylabs/proctor/server/testlib"
)

const examDayPassword = "correct horse battery staple"

// examDay is an institution ready to hold an exam: a class with one enrolled
// candidate, and a member of staff who may author, publish, schedule,
// supervise and review.
type examDay struct {
	unit         *model.AcademicUnit
	class        *model.Class
	candidate    *model.User
	manager      *model.User
	managerToken string
	managerInv   invocation.Invocation
}

func newExamDay(t *testing.T, helper *testlib.Helper, persistence *sqlstore.SQLStore) examDay {
	t.Helper()
	ctx := t.Context()
	bootstrap, err := helper.App.Identity.BootstrapInstallation(ctx, invocation.Invocation{}, identity.BootstrapInstallationCommand{
		InstitutionName: "native-flow", InstitutionDisplayName: "Native Flow University",
		AdministratorUsername: "native-flow-administrator", AdministratorEmail: "native-flow-administrator@example.edu",
		AdministratorDisplayName: "Native Flow Administrator", AdministratorLocale: "en", AdministratorTimezone: "UTC",
		Password: examDayPassword, BootstrapSecret: testlib.BootstrapSecret, Source: "127.0.0.1:1",
	})
	require.NoError(t, err)
	unit, err := storetest.SaveAcademicUnit(ctx, persistence, &model.AcademicUnit{
		InstitutionID: bootstrap.Institution.ID, Name: "native-flow-computing", DisplayName: "Native Flow Computing",
	})
	require.NoError(t, err)
	programme, err := storetest.SaveProgramme(ctx, persistence, &model.Programme{
		AcademicUnitID: unit.ID, Name: "native-flow-cs", DisplayName: "Native Flow CS",
	})
	require.NoError(t, err)
	level, err := storetest.SaveProgrammeLevel(ctx, persistence, &model.ProgrammeLevel{
		ProgrammeID: programme.ID, Name: "native-flow-year-one", DisplayName: "Native Flow Year One",
	})
	require.NoError(t, err)
	now := storetest.DatabaseNow(t, persistence)
	period, err := storetest.SaveAcademicPeriod(ctx, persistence, &model.AcademicPeriod{
		Owner: model.NewInstitutionAcademicPeriodOwner(bootstrap.Institution.ID), Name: "native-flow-period",
		DisplayName: "Native Flow Period", StartsAt: now.Add(-time.Hour), EndsAt: now.Add(24 * time.Hour),
	})
	require.NoError(t, err)
	class, err := storetest.SaveClass(ctx, persistence, &model.Class{
		ProgrammeLevelID: level.ID, AcademicPeriodID: period.ID, Name: "native-flow-class", DisplayName: "Native Flow Class",
	})
	require.NoError(t, err)
	candidate, err := helper.App.Identity.CreateLocalUser(ctx, identity.CreateLocalUserCommand{User: &model.User{
		Username: "native-flow-candidate", Email: "native-flow-candidate@example.edu", DisplayName: "Native Flow Candidate",
		EmailVerified: true, Locale: "en", Timezone: "UTC",
	}, Password: examDayPassword})
	require.NoError(t, err)
	_, err = persistence.SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent, StartsAt: period.StartsAt})
	require.NoError(t, err)
	_, err = persistence.SeedClassEnrollment(ctx, &model.ClassMember{ClassID: class.ID, UserID: candidate.ID, StartsAt: period.StartsAt})
	require.NoError(t, err)
	manager, err := helper.App.Identity.CreateLocalUser(ctx, identity.CreateLocalUserCommand{User: &model.User{
		Username: "native-flow-manager", Email: "native-flow-manager@example.edu", DisplayName: "Native Flow Manager",
	}, Password: examDayPassword})
	require.NoError(t, err)
	managerLogin, err := helper.App.Identity.Login(ctx, invocation.Invocation{}, identity.LoginCommand{
		LoginID: manager.Username, Password: examDayPassword, ClientType: model.SessionClientCLI,
		DeviceID: "native-flow-manager-cli", Source: "127.0.0.1:1",
	})
	require.NoError(t, err)
	managerPrincipal, err := helper.App.Identity.AuthenticateAccess(ctx, managerLogin.Tokens.AccessToken)
	require.NoError(t, err)
	_, err = persistence.SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: manager.ID, StartsAt: model.TimeFromMillis(model.GetMillis() - 1_000),
	})
	require.NoError(t, err)
	role, err := storetest.SaveRole(ctx, persistence, &model.Role{
		Name: "native-flow-manager", DisplayName: "Native Flow Manager",
		Permissions: []string{
			string(model.ActionExamCreate), string(model.ActionExamView), string(model.ActionExamManage),
			string(model.ActionExamPublish), string(model.ActionExamSittingCreate),
			string(model.ActionExamSittingView), string(model.ActionExamSittingManage), string(model.ActionSubmissionView),
			string(model.ActionSubmissionReview), string(model.ActionSubmissionRelease),
		},
	})
	require.NoError(t, err)
	_, err = storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{
		UserID: manager.ID, RoleID: role.ID, ScopeType: model.RoleScopeAcademicUnit,
		ScopeID: unit.ID.String(), StartsAt: model.TimeFromMillis(model.GetMillis() - 1_000),
	})
	require.NoError(t, err)

	return examDay{
		unit: unit, class: class, candidate: candidate, manager: manager, managerToken: managerLogin.Tokens.AccessToken,
		managerInv: invocation.New(*managerPrincipal, model.RequestMetadata{RequestID: "native-flow-manager"}),
	}
}
