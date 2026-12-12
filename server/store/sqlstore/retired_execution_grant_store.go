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

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Only a fenced transition to a fresh incarnation can put a grant on the
// cleanup queue. The original placement may have reported a lost grant before
// any epoch was assigned. In that case the grant ID must be deterministic.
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
	if next.State != model.AttemptEnvironmentLost || next.GrantID != "" || next.Incarnation != current.Incarnation+1 ||
		grant.AttemptID != current.AttemptID || grant.Incarnation != current.Incarnation || grant.Host == "" || grant.HostRevision < 0 {
		return invalid()
	}
	if current.GrantID == "" {
		if grant.GrantID != fmt.Sprintf("%s.%d", current.AttemptID, current.Incarnation) {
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
			SELECT exam_attempt_id, incarnation FROM retired_execution_grants
			WHERE retry_at <= `+sqlClockNow+`
			ORDER BY retry_at, exam_attempt_id, incarnation LIMIT 16 FOR UPDATE SKIP LOCKED
		)
		UPDATE retired_execution_grants g SET retry_at = `+sqlClockNow+` + interval '1 minute'
		FROM due WHERE g.exam_attempt_id = due.exam_attempt_id AND g.incarnation = due.incarnation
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
