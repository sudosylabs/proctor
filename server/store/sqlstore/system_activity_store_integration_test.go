//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestSystemActivityCountsSittings(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	ctx := t.Context()
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, ctx, db)

	for _, test := range []struct {
		state string
		want  int64
	}{
		{"scheduled", 0}, {"open", 1}, {"paused", 1},
		{"closing", 1}, {"closed", 0}, {"canceled", 0},
	} {
		_, err := db.GetMaster().Exec(ctx, `
			UPDATE exam_sittings SET state = ?,
				opened_at = CASE WHEN ? IN ('open','paused','closing','closed') THEN updated_at END,
				paused_at = CASE WHEN ? = 'paused' THEN updated_at END,
				closing_at = CASE WHEN ? IN ('closing','closed') THEN updated_at END,
				closed_at = CASE WHEN ? = 'closed' THEN updated_at END,
				canceled_at = CASE WHEN ? = 'canceled' THEN updated_at END,
				reason_code = CASE WHEN ? IN ('closing','closed') THEN 'manager_closed'
					WHEN ? = 'canceled' THEN 'manager_canceled' END
			WHERE id = (SELECT exam_sitting_id FROM exam_attempts WHERE id = ?)`,
			test.state, test.state, test.state, test.state, test.state, test.state,
			test.state, test.state, lease.AttemptID)
		require.NoError(t, err, test.state)
		counts, err := db.SystemActivity().Read(ctx)
		require.NoError(t, err)
		require.Equal(t, test.want, counts.OpenSittings, test.state)
	}
}

func TestSystemActivityCountsAttempts(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	ctx := t.Context()
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, ctx, db)

	for _, test := range []struct {
		state string
		want  int64
	}{
		{"ready", 0}, {"active", 1}, {"suspended", 1}, {"submitted", 0},
	} {
		_, err := db.GetMaster().Exec(ctx, `UPDATE exam_attempts SET state = ?,
			submitted_at = CASE WHEN ? = 'submitted' THEN updated_at END WHERE id = ?`,
			test.state, test.state, lease.AttemptID)
		require.NoError(t, err, test.state)
		counts, err := db.SystemActivity().Read(ctx)
		require.NoError(t, err)
		require.Equal(t, test.want, counts.ActiveAttempts, test.state)
	}
}

func TestSystemActivityCountsUnfinishedOrLeasedEnvironments(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	ctx := t.Context()
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, ctx, db)
	assertCount := func(want int64) {
		t.Helper()
		counts, err := db.SystemActivity().Read(ctx)
		require.NoError(t, err)
		require.Equal(t, want, counts.LiveEnvironments)
	}
	assertCount(1) // Unfinished and leased still counts once.
	_, err := db.GetMaster().Exec(ctx, `UPDATE exam_attempt_environments
		SET desired = 'ended', state = 'ended' WHERE exam_attempt_id = ?`, lease.AttemptID)
	require.NoError(t, err)
	assertCount(1) // Finished but the lease is still live.
	require.NoError(t, db.AdvanceClock(2*time.Minute))
	assertCount(0) // An expired lease cannot keep a finished environment live.
	_, err = db.GetMaster().Exec(ctx, `UPDATE exam_attempt_environments
		SET state = 'frozen' WHERE exam_attempt_id = ?`, lease.AttemptID)
	require.NoError(t, err)
	require.NoError(t, db.AttemptRuntimeLease().Release(ctx, &store.AttemptRuntimeLeaseRelease{Lease: lease}))
	assertCount(1) // Unfinished cleanup counts even after the lease is gone.
}
