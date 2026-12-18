// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ArchiveProbe archives a row, starts change while the archive still holds the
// row, commits the archive once the change waits for it, and returns what the
// change answered.
type ArchiveProbe func(t *testing.T, table, id string, change func() error) error

// TestAdditionsSeeTheirScopeArchivedWhileTheyWaited verifies that nobody joins,
// or is given a role in, a unit or class that is gone by the time they would.
func TestAdditionsSeeTheirScopeArchivedWhileTheyWaited(t *testing.T, ss store.Store, archive ArchiveProbe) {
	ctx := context.Background()
	fixture := saveClassFixture(t, ctx, ss)
	class := saveClass(t, ctx, ss, fixture.level.ID.String(), fixture.period.ID.String(), "archived-meanwhile")
	role, err := SaveRole(ctx, ss, &model.Role{
		Name: "archived-scope-role", DisplayName: "Archived", Permissions: []string{string(model.ActionClassView)},
	})
	require.NoError(t, err)
	grant := func(scopeType model.RoleScopeType, scopeID string) func() error {
		binding := &model.RoleBinding{
			UserID: saveUser(t, ctx, ss).ID, RoleID: role.ID, ScopeType: scopeType, ScopeID: scopeID, StartsAt: model.NowUTC(),
		}
		return func() error {
			_, grantErr := SaveRoleBinding(ctx, ss, binding)
			return grantErr
		}
	}
	unit := func(name string) string {
		return saveAcademicUnit(t, ctx, ss, fixture.institution.ID.String(), "", name).ID.String()
	}
	joined, granted := unit("joined"), unit("granted")
	member := &model.AcademicUnitMember{
		AcademicUnitID: model.AcademicUnitID(joined), UserID: saveUser(t, ctx, ss).ID, StartsAt: model.NowUTC(),
	}
	member.PrepareCreate(model.NewAcademicUnitMemberID(), model.NowUTC())
	joining := &store.AcademicUnitMemberCreation{
		Member: member, AuditEventID: saveAcademicUnitAuditAttempt(t, ctx, ss, joined).ID, AuditAt: model.NowUTC(),
	}

	for _, addition := range []struct {
		name, table, scopeID string
		add                  func() error
	}{
		{"a member of a unit", "academic_units", joined, func() error {
			_, addErr := ss.AcademicUnitMember().Create(ctx, joining)
			return addErr
		}},
		{"a role in a unit", "academic_units", granted, grant(model.RoleScopeAcademicUnit, granted)},
		{"a role in a class", "classes", class.ID.String(), grant(model.RoleScopeClass, class.ID.String())},
	} {
		t.Run(addition.name, func(t *testing.T) {
			var reference *store.ErrReference
			require.ErrorAs(t, archive(t, addition.table, addition.scopeID, addition.add), &reference)
		})
	}
}
