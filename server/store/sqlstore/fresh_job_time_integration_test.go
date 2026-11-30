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
	"crypto/sha256"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestResultReleaseBatchCompletionRechecksTimeAfterOutcomeLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	user := saveIntegrationUser(t, ctx, persistence, &model.User{Username: "result-clock", Email: "result-clock@example.edu"})
	command := &store.CommandIdempotency{
		UserID: user.ID, Operation: store.ExamResultReleaseBatchOperation,
		KeyDigest: sha256.Sum256([]byte("result-clock")), Fingerprint: sha256.Sum256([]byte("result-clock-input")),
		Retention: time.Hour, Wait: 8 * time.Second,
	}
	start := &store.ExamResultReleaseBatchStart{
		ExamID: model.NewExamID(), SittingID: model.NewExamSittingID(), AllFinalized: true,
		Audit: &model.AuditEvent{
			ActorID: user.ID, Action: string(model.ActionExamManage), Status: model.AuditStatusAttempt,
			Resource:  model.Resource{Type: model.ResourceInstitution, ID: model.NewID()},
			ScopeType: model.RoleScopeInstitution, ScopeID: model.NewID(), NodeID: "result-clock",
		},
	}
	claim, err := persistence.ExamIntegrityReview().ClaimResultReleaseBatch(ctx, start, command)
	require.NoError(t, err)
	require.Empty(t, claim.SubmissionIDs)

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var locked struct {
		PID int       `db:"pid"`
		End time.Time `db:"deadline"`
	}
	require.NoError(t, blocker.Get(ctx, &locked, `SELECT pg_backend_pid() AS pid,
		(outcome->>'claim_until')::timestamptz AS deadline
		FROM command_outcomes WHERE user_id = ? AND operation = ? AND key_digest = ? FOR UPDATE`,
		user.ID.String(), command.Operation, command.KeyDigest[:]))
	result := make(chan error, 1)
	go func() {
		result <- persistence.ExamIntegrityReview().CompleteResultReleaseBatch(ctx, &store.ExamResultReleaseBatchCompletion{Token: claim.Token}, command)
	}()
	waitForBlockedMailQuery(t, ctx, persistence, locked.PID, "FROM command_outcomes")
	storetest.AdvanceClockPast(t, persistence, locked.End)
	require.NoError(t, blocker.Commit())
	var expired *store.ErrIdempotencyInProgress
	require.ErrorAs(t, <-result, &expired)
}
