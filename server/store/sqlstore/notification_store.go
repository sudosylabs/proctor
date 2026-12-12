// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Lock order: projection group when needed, notification row, then the inbox advisory locks of every
// affected user in user ID order. A reader write takes only its own inbox
// lock. Each inbox lock is held from the first change sequence value until
// commit, so one user's change values commit in order and a client that
// syncs after its highest value never skips one.

const (
	notificationRecipientsPerCall = 500
	notificationReadRetention     = 30 * 24 * time.Hour
	notificationRetention         = 90 * 24 * time.Hour
)

// SQLNotificationStore is the PostgreSQL adapter for user inboxes.
type SQLNotificationStore struct{ *SQLStore }

func newSQLNotificationStore(sqlStore *SQLStore) store.NotificationStore {
	return &SQLNotificationStore{SQLStore: sqlStore}
}

type notificationRow struct {
	ID         string       `db:"id"`
	Kind       string       `db:"kind"`
	GroupKey   string       `db:"group_key"`
	SubjectID  string       `db:"subject_id"`
	Params     []byte       `db:"params"`
	CreatedAt  time.Time    `db:"created_at"`
	UpdatedAt  time.Time    `db:"updated_at"`
	ResolvedAt sql.NullTime `db:"resolved_at"`
}

func (row notificationRow) model() (model.Notification, error) {
	notification := model.Notification{
		ID: model.NotificationID(row.ID), Kind: model.NotificationKind(row.Kind), GroupKey: row.GroupKey,
		SubjectID: row.SubjectID, CreatedAt: model.TimeUTC(row.CreatedAt), UpdatedAt: model.TimeUTC(row.UpdatedAt),
		ResolvedAt: optionalTime(row.ResolvedAt),
	}
	if err := json.Unmarshal(row.Params, &notification.Params); err != nil {
		return model.Notification{}, invalidPersistedState("notification", "params", err)
	}
	if err := notification.Validate(); err != nil {
		return model.Notification{}, invalidPersistedState("notification", "value", err)
	}
	return notification, nil
}

type notificationItemRow struct {
	notificationRow
	ChangeSeq   int64        `db:"change_seq"`
	ReadAt      sql.NullTime `db:"read_at"`
	DismissedAt sql.NullTime `db:"dismissed_at"`
}

func (row notificationItemRow) item() (store.NotificationItem, error) {
	notification, err := row.model()
	if err != nil {
		return store.NotificationItem{}, err
	}
	return store.NotificationItem{
		Notification: notification, ChangeSeq: row.ChangeSeq,
		ReadAt: optionalTime(row.ReadAt), DismissedAt: optionalTime(row.DismissedAt),
	}, nil
}

const notificationColumns = `n.id, n.kind, n.group_key, n.subject_id, n.params, n.created_at, n.updated_at, n.resolved_at`

const notificationItemColumns = notificationColumns + `, r.change_seq, r.read_at, r.dismissed_at`

func (s *SQLNotificationStore) Publish(ctx context.Context, input *store.NotificationPublication) (*store.NotificationChange, error) {
	if err := validateNotificationPublication(input); err != nil {
		return nil, err
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "publish notification", func(ctx context.Context, tx *sqlxTxWrapper) (*store.NotificationChange, error) {
		return publishNotification(ctx, tx, input, false)
	})
}

func publishNotification(ctx context.Context, tx *sqlxTxWrapper, input *store.NotificationPublication, onIncrease bool) (*store.NotificationChange, error) {
	kind := input.Notification.Kind
	if kind == model.NotificationRoleChanged || kind == model.NotificationMailDeliveryFailing {
		// Serialize the state check even before the first publication,
		// when there is no open notification row to lock yet.
		if err := lockAdvisory(ctx, tx, advisoryLockKey("notification-state", input.Notification.GroupKey)); err != nil {
			return nil, err
		}
	}
	open, err := lockOpenNotification(ctx, tx, input.Notification.GroupKey)
	if err != nil {
		return nil, err
	}
	if kind == model.NotificationRoleChanged {
		current, checkErr := currentRoleNotification(ctx, tx, input.Notification, open)
		if checkErr != nil || !current {
			return &store.NotificationChange{}, checkErr
		}
	}
	if kind == model.NotificationMailDeliveryFailing {
		failing, checkErr := mailFailing(ctx, tx)
		if checkErr != nil || !failing {
			return &store.NotificationChange{}, checkErr
		}
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	opened := open == nil
	if opened {
		if open, err = insertNotification(ctx, tx, input.Notification, now); err != nil {
			return nil, err
		}
		opened = open.ID == input.Notification.ID
	}

	// Existing readers are touched only when the news itself changed, so
	// the same news delivered again changes nothing.
	changed := !opened && !maps.Equal(open.Params, input.Notification.Params)
	var existing []model.UserID
	if changed {
		if existing, err = notificationReaders(ctx, tx, open.ID); err != nil {
			return nil, err
		}
	}
	added := slices.DeleteFunc(slices.Clone(input.Recipients), func(id model.UserID) bool { return slices.Contains(existing, id) })
	affected := append(slices.Clone(existing), added...)
	if err = lockInboxes(ctx, tx, affected); err != nil {
		return nil, err
	}

	users := []model.UserID{}
	if changed {
		params, paramsErr := input.Notification.ParamsJSON()
		if paramsErr != nil {
			return nil, store.NewErrInvalidInput("notification", "params", nil).Wrap(paramsErr)
		}
		if _, err = tx.Exec(ctx, `UPDATE notifications SET params = ?, updated_at = ? WHERE id = ?`,
			jsonValue(params), now, open.ID.String()); err != nil {
			return nil, fmt.Errorf("update notification: %w", err)
		}
		renotify := input.Renotify
		if onIncrease {
			before, _ := strconv.ParseInt(open.Params["count"], 10, 64)
			after, _ := strconv.ParseInt(input.Notification.Params["count"], 10, 64)
			renotify = after > before
		}
		var touched []model.UserID
		if touched, err = touchNotificationReaders(ctx, tx, open.ID, renotify); err != nil {
			return nil, err
		}
		users = append(users, touched...)
	}
	inserted, err := insertNotificationRecipients(ctx, tx, open.ID, added)
	if err != nil {
		return nil, err
	}
	users = append(users, inserted...)
	if err = trimInboxes(ctx, tx, users, now); err != nil {
		return nil, err
	}
	cursors, err := inboxCursors(ctx, tx, users)
	if err != nil {
		return nil, err
	}
	return &store.NotificationChange{NotificationID: open.ID, Changed: cursors}, nil
}

// A binding is never reopened. In particular, delivery of the original
// grant after its ending must not change the message or make it unread.
func currentRoleNotification(ctx context.Context, tx *sqlxTxWrapper, proposed model.Notification, open *model.Notification) (bool, error) {
	ended := proposed.Params["change"] == "ended"
	if !ended && open != nil && open.Params["change"] == "ended" {
		return false, nil
	}
	var current bool
	err := tx.Get(ctx, &current, `SELECT EXISTS (
		SELECT 1 FROM role_bindings WHERE id=? AND role_id=? AND
			CASE WHEN ? THEN end_at IS NOT NULL OR archived_at IS NOT NULL
			ELSE archived_at IS NULL AND (end_at IS NULL OR (end_at>start_at AND end_at>`+sqlClockNow+`)) END
	)`, proposed.SubjectID, proposed.Params["role_id"], ended, tx.clock().offsetMicroseconds())
	if err != nil {
		return false, fmt.Errorf("recheck role notification: %w", err)
	}
	return current, nil
}

func validateNotificationPublication(input *store.NotificationPublication) error {
	if input == nil || len(input.Recipients) > notificationRecipientsPerCall {
		return store.NewErrInvalidInput("notification", "publication", nil)
	}
	candidate := input.Notification.Clone()
	candidate.CreatedAt, candidate.UpdatedAt = time.Unix(1, 0), time.Unix(1, 0)
	candidate.ResolvedAt = model.OptionalTime{}
	if err := candidate.Validate(); err != nil {
		return store.NewErrInvalidInput("notification", "value", nil).Wrap(err)
	}
	seen := make(map[model.UserID]struct{}, len(input.Recipients))
	for _, id := range input.Recipients {
		if _, repeated := seen[id]; repeated || !id.IsValid() {
			return store.NewErrInvalidInput("notification", "recipients", nil)
		}
		seen[id] = struct{}{}
	}
	return nil
}

func lockOpenNotification(ctx context.Context, tx *sqlxTxWrapper, groupKey string) (*model.Notification, error) {
	var row notificationRow
	err := tx.Get(ctx, &row, `SELECT `+notificationColumns+` FROM notifications n
		WHERE n.group_key = ? AND n.resolved_at IS NULL FOR UPDATE`, groupKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock open notification: %w", err)
	}
	notification, err := row.model()
	if err != nil {
		return nil, err
	}
	return &notification, nil
}

// insertNotification opens the group. A concurrent publisher may have opened
// it first; then the existing item is locked and returned instead.
func insertNotification(ctx context.Context, tx *sqlxTxWrapper, proposed model.Notification, now time.Time) (*model.Notification, error) {
	notification := proposed.Clone()
	notification.CreatedAt, notification.UpdatedAt, notification.ResolvedAt = now, now, model.OptionalTime{}
	if err := notification.Validate(); err != nil {
		return nil, store.NewErrInvalidInput("notification", "value", nil).Wrap(err)
	}
	params, err := notification.ParamsJSON()
	if err != nil {
		return nil, store.NewErrInvalidInput("notification", "params", nil).Wrap(err)
	}
	result, err := tx.Exec(ctx, `INSERT INTO notifications (id, kind, group_key, subject_id, params, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (group_key) WHERE resolved_at IS NULL DO NOTHING`,
		notification.ID.String(), string(notification.Kind), notification.GroupKey, notification.SubjectID,
		jsonValue(params), now, now)
	if err != nil {
		return nil, fmt.Errorf("insert notification: %w", translateError("notification", notification.ID.String(), err))
	}
	if rows, _ := result.RowsAffected(); rows == 1 {
		return notification, nil
	}
	open, err := lockOpenNotification(ctx, tx, notification.GroupKey)
	if err != nil {
		return nil, err
	}
	if open == nil {
		return nil, store.NewErrConflict("notification", "group_key", nil)
	}
	return open, nil
}

func notificationReaders(ctx context.Context, tx *sqlxTxWrapper, id model.NotificationID) ([]model.UserID, error) {
	var users []model.UserID
	if err := tx.Select(ctx, &users, `SELECT user_id FROM notification_recipients WHERE notification_id = ? ORDER BY user_id`,
		id.String()); err != nil {
		return nil, fmt.Errorf("read notification readers: %w", err)
	}
	return users, nil
}

// lockInboxes takes each user's inbox lock in user ID order.
func lockInboxes(ctx context.Context, tx *sqlxTxWrapper, users []model.UserID) error {
	for _, id := range sortedUsers(users) {
		if err := lockAdvisory(ctx, tx, advisoryLockKey("notification-inbox", id.String())); err != nil {
			return fmt.Errorf("lock notification inbox: %w", err)
		}
	}
	return nil
}

// touchNotificationReaders gives every reader a new change value. Renotify
// makes the news unread again, including for a reader who dismissed it,
// because it happened again.
func touchNotificationReaders(ctx context.Context, tx *sqlxTxWrapper, id model.NotificationID, renotify bool) ([]model.UserID, error) {
	query := `UPDATE notification_recipients SET change_seq = nextval('notification_changes')
		WHERE notification_id = ? AND dismissed_at IS NULL RETURNING user_id`
	if renotify {
		query = `UPDATE notification_recipients
			SET change_seq = nextval('notification_changes'), read_at = NULL, dismissed_at = NULL
			WHERE notification_id = ? RETURNING user_id`
	}
	var users []model.UserID
	if err := tx.Select(ctx, &users, query, id.String()); err != nil {
		return nil, fmt.Errorf("touch notification readers: %w", err)
	}
	return users, nil
}

func insertNotificationRecipients(ctx context.Context, tx *sqlxTxWrapper, id model.NotificationID, users []model.UserID) ([]model.UserID, error) {
	if len(users) == 0 {
		return nil, nil
	}
	var inserted []model.UserID
	if err := tx.Select(ctx, &inserted, `INSERT INTO notification_recipients (user_id, notification_id, change_seq)
		SELECT recipient, ?, nextval('notification_changes')
		FROM unnest(?::text[]) AS recipient
		ORDER BY recipient
		ON CONFLICT (user_id, notification_id) DO NOTHING
		RETURNING user_id`, id.String(), pq.Array(idStrings(sortedUsers(users)))); err != nil {
		return nil, fmt.Errorf("insert notification recipients: %w", translateError("notification_recipient", id.String(), err))
	}
	return inserted, nil
}

// trimInboxes dismisses what lies beyond each inbox's limit: read or resolved
// items first, oldest first, then the oldest unread ones. Dismissing rather
// than deleting lets every device see the item go.
func trimInboxes(ctx context.Context, tx *sqlxTxWrapper, users []model.UserID, now time.Time) error {
	if len(users) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE notification_recipients r
		SET dismissed_at = ?, change_seq = nextval('notification_changes')
		FROM (
			SELECT ranked.user_id, ranked.notification_id FROM (
				SELECT r.user_id, r.notification_id, row_number() OVER (
					PARTITION BY r.user_id
					ORDER BY (r.read_at IS NULL AND n.resolved_at IS NULL) DESC, n.updated_at DESC, n.id DESC
				) AS position
				FROM notification_recipients r
				JOIN notifications n ON n.id = r.notification_id
				WHERE r.user_id = ANY(?) AND r.dismissed_at IS NULL
			) ranked
			WHERE ranked.position > ?
		) beyond
		WHERE r.user_id = beyond.user_id AND r.notification_id = beyond.notification_id`,
		now, pq.Array(idStrings(sortedUsers(users))), model.NotificationInboxMaximum)
	if err != nil {
		return fmt.Errorf("trim notification inboxes: %w", err)
	}
	return nil
}

func (s *SQLNotificationStore) Resolve(ctx context.Context, groupKey string) (*store.NotificationChange, error) {
	if groupKey == "" || len(groupKey) > model.NotificationGroupKeyMaxLength {
		return nil, store.NewErrInvalidInput("notification", "group_key", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "resolve notification", func(ctx context.Context, tx *sqlxTxWrapper) (*store.NotificationChange, error) {
		return resolveNotification(ctx, tx, groupKey)
	})
}

func resolveNotification(ctx context.Context, tx *sqlxTxWrapper, groupKey string) (*store.NotificationChange, error) {
	open, err := lockOpenNotification(ctx, tx, groupKey)
	if err != nil || open == nil {
		return &store.NotificationChange{}, err
	}
	if open.Kind == model.NotificationMailDeliveryFailing {
		// The recovery task may have observed healthy mail before a newer
		// failure was published. Recheck while holding the open row.
		failing, checkErr := mailFailing(ctx, tx)
		if checkErr != nil || failing {
			return &store.NotificationChange{}, checkErr
		}
	}
	changed, err := resolveNotifications(ctx, tx, []model.NotificationID{open.ID})
	if err != nil {
		return nil, err
	}
	cursors, err := inboxCursors(ctx, tx, changed)
	if err != nil {
		return nil, err
	}
	return &store.NotificationChange{NotificationID: open.ID, Changed: cursors}, nil
}

func (s *SQLNotificationStore) ListOpenGroups(ctx context.Context, kind model.NotificationKind, after string, limit int) ([]string, error) {
	if !kind.IsValid() || limit < 1 || limit > notificationRecipientsPerCall {
		return nil, store.NewErrInvalidInput("notification", "open_groups", nil)
	}
	groups := []string{}
	// The open-group index holds only open items, in key order.
	if err := s.GetMaster().Select(ctx, &groups, `SELECT group_key FROM notifications
		WHERE resolved_at IS NULL AND kind = ? AND group_key > ?
		ORDER BY group_key LIMIT ?`, string(kind), after, limit); err != nil {
		return nil, fmt.Errorf("list open notification groups: %w", err)
	}
	return groups, nil
}

// inboxCursors reads each changed user's newest change. The caller holds
// their inbox locks, so no later change can commit before this one.
func inboxCursors(ctx context.Context, tx *sqlxTxWrapper, users []model.UserID) ([]store.NotificationInboxCursor, error) {
	cursors := []store.NotificationInboxCursor{}
	if len(users) == 0 {
		return cursors, nil
	}
	var rows []struct {
		UserID     model.UserID `db:"user_id"`
		SyncCursor int64        `db:"sync_cursor"`
	}
	if err := tx.Select(ctx, &rows, `SELECT user_id, MAX(change_seq) AS sync_cursor
		FROM notification_recipients WHERE user_id = ANY(?)
		GROUP BY user_id ORDER BY user_id`, pq.Array(idStrings(sortedUsers(users)))); err != nil {
		return nil, fmt.Errorf("read notification inbox cursors: %w", err)
	}
	for _, row := range rows {
		cursors = append(cursors, store.NotificationInboxCursor{UserID: row.UserID, SyncCursor: row.SyncCursor})
	}
	return cursors, nil
}

// resolveNotifications closes locked open items. Their place in the inbox
// stays where it was; resolving is not news.
func resolveNotifications(ctx context.Context, tx *sqlxTxWrapper, ids []model.NotificationID) ([]model.UserID, error) {
	idArray := pq.Array(idStrings(ids))
	var readers []model.UserID
	if err := tx.Select(ctx, &readers, `SELECT DISTINCT user_id FROM notification_recipients
		WHERE notification_id = ANY(?) AND dismissed_at IS NULL`, idArray); err != nil {
		return nil, fmt.Errorf("read notification readers: %w", err)
	}
	if err := lockInboxes(ctx, tx, readers); err != nil {
		return nil, err
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `UPDATE notifications SET resolved_at = GREATEST(?, created_at) WHERE id = ANY(?)`,
		now, idArray); err != nil {
		return nil, fmt.Errorf("resolve notifications: %w", err)
	}
	var changed []model.UserID
	if err = tx.Select(ctx, &changed, `UPDATE notification_recipients SET change_seq = nextval('notification_changes')
		WHERE notification_id = ANY(?) AND dismissed_at IS NULL RETURNING user_id`, idArray); err != nil {
		return nil, fmt.Errorf("touch resolved notification readers: %w", err)
	}
	return sortedUsers(changed), nil
}

func (s *SQLNotificationStore) ListInbox(ctx context.Context, query store.NotificationInboxQuery) (*store.NotificationInboxPage, error) {
	if !query.UserID.IsValid() || query.Limit < 1 || query.Limit > store.NotificationListMaximum ||
		query.AfterUpdatedAt.IsZero() != query.AfterID.IsZero() || !query.AfterID.IsZero() && !query.AfterID.IsValid() {
		return nil, store.NewErrInvalidInput("notification", "inbox_query", nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*store.NotificationInboxPage](false, nil),
		func(ctx context.Context, tx *sqlxTxWrapper) (*store.NotificationInboxPage, error) {
			return readInboxSnapshot(ctx, tx, query)
		})
}

func readInboxSnapshot(ctx context.Context, tx sqlxExecutor, query store.NotificationInboxQuery) (*store.NotificationInboxPage, error) {
	if _, err := tx.Exec(ctx, `SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY`); err != nil {
		return nil, fmt.Errorf("start notification inbox snapshot: %w", err)
	}
	sqlQuery, args := notificationInboxQuery(query)
	items, err := selectNotificationItems(ctx, tx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	state, err := inboxState(ctx, tx, query.UserID)
	if err != nil {
		return nil, err
	}
	return &store.NotificationInboxPage{Items: items, Unread: state.Unread, SyncCursor: state.SyncCursor}, nil
}

// notificationInboxQuery reads a page of undismissed items. The inbox index
// bounds the rows it reads to the inbox cap; they are joined and sorted.
func notificationInboxQuery(query store.NotificationInboxQuery) (string, []any) {
	sqlQuery := `SELECT ` + notificationItemColumns + ` FROM notification_recipients r
		JOIN notifications n ON n.id = r.notification_id
		WHERE r.user_id = ? AND r.dismissed_at IS NULL`
	args := []any{query.UserID.String()}
	if !query.AfterID.IsZero() {
		sqlQuery += ` AND (n.updated_at, n.id) < (?, ?)`
		args = append(args, query.AfterUpdatedAt, query.AfterID.String())
	}
	return sqlQuery + ` ORDER BY n.updated_at DESC, n.id DESC LIMIT ?`, append(args, query.Limit)
}

func (s *SQLNotificationStore) ListChanges(ctx context.Context, query store.NotificationChangesQuery) (*store.NotificationChangesPage, error) {
	if !query.UserID.IsValid() || query.After < 0 || query.Limit < 1 || query.Limit > store.NotificationListMaximum {
		return nil, store.NewErrInvalidInput("notification", "changes_query", nil)
	}
	items, err := selectNotificationItems(ctx, s.GetMaster(), `SELECT `+notificationItemColumns+` FROM notification_recipients r
		JOIN notifications n ON n.id = r.notification_id
		WHERE r.user_id = ? AND r.change_seq > ?
		ORDER BY r.change_seq LIMIT ?`, query.UserID.String(), query.After, query.Limit)
	if err != nil {
		return nil, err
	}
	return &store.NotificationChangesPage{Items: items}, nil
}

func selectNotificationItems(ctx context.Context, executor sqlxExecutor, query string, args ...any) ([]store.NotificationItem, error) {
	var rows []notificationItemRow
	if err := executor.Select(ctx, &rows, query, args...); err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	items := make([]store.NotificationItem, 0, len(rows))
	for _, row := range rows {
		item, err := row.item()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func inboxState(ctx context.Context, executor sqlxExecutor, userID model.UserID) (*store.NotificationInboxState, error) {
	var state struct {
		Unread     int   `db:"unread"`
		SyncCursor int64 `db:"sync_cursor"`
	}
	// The count reads undismissed rows only, and the cursor is the top of
	// the change index, so neither grows with dismissed rows awaiting purge.
	if err := executor.Get(ctx, &state, `SELECT
			(SELECT COUNT(*) FROM notification_recipients r
				JOIN notifications n ON n.id = r.notification_id
				WHERE r.user_id = ? AND r.dismissed_at IS NULL AND r.read_at IS NULL AND n.resolved_at IS NULL) AS unread,
			COALESCE((SELECT MAX(change_seq) FROM notification_recipients WHERE user_id = ?), 0) AS sync_cursor`,
		userID.String(), userID.String()); err != nil {
		return nil, fmt.Errorf("read notification inbox state: %w", err)
	}
	return &store.NotificationInboxState{Unread: state.Unread, SyncCursor: state.SyncCursor}, nil
}

func (s *SQLNotificationStore) MarkRead(ctx context.Context, userID model.UserID, id model.NotificationID) (*store.NotificationItem, error) {
	if !userID.IsValid() || !id.IsValid() {
		return nil, store.NewErrInvalidInput("notification", "id", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "mark notification read", func(ctx context.Context, tx *sqlxTxWrapper) (*store.NotificationItem, error) {
		if err := lockInboxes(ctx, tx, []model.UserID{userID}); err != nil {
			return nil, err
		}
		now, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE notification_recipients
			SET read_at = ?, change_seq = nextval('notification_changes')
			WHERE user_id = ? AND notification_id = ? AND read_at IS NULL`, now, userID.String(), id.String()); err != nil {
			return nil, fmt.Errorf("mark notification read: %w", err)
		}
		items, err := selectNotificationItems(ctx, tx, `SELECT `+notificationItemColumns+` FROM notification_recipients r
			JOIN notifications n ON n.id = r.notification_id
			WHERE r.user_id = ? AND r.notification_id = ?`, userID.String(), id.String())
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, store.NewErrNotFound("notification", id.String())
		}
		return &items[0], nil
	})
}

func (s *SQLNotificationStore) MarkAllRead(ctx context.Context, userID model.UserID, upTo int64) (*store.NotificationInboxState, error) {
	if !userID.IsValid() || upTo < 0 {
		return nil, store.NewErrInvalidInput("notification", "up_to", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "mark notifications read",
		func(ctx context.Context, tx *sqlxTxWrapper) (*store.NotificationInboxState, error) {
			if err := lockInboxes(ctx, tx, []model.UserID{userID}); err != nil {
				return nil, err
			}
			now, err := databaseWallTime(ctx, tx)
			if err != nil {
				return nil, err
			}
			if _, err = tx.Exec(ctx, `UPDATE notification_recipients
			SET read_at = ?, change_seq = nextval('notification_changes')
			WHERE user_id = ? AND change_seq <= ? AND read_at IS NULL AND dismissed_at IS NULL`,
				now, userID.String(), upTo); err != nil {
				return nil, fmt.Errorf("mark notifications read: %w", err)
			}
			return inboxState(ctx, tx, userID)
		})
}

func (s *SQLNotificationStore) Dismiss(ctx context.Context, userID model.UserID, ids []model.NotificationID) (*store.NotificationDismissal, error) {
	if !userID.IsValid() || len(ids) == 0 || len(ids) > notificationRecipientsPerCall {
		return nil, store.NewErrInvalidInput("notification", "ids", nil)
	}
	for _, id := range ids {
		if !id.IsValid() {
			return nil, store.NewErrInvalidInput("notification", "ids", nil)
		}
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "dismiss notifications",
		func(ctx context.Context, tx *sqlxTxWrapper) (*store.NotificationDismissal, error) {
			if err := lockInboxes(ctx, tx, []model.UserID{userID}); err != nil {
				return nil, err
			}
			now, err := databaseWallTime(ctx, tx)
			if err != nil {
				return nil, err
			}
			var held int
			if err = tx.Get(ctx, &held, `SELECT COUNT(*) FROM notification_recipients WHERE user_id = ? AND notification_id = ANY(?)`,
				userID.String(), pq.Array(idStrings(ids))); err != nil {
				return nil, fmt.Errorf("read dismissed notifications: %w", err)
			}
			if held == 0 {
				return nil, store.NewErrNotFound("notification", ids[0].String())
			}
			if _, err = tx.Exec(ctx, `UPDATE notification_recipients
			SET dismissed_at = ?, change_seq = nextval('notification_changes')
			WHERE user_id = ? AND notification_id = ANY(?) AND dismissed_at IS NULL`,
				now, userID.String(), pq.Array(idStrings(ids))); err != nil {
				return nil, fmt.Errorf("dismiss notifications: %w", err)
			}
			state, err := inboxState(ctx, tx, userID)
			if err != nil {
				return nil, err
			}
			return &store.NotificationDismissal{NotificationInboxState: *state, DismissedAt: now}, nil
		})
}

// Purge deletes a reader's row 30 days after it was read, dismissed or
// resolved, and any row 90 days after its notification was created. Deleting
// is no change a client must see: dismissed rows have already said goodbye,
// and the rest are past any inbox a client keeps.
func (s *SQLNotificationStore) Purge(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > store.NotificationPurgeMaximum {
		return 0, store.NewErrInvalidInput("notification", "limit", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "purge notifications", func(ctx context.Context, tx *sqlxTxWrapper) (int, error) {
		now, err := databaseWallTime(ctx, tx)
		if err != nil {
			return 0, err
		}
		settled, expired := now.Add(-notificationReadRetention), now.Add(-notificationRetention)
		result, err := tx.Exec(ctx, `DELETE FROM notification_recipients r
			USING (
				SELECT r.user_id, r.notification_id
				FROM notification_recipients r
				JOIN notifications n ON n.id = r.notification_id
				WHERE n.created_at < ?
					OR COALESCE(r.dismissed_at, r.read_at, n.resolved_at) < ?
					OR r.dismissed_at < ? OR r.read_at < ? OR n.resolved_at < ?
				LIMIT ?
				FOR UPDATE OF r SKIP LOCKED
			) old
			WHERE r.user_id = old.user_id AND r.notification_id = old.notification_id`,
			expired, settled, settled, settled, settled, limit)
		if err != nil {
			return 0, fmt.Errorf("purge notification recipients: %w", err)
		}
		recipients, _ := result.RowsAffected()
		result, err = tx.Exec(ctx, `DELETE FROM notifications n
			USING (
				SELECT n.id FROM notifications n
				WHERE (n.resolved_at IS NOT NULL OR n.created_at < ?)
					AND NOT EXISTS (SELECT 1 FROM notification_recipients r WHERE r.notification_id = n.id)
				LIMIT ?
				FOR UPDATE OF n SKIP LOCKED
			) orphan
			WHERE n.id = orphan.id`, expired, limit)
		if err != nil {
			return 0, fmt.Errorf("purge notifications: %w", err)
		}
		notifications, _ := result.RowsAffected()
		return int(recipients + notifications), nil
	})
}

func (s *SQLNotificationStore) Names(ctx context.Context, query store.NotificationNameQuery) (*store.NotificationNames, error) {
	names := &store.NotificationNames{
		ExamTitles:           map[model.ExamSittingID]string{},
		RoleNames:            map[model.RoleID]string{},
		DesktopRegistrations: map[model.DesktopRegistrationID]string{},
	}
	type pair struct {
		ID   string `db:"id"`
		Name string `db:"name"`
	}
	read := func(label, query string, ids []string, put func(pair)) error {
		if len(ids) == 0 {
			return nil
		}
		var rows []pair
		if err := s.GetMaster().Select(ctx, &rows, query, pq.Array(ids)); err != nil {
			return fmt.Errorf("read %s names: %w", label, err)
		}
		for _, row := range rows {
			put(row)
		}
		return nil
	}
	err := errors.Join(
		read("exam", `SELECT s.id, r.title AS name FROM exam_sittings s
			JOIN exam_revisions r ON r.id = s.exam_revision_id WHERE s.id = ANY(?)`,
			idStrings(query.SittingIDs), func(p pair) { names.ExamTitles[model.ExamSittingID(p.ID)] = p.Name }),
		read("role", `SELECT id, display_name AS name FROM roles WHERE id = ANY(?)`,
			idStrings(query.RoleIDs), func(p pair) { names.RoleNames[model.RoleID(p.ID)] = p.Name }),
		read("Desktop registration", `SELECT id, display_name AS name FROM desktop_registrations WHERE id = ANY(?)`,
			idStrings(query.DesktopRegistrationIDs), func(p pair) {
				names.DesktopRegistrations[model.DesktopRegistrationID(p.ID)] = p.Name
			}),
	)
	if err != nil {
		return nil, err
	}
	return names, nil
}

func (s *SQLNotificationStore) ListExamManagers(ctx context.Context, sittingID model.ExamSittingID, after model.UserID, limit int) ([]model.UserID, error) {
	if !sittingID.IsValid() || !after.IsZero() && !after.IsValid() || limit < 1 || limit > notificationRecipientsPerCall {
		return nil, store.NewErrInvalidInput("notification", "audience", nil)
	}
	var users []model.UserID
	if err := s.GetMaster().Select(ctx, &users, `SELECT m.user_id FROM exam_sittings s
		JOIN exam_managers m ON m.exam_id = s.exam_id
		JOIN users u ON u.id = m.user_id AND u.disabled_at IS NULL
		WHERE s.id = ? AND m.user_id > ?
		ORDER BY m.user_id LIMIT ?`, sittingID.String(), after.String(), limit); err != nil {
		return nil, fmt.Errorf("list exam managers: %w", err)
	}
	return users, nil
}

func (s *SQLNotificationStore) ListActionCandidates(ctx context.Context, action model.Action, after model.UserID, limit int) ([]model.UserID, error) {
	if _, known := model.DefinitionForAction(action); !known || !after.IsZero() && !after.IsValid() || limit < 1 || limit > notificationRecipientsPerCall {
		return nil, store.NewErrInvalidInput("notification", "audience", nil)
	}
	now, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	var users []model.UserID
	if err = s.GetMaster().Select(ctx, &users, `SELECT DISTINCT b.user_id FROM role_bindings b
		JOIN roles r ON r.id = b.role_id AND r.archived_at IS NULL
		JOIN users u ON u.id = b.user_id AND u.disabled_at IS NULL
		WHERE b.archived_at IS NULL AND b.start_at <= ? AND (b.end_at IS NULL OR b.end_at > ?)
			AND ? = ANY(r.permissions) AND b.user_id > ?
		ORDER BY b.user_id LIMIT ?`, now, now, string(action), after.String(), limit); err != nil {
		return nil, fmt.Errorf("list action holders: %w", err)
	}
	return users, nil
}

func sortedUsers(users []model.UserID) []model.UserID {
	sorted := slices.Clone(users)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

// sittingAttention is what the sitting notifications count. A sitting that is
// no longer open or paused has nothing waiting. NeedsAttention counts
// suspended candidates and unresolved integrity attention; failing checks
// come from time, not events, so the board alone shows them.
type sittingAttention struct {
	Live           bool
	HelpWaiting    int64
	NeedsAttention int64
}

func countSittingAttention(ctx context.Context, tx *sqlxTxWrapper, sittingID model.ExamSittingID) (*sittingAttention, error) {
	state, err := getOne[string](ctx, tx, "exam_sitting", sittingID.String(), `SELECT state FROM exam_sittings WHERE id = ?`, sittingID.String())
	if err != nil {
		return nil, err
	}
	result := &sittingAttention{Live: state == string(model.ExamSittingOpen) || state == string(model.ExamSittingPaused)}
	if !result.Live {
		return result, nil
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	cte, args := candidateStatusCTE(now, "",
		`SELECT id, class_id, state, scheduled_start_at, opened_at FROM exam_sittings WHERE id = ?`, sittingID.String())
	var counts struct {
		HelpWaiting    int64 `db:"help_waiting"`
		NeedsAttention int64 `db:"needs_attention"`
	}
	if err = tx.Get(ctx, &counts, cte+`
		SELECT COUNT(*) FILTER (WHERE status.help_request_id IS NOT NULL) AS help_waiting,
			COUNT(*) FILTER (WHERE status.suspension_id IS NOT NULL OR status.integrity_attention_count > 0) AS needs_attention
		FROM candidate_status status`, args...); err != nil {
		return nil, fmt.Errorf("count sitting attention: %w", err)
	}
	result.HelpWaiting, result.NeedsAttention = counts.HelpWaiting, counts.NeedsAttention
	return result, nil
}

// ReconcileSittingAttention serializes the read and update by the group key,
// including when the group has no open row.
func (s *SQLNotificationStore) ReconcileSittingAttention(ctx context.Context, input *store.NotificationSittingProjection) (*store.NotificationChange, error) {
	if input == nil || !input.SittingID.IsValid() || !input.ID.IsValid() {
		return nil, store.NewErrInvalidInput("notification", "sitting_projection", nil)
	}
	var suffix string
	switch input.Kind {
	case model.NotificationExamSittingHelpWaiting:
		suffix = "help"
	case model.NotificationExamSittingNeedsAttention:
		suffix = "attention"
	default:
		return nil, store.NewErrInvalidInput("notification", "sitting_projection_kind", nil)
	}
	group := "exam_sitting:" + input.SittingID.String() + ":" + suffix
	return runSQLTransaction(ctx, s.GetMaster().Begin, "reconcile sitting attention", func(ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.NotificationChange, error) {
		if err := lockAdvisory(ctx, tx, advisoryLockKey("notification-sitting", group)); err != nil {
			return nil, err
		}
		attention, err := countSittingAttention(ctx, tx, input.SittingID)
		if store.IsNotFound(err) {
			return resolveNotification(ctx, tx, group)
		}
		if err != nil {
			return nil, err
		}
		count := attention.HelpWaiting
		if input.Kind == model.NotificationExamSittingNeedsAttention {
			count = attention.NeedsAttention
		}
		if !attention.Live || count == 0 {
			return resolveNotification(ctx, tx, group)
		}
		if len(input.Recipients) == 0 {
			return &store.NotificationChange{}, nil
		}
		publication := &store.NotificationPublication{
			Notification: model.Notification{ID: input.ID, Kind: input.Kind, GroupKey: group, SubjectID: input.SittingID.String(),
				Params: map[string]string{"count": strconv.FormatInt(count, 10)}},
			Recipients: input.Recipients,
		}
		if err = validateNotificationPublication(publication); err != nil {
			return nil, err
		}
		return publishNotification(ctx, tx, publication, true)
	})
}

func (s *SQLNotificationStore) ListExpiringTokens(
	ctx context.Context, within time.Duration, after model.PersonalAccessTokenID, limit int,
) ([]store.NotificationExpiringToken, error) {
	if within <= 0 || !after.IsZero() && !after.IsValid() || limit < 1 || limit > notificationRecipientsPerCall {
		return nil, store.NewErrInvalidInput("notification", "expiring_tokens", nil)
	}
	db := s.GetMaster()
	now, err := databaseWallTime(ctx, db)
	if err != nil {
		return nil, err
	}
	tokens := []store.NotificationExpiringToken{}
	if err = db.Select(ctx, &tokens, `SELECT t.id, t.user_id
		FROM personal_access_tokens t
		JOIN users u ON u.id = t.user_id AND u.disabled_at IS NULL
		WHERE t.archived_at IS NULL AND t.disabled_at IS NULL AND t.revoked_at IS NULL
			AND t.expires_at > ? AND t.expires_at <= ? AND t.id > ?
		ORDER BY t.id LIMIT ?`, now, now.Add(within), after.String(), limit); err != nil {
		return nil, fmt.Errorf("list expiring personal access tokens: %w", err)
	}
	return tokens, nil
}

func (s *SQLNotificationStore) MailFailing(ctx context.Context) (bool, error) {
	return mailFailing(ctx, s.GetMaster())
}

func mailFailing(ctx context.Context, db sqlxExecutor) (bool, error) {
	var failing bool
	// Each newest-of-state lookup is one step down the terminal retention
	// index; a delivery's update time is when it finished.
	if err := db.Get(ctx, &failing, `SELECT COALESCE(
		(SELECT max(updated_at) FROM mail_deliveries WHERE state = ?) >
		COALESCE((SELECT max(updated_at) FROM mail_deliveries WHERE state = ?), '-infinity'::timestamptz),
		false)`, string(model.MailDeliveryFailed), string(model.MailDeliveryAccepted)); err != nil {
		return false, fmt.Errorf("read mail outcome: %w", err)
	}
	return failing, nil
}
