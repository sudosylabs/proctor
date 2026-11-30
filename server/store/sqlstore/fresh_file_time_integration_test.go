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

func TestUploadRenewalRechecksTimeAfterLeaseLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	at := storetest.DatabaseNow(t, persistence)
	end := at.Add(time.Minute)
	entry, revision, lease, actor := model.NewFileEntryID(), model.NewFileRevisionID(), model.NewUploadLeaseID(), model.NewUserID()
	_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "seed upload lease", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO file_entries (id,created_at,updated_at,revision,indexing_policy,purpose)
            VALUES (?,?,?,1,'none','exam_resource')`, entry.String(), at, at); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO file_revisions (id,file_entry_id,created_at,availability,indexing_state)
            VALUES (?,?,?,'pending','not_required')`, revision.String(), entry.String(), at); err != nil {
			return struct{}{}, err
		}
		_, err := tx.Exec(ctx, `INSERT INTO upload_leases (id,file_revision_id,created_by_user_id,created_at,updated_at,expires_at,revision,bytes_received)
            VALUES (?,?,?,?,?,?,1,0)`, lease.String(), revision.String(), actor.String(), at, at, end)
		return struct{}{}, err
	})
	require.NoError(t, err)

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM upload_leases WHERE id=? FOR UPDATE`, lease.String()))
	result := make(chan error, 1)
	go func() {
		_, err := persistence.File().RenewUploadLease(ctx, &store.UploadLeaseRenewal{ID: lease, ActorID: actor, ExpectedRevision: 1, BytesReceived: 1, ExpiresAt: end.Add(time.Minute)})
		result <- err
	}()
	waitForBlockedMailQuery(t, ctx, persistence, pid, "FROM upload_leases l")
	storetest.AdvanceClockPast(t, persistence, end)
	require.NoError(t, blocker.Commit())
	var conflict *store.ErrConflict
	require.ErrorAs(t, <-result, &conflict)
	require.Equal(t, "not_renewable", conflict.Constraint)
}
