// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// NotificationStore keeps each user's inbox. The store reads the time of
// every change from the database clock. Every change a reader should see
// takes a new change sequence value on that reader's row, so a client syncs
// from the highest value it holds.
//
// Publish, Resolve and the reader writes are idempotent: a domain event
// delivered twice, or a request sent twice, leaves the same state.
type NotificationStore interface {
	// Publish opens the group's item, or updates the open one, and adds the
	// recipients not already on it. An update that changes params marks the
	// item unread again for everyone on it when Renotify is set; one that
	// changes nothing touches no existing recipient, so the same news
	// delivered twice is one occurrence.
	Publish(context.Context, *NotificationPublication) (*NotificationChange, error)
	// Resolve closes the group's open item. Without one it changes nothing.
	Resolve(context.Context, string) (*NotificationChange, error)
	// ListOpenGroups pages the group keys of a kind's open items in key order,
	// after the given key, for producers that recompute the open set.
	ListOpenGroups(ctx context.Context, kind model.NotificationKind, after string, limit int) ([]string, error)

	ListInbox(context.Context, NotificationInboxQuery) (*NotificationInboxPage, error)
	ListChanges(context.Context, NotificationChangesQuery) (*NotificationChangesPage, error)
	// MarkRead returns ErrNotFound when the item is not in the user's inbox.
	MarkRead(context.Context, model.UserID, model.NotificationID) (*NotificationItem, error)
	// MarkAllRead marks read every item whose change sequence is at most upTo.
	MarkAllRead(context.Context, model.UserID, int64) (*NotificationInboxState, error)
	// Dismiss returns ErrNotFound when none of the items is in the inbox.
	Dismiss(context.Context, model.UserID, []model.NotificationID) (*NotificationDismissal, error)
	// Purge deletes up to limit recipient rows past retention, then the
	// notifications no recipient holds, and reports the rows deleted.
	Purge(context.Context, int) (int, error)

	// Names returns the display names a rendered notification needs.
	Names(context.Context, NotificationNameQuery) (*NotificationNames, error)
	// ListExamManagers pages the current managers of the sitting's exam, by
	// user ID. It is a superset; the caller checks each one's authority.
	ListExamManagers(context.Context, model.ExamSittingID, model.UserID, int) ([]model.UserID, error)
	// ListActionCandidates pages enabled users with a current binding to an
	// unarchived role that lists the action, by user ID. It is a superset;
	// the caller checks each one's authority at the resource.
	ListActionCandidates(context.Context, model.Action, model.UserID, int) ([]model.UserID, error)
	// ReconcileSittingAttention reads and applies the current sitting count
	// in one transaction. Recipients are a page of authorized managers.
	ReconcileSittingAttention(context.Context, *NotificationSittingProjection) (*NotificationChange, error)
	// SittingAttention counts what a sitting's managers are waiting on now.
	// It returns ErrNotFound for an unknown sitting.
	SittingAttention(context.Context, model.ExamSittingID) (*NotificationSittingAttention, error)
	// ListExpiringTokens pages, in ID order after the given ID, the enabled
	// personal access tokens of enabled users that expire within the window,
	// by the database clock.
	ListExpiringTokens(ctx context.Context, within time.Duration, after model.PersonalAccessTokenID, limit int) ([]NotificationExpiringToken, error)
	// MailFailing reports whether the newest delivery to finish failed.
	MailFailing(context.Context) (bool, error)
}

// NotificationExpiringToken is a token whose owner should renew it soon.
type NotificationExpiringToken struct {
	ID     model.PersonalAccessTokenID `db:"id"`
	UserID model.UserID                `db:"user_id"`
}

// NotificationSittingAttention is what the sitting notifications count. A
// sitting that is no longer open or paused has nothing waiting.
// NeedsAttention counts suspended candidates and unresolved integrity
// attention; failing checks come from time, not events, so the board alone
// shows them.
type NotificationSittingAttention struct {
	Live           bool
	HelpWaiting    int64
	NeedsAttention int64
}

// NotificationSittingProjection identifies one counted sitting notification.
type NotificationSittingProjection struct {
	SittingID  model.ExamSittingID
	ID         model.NotificationID
	Kind       model.NotificationKind
	Recipients []model.UserID
}

// NotificationPublication is one occurrence of news for some recipients.
// Notification.ID is used only when the group has no open item.
type NotificationPublication struct {
	Notification model.Notification
	Recipients   []model.UserID
	Renotify     bool
}

// NotificationChange names the open or resolved item and the users whose
// inbox changed, who get a realtime hint after commit.
type NotificationChange struct {
	NotificationID model.NotificationID
	Changed        []NotificationInboxCursor
}

// NotificationInboxCursor is a user's sync cursor after a change, in user ID
// order within a NotificationChange.
type NotificationInboxCursor struct {
	UserID     model.UserID
	SyncCursor int64
}

// NotificationItem is one notification as one reader holds it.
type NotificationItem struct {
	Notification model.Notification
	ChangeSeq    int64
	ReadAt       model.OptionalTime
	DismissedAt  model.OptionalTime
}

// NotificationListMaximum bounds one inbox or changes read, a page and the
// row that says another follows.
const NotificationListMaximum = 201

// NotificationPurgeMaximum bounds the rows one Purge deletes.
const NotificationPurgeMaximum = 10000

// NotificationInboxState is what a reader write leaves behind.
type NotificationInboxState struct {
	Unread     int
	SyncCursor int64
}

// NotificationDismissal is the inbox after a dismissal, and when the
// dismissed items left it.
type NotificationDismissal struct {
	NotificationInboxState
	DismissedAt time.Time
}

// NotificationInboxQuery pages undismissed items, newest first, after the
// keyset (AfterUpdatedAt, AfterID) when it is set.
type NotificationInboxQuery struct {
	UserID         model.UserID
	AfterUpdatedAt time.Time
	AfterID        model.NotificationID
	Limit          int
}

// NotificationInboxPage holds at most Limit items. Unread and SyncCursor
// describe the whole inbox at the time of the read.
type NotificationInboxPage struct {
	Items      []NotificationItem
	Unread     int
	SyncCursor int64
}

// NotificationChangesQuery pages the reader's rows whose change sequence is
// above After, oldest change first.
type NotificationChangesQuery struct {
	UserID model.UserID
	After  int64
	Limit  int
}

// NotificationChangesPage holds at most Limit items, including dismissed and
// resolved ones.
type NotificationChangesPage struct {
	Items []NotificationItem
}

// NotificationNameQuery lists what a page of notifications needs named.
type NotificationNameQuery struct {
	SittingIDs             []model.ExamSittingID
	RoleIDs                []model.RoleID
	DesktopRegistrationIDs []model.DesktopRegistrationID
}

// NotificationNames maps each found ID to its display name. A missing ID has
// no entry; the renderer falls back to neutral wording.
type NotificationNames struct {
	ExamTitles           map[model.ExamSittingID]string
	RoleNames            map[model.RoleID]string
	DesktopRegistrations map[model.DesktopRegistrationID]string
}
