// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestNotificationStateRechecks applies delayed facts after the authoritative
// aggregate and its notification have moved on.
func TestNotificationStateRechecks(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := t.Context()
	inbox := ss.Notification()
	user := saveUser(t, ctx, ss)
	institution := saveInstitution(t, ctx, ss)
	at := DatabaseNow(t, ss).Add(-time.Minute)
	publish := func(kind model.NotificationKind, group, subject string, params map[string]string) *store.NotificationChange {
		t.Helper()
		change, err := inbox.Publish(ctx, &store.NotificationPublication{
			Notification: model.Notification{ID: model.NewNotificationID(), Kind: kind, GroupKey: group, SubjectID: subject, Params: params},
			Recipients:   []model.UserID{user.ID}, Renotify: true,
		})
		require.NoError(t, err)
		return change
	}
	role, err := SaveRole(ctx, ss, &model.Role{Name: "reader-" + model.NewID(), DisplayName: "Reader",
		Permissions: []string{string(model.ActionMailView)}})
	require.NoError(t, err)
	binding, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: at})
	require.NoError(t, err)
	roleChange := func(change string) *store.NotificationChange {
		return publish(model.NotificationRoleChanged, "role_binding:"+binding.ID.String(), binding.ID.String(),
			map[string]string{"change": change, "role_id": role.ID.String()})
	}
	_, err = EndRoleBinding(ctx, ss, binding.ID, DatabaseNow(t, ss))
	require.NoError(t, err)
	require.Empty(t, roleChange("granted").Changed, "a late grant cannot open a group after the binding ended")
	ended := roleChange("ended")
	require.Len(t, ended.Changed, 1)
	_, err = inbox.MarkRead(ctx, user.ID, ended.NotificationID)
	require.NoError(t, err)
	require.Empty(t, roleChange("granted").Changed)
	page, err := inbox.ListInbox(ctx, store.NotificationInboxQuery{UserID: user.ID, Limit: 10})
	require.NoError(t, err)
	require.Zero(t, page.Unread)
	require.Equal(t, "ended", page.Items[0].Notification.Params["change"])

	const group = "mail:delivery_failing"
	deliver := func(failed bool) model.MailDeliveryID {
		t.Helper()
		at = at.Add(4 * time.Second)
		queued, deliveryErr := ss.Mail().EnqueueTest(ctx, mailTestEnqueueFixture(t, user, institution, at))
		require.NoError(t, deliveryErr)
		sending, deliveryErr := ss.Mail().StartDelivery(ctx, &store.MailDeliveryStart{ID: queued.ID, ExpectedRevision: queued.Revision, At: at.Add(time.Second)})
		require.NoError(t, deliveryErr)
		result := &store.MailDeliveryCompletion{DeliveryID: queued.ID, ExpectedRevision: sending.Revision,
			Kind: store.MailDeliveryCompletionAccepted, At: at.Add(2 * time.Second)}
		if failed {
			result.Kind, result.PublicFailureCode = store.MailDeliveryCompletionFailed, "mail.transport.permanent"
		}
		_, deliveryErr = ss.Mail().CompleteDelivery(ctx, result)
		require.NoError(t, deliveryErr)
		return queued.ID
	}
	broadcast := func(id model.MailDeliveryID) *store.NotificationChange {
		return publish(model.NotificationMailDeliveryFailing, group, "deliveries", map[string]string{"mail_delivery_id": id.String()})
	}
	first := broadcast(deliver(true))
	require.Len(t, first.Changed, 1)
	deliver(false)
	observed, err := inbox.MailFailing(ctx)
	require.NoError(t, err)
	require.False(t, observed)
	// A second failure commits between the task's health read and resolve.
	second := deliver(true)
	require.Len(t, broadcast(second).Changed, 1)
	stale, err := inbox.Resolve(ctx, group)
	require.NoError(t, err)
	require.Empty(t, stale.Changed)
	deliver(false)
	healthy, err := inbox.Resolve(ctx, group)
	require.NoError(t, err)
	require.Len(t, healthy.Changed, 1)
	require.Empty(t, broadcast(second).Changed, "recovery also wins against a delayed failure event")
}
