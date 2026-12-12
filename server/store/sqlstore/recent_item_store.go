// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLRecentItemStore keeps user_recent_items.
type SQLRecentItemStore struct {
	*SQLStore
}

func newSQLRecentItemStore(sqlStore *SQLStore) store.RecentItemStore {
	return &SQLRecentItemStore{SQLStore: sqlStore}
}

// Open writes and trims in one transaction. Two devices opening items at
// the same instant may each miss the other's new row and leave one extra;
// List still returns RecentItemsKept, and the next Open trims it.
func (s SQLRecentItemStore) Open(ctx context.Context, userID model.UserID, itemType, itemID string) error {
	if !userID.IsValid() || !model.IsValidOpaqueID(itemID) || itemType == "" {
		return store.NewErrInvalidInput("recent_item", "item", nil)
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "open recent item", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO user_recent_items (user_id, item_type, item_id, opened_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, item_type, item_id) DO UPDATE SET opened_at = GREATEST(user_recent_items.opened_at, EXCLUDED.opened_at)`,
			userID.String(), itemType, itemID, at); err != nil {
			return struct{}{}, fmt.Errorf("record recent item: %w", err)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM user_recent_items WHERE user_id = ? AND (item_type, item_id) IN (
				SELECT item_type, item_id FROM user_recent_items WHERE user_id = ?
				ORDER BY opened_at DESC, item_type, item_id OFFSET ?)`,
			userID.String(), userID.String(), store.RecentItemsKept); err != nil {
			return struct{}{}, fmt.Errorf("trim recent items: %w", err)
		}
		return struct{}{}, nil
	})
	return err
}

func (s SQLRecentItemStore) List(ctx context.Context, userID model.UserID) ([]store.RecentItem, error) {
	if !userID.IsValid() {
		return nil, store.NewErrInvalidInput("recent_item", "user_id", nil)
	}
	var rows []struct {
		Type     string    `db:"item_type"`
		ID       string    `db:"item_id"`
		OpenedAt time.Time `db:"opened_at"`
	}
	if err := s.GetMaster().Select(ctx, &rows, `SELECT item_type, item_id, opened_at FROM user_recent_items
		WHERE user_id = ? ORDER BY opened_at DESC, item_type, item_id LIMIT ?`, userID.String(), store.RecentItemsKept); err != nil {
		return nil, fmt.Errorf("list recent items: %w", err)
	}
	items := make([]store.RecentItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, store.RecentItem{Type: row.Type, ID: row.ID, OpenedAt: model.TimeUTC(row.OpenedAt)})
	}
	return items, nil
}

func (s SQLRecentItemStore) Forget(ctx context.Context, userID model.UserID, items []store.RecentItem) error {
	if !userID.IsValid() || len(items) > store.RecentItemsKept*2 {
		return store.NewErrInvalidInput("recent_item", "items", nil)
	}
	for _, item := range items {
		if _, err := s.GetMaster().Exec(ctx, `DELETE FROM user_recent_items
			WHERE user_id = ? AND item_type = ? AND item_id = ? AND opened_at = ?`,
			userID.String(), item.Type, item.ID, item.OpenedAt); err != nil {
			return fmt.Errorf("forget recent item: %w", err)
		}
	}
	return nil
}

func (s SQLRecentItemStore) Clear(ctx context.Context, userID model.UserID) error {
	if !userID.IsValid() {
		return store.NewErrInvalidInput("recent_item", "user_id", nil)
	}
	if _, err := s.GetMaster().Exec(ctx, `DELETE FROM user_recent_items WHERE user_id = ?`, userID.String()); err != nil {
		return fmt.Errorf("clear recent items: %w", err)
	}
	return nil
}

func (s SQLRecentItemStore) DeleteExpired(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 500 {
		return 0, store.NewErrInvalidInput("recent_item", "limit", limit)
	}
	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return 0, err
	}
	result, err := s.GetMaster().Exec(ctx, `WITH expired AS (
			SELECT ctid FROM user_recent_items
			WHERE opened_at <= ?
			ORDER BY opened_at
			FOR UPDATE SKIP LOCKED
			LIMIT ?
		)
		DELETE FROM user_recent_items AS items USING expired
		WHERE items.ctid = expired.ctid`, at.Add(-store.RecentItemRetention), limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired recent items: %w", err)
	}
	return result.RowsAffected()
}
