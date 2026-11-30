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
	"fmt"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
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

func TestLockOrderRenewalAgainstSessionRevocation(t *testing.T) {
	t.Parallel()
	testLockOrderAgainstSessionRevocation(t, func(ctx context.Context, db *SQLStore, tx *sqlxTxWrapper,
		connect *store.ExamAttemptConnect, proof store.CandidateAttemptProof,
	) error {
		_, err := (&SQLExamAttemptParticipationStore{db}).changeParticipationControlInTx(ctx, tx,
			&store.ExamAttemptParticipationRenewal{CandidateAttemptProof: proof, Sequence: 1,
				DesktopCompatibilityPolicyRevision: connect.DesktopCompatibilityPolicyRevision}, true)
		var conflict *store.ErrConflict
		if errors.As(err, &conflict) && conflict.Constraint == "attempt_participation_credential" {
			return nil
		}
		return fmt.Errorf("expected renewal to reject the revoked Session: %w", err)
	})
}

func TestLockOrderDeliveryOwnerAgainstSessionRevocation(t *testing.T) {
	t.Parallel()
	testLockOrderAgainstSessionRevocation(t, func(ctx context.Context, _ *SQLStore, tx *sqlxTxWrapper,
		_ *store.ExamAttemptConnect, proof store.CandidateAttemptProof,
	) error {
		err := lockCandidateDeliveryOwner(ctx, tx, proof, "native_delivery", proof.AttemptID.String())
		if store.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("expected delivery ownership to reject the revoked Session: %w", err)
	})
}

func testLockOrderAgainstSessionRevocation(t *testing.T, candidateAccess func(
	context.Context, *SQLStore, *sqlxTxWrapper, *store.ExamAttemptConnect, store.CandidateAttemptProof,
) error) {
	t.Helper()
	ctx, db := openLockOrderTest(t)
	input, command := storetest.PrepareLockOrderConnect(t, ctx, db)
	connected, err := db.ExamAttemptParticipation().Connect(ctx, input, command)
	require.NoError(t, err)
	proof := store.CandidateAttemptProof{
		AttemptID: connected.Attempt.ID, ParticipationID: connected.Participation.ID,
		Generation: connected.Participation.Generation, ConnectionID: connected.Connection.ID,
		CandidateUserID: input.CandidateUserID, SessionID: input.SessionID,
		DesktopRegistrationID: input.DesktopRegistrationID, DPoPKeyThumbprint: input.DPoPKeyThumbprint,
		ContinuityCredentialHash: input.ContinuityCredentialHash,
	}

	revocation, revocationPID := beginLockOrderTx(t, ctx, db)
	candidate, candidatePID := beginLockOrderTx(t, ctx, db)
	_, err = revocation.Exec(ctx, `SELECT id FROM sessions WHERE id = ? FOR UPDATE`, input.SessionID.String())
	require.NoError(t, err)
	access := runLockOrderTx(candidate, func() error { return candidateAccess(ctx, db, candidate, input, proof) })
	waitForLockOrderBlock(t, ctx, db, candidatePID, revocationPID, access)
	revoked := runLockOrderTx(revocation, func() error {
		_, fenced, revokeErr := revokeOneUserSessionAt(ctx, revocation, input.SessionID.String(), input.CandidateUserID.String(), model.NowUTC(), model.SessionRevocationUserSession)
		if revokeErr == nil && (len(fenced) != 1 || fenced[0].AttemptID != connected.Attempt.ID) {
			return fmt.Errorf("revocation fenced %v, want attempt %s", fenced, connected.Attempt.ID)
		}
		return revokeErr
	})
	requireLockOrderResults(t, ctx, revoked, access)
}

func TestLockOrderRefreshAgainstBulkRevocation(t *testing.T) {
	t.Parallel()
	ctx, db := openLockOrderTest(t)
	input, _ := storetest.PrepareLockOrderConnect(t, ctx, db)
	var refreshHash string
	require.NoError(t, db.GetMaster().Get(ctx, &refreshHash, `SELECT token_hash FROM session_credentials
		WHERE session_id = ? AND kind = 'refresh'`, input.SessionID.String()))

	revocation, revocationPID := beginLockOrderTx(t, ctx, db)
	refresh, refreshPID := beginLockOrderTx(t, ctx, db)
	_, err := revocation.Exec(ctx, `SELECT id FROM sessions WHERE id = ? FOR UPDATE`, input.SessionID.String())
	require.NoError(t, err)
	rotated := runLockOrderTx(refresh, func() error {
		now := model.NowUTC()
		access := &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken()), ExpiresAt: now.Add(time.Minute)}
		replacement := &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken()), ExpiresAt: now.Add(time.Hour)}
		_, rotateErr := rotateRefreshCredential(ctx, refresh, refreshHash, access, replacement, now, now.Add(time.Hour), false)
		var conflict *store.ErrConflict
		if errors.As(rotateErr, &conflict) && conflict.Constraint == "session_credentials_inactive" {
			return nil
		}
		return fmt.Errorf("expected refresh to reject the revoked Session: %w", rotateErr)
	})
	waitForLockOrderBlock(t, ctx, db, refreshPID, revocationPID, rotated)
	revoked := runLockOrderTx(revocation, func() error {
		return revokeLocalPolicySessions(ctx, revocation)
	})
	requireLockOrderResults(t, ctx, revoked, rotated)
}

func TestLockOrderSittingMailTerminalizationAgainstBundleRekey(t *testing.T) {
	t.Parallel()
	ctx, db := openLockOrderTest(t)
	fixture := storetest.PrepareExamSittingMailRecoveryFixture(t, db)
	occurrenceID := fixture.ExpiredOccurrence

	var oldKey string
	require.NoError(t, db.GetMaster().Get(ctx, &oldKey, `SELECT payload_key_id FROM mail_fanout_bundles WHERE id = ?`, occurrenceID.String()))
	const newKey = "22222222222222222222222222222222"
	var oldReferences int64
	require.NoError(t, db.GetMaster().Get(ctx, &oldReferences, `SELECT active_references FROM mail_payload_keys WHERE key_id = ?`, oldKey))
	require.GreaterOrEqual(t, oldReferences, int64(2), "another bundle must keep the retiring key in use")

	rekey, rekeyPID := beginLockOrderTx(t, ctx, db)
	_, err := rekey.Exec(ctx, `SELECT id FROM mail_fanout_bundles WHERE id = ? FOR UPDATE`, occurrenceID.String())
	require.NoError(t, err)

	maintenance, maintenancePID := beginLockOrderTx(t, ctx, db)
	// MaintainMailExpansions owns the fan-out row before terminalizing it.
	_, err = maintenance.Exec(ctx, `SELECT occurrence_id FROM exam_sitting_mail_fanouts WHERE occurrence_id = ? FOR UPDATE`, occurrenceID.String())
	require.NoError(t, err)
	at, err := databaseWallTime(ctx, maintenance)
	require.NoError(t, err)
	terminalized := runLockOrderTx(maintenance, func() error {
		_, terminalErr := terminalizeSittingMailExpansion(ctx, maintenance, occurrenceID, at.Add(-time.Minute), at)
		return terminalErr
	})
	waitForLockOrderBlock(t, ctx, db, maintenancePID, rekeyPID, terminalized)

	// Apply the same bundle and reference changes as ReplaceRekeyTarget in
	// the transaction whose bundle lock blocked maintenance.
	rekeyed := runLockOrderTx(rekey, func() error {
		if _, execErr := rekey.Exec(ctx, `UPDATE mail_fanout_bundles
			SET payload_key_id = ?, encrypted_payload = jsonb_set(encrypted_payload, '{key_id}', to_jsonb(?::text))
			WHERE id = ?`, newKey, newKey, occurrenceID.String()); execErr != nil {
			return execErr
		}
		if dropErr := decrementMailPayloadKeyReference(ctx, rekey, oldKey); dropErr != nil {
			return dropErr
		}
		return incrementMailPayloadKeyReference(ctx, rekey, newKey)
	})
	requireLockOrderResults(t, ctx, rekeyed, terminalized)

	var after struct {
		Old int64 `db:"old_references"`
		New int64 `db:"new_references"`
	}
	require.NoError(t, db.GetMaster().Get(ctx, &after, `SELECT
		COALESCE(SUM(active_references) FILTER (WHERE key_id = ?), 0) AS old_references,
		COALESCE(SUM(active_references) FILTER (WHERE key_id = ?), 0) AS new_references
		FROM mail_payload_keys`, oldKey, newKey))
	require.Equal(t, oldReferences-1, after.Old, "terminalization changed the retiring key after rekey")
	require.Zero(t, after.New, "terminalization kept a reference to the rotated bundle")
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
