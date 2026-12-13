// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestRecentItemStore checks that each person keeps their own newest items.
func TestRecentItemStore(t *testing.T, ss store.Store) {
	t.Run("KeepsTheNewestPerPerson", func(t *testing.T) { testRecentItemsKeepTheNewest(t, ss) })
	t.Run("ForgetsOnlyWhatWasNotOpenedAgain", func(t *testing.T) { testRecentItemsForget(t, ss) })
}

func recentItemUser(t *testing.T, ctx context.Context, ss store.Store) model.UserID {
	t.Helper()
	user, err := createUser(t, ctx, ss, newUser())
	require.NoError(t, err)
	return user.ID
}

func recentItemIDs(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID) []string {
	t.Helper()
	items, err := ss.RecentItem().List(ctx, userID)
	require.NoError(t, err)
	ids := []string{}
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func testRecentItemsKeepTheNewest(t *testing.T, ss store.Store) {
	ctx := context.Background()
	person, other := recentItemUser(t, ctx, ss), recentItemUser(t, ctx, ss)
	opened := []string{}
	for range store.RecentItemsKept + 2 {
		id := model.NewID()
		require.NoError(t, ss.RecentItem().Open(ctx, person, "class", id))
		opened = append([]string{id}, opened...)
	}
	require.Equal(t, opened[:store.RecentItemsKept], recentItemIDs(t, ctx, ss, person), "the two oldest are gone")

	oldest := opened[store.RecentItemsKept-1]
	require.NoError(t, ss.RecentItem().Open(ctx, person, "class", oldest))
	require.Equal(t, oldest, recentItemIDs(t, ctx, ss, person)[0], "opening an item again moves it first")
	require.NoError(t, ss.RecentItem().Open(ctx, person, "user", oldest))
	require.Len(t, recentItemIDs(t, ctx, ss, person), store.RecentItemsKept, "the same ID of another type is another item")

	require.Empty(t, recentItemIDs(t, ctx, ss, other), "items are each person's own")
	require.NoError(t, ss.RecentItem().Open(ctx, other, "class", oldest))
	require.NoError(t, ss.RecentItem().Clear(ctx, person))
	require.Empty(t, recentItemIDs(t, ctx, ss, person))
	require.Equal(t, []string{oldest}, recentItemIDs(t, ctx, ss, other), "clearing keeps another person's items")

	var invalid *store.ErrInvalidInput
	require.ErrorAs(t, ss.RecentItem().Open(ctx, person, "class", "not-an-id"), &invalid)
}

func testRecentItemsForget(t *testing.T, ss store.Store) {
	ctx := context.Background()
	person := recentItemUser(t, ctx, ss)
	kept, gone := model.NewID(), model.NewID()
	require.NoError(t, ss.RecentItem().Open(ctx, person, "role", kept))
	require.NoError(t, ss.RecentItem().Open(ctx, person, "role", gone))
	listed, err := ss.RecentItem().List(ctx, person)
	require.NoError(t, err)

	// Reopened after the list was read: a read that decided to forget the
	// earlier opening must not remove the newer one.
	require.NoError(t, ss.RecentItem().Open(ctx, person, "role", kept))
	reopened, err := ss.RecentItem().List(ctx, person)
	require.NoError(t, err)
	if reopened[0].OpenedAt.Equal(listed[1].OpenedAt) {
		t.Skip("the database clock did not move between the two openings")
	}
	require.NoError(t, ss.RecentItem().Forget(ctx, person, listed))
	require.Equal(t, []string{kept}, recentItemIDs(t, ctx, ss, person))
}
