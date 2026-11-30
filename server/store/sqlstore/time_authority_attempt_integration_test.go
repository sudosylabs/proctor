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

	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
)

// TestTimeAuthorityAttemptWorkspaceCleanupClaimFollowsLaterModification claims
// a reclaimable Attempt Workspace object whose modification time is after the
// claiming statement's PostgreSQL time, as when a cleanup release commits after
// the claim statement began. The lifecycle CHECK requires claimed_at to equal
// updated_at, so the claim must record the same raised instant.
func TestTimeAuthorityAttemptWorkspaceCleanupClaimFollowsLaterModification(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	objectID := model.NewAttemptWorkspaceObjectID()
	storetest.AdvanceClock(t, persistence, time.Second)
	now := storetest.DatabaseNow(t, persistence)
	// The object is the only row under test; replica role skips the
	// Workspace and Starter foreign keys while every CHECK still applies.
	_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "insert leading Attempt Workspace object fixture",
		func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
				return struct{}{}, err
			}
			_, err := tx.Exec(ctx, `INSERT INTO exam_attempt_workspace_objects
				(id,workspace_id,admission_revision_id,storage_origin,state,created_at,updated_at,reclaim_after)
				VALUES (?,?,?,'attempt','reclaimable',?,?,?)`,
				objectID.String(), model.NewExamAttemptWorkspaceID().String(), model.NewExamRevisionID().String(),
				now.Add(time.Minute), now.Add(time.Minute), now.Add(-time.Second))
			return struct{}{}, err
		})
	require.NoError(t, err)

	claimed, err := NewSQLExamAttemptWorkspaceStore(persistence).ClaimObjectsForCleanup(ctx, &store.AttemptWorkspaceCleanupClaim{Limit: 10, ClaimToken: "time-authority-claim"})
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.Equal(t, objectID, claimed[0].ID)
	require.Equal(t, model.AttemptWorkspaceObjectClaimed, claimed[0].State)
	require.True(t, claimed[0].ClaimedAt.Valid)
	require.True(t, claimed[0].ClaimedAt.Time.Equal(claimed[0].UpdatedAt))
	require.False(t, claimed[0].UpdatedAt.Before(claimed[0].CreatedAt))
	var row attemptWorkspaceObjectRow
	err = persistence.GetMaster().Get(ctx, &row, attemptWorkspaceObjectSelect+` WHERE id=?`, objectID.String())
	require.NoError(t, err)
	stored, err := row.model()
	require.NoError(t, err)
	require.True(t, stored.ClaimedAt.Time.Equal(claimed[0].ClaimedAt.Time), "stored")
	require.True(t, stored.UpdatedAt.Equal(claimed[0].UpdatedAt), "stored")
	require.Equal(t, claimed[0].ClaimToken, stored.ClaimToken, "stored")
}
