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

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestNotificationStateRechecks(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestNotificationStateRechecks)
}

type publishAfterInboxRead struct {
	sqlxExecutor
	publish func()
}

func (q publishAfterInboxRead) Select(ctx context.Context, rows any, query string, args ...any) error {
	if err := q.sqlxExecutor.Select(ctx, rows, query, args...); err != nil {
		return err
	}
	q.publish()
	return nil
}

func TestInboxSnapshotDoesNotSkipConcurrentPublication(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	reader := saveNotificationPlanUser(t, db)
	inbox := db.Notification()
	publish := func(group string) *store.NotificationChange {
		change, err := inbox.Publish(ctx, &store.NotificationPublication{Notification: model.Notification{
			ID: model.NewNotificationID(), Kind: model.NotificationJobFailed, GroupKey: group, SubjectID: "job",
		}, Recipients: []model.UserID{reader}})
		require.NoError(t, err)
		return change
	}
	first := publish("first")
	tx, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var later *store.NotificationChange
	page, err := readInboxSnapshot(ctx, publishAfterInboxRead{tx, func() { later = publish("later") }},
		store.NotificationInboxQuery{UserID: reader, Limit: 20})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.Len(t, page.Items, 1)
	require.Equal(t, 1, page.Unread)
	require.Equal(t, first.Changed[0].SyncCursor, page.SyncCursor)
	changes, err := inbox.ListChanges(ctx, store.NotificationChangesQuery{UserID: reader, After: page.SyncCursor, Limit: 20})
	require.NoError(t, err)
	require.Len(t, changes.Items, 1)
	require.Equal(t, later.NotificationID, changes.Items[0].Notification.ID)
	state, err := inbox.MarkAllRead(ctx, reader, page.SyncCursor)
	require.NoError(t, err)
	require.Equal(t, 1, state.Unread)
}
