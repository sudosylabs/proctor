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
	"github.com/sudosylabs/proctor/server/store"
)

// The owner queues a retirement only with a fenced transition to a fresh
// incarnation, or with ending the environment while its host has not
// confirmed the revoke. The original placement may have reported a lost
// grant before any epoch was assigned. In that case the grant ID must be
// deterministic.
func retireExecutionGrant(ctx context.Context, tx *sqlxTxWrapper, current, next *model.AttemptEnvironment, grant *store.RetiredExecutionGrant) error {
	invalid := func() error { return store.NewErrInvalidInput("attempt_environment", "retiring_grant", nil) }
	if next.Incarnation < current.Incarnation {
		return invalid()
	}
	if grant == nil {
		if current.GrantID != "" && next.State != model.AttemptEnvironmentEnded &&
			(current.Incarnation != next.Incarnation || current.GrantID != next.GrantID ||
				current.Host != next.Host || current.HostRevision != next.HostRevision) {
			return invalid()
		}
		return nil
	}
	successor := current.Incarnation + 1
	if next.State == model.AttemptEnvironmentEnded {
		successor = current.Incarnation
	} else if next.State != model.AttemptEnvironmentLost {
		return invalid()
	}
	if next.GrantID != "" || next.Incarnation != successor ||
		grant.AttemptID != current.AttemptID || grant.Incarnation != current.Incarnation || grant.Host == "" || grant.HostRevision < 0 {
		return invalid()
	}
	if current.GrantID == "" {
		if grant.GrantID != model.AttemptEnvironmentGrantID(current.AttemptID, current.Incarnation) {
			return invalid()
		}
	} else if grant.GrantID != current.GrantID || grant.Host != current.Host || grant.HostRevision != current.HostRevision {
		return invalid()
	}
	// Give the replacing owner a head start on its immediate revoke.
	_, err := tx.Exec(ctx, `INSERT INTO retired_execution_grants
		(exam_attempt_id, incarnation, host, host_revision, grant_id, retry_at)
		VALUES (?, ?, ?, ?, ?, `+sqlClockNow+` + interval '10 seconds')`,
		grant.AttemptID.String(), grant.Incarnation, grant.Host, grant.HostRevision, grant.GrantID, tx.clock().offsetMicroseconds())
	if err != nil {
		return fmt.Errorf("queue retired execution grant: %w", err)
	}
	return nil
}

// QueueSupersededGrants recovers copies left by a timed-out Ensure. A NULL
// host protects pending placement, but after teardown every copy is stale.
func (s SQLAttemptEnvironmentStore) QueueSupersededGrants(ctx context.Context, observed *store.ObservedExecutionGrants) error {
	if observed == nil || observed.Host == "" || len(observed.Host) > 63 || observed.HostRevision < 0 ||
		len(observed.GrantIDs) > store.MaximumObservedGrants {
		return store.NewErrInvalidInput("attempt_environment", "grant_inventory", nil)
	}
	var attempts []string
	var incarnations []int64
	for _, raw := range observed.GrantIDs {
		id, incarnation, ok := model.ParseAttemptEnvironmentGrantID(raw)
		if !ok {
			continue
		}
		attempts = append(attempts, id.String())
		incarnations = append(incarnations, incarnation)
	}
	if len(attempts) == 0 {
		return nil
	}
	_, err := s.GetMaster().Exec(ctx, `INSERT INTO retired_execution_grants
		(exam_attempt_id, incarnation, host, host_revision, grant_id, retry_at)
		SELECT g.attempt, g.generation, ?, ?, g.attempt || '.' || g.generation, `+sqlClockNow+`
		FROM unnest(?::varchar[], ?::bigint[]) AS g(attempt, generation)
		JOIN exam_attempt_environments e ON e.exam_attempt_id=g.attempt
		WHERE (e.incarnation > g.generation
			AND e.grant_id IS DISTINCT FROM (g.attempt || '.' || g.generation))
			OR (e.incarnation = g.generation AND (e.state = 'ended' OR e.host <> ?))
		ON CONFLICT (exam_attempt_id, incarnation, host) DO NOTHING`,
		observed.Host, observed.HostRevision, s.GetMaster().clock().offsetMicroseconds(),
		pq.Array(attempts), pq.Array(incarnations), observed.Host)
	if err != nil {
		return fmt.Errorf("queue superseded execution grants: %w", err)
	}
	return nil
}

// ClaimRetiredGrants moves each due time before contacting hosts. Failed or
// interrupted calls reappear behind grants that have not had a turn yet.
func (s SQLAttemptEnvironmentStore) ClaimRetiredGrants(ctx context.Context) ([]store.RetiredExecutionGrant, error) {
	var rows []struct {
		AttemptID    model.ExamAttemptID `db:"exam_attempt_id"`
		Incarnation  int64               `db:"incarnation"`
		Host         string              `db:"host"`
		HostRevision int64               `db:"host_revision"`
		GrantID      string              `db:"grant_id"`
	}
	offset := s.GetMaster().clock().offsetMicroseconds()
	err := s.GetMaster().Select(ctx, &rows, `WITH due AS (
			SELECT exam_attempt_id, incarnation, host FROM retired_execution_grants
			WHERE retry_at <= `+sqlClockNow+`
			ORDER BY retry_at, exam_attempt_id, incarnation, host LIMIT 16 FOR UPDATE SKIP LOCKED
		)
		UPDATE retired_execution_grants g SET retry_at = `+sqlClockNow+` + interval '1 minute'
		FROM due WHERE g.exam_attempt_id = due.exam_attempt_id AND g.incarnation = due.incarnation AND g.host = due.host
		RETURNING g.exam_attempt_id, g.incarnation, g.host, g.host_revision, g.grant_id`, offset, offset)
	if err != nil {
		return nil, fmt.Errorf("claim retired execution grants: %w", err)
	}
	grants := make([]store.RetiredExecutionGrant, len(rows))
	for i, row := range rows {
		grants[i] = store.RetiredExecutionGrant(row)
	}
	return grants, nil
}

// ConfirmGrantRevoked removes only the exact grant the host acknowledged.
func (s SQLAttemptEnvironmentStore) ConfirmGrantRevoked(ctx context.Context, grant store.RetiredExecutionGrant) error {
	_, err := s.GetMaster().Exec(ctx, `DELETE FROM retired_execution_grants
		WHERE exam_attempt_id = ? AND incarnation = ? AND host = ? AND host_revision = ? AND grant_id = ?`,
		grant.AttemptID.String(), grant.Incarnation, grant.Host, grant.HostRevision, grant.GrantID)
	if err != nil {
		return fmt.Errorf("confirm retired grant revocation: %w", err)
	}
	return nil
}
