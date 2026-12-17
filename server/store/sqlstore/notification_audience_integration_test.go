//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

// Notifications page a superset of their audience from SQL and keep those
// the authorizer allows. This holds the superset to the real authorizer on
// the same fixtures: whoever it allows must be a candidate, or they would
// never hear.
func TestNotificationAudienceCoversEveryoneTheAuthorizerAllows(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	sitting := storetest.ScheduleExamSittingFixture(t, persistence)
	institution, unit := sitting.InstitutionID, sitting.AcademicUnitID
	authorizer := newAudienceAuthorizer(t, persistence)
	now := storetest.DatabaseNow(t, persistence)

	for _, action := range []model.Action{model.ActionMailView, model.ActionSettingsView, model.ActionExamSittingManageOverride} {
		t.Run(string(action), func(t *testing.T) {
			role := func(permissions ...model.Action) model.RoleID {
				t.Helper()
				names := make([]string, len(permissions))
				for i, permission := range permissions {
					names[i] = string(permission)
				}
				saved, saveErr := storetest.SaveRole(ctx, persistence, &model.Role{Name: "audience-" + model.NewID()[:12], DisplayName: "Audience", Permissions: names})
				require.NoError(t, saveErr)
				return saved.ID
			}
			user := func() model.UserID {
				t.Helper()
				name := "audience-" + model.NewID()[:12]
				return saveIntegrationUser(t, ctx, persistence, &model.User{Username: name, Email: name + "@example.edu", DisplayName: "Reader"}).ID
			}
			bind := func(userID model.UserID, roleID model.RoleID, scope model.RoleScopeType, scopeID string, starts time.Time, ends model.OptionalTime) {
				t.Helper()
				_, bindErr := storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{
					UserID: userID, RoleID: roleID, ScopeType: scope, ScopeID: scopeID, StartsAt: starts, EndsAt: ends,
				})
				require.NoError(t, bindErr)
			}
			holding, other := role(action), role(model.ActionAuditView)
			archived := role(action)

			atInstitution, atUnit, ended, future, archivedRole, withoutAction := user(), user(), user(), user(), user(), user()
			bind(atInstitution, holding, model.RoleScopeInstitution, institution.String(), now.Add(-time.Hour), model.OptionalTime{})
			bind(atUnit, holding, model.RoleScopeAcademicUnit, unit.String(), now.Add(-time.Hour), model.OptionalTime{})
			bind(ended, holding, model.RoleScopeInstitution, institution.String(), now.Add(-2*time.Hour), model.OptionalTimeFrom(now.Add(-time.Hour)))
			bind(future, holding, model.RoleScopeInstitution, institution.String(), now.Add(time.Hour), model.OptionalTime{})
			// A held role cannot be archived, so this binding has already ended.
			bind(archivedRole, archived, model.RoleScopeInstitution, institution.String(), now.Add(-time.Hour), model.OptionalTimeFrom(now.Add(-30*time.Minute)))
			bind(withoutAction, other, model.RoleScopeInstitution, institution.String(), now.Add(-time.Hour), model.OptionalTime{})
			_, err := storetest.ArchiveRole(ctx, persistence, archived, storetest.DatabaseNow(t, persistence).Add(time.Second))
			require.NoError(t, err)

			candidates, err := persistence.Notification().ListActionCandidates(ctx, action, "", 500)
			require.NoError(t, err)
			fixtures := []model.UserID{atInstitution, atUnit, ended, future, archivedRole, withoutAction}
			candidates = slices.DeleteFunc(candidates, func(id model.UserID) bool { return !slices.Contains(fixtures, id) })
			require.ElementsMatch(t, []model.UserID{atInstitution, atUnit}, candidates,
				"an ended, future or archived grant, or a role without the action, is no candidate")

			checked := 0
			for _, userID := range fixtures {
				for _, resource := range []model.Resource{
					{Type: model.ResourceInstitution, ID: institution.String()},
					{Type: model.ResourceAcademicUnit, ID: unit.String()},
					{Type: model.ResourceExamSitting, ID: sitting.SittingID.String()},
				} {
					if definition, _ := model.DefinitionForAction(action); !definition.AcceptsResource(resource.Type) {
						continue
					}
					granted, grantErr := authorizer.CurrentGrant(ctx, userID, action, resource)
					require.NoError(t, grantErr)
					if granted {
						checked++
						require.Contains(t, candidates, userID, "the authorizer allows %s on %s to a user the audience misses", action, resource.Type)
					}
				}
			}
			require.Positive(t, checked, "the authorizer allowed nobody, so nothing was compared")
		})
	}
}

func newAudienceAuthorizer(t *testing.T, persistence *SQLStore) *access.Authorizer {
	t.Helper()
	resolver, err := access.NewScopeResolver(access.ScopeResolverDependencies{
		Institutions: persistence.Institution(), AcademicUnits: persistence.AcademicUnit(), Classes: persistence.Class(),
		Users: persistence.User(), ClassMembers: persistence.ClassMember(), Exams: persistence.ExamAuthoring(),
		Sittings: persistence.ExamSitting(), Submissions: persistence.ExamSubmission(), AcademicPeriods: persistence.AcademicPeriod(),
	})
	require.NoError(t, err)
	auditor, err := access.NewAuditor(access.AuditorDependencies{Audits: persistence.Audit(), Institutions: persistence.Institution(), NodeID: "audience-test"})
	require.NoError(t, err)
	authorizer, err := access.NewAuthorizer(access.AuthorizerDependencies{
		Roles: persistence.Role(), Bindings: persistence.RoleBinding(), Resolver: resolver, Audit: auditor,
	})
	require.NoError(t, err)
	return authorizer
}
