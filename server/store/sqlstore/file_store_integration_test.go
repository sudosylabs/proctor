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
	actor := saveIntegrationUser(t, t.Context(), persistence, &model.User{Username: "upload-clock", Email: "upload-clock@example.edu"})
	at := storetest.DatabaseNow(t, persistence)
	entry, err := model.NewFileEntry(model.NewFileEntryID(), model.FileIndexingNone, at)
	require.NoError(t, err)
	revision, err := model.NewFileRevision(model.NewFileRevisionID(), entry.ID, model.FileAvailabilityPending, model.FileIndexingNotRequired, at)
	require.NoError(t, err)
	lease, err := model.NewUploadLease(model.NewUploadLeaseID(), revision.ID, actor.ID, at, at.Add(model.UploadLeaseMaximumLifetime))
	require.NoError(t, err)
	_, err = persistence.File().CreateUpload(t.Context(), &store.FileUploadCreation{Entry: entry, Revision: revision, Lease: lease})
	require.NoError(t, err)
	require.NoError(t, persistence.AdvanceClock(model.UploadLeaseMaximumLifetime-time.Minute))

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM upload_leases WHERE id=? FOR UPDATE`, lease.ID.String()))
	result := make(chan error, 1)
	go func() {
		_, err := persistence.File().RenewUploadLease(ctx, &store.UploadLeaseRenewal{
			ID: lease.ID, ActorID: actor.ID, ExpectedRevision: lease.Revision, BytesReceived: 1, ExpiresAt: lease.ExpiresAt.Add(time.Minute),
		})
		result <- err
	}()
	waitForBlockedQuery(t, ctx, persistence, pid, "FROM upload_leases l")
	storetest.AdvanceClockPast(t, persistence, lease.ExpiresAt)
	require.NoError(t, blocker.Commit())
	var conflict *store.ErrConflict
	require.ErrorAs(t, <-result, &conflict)
	require.Equal(t, "not_renewable", conflict.Constraint)
}
