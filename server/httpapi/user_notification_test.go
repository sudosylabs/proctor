// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/notification"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/httpapi/route/routetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestNotificationInboxIsTranslatedAndSyncs(t *testing.T) {
	t.Parallel()

	logger, _ := routetest.NewLogger(t)
	now := time.Now()
	principal := model.Principal{
		UserID: model.NewUserID(), SessionID: model.NewSessionID(),
		CredentialID:         model.PrincipalCredentialID(model.NewID()),
		CredentialType:       model.CredentialSessionAccess,
		AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
		AuthenticatedAt: now, ClientType: model.SessionClientWeb,
	}
	role := model.NewRoleID()
	granted := store.NotificationItem{
		Notification: model.Notification{
			ID: model.NewNotificationID(), Kind: model.NotificationRoleChanged, GroupKey: "role_binding:b", SubjectID: "b",
			Params:    map[string]string{"change": "granted", "role_id": role.String()},
			CreatedAt: now, UpdatedAt: now,
		},
		ChangeSeq: 41,
	}
	inbox := &notificationInbox{
		items: []store.NotificationItem{granted},
		names: &store.NotificationNames{RoleNames: map[model.RoleID]string{role: "Invigilator"}},
	}
	service, err := notification.New(inbox, accesstest.New(t, accesstest.Options{}).Authorizer, &sitting.Service{}, &realtimetest.Publisher{})
	require.NoError(t, err)
	api := newFocusedResourceAPIAt(t, now, logger, routetest.Authenticator{Principal: principal}, notificationResource(service))
	call := func(method, target, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer credential")
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}

	listed := call(http.MethodGet, "/api/v1/users/me/notifications", "")
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	var page notificationInboxResponse
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	require.Equal(t, "Your access changed", page.Items[0].Title)
	require.Equal(t, "You were given the Invigilator role.", page.Items[0].Body)
	require.Equal(t, &notificationSubjectResponse{Type: "role_binding", ID: "b"}, page.Items[0].Subject)
	require.JSONEq(t, `{"change":"granted","role_id":"`+role.String()+`"}`, string(mustJSON(t, page.Items[0].Params)),
		"params carry only what the kind uses")
	require.NotContains(t, listed.Body.String(), "read_at", "an absent instant is omitted")

	changes := call(http.MethodGet, "/api/v1/users/me/notifications/changes?cursor=40&limit=1", "")
	require.Equal(t, http.StatusOK, changes.Code, changes.Body.String())
	require.Equal(t, int64(40), inbox.changesAfter)
	require.JSONEq(t, `"41"`, mustField(t, changes.Body.Bytes(), "next_cursor"), "a full page continues from its last change")

	require.Equal(t, http.StatusBadRequest, call(http.MethodGet, "/api/v1/users/me/notifications/changes?cursor=soon", "").Code)
	require.Equal(t, http.StatusBadRequest, call(http.MethodGet, "/api/v1/users/me/notifications/changes?after=1", "").Code)

	read := call(http.MethodPost, "/api/v1/users/me/notifications/read", `{"up_to":41}`)
	require.Equal(t, http.StatusOK, read.Code, read.Body.String())
	require.Equal(t, int64(41), inbox.readUpTo)

	dismissed := call(http.MethodPost, "/api/v1/users/me/notifications/"+granted.Notification.ID.String()+"/dismiss", "")
	require.Equal(t, http.StatusNoContent, dismissed.Code, dismissed.Body.String())
	require.Equal(t, []model.NotificationID{granted.Notification.ID}, inbox.dismissed)
}

func mustField(t *testing.T, body []byte, name string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &fields))
	return string(fields[name])
}

type notificationInbox struct {
	store.NotificationStore
	items        []store.NotificationItem
	names        *store.NotificationNames
	changesAfter int64
	readUpTo     int64
	dismissed    []model.NotificationID
}

func (f *notificationInbox) ListInbox(context.Context, store.NotificationInboxQuery) (*store.NotificationInboxPage, error) {
	return &store.NotificationInboxPage{Items: f.items, Unread: len(f.items), SyncCursor: 41}, nil
}

func (f *notificationInbox) ListChanges(_ context.Context, query store.NotificationChangesQuery) (*store.NotificationChangesPage, error) {
	f.changesAfter = query.After
	return &store.NotificationChangesPage{Items: append(f.items, f.items...)[:min(2, query.Limit)]}, nil
}

func (f *notificationInbox) MarkAllRead(_ context.Context, _ model.UserID, upTo int64) (*store.NotificationInboxState, error) {
	f.readUpTo = upTo
	return &store.NotificationInboxState{SyncCursor: 42}, nil
}

func (f *notificationInbox) Dismiss(_ context.Context, _ model.UserID, ids []model.NotificationID) (*store.NotificationDismissal, error) {
	f.dismissed = append(f.dismissed, ids...)
	return &store.NotificationDismissal{NotificationInboxState: store.NotificationInboxState{SyncCursor: 43}}, nil
}

func (f *notificationInbox) Names(context.Context, store.NotificationNameQuery) (*store.NotificationNames, error) {
	return f.names, nil
}

func TestNotificationCountIsANumber(t *testing.T) {
	t.Parallel()
	item := notification.Item{NotificationItem: store.NotificationItem{Notification: model.Notification{
		Kind: model.NotificationExamSittingHelpWaiting, Params: map[string]string{"count": "3"},
	}}}
	response := notificationResponseFrom(route.Request{HTTP: httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)}, &item)
	require.JSONEq(t, `{"count":3}`, string(mustJSON(t, response.Params)))
}
