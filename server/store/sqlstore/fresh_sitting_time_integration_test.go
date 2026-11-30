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
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestSittingScheduleRechecksTimeAfterClassLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestSittingScheduleRechecksTimeAfterClassLock(t, persistence, func(sitting *model.ExamSitting, schedule func() error) error {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		blocker, err := persistence.GetMaster().Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = blocker.Rollback() }()
		var pid int
		require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM classes WHERE id=? FOR UPDATE`, sitting.ClassID.String()))
		result := make(chan error, 1)
		go func() { result <- schedule() }()
		waitForBlockedMailQuery(t, ctx, persistence, pid, "FROM classes c")
		storetest.AdvanceClockPast(t, persistence, sitting.ScheduledStartAt)
		require.NoError(t, blocker.Commit())
		return <-result
	})
}
