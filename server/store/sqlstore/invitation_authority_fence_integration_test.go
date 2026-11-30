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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func invitationAuthoritySQLProbe(t *testing.T, primary *SQLStore) storetest.InvitationSQLProbe {
	t.Helper()
	secondary := openTestStore(t)
	return storetest.InvitationSQLProbe{
		PayloadKeyReferences: func(t *testing.T, ctx context.Context, keyID string) int64 {
			var references int64
			require.NoError(t, primary.GetMaster().Get(ctx, &references,
				`SELECT COALESCE((SELECT active_references FROM mail_payload_keys WHERE key_id=?),0)`, keyID))
			return references
		},
		SetInvitationExpiresAt: func(t *testing.T, ctx context.Context, id model.InvitationID, expiresAt time.Time) {
			t.Helper()
			result, err := primary.GetMaster().Exec(ctx, `UPDATE invitations SET created_at=?, expires_at=? WHERE id=?`,
				expiresAt.Add(-model.InvitationLifetime), expiresAt, id.String())
			require.NoError(t, err)
			affected, affectedErr := result.RowsAffected()
			require.NoError(t, affectedErr, "set Invitation expiry: affected")
			require.Equal(t, int64(1), affected, "set Invitation expiry: affected")
		},
		SetInvitationLifetime: func(t *testing.T, ctx context.Context, id model.InvitationID, lifetime time.Duration) error {
			t.Helper()
			_, err := primary.GetMaster().Exec(ctx, `UPDATE invitations SET expires_at=created_at+make_interval(secs => ?) WHERE id=?`,
				lifetime.Seconds(), id.String())
			return err
		},
		SetInvitationIntendedEndsAt: func(t *testing.T, ctx context.Context, id model.InvitationID, intendedEnd time.Time) {
			t.Helper()
			result, err := primary.GetMaster().Exec(ctx, `UPDATE invitations SET intended_end_at=? WHERE id=?`, intendedEnd, id.String())
			require.NoError(t, err)
			affected, affectedErr := result.RowsAffected()
			require.NoError(t, affectedErr, "set Invitation intended end: affected")
			require.Equal(t, int64(1), affected, "set Invitation intended end: affected")
		},
		BrowserTransactionExists: func(t *testing.T, ctx context.Context, id model.BrowserAuthenticationTransactionID) bool {
			t.Helper()
			var exists bool
			require.NoError(t, primary.GetMaster().Get(ctx, &exists,
				`SELECT EXISTS (SELECT 1 FROM browser_authentication_transactions WHERE id=?)`, id.String()))
			return exists
		},
		ArchiveTeacherUnitBeforeAccept: func(t *testing.T, ctx context.Context, unit *model.AcademicUnit, operation func() error) error {
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "teacher_invitation_unit_archive", "academic_units", "UPDATE academic_units", 8154700260827, func() error {
				_, err := storetest.ArchiveAcademicUnit(ctx, secondary, unit.ID, model.NowUTC())
				return err
			}, operation)
		},
		ArchiveTeacherUnitBeforeMail: func(t *testing.T, ctx context.Context, unit *model.AcademicUnit, operation func() error) error {
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "teacher_invitation_mail_unit_archive", "academic_units", "UPDATE academic_units", 8154700260828, func() error {
				_, err := storetest.ArchiveAcademicUnit(ctx, secondary, unit.ID, model.NowUTC())
				return err
			}, operation)
		},
		MutateTeacherRoleBeforeMail: func(t *testing.T, ctx context.Context, role *model.Role, operation func() error) error {
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "teacher_invitation_mail_role_update", "roles", "UPDATE roles", 8154700260829, func() error {
				candidate := role.Clone()
				candidate.Permissions = []string{string(model.ActionProgrammeManage)}
				_, err := storetest.UpdateRole(ctx, secondary, candidate)
				return err
			}, operation)
		},
		DisableInviterBeforeIssue: func(t *testing.T, ctx context.Context, inviter *model.User, operation func() error) error {
			audit := saveInvitationAuthorityAudit(t, ctx, secondary, inviter.ID, string(model.ActionUserManage), model.ResourceUser, inviter.ID.String(), model.RoleScopeInstitution, invitationTestInstitutionID(t, ctx, secondary).String())
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "invitation_disable", "users", "UPDATE users", 8154700260822, func() error {
				_, err := secondary.User().SetDisabled(ctx, storetest.UserDisabledStateChangeWithNotice(t, &store.UserDisabledStateChange{
					ID: inviter.ID, ExpectedRevision: inviter.Revision, Disabled: true, ChangedAt: model.NowUTC(),
					RevocationReason: model.SessionRevocationAccountDisabled, AuditEventID: audit.ID, AuditAt: model.NowUTC(),
					Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}},
				}))
				return err
			}, operation)
		},
		EndBindingBeforeAccept: func(t *testing.T, ctx context.Context, binding *model.RoleBinding, operation func() error) error {
			audit := saveInvitationAuthorityAudit(t, ctx, secondary, binding.UserID, string(model.ActionRoleBindingManage), model.ResourceClass, binding.ScopeID, binding.ScopeType, binding.ScopeID)
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "invitation_binding_end", "role_bindings", "UPDATE role_bindings", 8154700260823, func() error {
				endedAt := model.NowUTC().Add(-1_000 * time.Millisecond)
				_, err := secondary.RoleBinding().End(ctx, &store.RoleBindingEnd{
					ID: binding.ID, EndAt: endedAt, AuditEventID: audit.ID, AuditAt: model.NowUTC(),
					Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}},
				})
				return err
			}, operation)
		},
		ArchiveRoleBeforeAccept: func(t *testing.T, ctx context.Context, role *model.Role, operation func() error) error {
			institutionID := invitationTestInstitutionID(t, ctx, secondary)
			audit := saveInvitationAuthorityAudit(t, ctx, secondary, invitationRoleActorID(t, ctx, secondary, role.ID), string(model.ActionRoleManage), model.ResourceInstitution, institutionID.String(), model.RoleScopeInstitution, institutionID.String())
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "invitation_role_archive", "roles", "UPDATE roles", 8154700260824, func() error {
				_, err := secondary.Role().Archive(ctx, &store.RoleArchive{
					ID: role.ID, ArchiveAt: model.NowUTC(), AuditEventID: audit.ID, AuditAt: model.NowUTC(),
				})
				return err
			}, operation)
		},
	}
}

func invitationHierarchySQLProbe(t *testing.T, primary *SQLStore) storetest.InvitationHierarchySQLProbe {
	t.Helper()
	secondary := openTestStore(t)
	return storetest.InvitationHierarchySQLProbe{
		MoveProgrammeBeforeIssue: func(t *testing.T, ctx context.Context, programme *model.Programme, targetUnitID model.AcademicUnitID, operation func() error) error {
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "invitation_programme_move", "programmes", "UPDATE programmes", 8154700260825, func() error {
				candidate := *programme
				candidate.AcademicUnitID = targetUnitID
				_, err := secondary.SeedProgrammeUpdate(ctx, &candidate)
				return err
			}, operation)
		},
		MoveLevelBeforeAccept: func(t *testing.T, ctx context.Context, level *model.ProgrammeLevel, targetProgrammeID model.ProgrammeID, operation func() error) error {
			return runInvitationAuthorityMutationFirst(t, ctx, primary, "invitation_level_move", "programme_levels", "UPDATE programme_levels", 8154700260826, func() error {
				candidate := *level
				candidate.ProgrammeID = targetProgrammeID
				_, err := secondary.SeedProgrammeLevelUpdate(ctx, &candidate)
				return err
			}, operation)
		},
	}
}

func invitationRoleActorID(t *testing.T, ctx context.Context, persistence *SQLStore, roleID model.RoleID) model.UserID {
	t.Helper()
	var id string
	require.NoError(t, persistence.GetMaster().Get(ctx, &id, `SELECT user_id FROM role_bindings
		WHERE role_id=? AND archived_at IS NULL ORDER BY id LIMIT 1`, roleID.String()))
	return model.UserID(id)
}

func runInvitationAuthorityMutationFirst(
	t *testing.T,
	ctx context.Context,
	persistence *SQLStore,
	name string,
	table string,
	mutationQuery string,
	pauseKey int64,
	mutation func() error,
	operation func() error,
) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	controller, err := persistence.GetMaster().DB().Conn(ctx)
	require.NoError(t, err)
	defer controller.Close()
	var controllerPID int
	err = controller.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&controllerPID)
	require.NoError(t, err)
	_, err = controller.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, pauseKey)
	require.NoError(t, err)
	locked := true
	defer func() {
		if locked {
			_, _ = controller.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, pauseKey)
		}
	}()
	functionName := "proctor_test_pause_" + name
	triggerName := functionName + "_trigger"
	statement := fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_advisory_xact_lock(%d);
			RETURN NEW;
		END $$;
		CREATE TRIGGER %s BEFORE UPDATE ON %s
		FOR EACH ROW EXECUTE FUNCTION %s()`, functionName, pauseKey, triggerName, table, functionName)
	_, err = persistence.GetMaster().Exec(ctx, statement)
	require.NoError(t, err)
	defer func() {
		_, _ = persistence.GetMaster().Exec(context.Background(), fmt.Sprintf(
			`DROP TRIGGER IF EXISTS %s ON %s; DROP FUNCTION IF EXISTS %s()`, triggerName, table, functionName))
	}()

	mutationResult := make(chan error, 1)
	go func() { mutationResult <- mutation() }()
	mutationPID := waitForBlockedQuery(t, ctx, persistence, controllerPID, mutationQuery)
	operationResult := make(chan error, 1)
	go func() { operationResult <- operation() }()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case operationErr := <-operationResult:
			_, _ = controller.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, pauseKey)
			locked = false
			require.NoError(t, (<-mutationResult))
			return operationErr
		case <-ticker.C:
			var blocked bool
			err = persistence.GetMaster().Get(ctx, &blocked, `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, mutationPID)
			require.NoError(t, err)
			if !blocked {
				continue
			}
			_, err = controller.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, pauseKey)
			require.NoError(t, err)
			locked = false
			require.NoError(t, (<-mutationResult))
			return <-operationResult
		case <-ctx.Done():
			require.FailNow(t, fmt.Sprintf("wait for Invitation authority serialization: %v", ctx.Err()))
		}
	}
}

func invitationTestInstitutionID(t *testing.T, ctx context.Context, persistence *SQLStore) model.InstitutionID {
	t.Helper()
	var id string
	require.NoError(t, persistence.GetMaster().Get(ctx, &id, `SELECT id FROM institutions ORDER BY id LIMIT 1`))
	return model.InstitutionID(id)
}

func saveInvitationAuthorityAudit(
	t *testing.T,
	ctx context.Context,
	persistence *SQLStore,
	actorID model.UserID,
	action string,
	resourceType model.ResourceType,
	resourceID string,
	scopeType model.RoleScopeType,
	scopeID string,
) *model.AuditEvent {
	t.Helper()
	audit, err := persistence.Audit().Save(ctx, &model.AuditEvent{
		ActorID: actorID, Action: action, Resource: model.Resource{Type: resourceType, ID: resourceID},
		ScopeType: scopeType, ScopeID: scopeID, Status: model.AuditStatusAttempt, NodeID: "invitation-authority-fence-test",
	})
	require.NoError(t, err)
	return audit
}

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
	waitForBlockedQuery(t, ctx, persistence, pid, "FROM role_bindings rb")
	storetest.AdvanceClockPast(t, persistence, deadline)
	require.NoError(t, blocker.Commit())
	var expired *store.ErrConflict
	require.ErrorAs(t, <-result, &expired)
	require.Equal(t, "invitation_authority", expired.Constraint)
}
