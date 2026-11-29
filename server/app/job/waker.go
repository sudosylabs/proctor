// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package job

import (
	"sync"

	"github.com/sudosylabs/proctor/server/model"
)

// Waker collects local wakeups before the engine exists or starts.
type Waker struct {
	recorder   QueueRecorder
	mu         sync.Mutex
	pending    map[model.JobType]struct{}
	pendingAll bool
	notify     chan struct{}
}

// NewWaker prepares the nonblocking signal shared by job producers and the engine.
func NewWaker(recorder Recorder) *Waker {
	queue, _ := recorder.(QueueRecorder)
	return &Waker{recorder: queue, pending: make(map[model.JobType]struct{}), notify: make(chan struct{}, 1)}
}

// Wake asks workers for every registered job type to look for work.
func (w *Waker) Wake() {
	w.wake(WakeLocal)
}

// wake asks for the types' workers to look for work now; no types means
// every type. It never blocks, and wakes that arrive together coalesce.
func (w *Waker) wake(source WakeSource, types ...model.JobType) {
	w.record(source)
	w.mu.Lock()
	if len(types) == 0 {
		w.pendingAll = true
	}
	for _, jobType := range types {
		w.pending[jobType] = struct{}{}
	}
	w.mu.Unlock()
	select {
	case w.notify <- struct{}{}:
	default:
	}
}

func (w *Waker) record(source WakeSource) {
	if w.recorder != nil && source != "" {
		w.recorder.Woke(source)
	}
}
