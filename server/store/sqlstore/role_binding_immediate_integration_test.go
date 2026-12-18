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

// TestImmediateRoleGrantStartsAfterItsLockWait holds the grant's tuple lock,
// lets an immediate grant queue behind it, and moves the database's clock an
// hour on while the grant waits. The grant must start after the wait, by the
// clock authorization reads, so it applies as soon as it commits. A start
// taken before the wait would be an hour in the past.
func TestImmediateRoleGrantStartsAfterItsLockWait(t *testing.T) {
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	institution, err := persistence.SeedInstitution(ctx, &model.Institution{Name: "immediate-grant", DisplayName: "Immediate Grant"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, persistence, &model.User{Username: "immediate-grantee",
		Email: "immediate-grantee@example.edu", DisplayName: "Immediate Grantee"})
	role, err := storetest.SaveRole(ctx, persistence, &model.Role{Name: "immediate-viewer", DisplayName: "Viewer",
		Permissions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)

	blocker, release := holdSQLAdvisoryFence(t, ctx, persistence, advisoryLockKey("role-binding-grant",
		user.ID.String(), role.ID.String(), string(model.RoleScopeInstitution), institution.ID.String()))
	defer release()

	type outcome struct {
		binding *model.RoleBinding
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		binding, saveErr := storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{UserID: user.ID, RoleID: role.ID,
			ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String()})
		done <- outcome{binding, saveErr}
	}()

	waitForBlockedQuery(t, ctx, persistence, blocker, "pg_advisory_xact_lock")
	require.NoError(t, persistence.AdvanceClock(time.Hour))
	releasedAt := storetest.DatabaseNow(t, persistence)
	release()

	result := <-done
	require.NoError(t, result.err)
	require.False(t, result.binding.StartsAt.Before(releasedAt),
		"the grant started at %v, before its lock wait ended at %v", result.binding.StartsAt, releasedAt)
	current, err := persistence.RoleBinding().ListCurrentGrants(ctx, user.ID,
		store.RoleGrantQuery{Actions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)
	require.Len(t, current, 1, "the committed immediate grant applies at once")
}
