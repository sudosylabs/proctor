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

func TestAttemptEnvironmentStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAttemptEnvironmentStore)
}

func TestAutomaticSealRecordsGapBeforeClosingFact(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	id := storetest.SealBeforeClosingFact(t, db)
	var canonical []byte
	require.NoError(t, db.GetMaster().Get(t.Context(), &canonical,
		`SELECT canonical FROM exam_attempt_evidence WHERE exam_attempt_id = ? AND kind = 'execution.gap'`, id.String()))
	gap, err := model.DecodeAttemptEvidence(canonical)
	require.NoError(t, err)
	require.JSONEq(t, `{"gap":"settle_incomplete","settle":1}`, string(gap.Detail))
}

func TestWorkspaceOwnerRechecksTimeAfterEnvironmentLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	lease, access := storetest.NewAttemptEnvironmentOwnerFixture(t, t.Context(), persistence)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM exam_attempt_environments WHERE exam_attempt_id=? FOR UPDATE`, access.AttemptID.String()))
	result := make(chan error, 1)
	go func() {
		_, err := persistence.ExamAttemptWorkspace().List(ctx, store.CandidateWorkspaceListOptions{
			Access: access, ExpectedCursor: -1, Limit: 10,
		})
		result <- err
	}()
	waitForBlockedQuery(t, ctx, persistence, pid, "JOIN exam_attempt_environments")
	storetest.AdvanceClockPast(t, persistence, lease.ExpiresAt)
	require.NoError(t, blocker.Commit())
	var conflict *store.ErrConflict
	require.ErrorAs(t, <-result, &conflict)
	require.Equal(t, "attempt_environment_owner", conflict.Constraint)
}

func TestDisabledExecutionAdmission(t *testing.T) {
	db := openTestStore(t)
	resetTestStore(t, db)
	_, err := db.Settings().Seed(t.Context(), newSettingsSeed(t))
	require.NoError(t, err)
	storetest.TestDisabledExecutionAdmission(t, db)
}
