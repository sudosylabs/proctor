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
)

func TestMFAResetWaitsForEmailVerification(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	fixture := mfaRecoveryFixture(t, ctx)
	persistence, user := fixture.persistence, fixture.target
	input := fixture.resetInput(t, ctx)

	verification, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = verification.Rollback() }()
	require.NoError(t, lockUserTokenPurpose(ctx, verification, user.ID.String(), model.UserTokenEmailVerification))
	var verifierPID int
	require.NoError(t, verification.Get(ctx, &verifierPID, "SELECT pg_backend_pid()"))

	reset := make(chan error, 1)
	go func() {
		_, resetErr := persistence.MFA().Reset(ctx, input)
		reset <- resetErr
	}()

	require.Eventually(t, func() bool {
		var blocked bool
		queryErr := persistence.GetMaster().Get(ctx, &blocked, `SELECT EXISTS (
            SELECT 1 FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))
        )`, verifierPID)
		return queryErr == nil && blocked
	}, time.Second, 5*time.Millisecond, "reset overtook the unfinished email verification")
	// The verifier can still take the user row needed to mark the address
	// verified while the reset is waiting to retire the token.
	_, err = verification.Exec(ctx, `UPDATE users SET email_verified = true WHERE id = ?`, user.ID.String())
	require.NoError(t, err)
	require.NoError(t, verification.Commit())
	require.NoError(t, <-reset)
	current, err := persistence.User().Get(ctx, user.ID)
	require.NoError(t, err)
	require.True(t, current.EmailVerified)
}
