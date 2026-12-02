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

	"github.com/sudosylabs/proctor/server/store"
)

const countOpenSittingsSQL = `SELECT count(*) FROM exam_sittings WHERE state IN ('open', 'paused', 'closing')`
const countActiveAttemptsSQL = `SELECT count(*) FROM exam_attempts WHERE state IN ('active', 'suspended')`

// The two groups are disjoint, so an unfinished environment with a live lease
// counts once. The clock read is part of a SELECT that takes no row locks.
const countLiveEnvironmentsSQL = `
	WITH cutoff AS MATERIALIZED (SELECT ` + sqlClockNow + ` AS at)
	SELECT count(*) FROM (
		SELECT exam_attempt_id FROM exam_attempt_environments
		WHERE NOT (desired = 'ended' AND state = 'ended')
		UNION ALL
		SELECT lease.exam_attempt_id FROM attempt_runtime_leases lease
		JOIN exam_attempt_environments environment ON environment.exam_attempt_id = lease.exam_attempt_id
		CROSS JOIN cutoff
		WHERE lease.expires_at > cutoff.at AND environment.desired = 'ended' AND environment.state = 'ended'
	) live`

// SQLSystemActivityStore reads installation-wide exam activity.
type SQLSystemActivityStore struct{ *SQLStore }

// Read counts each kind of activity directly on the primary database.
func (s SQLSystemActivityStore) Read(ctx context.Context) (store.SystemActivityCounts, error) {
	db := s.GetMaster()
	var counts store.SystemActivityCounts
	if err := db.Get(ctx, &counts.OpenSittings, countOpenSittingsSQL); err != nil {
		return store.SystemActivityCounts{}, fmt.Errorf("count open sittings: %w", err)
	}
	if err := db.Get(ctx, &counts.ActiveAttempts, countActiveAttemptsSQL); err != nil {
		return store.SystemActivityCounts{}, fmt.Errorf("count active attempts: %w", err)
	}
	if err := db.Get(ctx, &counts.LiveEnvironments, countLiveEnvironmentsSQL, db.clock().offsetMicroseconds()); err != nil {
		return store.SystemActivityCounts{}, fmt.Errorf("count live attempt environments: %w", err)
	}
	return counts, nil
}
