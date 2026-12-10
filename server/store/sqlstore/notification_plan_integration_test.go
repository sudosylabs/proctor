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
	"encoding/json"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// The inbox and its state read through the inbox index, so a reader with a
// month of dismissed rows reads no more than a full inbox.
func TestNotificationInboxReadsAreBoundedByTheCap(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	reader := saveNotificationPlanUser(t, persistence)
	others := make([]model.UserID, 50)
	for i := range others {
		others[i] = saveNotificationPlanUser(t, persistence)
	}

	// The reader holds a full inbox and a month of dismissed rows; the
	// others hold the rest of the table. Like every user, the others keep
	// at most a full inbox, so most of their rows are dismissed too and the
	// planner sees the inbox index as the narrow read it is. Each row has
	// its own notification, so no row shares a join with another.
	var users, ids, groups []string
	var at []time.Time
	var dismissedAt []*time.Time
	base := model.NowUTC().Add(-24 * time.Hour)
	add := func(user model.UserID, gone bool) {
		id := model.NewNotificationID().String()
		when := base.Add(time.Duration(len(ids)) * time.Millisecond)
		users, ids, groups, at = append(users, user.String()), append(ids, id), append(groups, "plan:"+id), append(at, when)
		if gone {
			dismissedAt = append(dismissedAt, &when)
		} else {
			dismissedAt = append(dismissedAt, nil)
		}
	}
	for range model.NotificationInboxMaximum {
		add(reader, false)
	}
	for range 5000 {
		add(reader, true)
	}
	for _, other := range others {
		for i := range 4000 {
			add(other, i >= model.NotificationInboxMaximum)
		}
	}
	// Chunks keep each statement inside the test store's statement timeout.
	const chunk = 10000
	for start := 0; start < len(ids); start += chunk {
		end := min(len(ids), start+chunk)
		_, err := persistence.GetMaster().Exec(ctx, `INSERT INTO notifications (id, kind, group_key, subject_id, params, created_at, updated_at)
			SELECT id, 'job.failed', group_key, 'subject', '{}', at, at FROM unnest(?::text[], ?::text[], ?::timestamptz[]) AS t(id, group_key, at)`,
			pq.Array(ids[start:end]), pq.Array(groups[start:end]), pq.Array(at[start:end]))
		require.NoError(t, err)
		_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO notification_recipients (user_id, notification_id, change_seq, dismissed_at)
			SELECT user_id, id, nextval('notification_changes'), dismissed_at
			FROM unnest(?::text[], ?::text[], ?::timestamptz[]) AS t(user_id, id, dismissed_at)`,
			pq.Array(users[start:end]), pq.Array(ids[start:end]), pq.Array(dismissedAt[start:end]))
		require.NoError(t, err)
	}
	_, err := persistence.GetMaster().Exec(ctx, `ANALYZE notifications`)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `ANALYZE notification_recipients`)
	require.NoError(t, err)

	query, args := notificationInboxQuery(store.NotificationInboxQuery{UserID: reader, Limit: 50})
	requireNotificationPlanBound(t, persistence, query, args)
	requireNotificationPlanBound(t, persistence, `SELECT COUNT(*) FROM notification_recipients r
		JOIN notifications n ON n.id = r.notification_id
		WHERE r.user_id = ? AND r.dismissed_at IS NULL AND r.read_at IS NULL AND n.resolved_at IS NULL`,
		[]any{reader.String()})

	page, err := persistence.Notification().ListInbox(ctx, store.NotificationInboxQuery{UserID: reader, Limit: 50})
	require.NoError(t, err)
	require.Len(t, page.Items, 50)
	require.Equal(t, model.NotificationInboxMaximum, page.Unread)
}

func requireNotificationPlanBound(t *testing.T, persistence *SQLStore, query string, args []any) {
	t.Helper()
	var encoded []byte
	require.NoError(t, persistence.GetMaster().Get(context.Background(), &encoded, `EXPLAIN (ANALYZE, FORMAT JSON) `+query, args...))
	var documents []examCatalogPlanDocument
	require.NoError(t, json.Unmarshal(encoded, &documents))
	require.Len(t, documents, 1)
	index, found := findExamCatalogIndex(documents[0].Plan, "notification_recipients_inbox_idx")
	require.True(t, found, "plan does not read the inbox index: %s", encoded)
	require.LessOrEqual(t, index.ActualRows+index.FilteredRows, float64(model.NotificationInboxMaximum),
		"read more than a full inbox: %s", encoded)
}

func saveNotificationPlanUser(t *testing.T, persistence *SQLStore) model.UserID {
	t.Helper()
	name := "plan-" + model.NewID()[:12]
	return saveIntegrationUser(t, context.Background(), persistence,
		&model.User{Username: name, Email: name + "@example.edu", DisplayName: "Reader"}).ID
}
