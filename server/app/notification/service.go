// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// PageMaximum is the most items one inbox or changes read returns.
const PageMaximum = store.NotificationListMaximum - 1

var storeErrors = apperror.StoreTable{
	NotFound:    "resource.not_found",
	Invalid:     "request.invalid",
	Unavailable: "notification.unavailable",
}

// Service serves each user's own inbox. Every method acts for the
// invocation's principal; there is no way to read another user's inbox.
type Service struct {
	inbox      store.NotificationStore
	authorizer *access.Authorizer
	sittings   *sitting.Service
	publisher  realtime.Publisher
}

// New wires the inbox service.
func New(inbox store.NotificationStore, authorizer *access.Authorizer, sittings *sitting.Service, publisher realtime.Publisher) (*Service, error) {
	if inbox == nil || authorizer == nil || sittings == nil || publisher == nil {
		return nil, errors.New("notification service requires its store, authorizer, sittings and publisher")
	}
	return &Service{inbox: inbox, authorizer: authorizer, sittings: sittings, publisher: publisher}, nil
}

// Item is one notification as its reader sees it now. A Hidden item is one
// the reader may no longer see: it carries no params or subject, and its
// message names nothing.
type Item struct {
	store.NotificationItem
	Message Message
	Hidden  bool
}

// InboxCursor continues an inbox read after the item it names.
type InboxCursor struct {
	UpdatedAt time.Time
	ID        model.NotificationID
}

// InboxPage is the newest undismissed items. Next is set when more may follow.
type InboxPage struct {
	Items      []Item
	Unread     int
	SyncCursor int64
	Next       *InboxCursor
}

// ChangesPage is every item whose state changed for the reader after a
// cursor, oldest change first. SyncCursor is where the next read starts.
type ChangesPage struct {
	Items      []Item
	SyncCursor int64
	HasMore    bool
}

// Inbox returns a page of the reader's inbox. Items the reader may no longer
// see are dismissed for them and left out, so the unread count settles.
func (s *Service) Inbox(ctx context.Context, inv invocation.Invocation, after *InboxCursor, limit int) (*InboxPage, error) {
	userID, err := reader(inv)
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > PageMaximum {
		return nil, apperror.Invalid("request.invalid", "limit")
	}
	query := store.NotificationInboxQuery{UserID: userID, Limit: limit}
	if after != nil {
		query.AfterUpdatedAt, query.AfterID = after.UpdatedAt, after.ID
	}
	page, err := s.inbox.ListInbox(ctx, query)
	if err != nil {
		return nil, storeErrors.Translate(err)
	}
	result := &InboxPage{Unread: page.Unread, SyncCursor: page.SyncCursor}
	if len(page.Items) == limit {
		last := page.Items[len(page.Items)-1].Notification
		result.Next = &InboxCursor{UpdatedAt: last.UpdatedAt, ID: last.ID}
	}

	items, gone, err := s.present(ctx, userID, page.Items)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if !item.Hidden {
			result.Items = append(result.Items, item)
		}
	}
	dismissal, err := s.dismissGone(ctx, userID, gone)
	if err != nil {
		return nil, err
	}
	if dismissal != nil {
		// The dismissal has its own change. Advancing the page cursor
		// here could skip a publication that arrived after the page read.
		result.Unread = dismissal.Unread
	}
	return result, nil
}

// Changes returns what changed for the reader after the cursor, dismissed
// and resolved items included, so another device can catch up.
func (s *Service) Changes(ctx context.Context, inv invocation.Invocation, after int64, limit int) (*ChangesPage, error) {
	userID, err := reader(inv)
	if err != nil {
		return nil, err
	}
	if after < 0 {
		return nil, apperror.Invalid("request.invalid", "after")
	}
	if limit < 1 || limit > PageMaximum {
		return nil, apperror.Invalid("request.invalid", "limit")
	}
	page, err := s.inbox.ListChanges(ctx, store.NotificationChangesQuery{UserID: userID, After: after, Limit: limit + 1})
	if err != nil {
		return nil, storeErrors.Translate(err)
	}
	result := &ChangesPage{SyncCursor: after, HasMore: len(page.Items) > limit}
	rows := page.Items[:min(len(page.Items), limit)]
	if len(rows) > 0 {
		result.SyncCursor = rows[len(rows)-1].ChangeSeq
	}
	items, gone, err := s.present(ctx, userID, rows)
	if err != nil {
		return nil, err
	}
	result.Items = items
	dismissal, err := s.dismissGone(ctx, userID, gone)
	if err != nil || dismissal == nil {
		return result, err
	}
	// The device sees the dismissal now; the change it made comes again on
	// the next read and changes nothing there.
	for i := range result.Items {
		if result.Items[i].Hidden && slices.Contains(gone, result.Items[i].Notification.ID) {
			result.Items[i].DismissedAt = model.OptionalTimeFrom(dismissal.DismissedAt)
		}
	}
	return result, nil
}

// dismissGone dismisses for the reader the items they may no longer see. It
// returns nil when there were none, or when another device dismissed them
// first.
func (s *Service) dismissGone(ctx context.Context, userID model.UserID, gone []model.NotificationID) (*store.NotificationDismissal, error) {
	if len(gone) == 0 {
		return nil, nil
	}
	dismissal, err := s.inbox.Dismiss(ctx, userID, gone)
	if store.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, storeErrors.Translate(err)
	}
	s.announce(ctx, userID, dismissal.SyncCursor)
	return dismissal, nil
}

// MarkRead marks one item read. An item not in the reader's inbox is
// resource.not_found, whoever else holds it.
func (s *Service) MarkRead(ctx context.Context, inv invocation.Invocation, id model.NotificationID) (*Item, error) {
	userID, err := reader(inv)
	if err != nil {
		return nil, err
	}
	if !id.IsValid() {
		return nil, apperror.Invalid("request.invalid", "notification_id")
	}
	stored, err := s.inbox.MarkRead(ctx, userID, id)
	if err != nil {
		return nil, storeErrors.Translate(err)
	}
	// The row just took the reader's newest change sequence value.
	s.announce(ctx, userID, stored.ChangeSeq)
	items, _, err := s.present(ctx, userID, []store.NotificationItem{*stored})
	if err != nil {
		return nil, err
	}
	if items[0].Hidden {
		return nil, apperror.New("resource.not_found")
	}
	return &items[0], nil
}

// MarkAllRead marks read every item at or before upTo, a sync cursor the
// reader was shown, so news that arrived since stays unread.
func (s *Service) MarkAllRead(ctx context.Context, inv invocation.Invocation, upTo int64) (*store.NotificationInboxState, error) {
	userID, err := reader(inv)
	if err != nil {
		return nil, err
	}
	if upTo < 0 {
		return nil, apperror.Invalid("request.invalid", "up_to")
	}
	state, err := s.inbox.MarkAllRead(ctx, userID, upTo)
	if err != nil {
		return nil, storeErrors.Translate(err)
	}
	s.announce(ctx, userID, state.SyncCursor)
	return state, nil
}

// Dismiss removes one item from the reader's inbox.
func (s *Service) Dismiss(ctx context.Context, inv invocation.Invocation, id model.NotificationID) error {
	userID, err := reader(inv)
	if err != nil {
		return err
	}
	if !id.IsValid() {
		return apperror.Invalid("request.invalid", "notification_id")
	}
	state, err := s.inbox.Dismiss(ctx, userID, []model.NotificationID{id})
	if err != nil {
		return storeErrors.Translate(err)
	}
	s.announce(ctx, userID, state.SyncCursor)
	return nil
}

func reader(inv invocation.Invocation) (model.UserID, error) {
	principal := inv.Principal()
	if principal.Validate() != nil {
		return "", access.InvalidTokenAppError()
	}
	return principal.UserID, nil
}

// announce tells the reader's other devices to sync, after the write
// committed. A failure only delays them until their next read.
func (s *Service) announce(ctx context.Context, userID model.UserID, syncCursor int64) {
	event, err := realtime.NewCurrentUserNotificationsChangedEvent(userID, syncCursor)
	if err == nil {
		err = s.publisher.Publish(ctx, event)
	}
	if err != nil {
		s.publisher.Report(ctx, "notification.inbox_changed", err)
	}
}
