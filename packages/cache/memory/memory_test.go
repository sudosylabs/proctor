// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package memory_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/cache"
	"github.com/sudosylabs/proctor/packages/cache/cachetest"
	"github.com/sudosylabs/proctor/packages/cache/memory"
)

func TestConformance(t *testing.T) {
	cachetest.Run(t, func(t *testing.T) cache.Store[string] {
		t.Helper()
		store, err := memory.New(cache.StringCodec())
		require.NoError(t, err)
		return store
	})
}

func TestValueExpiresAtItsDeadline(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := memory.New(cache.StringCodec(), memory.Config{MaxEntries: 10, MaxBytes: 1024})
	require.NoError(t, err)
	now := time.Now()
	memory.SetClock(store, func() time.Time { return now })
	require.NoError(t, store.Set(ctx, "expiring", "value", cache.SetOptions{TTL: time.Second}))
	now = now.Add(time.Second - time.Nanosecond)
	value, err := store.Get(ctx, "expiring")
	require.NoError(t, err)
	require.Equal(t, "value", value)
	now = now.Add(time.Nanosecond)
	_, err = store.Get(ctx, "expiring")
	require.ErrorIs(t, err, cache.ErrNotFound)
}

func TestLRUEvictsTheLeastRecentlyUsedEntry(t *testing.T) {
	t.Parallel()
	store, err := memory.New(cache.StringCodec(), memory.Config{MaxEntries: 2, MaxBytes: 1024})
	require.NoError(t, err)
	for _, key := range []string{"first", "second"} {
		require.NoError(t, store.Set(t.Context(), key, key, cache.SetOptions{}))
	}
	_, err = store.Get(t.Context(), "first")
	require.NoError(t, err)
	require.NoError(t, store.Set(t.Context(), "third", "third", cache.SetOptions{}))
	_, err = store.Get(t.Context(), "second")
	require.ErrorIs(t, err, cache.ErrNotFound, "least-recent entry Get() error")
	value, err := store.Get(t.Context(), "first")
	require.NoError(t, err, "recent entry Get()")
	require.Equal(t, "first", value, "recent entry Get()")
}

func TestByteBudgetEvictsAndRejectsAnOversizedEntry(t *testing.T) {
	t.Parallel()
	store, err := memory.New(cache.StringCodec(), memory.Config{MaxEntries: 10, MaxBytes: 11})
	require.NoError(t, err)
	require.NoError(t, store.Set(t.Context(), "a", "12345", cache.SetOptions{}))
	require.NoError(t, store.Set(t.Context(), "b", "67890", cache.SetOptions{}))
	_, err = store.Get(t.Context(), "a")
	require.ErrorIs(t, err, cache.ErrNotFound, "byte-budget eviction error")
	require.ErrorIs(t, store.Set(t.Context(), "oversized", "payload", cache.SetOptions{}), cache.ErrInvalidValue, "oversized Set() error")
}

func TestConfigurationMustBeBounded(t *testing.T) {
	t.Parallel()
	for _, configuration := range []memory.Config{{MaxBytes: 1}, {MaxEntries: 1}} {
		_, err := memory.New(cache.StringCodec(), configuration)
		require.Error(t, err, "New(%#v) error = nil", configuration)
	}
	_, err := memory.New(cache.StringCodec(), memory.DefaultConfig(), memory.DefaultConfig())
	require.Error(t, err, "New() accepted multiple configurations")
}

func TestEncodedIsolation(t *testing.T) {
	t.Parallel()

	store, err := memory.New(cache.BytesCodec())
	require.NoError(t, err)
	source := []byte("value")
	require.NoError(t, store.Set(t.Context(), "key", source, cache.SetOptions{}))
	source[0] = 'X'
	first, err := store.Get(t.Context(), "key")
	require.NoError(t, err)
	first[0] = 'Y'
	second, err := store.Get(t.Context(), "key")
	require.NoError(t, err)
	require.Equal(t, "value", string(second), "stored value was aliased")
}

func BenchmarkFullValueInsertion(b *testing.B) {
	for _, capacity := range []int{1000, 100000} {
		b.Run(strconv.Itoa(capacity), func(b *testing.B) {
			store, err := memory.New(cache.StringCodec(), memory.Config{MaxEntries: capacity, MaxBytes: 64 << 20})
			require.NoError(b, err)
			ctx := b.Context()
			for i := range capacity {
				if err := store.Set(ctx, strconv.Itoa(i), "v", cache.SetOptions{TTL: time.Hour}); err != nil {
					b.Fatal(err)
				}
			}
			key := capacity
			for b.Loop() {
				if err := store.Set(ctx, strconv.Itoa(key), "v", cache.SetOptions{TTL: time.Hour}); err != nil {
					b.Fatal(err)
				}
				key++
			}
		})
	}
}

func TestExpiredValuesLeaveBeforeLiveLRUAfterTTLChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := memory.New(cache.StringCodec(), memory.Config{MaxEntries: 3, MaxBytes: 1024, MaxCounters: 1})
	require.NoError(t, err)
	now := time.Now()
	memory.SetClock(store, func() time.Time { return now })
	put := func(key string, ttl time.Duration) {
		t.Helper()
		require.NoError(t, store.Set(ctx, key, "1", cache.SetOptions{TTL: ttl}))
	}
	put("old", time.Second)
	put("old", 0)
	put("new", time.Hour)
	put("expired", 0)
	put("expired", time.Hour)
	put("expired", time.Second)
	now = now.Add(time.Second)
	put("insert", time.Minute)
	_, err = store.Get(ctx, "old")
	require.NoError(t, err)
	_, err = store.Get(ctx, "expired")
	require.ErrorIs(t, err, cache.ErrNotFound)
	_, err = store.Add(ctx, "insert", 1, cache.CounterOptions{})
	require.NoError(t, err)
	put("insert", time.Hour)
	require.NoError(t, store.Delete(ctx, "new"))
	require.NoError(t, store.Purge(ctx))
	now = now.Add(time.Hour)
	for _, key := range []string{"old", "insert", "new", "overflow"} {
		put(key, 0)
	}
	_, err = store.Get(ctx, "insert")
	require.NoError(t, err)
}
