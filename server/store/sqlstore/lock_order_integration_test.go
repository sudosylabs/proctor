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
	"errors"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestLockOrderConnectAgainstBulkRevocation(t *testing.T) {
	t.Parallel()
	ctx, db := openLockOrderTest(t)
	input, _ := storetest.PrepareLockOrderConnect(t, ctx, db)
	// The policy's first match in Session ID order must be the other Session.
	const otherID = "11111111111111111111111111"
	var firstID string
	_, err := db.GetMaster().Exec(ctx, `INSERT INTO sessions (
		id, user_id, client_type, authentication_method, authentication_strength, created_at, updated_at,
		authenticated_at, last_activity_at, idle_expires_at, expires_at)
		SELECT ?, user_id, 'web', authentication_method, authentication_strength, created_at, updated_at,
			authenticated_at, last_activity_at, idle_expires_at, expires_at
		FROM sessions WHERE id = ?`, otherID, input.SessionID.String())
	require.NoError(t, err)
	require.NoError(t, db.GetMaster().Get(ctx, &firstID, `SELECT id FROM sessions WHERE user_id = ? ORDER BY id LIMIT 1`, input.CandidateUserID.String()))
	require.Equal(t, otherID, firstID)

	gate, gatePID := beginLockOrderTx(t, ctx, db)
	admission, admissionPID := beginLockOrderTx(t, ctx, db)
	revocation, revocationPID := beginLockOrderTx(t, ctx, db)
	// First admission shares these settings after it proves its own Session
	// and before it revokes the other Session. Holding them lets us pause the
	// real Connect path without adding a hook to it.
	_, err = gate.Exec(ctx, `SELECT revision FROM user_settings_documents WHERE user_id = ? FOR UPDATE`, input.CandidateUserID.String())
	require.NoError(t, err)
	admitted := runLockOrderTx(admission, func() error {
		_, connectErr := db.ExamAttemptParticipation().(*SQLExamAttemptParticipationStore).connect(ctx, admission, input)
		return connectErr
	})
	waitForLockOrderBlock(t, ctx, db, admissionPID, gatePID, admitted)
	revoked := runLockOrderTx(revocation, func() error {
		return revokeLocalPolicySessions(ctx, revocation)
	})
	waitForLockOrderBlock(t, ctx, db, revocationPID, admissionPID, revoked)
	require.NoError(t, gate.Commit())
	requireLockOrderResults(t, ctx, admitted, revoked)

	var revocationReason model.SessionRevocationReason
	require.NoError(t, db.GetMaster().Get(ctx, &revocationReason, `SELECT revocation_reason FROM sessions WHERE id = ?`, otherID))
	require.Equal(t, model.SessionRevocationAttemptSessionLock, revocationReason)
	require.NoError(t, db.GetMaster().Get(ctx, &revocationReason, `SELECT revocation_reason FROM sessions WHERE id = ?`, input.SessionID.String()))
	require.Equal(t, model.SessionRevocationAccessPolicyChanged, revocationReason)
}

func openLockOrderTest(t *testing.T) (context.Context, *SQLStore) {
	t.Helper()
	db := openTestStore(t)
	resetTestStore(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	return ctx, db
}

func beginLockOrderTx(t *testing.T, ctx context.Context, db *SQLStore) (*sqlxTxWrapper, int) {
	t.Helper()
	tx, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	var pid int
	require.NoError(t, tx.Get(ctx, &pid, `SELECT pg_backend_pid()`))
	return tx, pid
}

func runLockOrderTx(tx *sqlxTxWrapper, operation func() error) <-chan error {
	result := make(chan error, 1)
	go func() {
		defer func() { _ = tx.Rollback() }()
		err := operation()
		if err == nil {
			err = tx.Commit()
		}
		result <- err
	}()
	return result
}

func waitForLockOrderBlock(t *testing.T, ctx context.Context, db *SQLStore, waiting, holding int, result <-chan error) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		require.NoError(t, db.GetMaster().Get(ctx, &blocked, `SELECT ? = ANY(pg_blocking_pids(?))`, holding, waiting))
		if blocked {
			return
		}
		select {
		case err := <-result:
			t.Fatalf("transaction finished without waiting for its blocker: %v", err)
		case <-ctx.Done():
			t.Fatalf("wait for transaction lock: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

func requireLockOrderResults(t *testing.T, ctx context.Context, first, second <-chan error) {
	t.Helper()
	results := make([]error, 0, 2)
	for _, result := range []<-chan error{first, second} {
		select {
		case err := <-result:
			var pgErr *pq.Error
			if errors.As(err, &pgErr) {
				t.Logf("PostgreSQL SQLSTATE %s: %v", pgErr.Code, err)
			}
			results = append(results, err)
		case <-ctx.Done():
			t.Fatalf("wait for transaction result: %v", ctx.Err())
		}
	}
	require.NoError(t, errors.Join(results...))
}

func revokeLocalPolicySessions(ctx context.Context, tx *sqlxTxWrapper) error {
	_, err := revokeSessionsForDisabledAccessMethods(ctx, tx, &model.AccessPolicy{LocalLoginEnabled: true}, &model.AccessPolicy{}, model.NowUTC())
	return err
}
