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

func TestRuntimeRenewalRechecksTimeAfterLeaseLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, t.Context(), persistence)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM attempt_runtime_leases WHERE exam_attempt_id=? FOR UPDATE`, lease.AttemptID.String()))
	result := make(chan error, 1)
	go func() {
		_, err := persistence.AttemptRuntimeLease().Renew(ctx, &store.AttemptRuntimeLeaseRenewal{Lease: lease, Lifetime: time.Minute})
		result <- err
	}()

	waitForBlockedQuery(t, ctx, persistence, pid, "attempt_runtime_leases")
	storetest.AdvanceClockPast(t, persistence, lease.ExpiresAt)
	require.NoError(t, blocker.Commit())
	require.ErrorIs(t, <-result, store.ErrAttemptRuntimeLeaseLost)
}
