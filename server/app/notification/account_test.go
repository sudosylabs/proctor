// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestEachEndedSessionIsItsOwnNotice(t *testing.T) {
	owner := model.NewUserID()
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})
	first, second := model.NewSessionID(), model.NewSessionID()
	event, err := model.NewDomainEvent(model.DomainEventTopicSessionsEnded, model.NowUTC(),
		model.SessionsEnded{UserID: owner, SessionIDs: []model.SessionID{first, second}, ByAdministrator: true})
	require.NoError(t, err)

	require.NoError(t, service.onSessionsEnded(t.Context(), *event))

	require.Len(t, inbox.published, 2)
	for i, id := range []model.SessionID{first, second} {
		published := inbox.published[i]
		require.Equal(t, "session:"+id.String()+":ended", published.Notification.GroupKey)
		require.Equal(t, map[string]string{paramEndedBy: endedByAdmin}, published.Notification.Params)
		require.Equal(t, []model.UserID{owner}, published.Recipients)
	}
}

func TestEndingARoleReopensItsGrantNotice(t *testing.T) {
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})
	binding, role := model.NewRoleBindingID(), model.NewRoleID()
	event, err := model.NewDomainEvent(model.DomainEventTopicRoleBindingChanged, model.NowUTC(),
		model.RoleBindingChanged{BindingID: binding, UserID: model.NewUserID(), RoleID: role, Ended: true})
	require.NoError(t, err)

	require.NoError(t, service.onRoleBindingChanged(t.Context(), *event))

	published := inbox.published[0]
	require.Equal(t, "role_binding:"+binding.String(), published.Notification.GroupKey)
	require.Equal(t, map[string]string{paramChange: changeEnded, paramRoleID: role.String()}, published.Notification.Params)
	require.True(t, published.Renotify, "the reader sees the grant they knew of has ended")
}

func TestTokenExpiryKeepsOnlyTokensStillExpiring(t *testing.T) {
	token := store.NotificationExpiringToken{ID: model.NewPersonalAccessTokenID(), UserID: model.NewUserID()}
	inbox := &fakeInbox{expiring: []store.NotificationExpiringToken{token}}
	service, _ := newTestService(t, inbox, accesstest.Options{})

	require.NoError(t, service.tokenExpiryTask().Runner.Run(t.Context()))

	group := "personal_access_token:" + token.ID.String() + ":expiring"
	require.Equal(t, 7*24*time.Hour, inbox.expiringWithin)
	require.Equal(t, group, inbox.published[0].Notification.GroupKey)
	require.Equal(t, []string{group}, inbox.keptOpen, "a revoked, disabled or expired token's notice settles")
}

func (f *fakeInbox) ListExpiringTokens(_ context.Context, within time.Duration) ([]store.NotificationExpiringToken, error) {
	f.expiringWithin = within
	return f.expiring, nil
}

func (f *fakeInbox) ResolveExcept(_ context.Context, _ model.NotificationKind, keep []string) (*store.NotificationChange, error) {
	f.keptOpen = keep
	return &store.NotificationChange{}, nil
}

func TestChangingYourOwnRoleTellsNobody(t *testing.T) {
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})
	user := model.NewUserID()
	event, err := model.NewDomainEvent(model.DomainEventTopicRoleBindingChanged, model.NowUTC(), model.RoleBindingChanged{
		BindingID: model.NewRoleBindingID(), UserID: user, RoleID: model.NewRoleID(), ActorUserID: user,
	})
	require.NoError(t, err)

	require.NoError(t, service.onRoleBindingChanged(t.Context(), *event))

	require.Empty(t, inbox.published)
}
