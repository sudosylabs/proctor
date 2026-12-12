// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package search

import (
	"container/list"
	"sync"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

const (
	// admissionInterval and admissionBurst let one person search ten times a
	// second, in bursts of twenty: faster than anyone types.
	admissionInterval = 100 * time.Millisecond
	admissionBurst    = 20
	// recordInterval is how often one person's searching is recorded.
	recordInterval = time.Minute
	// admissionUsers bounds the people one node tracks. The least recently
	// seen is forgotten and starts again with a full burst and a fresh
	// record, which can only favor someone idle.
	admissionUsers = 4096
)

// admission is one node's per-person search allowance and record clock.
// Every node keeps its own, so N nodes admit N times the rate and may each
// record the same person once a minute.
type admission struct {
	mu      sync.Mutex
	users   map[model.UserID]*list.Element
	recency list.List
}

type allowance struct {
	user       model.UserID
	credit     time.Duration
	at         time.Time
	recordedAt time.Time
}

// admit spends one search from the person's allowance and reports whether
// this search is the one to record.
func (a *admission) admit(user model.UserID, now time.Time) (admitted, record bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.users == nil {
		a.users = map[model.UserID]*list.Element{}
	}
	element, known := a.users[user]
	if !known {
		if a.recency.Len() >= admissionUsers {
			oldest := a.recency.Back()
			delete(a.users, oldest.Value.(*allowance).user)
			a.recency.Remove(oldest)
		}
		element = a.recency.PushFront(&allowance{user: user, credit: admissionBurst * admissionInterval, at: now})
		a.users[user] = element
	}
	a.recency.MoveToFront(element)
	current := element.Value.(*allowance)

	if elapsed := now.Sub(current.at); elapsed > 0 {
		current.credit = min(current.credit+elapsed, admissionBurst*admissionInterval)
	}
	current.at = now
	if current.credit < admissionInterval {
		return false, false
	}
	current.credit -= admissionInterval

	if current.recordedAt.IsZero() || now.Sub(current.recordedAt) >= recordInterval {
		current.recordedAt = now
		return true, true
	}
	return true, false
}
