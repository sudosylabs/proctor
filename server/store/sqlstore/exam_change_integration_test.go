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

func TestExamChangesSeeAManagerRemovedWhileTheyWaited(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestExamChangesSeeAManagerRemovedWhileTheyWaited(t, persistence, managerRemovedMeanwhile(persistence))
}

func TestExamSupervisionSeesAManagerRemovedWhileTheyWaited(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, func(t *testing.T, ss store.Store) {
		persistence, ok := ss.(*SQLStore)
		require.True(t, ok)
		storetest.TestExamSupervisionSeesAManagerRemovedWhileTheyWaited(t, ss, managerRemovedMeanwhile(persistence))
	})
}

// managerRemovedMeanwhile removes a manager in a transaction that commits only
// once the change waits for the exam, and restores them afterwards.
func managerRemovedMeanwhile(persistence *SQLStore) storetest.ExamAuthoritySQLProbe {
	database := persistence.GetMaster().DB()
	return func(t *testing.T, examID model.ExamID, userID model.UserID, change func() error) error {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		removal, err := database.BeginTxx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = removal.Rollback() }()
		var pid int
		require.NoError(t, removal.GetContext(ctx, &pid, `SELECT pg_backend_pid()`))
		removal.MustExecContext(ctx, `UPDATE exams SET revision = revision WHERE id = $1`, examID.String())
		var manager []byte
		require.NoError(t, removal.GetContext(ctx, &manager, `DELETE FROM exam_managers AS m
				WHERE m.exam_id = $1 AND m.user_id = $2
				RETURNING to_jsonb(m)`, examID.String(), userID.String()))

		changed := make(chan error, 1)
		go func() { changed <- change() }()
		waitForBlockedQuery(t, ctx, persistence, pid, "FROM exams")
		require.NoError(t, removal.Commit())
		result := <-changed
		database.MustExecContext(ctx, `INSERT INTO exam_managers
				SELECT * FROM jsonb_populate_record(NULL::exam_managers, $1)`, manager)
		return result
	}
}

// A copy reads two units' memberships and the roles held in each. Were it to
// read the source's role before the target's membership, ending that membership
// together with the role would leave each waiting for the other.
func TestExamCreationAuthority(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	database := persistence.GetMaster().DB()
	storetest.TestExamCreationAuthority(t, persistence,
		func(t *testing.T, membershipID model.AcademicUnitMemberID, userID model.UserID, commit func() error) error {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ending, err := database.BeginTxx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = ending.Rollback() }()
			var pid int
			require.NoError(t, ending.GetContext(ctx, &pid, `SELECT pg_backend_pid()`))
			ending.MustExecContext(ctx, `UPDATE academic_unit_members SET revision = revision WHERE id = $1`, membershipID.String())

			committed := make(chan error, 1)
			go func() { committed <- commit() }()
			waitForBlockedQuery(t, ctx, persistence, pid, "FROM academic_unit_members")
			_, err = ending.ExecContext(ctx, `UPDATE role_bindings SET updated_at = updated_at WHERE user_id = $1`, userID.String())
			require.NoError(t, err, "the waiting copy holds a role binding already")
			require.NoError(t, ending.Commit())
			return <-committed
		})
}

func TestSealsDoNotWaitForTheExam(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, func(t *testing.T, ss store.Store) {
		persistence, ok := ss.(*SQLStore)
		require.True(t, ok)
		storetest.TestSealsDoNotWaitForTheExam(t, ss, func(t *testing.T, examID model.ExamID, seal func() error) {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			change, err := persistence.GetMaster().DB().BeginTxx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = change.Rollback() }()
			change.MustExecContext(ctx, `SELECT id FROM exams WHERE id = $1 `+string(lockExamToChange), examID.String())
			sealed := make(chan error, 1)
			go func() { sealed <- seal() }()
			select {
			case err := <-sealed:
				require.NoError(t, err)
			case <-ctx.Done():
				require.FailNow(t, "the seal waited for the exam")
			}
		})
	})
}
