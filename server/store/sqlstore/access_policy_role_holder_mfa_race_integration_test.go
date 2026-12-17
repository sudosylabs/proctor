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

	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestRoleHolderMFAIssuanceSerializesWithPolicyChange(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t).runOnce()
	resetPristineTestStore(t, persistence)
	storetest.TestRoleHolderMFAIssuanceSerialization(t, persistence, func(t *testing.T, ctx context.Context, issue func() error) error {
		t.Helper()
		// The controller stands in for a policy replacement between its
		// write of the rule and its commit.
		controller, err := persistence.GetMaster().DB().Conn(ctx)
		if err != nil {
			return err
		}
		defer controller.Close()
		var controllerPID int
		if err = controller.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&controllerPID); err != nil {
			return err
		}
		if _, err = controller.ExecContext(ctx, `BEGIN`); err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = controller.ExecContext(context.Background(), `ROLLBACK`)
			}
		}()
		if _, err = controller.ExecContext(ctx, `UPDATE access_policies SET role_holder_mfa_required = true WHERE singleton = 1`); err != nil {
			return err
		}

		issued := make(chan error, 1)
		go func() { issued <- issue() }()
		_ = waitForBlockedQuery(t, ctx, persistence, controllerPID, "access_policies")
		if _, err = controller.ExecContext(ctx, `COMMIT`); err != nil {
			return err
		}
		committed = true
		return <-issued
	})
}
