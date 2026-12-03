// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package memory

import "time"

// SetClock replaces the store's clock so tests can close counter windows.
func SetClock[V any](store *Store[V], now func() time.Time) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.now = now
}
