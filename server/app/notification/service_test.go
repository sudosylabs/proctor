// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestInboxWithdrawsWhatTheReaderMayNoLongerSee(t *testing.T) {
	reader := model.NewUserID()
	mail := inboxItem(model.NotificationMailDeliveryFailing, "mail_deliveries", nil, 7)
	session := inboxItem(model.NotificationSessionEnded, "session-1", map[string]string{paramEndedBy: endedByAdmin}, 8)
	inbox := &fakeInbox{items: []store.NotificationItem{session, mail}, unread: 2, cursor: 8}
	service, publisher := newTestService(t, inbox, accesstest.Options{})

	page, err := service.Inbox(t.Context(), as(reader), nil, 50)
	require.NoError(t, err)

	require.Len(t, page.Items, 1, "the reader no longer holds mail.view")
	require.Equal(t, session.Notification.ID, page.Items[0].Notification.ID)
	require.Equal(t, "notification.account.session_ended.body.administrator", page.Items[0].Message.BodyID)
	require.Equal(t, []model.NotificationID{mail.Notification.ID}, inbox.dismissed)
	require.Equal(t, 1, page.Unread, "the count comes from the inbox after the withdrawal")
	require.Equal(t, int64(8), page.SyncCursor, "dismissal cannot move the snapshot cursor")
	require.Nil(t, page.Next)
	requireAnnounced(t, publisher, reader, 9)
}

func TestInboxKeepsAnItemWhoseCheckFailed(t *testing.T) {
	reader := model.NewUserID()
	mail := inboxItem(model.NotificationMailDeliveryFailing, "mail_deliveries", nil, 7)
	inbox := &fakeInbox{items: []store.NotificationItem{mail}, unread: 1, cursor: 7}
	service, publisher := newTestService(t, inbox, accesstest.Options{
		Grants:                 []accesstest.Grant{{UserID: reader, Actions: []model.Action{model.ActionMailView}}},
		InstitutionLookupError: errors.New("database is restarting"),
	})

	page, err := service.Inbox(t.Context(), as(reader), nil, 1)
	require.NoError(t, err)

	require.Empty(t, page.Items, "an unchecked item is not shown")
	require.Empty(t, inbox.dismissed, "nor is it withdrawn for good")
	require.Equal(t, 1, page.Unread)
	require.NotNil(t, page.Next, "a full page may continue")
	require.Empty(t, publisher.Calls())
}

func TestChangesReturnAWithdrawnItemDismissedAndNameless(t *testing.T) {
	reader := model.NewUserID()
	mail := inboxItem(model.NotificationMailDeliveryFailing, "mail_deliveries", map[string]string{paramCount: "3"}, 4)
	role := inboxItem(model.NotificationRoleChanged, "binding-1", map[string]string{paramChange: changeEnded, paramRoleID: model.NewRoleID().String()}, 5)
	later := inboxItem(model.NotificationTokenExpiring, "token-1", nil, 6)
	inbox := &fakeInbox{changes: []store.NotificationItem{mail, role, later}, cursor: 6}
	service, _ := newTestService(t, inbox, accesstest.Options{})

	changes, err := service.Changes(t.Context(), as(reader), 3, 2)
	require.NoError(t, err)

	require.Equal(t, store.NotificationChangesQuery{UserID: reader, After: 3, Limit: 3}, inbox.changesQuery)
	require.True(t, changes.HasMore)
	require.Equal(t, int64(5), changes.SyncCursor, "the page ends at its last change, not the inbox's")
	require.Len(t, changes.Items, 2)

	withdrawn := changes.Items[0]
	require.True(t, withdrawn.Hidden)
	require.Equal(t, model.OptionalTimeFrom(dismissedAt), withdrawn.DismissedAt, "the device sees the time the store recorded")
	require.Empty(t, withdrawn.Notification.Params)
	require.Empty(t, withdrawn.Notification.SubjectID)
	require.Equal(t, hiddenMessage(), withdrawn.Message)

	require.Equal(t, "notification.account.role_changed.body.ended.unnamed", changes.Items[1].Message.BodyID,
		"a role the reader can't name is described without its name")
}

func TestMarkReadOfAnotherUsersItemIsNotFound(t *testing.T) {
	inbox := &fakeInbox{markReadErr: store.NewErrNotFound("notification", "id")}
	service, publisher := newTestService(t, inbox, accesstest.Options{})

	_, err := service.MarkRead(t.Context(), as(model.NewUserID()), model.NewNotificationID())
	requireCode(t, err, "resource.not_found")
	require.Empty(t, publisher.Calls())
}

func TestRenderPicksTheBodyFromParamsAndNames(t *testing.T) {
	waiting := &model.Notification{Kind: model.NotificationExamSittingHelpWaiting, Params: map[string]string{paramCount: "2"}}
	message := render(waiting, "Data Structures Midterm")
	require.Equal(t, Message{
		TitleID: "notification.exam_sitting.help_waiting.title",
		BodyID:  "notification.exam_sitting.help_waiting.body",
		Values:  map[string]any{variableCount: int64(2), variableName: "Data Structures Midterm"},
		Count:   int64(2),
	}, message)
	require.Equal(t, "notification.exam_sitting.help_waiting.body.unnamed", render(waiting, "").BodyID)

	broken := &model.Notification{Kind: model.NotificationExamSittingHelpWaiting, Params: map[string]string{paramCount: "two"}}
	require.Equal(t, hiddenMessage(), render(broken, "Data Structures Midterm"), "a bad count shows nothing rather than a wrong number")

	unknown := &model.Notification{Kind: model.NotificationSessionEnded, Params: map[string]string{paramEndedBy: "robot"}}
	require.Equal(t, hiddenMessage(), render(unknown, ""))
}

func TestEveryKindHasItsMessages(t *testing.T) {
	declared := map[string]bool{}
	for _, definition := range LocalizationDefinitions() {
		declared[definition.ID] = true
	}
	for _, kind := range model.NotificationKinds() {
		require.Contains(t, messageSpecs, kind)
		require.True(t, declared["notification."+string(kind)+".title"], kind)
	}
}

func newTestService(t *testing.T, inbox *fakeInbox, options accesstest.Options) (*Service, *realtimetest.Publisher) {
	t.Helper()
	publisher := &realtimetest.Publisher{}
	// No test here reads a sitting kind; those run against a real store.
	service, err := New(inbox, accesstest.New(t, options).Authorizer, &sitting.Service{}, publisher)
	require.NoError(t, err)
	return service, publisher
}

func as(userID model.UserID) invocation.Invocation {
	return invocation.New(model.Principal{
		UserID: userID, SessionID: model.NewSessionID(),
		CredentialID:         model.PrincipalCredentialID(model.NewSessionCredentialID()),
		CredentialType:       model.CredentialSessionAccess,
		AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
		ClientType: model.SessionClientWeb, AuthenticatedAt: time.Now(),
	}, model.RequestMetadata{})
}

func inboxItem(kind model.NotificationKind, subject string, params map[string]string, seq int64) store.NotificationItem {
	at := time.Date(2026, 12, 7, 9, 0, int(seq), 0, time.UTC)
	return store.NotificationItem{
		Notification: model.Notification{ID: model.NewNotificationID(), Kind: kind, GroupKey: string(kind) + ":" + subject,
			SubjectID: subject, Params: params, CreatedAt: at, UpdatedAt: at},
		ChangeSeq: seq,
	}
}

func requireAnnounced(t *testing.T, publisher *realtimetest.Publisher, userID model.UserID, cursor int64) {
	t.Helper()
	calls := publisher.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, realtimetest.Publish, calls[0].Method)
	require.Equal(t, userID, calls[0].Event.UserID)
	var data struct {
		SyncCursor int64 `json:"sync_cursor"`
	}
	require.NoError(t, json.Unmarshal(calls[0].Event.Data, &data))
	require.Equal(t, cursor, data.SyncCursor)
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var coded interface{ Code() string }
	require.ErrorAs(t, err, &coded)
	require.Equal(t, code, coded.Code())
}

// fakeInbox answers the reads a test sets up; any other call panics through
// the embedded interface.
type fakeInbox struct {
	store.NotificationStore
	items        []store.NotificationItem
	changes      []store.NotificationItem
	unread       int
	cursor       int64
	changesQuery store.NotificationChangesQuery
	dismissed    []model.NotificationID
	markReadErr  error
	candidates   []model.UserID
	published    []store.NotificationPublication
	resolved     []string
	purged       []int
	// expiring and openGroups answer the token task's reads; expiringWithin
	// records the window it asked for.
	expiring       []store.NotificationExpiringToken
	expiringWithin time.Duration
	openGroups     []string
	resolveErr     error
	mailFailing    bool
	actionsListed  []model.Action
}

func (f *fakeInbox) ListInbox(_ context.Context, query store.NotificationInboxQuery) (*store.NotificationInboxPage, error) {
	items := f.items[:min(len(f.items), query.Limit)]
	return &store.NotificationInboxPage{Items: items, Unread: f.unread, SyncCursor: f.cursor}, nil
}

func (f *fakeInbox) ListChanges(_ context.Context, query store.NotificationChangesQuery) (*store.NotificationChangesPage, error) {
	f.changesQuery = query
	return &store.NotificationChangesPage{Items: f.changes[:min(len(f.changes), query.Limit)]}, nil
}

func (f *fakeInbox) Dismiss(_ context.Context, _ model.UserID, ids []model.NotificationID) (*store.NotificationDismissal, error) {
	f.dismissed = append(f.dismissed, ids...)
	f.unread -= len(ids)
	f.cursor++
	return &store.NotificationDismissal{
		NotificationInboxState: store.NotificationInboxState{Unread: f.unread, SyncCursor: f.cursor}, DismissedAt: dismissedAt,
	}, nil
}

// dismissedAt is when the fake store dismisses anything.
var dismissedAt = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func (f *fakeInbox) MailFailing(context.Context) (bool, error) { return f.mailFailing, nil }

func (f *fakeInbox) MarkRead(context.Context, model.UserID, model.NotificationID) (*store.NotificationItem, error) {
	return nil, f.markReadErr
}

func (f *fakeInbox) Names(context.Context, store.NotificationNameQuery) (*store.NotificationNames, error) {
	return &store.NotificationNames{}, nil
}
