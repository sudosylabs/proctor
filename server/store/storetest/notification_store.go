// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestNotificationStore verifies inbox publication, sync and retention. The
// subtests share one clock, so they run in order.
func TestNotificationStore(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()
	inbox := ss.Notification()

	publish := func(t *testing.T, group string, params map[string]string, renotify bool, recipients ...model.UserID) *store.NotificationChange {
		t.Helper()
		change, err := inbox.Publish(ctx, &store.NotificationPublication{
			Notification: model.Notification{ID: model.NewNotificationID(), Kind: model.NotificationJobFailed,
				GroupKey: group, SubjectID: "subject", Params: params},
			Recipients: recipients, Renotify: renotify,
		})
		require.NoError(t, err)
		return change
	}
	page := func(t *testing.T, user model.UserID) *store.NotificationInboxPage {
		t.Helper()
		result, err := inbox.ListInbox(ctx, store.NotificationInboxQuery{UserID: user, Limit: 50})
		require.NoError(t, err)
		return result
	}

	t.Run("RepeatsCollapseIntoTheOpenItem", func(t *testing.T) {
		reader, other := saveUser(t, ctx, ss), saveUser(t, ctx, ss)
		first := publish(t, "repeat", map[string]string{"count": "1"}, true, reader.ID)
		require.Equal(t, []model.UserID{reader.ID}, changedUsers(first))
		require.Equal(t, page(t, reader.ID).SyncCursor, first.Changed[0].SyncCursor, "the change reports the reader's new cursor")

		_, err := inbox.MarkRead(ctx, reader.ID, first.NotificationID)
		require.NoError(t, err)
		redelivered := publish(t, "repeat", map[string]string{"count": "1"}, true, reader.ID)
		require.Equal(t, first.NotificationID, redelivered.NotificationID)
		require.Empty(t, changedUsers(redelivered), "the same news delivered again changes nobody's inbox")
		require.Zero(t, page(t, reader.ID).Unread)

		again := publish(t, "repeat", map[string]string{"count": "2"}, true, reader.ID, other.ID)
		require.Equal(t, first.NotificationID, again.NotificationID)
		require.ElementsMatch(t, []model.UserID{reader.ID, other.ID}, changedUsers(again))
		readerPage := page(t, reader.ID)
		require.Equal(t, 1, readerPage.Unread, "news that happened again is unread again")
		require.Equal(t, "2", readerPage.Items[0].Notification.Params["count"])

		quiet := publish(t, "repeat", map[string]string{"count": "1"}, false)
		require.ElementsMatch(t, []model.UserID{reader.ID, other.ID}, changedUsers(quiet))
		_, err = inbox.MarkRead(ctx, reader.ID, first.NotificationID)
		require.NoError(t, err)
		require.Zero(t, page(t, reader.ID).Unread)
	})

	t.Run("ResolvedGroupsOpenANewItem", func(t *testing.T) {
		reader := saveUser(t, ctx, ss).ID
		first := publish(t, "resolved", nil, true, reader)
		resolved, err := inbox.Resolve(ctx, "resolved")
		require.NoError(t, err)
		require.Equal(t, []model.UserID{reader}, changedUsers(resolved))
		require.Zero(t, page(t, reader).Unread, "a resolved item no longer counts as unread")

		nothing, err := inbox.Resolve(ctx, "resolved")
		require.NoError(t, err)
		require.Empty(t, changedUsers(nothing))

		second := publish(t, "resolved", nil, true, reader)
		require.NotEqual(t, first.NotificationID, second.NotificationID)
		require.Equal(t, 1, page(t, reader).Unread)
	})

	t.Run("ListsOpenGroupsOfAKindInKeyOrder", func(t *testing.T) {
		reader := saveUser(t, ctx, ss).ID
		publish(t, "open-groups-a", nil, true, reader)
		publish(t, "open-groups-b", nil, true, reader)
		publish(t, "open-groups-c", nil, true, reader)
		_, err := inbox.Resolve(ctx, "open-groups-b")
		require.NoError(t, err)
		groups, err := inbox.ListOpenGroups(ctx, model.NotificationJobFailed, "open-groups-", 500)
		require.NoError(t, err)
		groups = slices.DeleteFunc(groups, func(g string) bool { return !strings.HasPrefix(g, "open-groups-") })
		require.Equal(t, []string{"open-groups-a", "open-groups-c"}, groups, "a resolved group is not open")
		next, err := inbox.ListOpenGroups(ctx, model.NotificationJobFailed, "open-groups-a", 1)
		require.NoError(t, err)
		require.Equal(t, []string{"open-groups-c"}, next)
	})

	t.Run("ChangesSyncAnotherDevice", func(t *testing.T) {
		reader := saveUser(t, ctx, ss).ID
		older := publish(t, "sync-older", nil, true, reader)
		state := page(t, reader)
		newer := publish(t, "sync-newer", nil, true, reader)

		read, err := inbox.MarkAllRead(ctx, reader, state.SyncCursor)
		require.NoError(t, err)
		require.Equal(t, 1, read.Unread, "marking read up to a cursor leaves newer news unread")

		changes, err := inbox.ListChanges(ctx, store.NotificationChangesQuery{UserID: reader, After: state.SyncCursor, Limit: 50})
		require.NoError(t, err)
		require.Equal(t, []model.NotificationID{newer.NotificationID, older.NotificationID}, notificationIDs(changes.Items))
		require.True(t, changes.Items[1].ReadAt.Valid)

		dismissed, err := inbox.Dismiss(ctx, reader, []model.NotificationID{newer.NotificationID})
		require.NoError(t, err)
		require.Zero(t, dismissed.Unread)
		require.Equal(t, []model.NotificationID{older.NotificationID}, notificationIDs(page(t, reader).Items))
		changes, err = inbox.ListChanges(ctx, store.NotificationChangesQuery{UserID: reader, After: read.SyncCursor, Limit: 50})
		require.NoError(t, err)
		require.Equal(t, []model.NotificationID{newer.NotificationID}, notificationIDs(changes.Items))
		require.True(t, changes.Items[0].DismissedAt.Valid)
	})

	t.Run("AnotherReadersItemIsNotFound", func(t *testing.T) {
		reader, stranger := saveUser(t, ctx, ss).ID, saveUser(t, ctx, ss).ID
		change := publish(t, "private", nil, true, reader)
		_, err := inbox.MarkRead(ctx, stranger, change.NotificationID)
		require.True(t, store.IsNotFound(err), "err=%v", err)
		_, err = inbox.Dismiss(ctx, stranger, []model.NotificationID{change.NotificationID})
		require.True(t, store.IsNotFound(err), "err=%v", err)
		require.Equal(t, 1, page(t, reader).Unread)
	})

	t.Run("FullInboxDismissesTheOldestReadFirst", func(t *testing.T) {
		reader := saveUser(t, ctx, ss).ID
		oldestRead := publish(t, "cap-0", nil, true, reader)
		_, err := inbox.MarkRead(ctx, reader, oldestRead.NotificationID)
		require.NoError(t, err)
		oldestUnread := publish(t, "cap-1", nil, true, reader)
		for i := 2; i <= model.NotificationInboxMaximum; i++ {
			publish(t, fmt.Sprintf("cap-%d", i), nil, true, reader)
		}

		kept := pageAll(t, ctx, inbox, reader)
		require.Len(t, kept, model.NotificationInboxMaximum)
		require.NotContains(t, kept, oldestRead.NotificationID, "the oldest read item goes first")
		require.Contains(t, kept, oldestUnread.NotificationID)
	})

	t.Run("PurgeKeepsRecentAndUnreadNews", func(t *testing.T) {
		reader := saveUser(t, ctx, ss).ID
		read := publish(t, "purge-read", nil, true, reader)
		_, err := inbox.MarkRead(ctx, reader, read.NotificationID)
		require.NoError(t, err)
		unread := publish(t, "purge-unread", nil, true, reader)

		AdvanceClock(t, ss, 31*24*time.Hour)
		_, err = inbox.Purge(ctx, 10000)
		require.NoError(t, err)
		require.Equal(t, []model.NotificationID{unread.NotificationID}, pageAllIDs(t, ctx, inbox, reader),
			"an item read 30 days ago goes; an unread one stays")

		AdvanceClock(t, ss, 60*24*time.Hour)
		_, err = inbox.Purge(ctx, 10000)
		require.NoError(t, err)
		require.Empty(t, pageAllIDs(t, ctx, inbox, reader), "nothing outlives 90 days")
	})

	t.Run("ListsEnabledTokensExpiringSoon", func(t *testing.T) {
		saveInstitution(t, ctx, ss)
		owner, _ := saveLocalUser(t, ctx, ss)
		now := DatabaseNow(t, ss)
		token := func(expiresIn time.Duration) *model.PersonalAccessToken {
			candidate := newPersonalAccessToken(owner.ID.String(), model.NewCredentialToken(), now)
			candidate.ExpiresAt = now.Add(expiresIn)
			created, err := createPersonalAccessTokenWithNotice(t, ctx, ss, candidate, 10)
			require.NoError(t, err)
			return created
		}
		soon, later := token(2*time.Hour), token(40*time.Hour)
		expiring := func() []store.NotificationExpiringToken {
			tokens, err := inbox.ListExpiringTokens(ctx, 24*time.Hour, "", 500)
			require.NoError(t, err)
			return slices.DeleteFunc(tokens, func(t store.NotificationExpiringToken) bool { return t.UserID != owner.ID })
		}
		require.Equal(t, []store.NotificationExpiringToken{{ID: soon.ID, UserID: owner.ID}}, expiring(), later.ID)

		_, err := changePersonalAccessTokenStateWithNotice(t, ctx, ss, soon, true, 10)
		require.NoError(t, err)
		require.Empty(t, expiring(), "a disabled token needs no renewal")
	})

	t.Run("MailFailsWhileTheNewestFinishedDeliveryFailed", func(t *testing.T) {
		user, institution := saveUser(t, ctx, ss), saveInstitution(t, ctx, ss)
		// Far enough ahead that deliveries other tests finish come before.
		at := DatabaseNow(t, ss).Add(365 * 24 * time.Hour)
		finish := func(kind store.MailDeliveryCompletionKind, offset time.Duration) {
			t.Helper()
			delivery, err := ss.Mail().EnqueueTest(ctx, mailTestEnqueueFixture(t, user, institution, at.Add(offset)))
			require.NoError(t, err)
			delivery, err = ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: at.Add(offset + time.Second)})
			require.NoError(t, err)
			completion := &store.MailDeliveryCompletion{DeliveryID: delivery.ID, ExpectedRevision: delivery.Revision, Kind: kind, At: at.Add(offset + 2*time.Second)}
			if kind == store.MailDeliveryCompletionFailed {
				completion.PublicFailureCode = "mail.transport.permanent"
			}
			_, err = ss.Mail().CompleteDelivery(ctx, completion)
			require.NoError(t, err)
		}
		failing := func() bool {
			failing, err := inbox.MailFailing(ctx)
			require.NoError(t, err)
			return failing
		}

		finish(store.MailDeliveryCompletionFailed, 0)
		require.True(t, failing())
		finish(store.MailDeliveryCompletionAccepted, time.Minute)
		require.False(t, failing(), "a later accepted delivery means mail works again")
		finish(store.MailDeliveryCompletionFailed, 2*time.Minute)
		require.True(t, failing())
	})

	t.Run("RefusesInvalidInput", func(t *testing.T) {
		var invalid *store.ErrInvalidInput
		_, err := inbox.Publish(ctx, &store.NotificationPublication{Notification: model.Notification{
			ID: model.NewNotificationID(), Kind: "unknown", GroupKey: "g", SubjectID: "s"}})
		require.ErrorAs(t, err, &invalid)
		_, err = inbox.Publish(ctx, &store.NotificationPublication{Notification: model.Notification{
			ID: model.NewNotificationID(), Kind: model.NotificationJobFailed, GroupKey: "g", SubjectID: "s",
			Params: map[string]string{"name": "line\nbreak"}}})
		require.ErrorAs(t, err, &invalid)
	})
}

func changedUsers(change *store.NotificationChange) []model.UserID {
	users := make([]model.UserID, 0, len(change.Changed))
	for _, cursor := range change.Changed {
		users = append(users, cursor.UserID)
	}
	return users
}

func notificationIDs(items []store.NotificationItem) []model.NotificationID {
	ids := make([]model.NotificationID, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.Notification.ID)
	}
	return ids
}

func pageAll(t *testing.T, ctx context.Context, inbox store.NotificationStore, reader model.UserID) []model.NotificationID {
	t.Helper()
	var ids []model.NotificationID
	query := store.NotificationInboxQuery{UserID: reader, Limit: 200}
	for {
		page, err := inbox.ListInbox(ctx, query)
		require.NoError(t, err)
		ids = append(ids, notificationIDs(page.Items)...)
		if len(page.Items) < query.Limit {
			return ids
		}
		last := page.Items[len(page.Items)-1].Notification
		query.AfterUpdatedAt, query.AfterID = last.UpdatedAt, last.ID
	}
}

func pageAllIDs(t *testing.T, ctx context.Context, inbox store.NotificationStore, reader model.UserID) []model.NotificationID {
	t.Helper()
	ids := pageAll(t, ctx, inbox, reader)
	slices.Sort(ids)
	return ids
}
