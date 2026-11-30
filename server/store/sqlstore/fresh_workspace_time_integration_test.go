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

func TestWorkspaceOwnerRechecksTimeAfterEnvironmentLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	now := storetest.DatabaseNow(t, persistence)
	expiresAt := now.Add(time.Minute)
	access := store.ExamAttemptWorkspaceEnvironmentAccess{AttemptID: model.NewExamAttemptID(), Incarnation: 1, Fence: 1}
	sitting := model.NewExamSittingID()
	// External references are immaterial to the Attempt, lease and environment fences.
	_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "seed Workspace owner", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO exam_attempts (id,exam_id,exam_sitting_id,candidate_user_id,admission_revision_id,
            attempt_configuration_canonical,attempt_configuration_digest,initial_desktop_release,initial_desktop_build_id,
            initial_desktop_platform,initial_desktop_architecture,state,created_at,updated_at)
            VALUES (?,?,?,?,?,?::bytea,?,'1.0.0','fixture','linux','x64','active',?,?)`, access.AttemptID.String(), model.NewExamID().String(),
			sitting.String(), model.NewUserID().String(), model.NewExamRevisionID().String(), "{}", model.SHA256Fingerprint([]byte("{}")), now, now); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO attempt_runtime_leases (exam_attempt_id,node_id,fence,acquired_at,renewed_at,expires_at)
            VALUES (?,'owner',1,?,?,?)`, access.AttemptID.String(), now, now, expiresAt); err != nil {
			return struct{}{}, err
		}
		_, err := tx.Exec(ctx, `INSERT INTO exam_attempt_environments (exam_attempt_id,exam_sitting_id,environment_profile_id,
            image,cpu_millis,memory_bytes,disk_bytes,network,idle_window_seconds,terminals,record_input,preview_policy,desired,state,
            generation,incarnation,control_fence,projection_cursor,observation_cursor,process_cursor,projected_versions,evidence_sequence,revision,created_at,updated_at)
            VALUES (?,?,?,'fixture',1,1,1,'none',1,1,false,'{}','running','pending',1,1,0,0,0,0,'{}',0,1,?,?)`,
			access.AttemptID.String(), sitting.String(), model.NewEnvironmentProfileID().String(), now, now)
		return struct{}{}, err
	})
	require.NoError(t, err)

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM exam_attempt_environments WHERE exam_attempt_id=? FOR UPDATE`, access.AttemptID.String()))
	result := make(chan error, 1)
	go func() {
		_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "check Workspace owner", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			return struct{}{}, lockAttemptEnvironmentReadGuard(ctx, tx, access)
		})
		result <- err
	}()
	waitForBlockedMailQuery(t, ctx, persistence, pid, "JOIN exam_attempt_environments")
	storetest.AdvanceClockPast(t, persistence, expiresAt)
	require.NoError(t, blocker.Commit())
	var conflict *store.ErrConflict
	require.ErrorAs(t, <-result, &conflict)
	require.Equal(t, "attempt_environment_owner", conflict.Constraint)
}
