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

	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

// A lease is its holder's until another node takes it: running out alone
// doesn't end it.
func TestRuntimeRenewalKeepsAnExpiredLeaseNobodyTook(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, t.Context(), persistence)

	storetest.AdvanceClockPast(t, persistence, lease.ExpiresAt)
	renewed, err := persistence.AttemptRuntimeLease().Renew(t.Context(), &store.AttemptRuntimeLeaseRenewal{Lease: lease, Lifetime: time.Minute})
	require.NoError(t, err)
	require.Equal(t, lease.Fence, renewed.Fence)
	require.True(t, renewed.ExpiresAt.After(storetest.DatabaseNow(t, persistence)), "the renewal did not extend the lease")
}

func TestRuntimeRenewalFailsAfterATakeover(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, t.Context(), persistence)

	storetest.AdvanceClockPast(t, persistence, lease.ExpiresAt)
	taken, err := persistence.AttemptRuntimeLease().Claim(t.Context(), &store.AttemptRuntimeLeaseClaim{
		AttemptID: lease.AttemptID, NodeID: "takeover-node", Lifetime: time.Minute,
	})
	require.NoError(t, err)
	require.NotNil(t, taken, "the expired lease was not taken over")
	_, err = persistence.AttemptRuntimeLease().Renew(t.Context(), &store.AttemptRuntimeLeaseRenewal{Lease: lease, Lifetime: time.Minute})
	require.ErrorIs(t, err, store.ErrAttemptRuntimeLeaseLost)
}

// A renewal that waits on the lease row while another node takes it over
// rechecks the fence once the takeover commits.
func TestRuntimeRenewalWaitingOnATakeoverFails(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, t.Context(), persistence)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()

	takeover, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = takeover.Rollback() }()
	var pid int
	require.NoError(t, takeover.Get(ctx, &pid, `SELECT pg_backend_pid() FROM attempt_runtime_leases WHERE exam_attempt_id=? FOR UPDATE`, lease.AttemptID.String()))
	result := make(chan error, 1)
	go func() {
		_, err := persistence.AttemptRuntimeLease().Renew(ctx, &store.AttemptRuntimeLeaseRenewal{Lease: lease, Lifetime: time.Minute})
		result <- err
	}()

	waitForBlockedQuery(t, ctx, persistence, pid, "attempt_runtime_leases")
	_, err = takeover.Exec(ctx, `UPDATE attempt_runtime_leases
		SET node_id = 'takeover-node', fence = nextval('attempt_runtime_fences')
		WHERE exam_attempt_id = ?`, lease.AttemptID.String())
	require.NoError(t, err)
	require.NoError(t, takeover.Commit())
	require.ErrorIs(t, <-result, store.ErrAttemptRuntimeLeaseLost)
}
