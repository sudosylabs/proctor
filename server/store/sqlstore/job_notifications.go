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

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
)

// jobNotificationChannel carries committed queued Job types.
const jobNotificationChannel = "proctor_jobs"

// notifyJobsQueued sends one wake per type. The caller's transaction controls
// when the notifications become visible to other nodes.
func notifyJobsQueued(ctx context.Context, executor sqlxExecutor, types ...model.JobType) error {
	seen := make(map[model.JobType]struct{}, len(types))
	for _, kind := range types {
		if _, ok := seen[kind]; ok {
			continue
		}
		seen[kind] = struct{}{}
		if _, err := executor.Exec(ctx, `SELECT pg_notify(?, ?)`, jobNotificationChannel, string(kind)); err != nil {
			return fmt.Errorf("notify queued Job type %s: %w", kind, err)
		}
	}
	return nil
}

// ListenJobs holds one dedicated connection that hears every Job of any node
// becoming claimable, and calls wake with its type. It calls wake with no
// type after connecting and after every reconnect, because a notification
// sent while the connection was down is lost. It returns when ctx ends.
func (ss *SQLStore) ListenJobs(ctx context.Context, wake func(types ...model.JobType)) error {
	return ss.listenNotifications(ctx, jobNotificationChannel, func(notification *pq.Notification) {
		if notification == nil {
			wake()
			return
		}
		wake(model.JobType(notification.Extra))
	})
}
