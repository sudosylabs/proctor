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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestInvitationAuthorityRechecksTimeAfterRoleBindingLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	institution, err := persistence.SeedInstitution(ctx, &model.Institution{Name: "grant-clock", DisplayName: "Grant Clock"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, persistence, &model.User{Username: "grant-clock", Email: "grant-clock@example.edu"})
	role, err := storetest.SaveRole(ctx, persistence, &model.Role{
		Name: "grant-clock", DisplayName: "Grant Clock",
		Permissions: []string{string(model.ActionInvitationCreate), string(model.ActionRoleBindingManage)},
	})
	require.NoError(t, err)
	at := storetest.DatabaseNow(t, persistence)
	deadline := at.Add(time.Minute)
	binding, err := storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{
		UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
		StartsAt: at.Add(-time.Minute), EndsAt: model.OptionalTimeFrom(deadline),
	})
	require.NoError(t, err)

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM role_bindings WHERE id = ? FOR UPDATE`, binding.ID.String()))
	result := make(chan error, 1)
	go func() {
		_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "check invitation authority", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			checkedAt, err := databaseWallTime(ctx, tx)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, requireScopedRoleInvitationAuthority(ctx, tx, &model.Invitation{
				InviterUserID: user.ID, Purpose: model.InvitationPurposeInstitutionRole, ScopeID: institution.ID.String(),
			}, checkedAt)
		})
		result <- err
	}()
	waitForBlockedMailQuery(t, ctx, persistence, pid, "FROM role_bindings rb")
	storetest.AdvanceClockPast(t, persistence, deadline)
	require.NoError(t, blocker.Commit())
	var expired *store.ErrConflict
	require.ErrorAs(t, <-result, &expired)
	require.Equal(t, "invitation_authority", expired.Constraint)
}
