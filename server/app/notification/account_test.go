// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"slices"
	"strings"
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
	// More tokens than one page, so the task must page through them.
	tokens := make([]store.NotificationExpiringToken, audiencePage+1)
	for i := range tokens {
		tokens[i] = store.NotificationExpiringToken{ID: model.NewPersonalAccessTokenID(), UserID: model.NewUserID()}
	}
	slices.SortFunc(tokens, func(a, b store.NotificationExpiringToken) int { return strings.Compare(string(a.ID), string(b.ID)) })
	revoked := tokenExpiryGroup(model.NewPersonalAccessTokenID())
	still := tokenExpiryGroup(tokens[len(tokens)-1].ID)
	open := []string{revoked, still}
	slices.Sort(open)
	inbox := &fakeInbox{expiring: tokens, openGroups: open}
	service, _ := newTestService(t, inbox, accesstest.Options{})

	require.NoError(t, service.tokenExpiryTask().Runner.Run(t.Context()))

	require.Equal(t, 7*24*time.Hour, inbox.expiringWithin)
	require.Len(t, inbox.published, len(tokens), "every page of tokens is told")
	require.Equal(t, still, inbox.published[len(tokens)-1].Notification.GroupKey)
	require.Equal(t, []string{revoked}, inbox.resolved, "a revoked, disabled or expired token's notice settles")
}

func (f *fakeInbox) ListExpiringTokens(_ context.Context, within time.Duration, after model.PersonalAccessTokenID, limit int) ([]store.NotificationExpiringToken, error) {
	f.expiringWithin = within
	start := 0
	for start < len(f.expiring) && after != "" && f.expiring[start].ID <= after {
		start++
	}
	return f.expiring[start:min(len(f.expiring), start+limit)], nil
}

func (f *fakeInbox) ListOpenGroups(_ context.Context, _ model.NotificationKind, after string, limit int) ([]string, error) {
	start := 0
	for start < len(f.openGroups) && f.openGroups[start] <= after {
		start++
	}
	return f.openGroups[start:min(len(f.openGroups), start+limit)], nil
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
