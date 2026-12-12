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

const (
	// RecentItemsKept is how many items each person keeps; opening one more
	// removes the oldest.
	RecentItemsKept = 20
	// RecentItemRetention is how long an item is kept after it was last
	// opened.
	RecentItemRetention = 90 * 24 * time.Hour
)

// RecentItem is one item a person opened. The store checks only its shape:
// whether the person may still see the item is decided again on every read.
type RecentItem struct {
	Type     string
	ID       string
	OpenedAt time.Time
}

// RecentItemStore keeps what each person opened most recently. Every method
// acts on one person's own items.
type RecentItemStore interface {
	// Open records that the person opened the item now and keeps only
	// their newest RecentItemsKept. Opening an item again moves it first.
	Open(ctx context.Context, userID model.UserID, itemType, itemID string) error
	// List returns the person's items, newest first.
	List(ctx context.Context, userID model.UserID) ([]RecentItem, error)
	// Forget removes the named items, each only if it was not opened again
	// since it was listed.
	Forget(ctx context.Context, userID model.UserID, items []RecentItem) error
	// Clear removes all of the person's items.
	Clear(ctx context.Context, userID model.UserID) error
	// DeleteExpired removes up to limit items opened more than
	// RecentItemRetention ago, across everyone.
	DeleteExpired(ctx context.Context, limit int) (int64, error)
}
