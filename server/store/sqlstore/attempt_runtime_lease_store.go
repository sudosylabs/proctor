// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLAttemptRuntimeLeaseStore implements store.AttemptRuntimeLeaseStore on
// attempt_runtime_leases. Fences come from the attempt_runtime_fences
// sequence, so a released row can be deleted without a later claim reusing
// its fence.
type SQLAttemptRuntimeLeaseStore struct{ *SQLStore }

func newSQLAttemptRuntimeLeaseStore(sqlStore *SQLStore) store.AttemptRuntimeLeaseStore {
	return &SQLAttemptRuntimeLeaseStore{SQLStore: sqlStore}
}

type attemptRuntimeLeaseRow struct {
	AttemptID string    `db:"exam_attempt_id"`
	NodeID    string    `db:"node_id"`
	Fence     int64     `db:"fence"`
	ExpiresAt time.Time `db:"expires_at"`
}

func (row attemptRuntimeLeaseRow) model() (store.AttemptRuntimeLease, error) {
	lease := store.AttemptRuntimeLease{AttemptID: model.ExamAttemptID(row.AttemptID), NodeID: row.NodeID, Fence: row.Fence,
		ExpiresAt: model.TimeUTC(row.ExpiresAt)}
	if !lease.AttemptID.IsValid() || lease.NodeID == "" || lease.Fence < 1 {
		return store.AttemptRuntimeLease{}, invalidPersistedState("attempt_runtime_lease", "value", errors.New("invalid lease"))
	}
	return lease, nil
}

// claimLockedAttemptRuntimeLeases is called with the parent Attempts locked.
// This serializes inserts as well as claims on existing lease rows.
func claimLockedAttemptRuntimeLeases(
	ctx context.Context, tx *sqlxTxWrapper, ids []string, nodeID string, lifetime time.Duration,
) ([]attemptRuntimeLeaseRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT exam_attempt_id FROM attempt_runtime_leases
		WHERE exam_attempt_id = ANY(?) ORDER BY exam_attempt_id FOR UPDATE`, pq.Array(ids)); err != nil {
		return nil, err
	}

	// The Attempt and any existing lease are locked before this upsert.
	return list[attemptRuntimeLeaseRow](ctx, tx, "attempt_runtime_lease", "", `
		WITH decision AS MATERIALIZED (SELECT `+sqlClockNow+` AS at)
		INSERT INTO attempt_runtime_leases AS lease (exam_attempt_id, node_id, fence, acquired_at, renewed_at, expires_at)
		SELECT wanted.exam_attempt_id, ?, nextval('attempt_runtime_fences'), decision.at, decision.at,
			decision.at + ?::double precision * interval '1 millisecond'
		FROM unnest(?::varchar[]) AS wanted(exam_attempt_id) CROSS JOIN decision
		WHERE NOT EXISTS (SELECT 1 FROM attempt_runtime_leases held
			WHERE held.exam_attempt_id = wanted.exam_attempt_id AND held.expires_at > decision.at)
		ORDER BY wanted.exam_attempt_id
		ON CONFLICT (exam_attempt_id) DO UPDATE
		SET node_id = EXCLUDED.node_id, fence = EXCLUDED.fence, acquired_at = EXCLUDED.acquired_at,
			renewed_at = EXCLUDED.renewed_at, expires_at = EXCLUDED.expires_at
		WHERE lease.expires_at <= EXCLUDED.acquired_at
		RETURNING lease.exam_attempt_id, lease.node_id, lease.fence, lease.expires_at`,
		tx.clock().offsetMicroseconds(), nodeID, lifetime.Milliseconds(), pq.Array(ids))
}

func validLeaseClaim(nodeID string, lifetime time.Duration) bool {
	return nodeID != "" && len(nodeID) <= 128 && lifetime >= time.Second && lifetime <= 10*time.Minute
}

const environmentLeaseColumns = `attempt.id, attempt.state AS attempt_state,
	sitting.state AS sitting_state, COALESCE(participation.state, '') AS participation_state,
	environment.created_at, environment.desired, environment.state,
	environment.grant_id IS NOT NULL AS has_grant,
	environment.settle_requested > environment.settle_completed AS settle_pending`

const environmentLeaseJoins = `JOIN exam_sittings sitting ON sitting.id = attempt.exam_sitting_id
	LEFT JOIN LATERAL (
		SELECT p.state FROM exam_attempt_participations p WHERE p.exam_attempt_id = attempt.id
		ORDER BY p.generation DESC LIMIT 1
	) participation ON true`

type environmentLeaseCandidate struct {
	ID            string                          `db:"id"`
	Attempt       model.ExamAttemptState          `db:"attempt_state"`
	Sitting       model.ExamSittingState          `db:"sitting_state"`
	Participation model.AttemptParticipationState `db:"participation_state"`
	Desired       model.AttemptEnvironmentDesired `db:"desired"`
	State         model.AttemptEnvironmentState   `db:"state"`
	CreatedAt     time.Time                       `db:"created_at"`
	HasGrant      bool                            `db:"has_grant"`
	SettlePending bool                            `db:"settle_pending"`
}

func (c environmentLeaseCandidate) eligible() bool {
	if c.Desired == model.AttemptEnvironmentDesiredEnded {
		return c.State != model.AttemptEnvironmentEnded
	}
	authority := model.AttemptEnvironmentAuthority{Attempt: c.Attempt, Sitting: c.Sitting, Participation: c.Participation}
	desired := authority.Desired()
	if desired == model.AttemptEnvironmentDesiredEnded {
		// Submission committed before its outbox delivery. Let reconciliation
		// mark the environment terminal before a new owner touches it.
		return false
	}
	return c.HasGrant || c.SettlePending ||
		(desired == model.AttemptEnvironmentDesiredRunning && c.Desired == model.AttemptEnvironmentDesiredRunning)
}

// Claim takes one attempt's lease when it is free or expired.
func (s SQLAttemptRuntimeLeaseStore) Claim(
	ctx context.Context,
	claim *store.AttemptRuntimeLeaseClaim,
) (*store.AttemptRuntimeLease, error) {
	if claim == nil || !claim.AttemptID.IsValid() || !validLeaseClaim(claim.NodeID, claim.Lifetime) {
		return nil, store.NewErrInvalidInput("attempt_runtime_lease", "claim", nil)
	}
	rows, err := runSQLTransaction(ctx, s.GetMaster().Begin, "claim attempt runtime lease", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) ([]attemptRuntimeLeaseRow, error) {
		var state model.ExamAttemptState
		if err := tx.Get(ctx, &state, `SELECT state FROM exam_attempts WHERE id = ? FOR NO KEY UPDATE`, claim.AttemptID.String()); err != nil {
			return nil, err
		}
		var candidate environmentLeaseCandidate
		err := tx.Get(ctx, &candidate, `SELECT `+environmentLeaseColumns+`
			FROM exam_attempts attempt JOIN exam_attempt_environments environment ON environment.exam_attempt_id = attempt.id
			`+environmentLeaseJoins+` WHERE attempt.id = ?`, claim.AttemptID.String())
		switch {
		case errors.Is(err, sql.ErrNoRows) && !state.IsTerminal():
			// A single-lease caller can claim an Attempt before its environment is present.
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return nil, err
		case !candidate.eligible():
			return nil, nil
		}
		return claimLockedAttemptRuntimeLeases(ctx, tx, []string{claim.AttemptID.String()}, claim.NodeID, claim.Lifetime)
	})
	if err != nil {
		return nil, fmt.Errorf("claim attempt runtime lease: %w", translateError("attempt_runtime_lease", claim.AttemptID.String(), err))
	}
	if len(rows) == 0 {
		return nil, nil
	}
	lease, err := rows[0].model()
	if err != nil {
		return nil, err
	}
	return &lease, nil
}

// ClaimAvailable takes up to the limit of Attempts whose environment is not done
// and whose lease is free, oldest environment first.
func (s SQLAttemptRuntimeLeaseStore) ClaimAvailable(
	ctx context.Context,
	claim *store.AttemptRuntimeLeaseAvailableClaim,
) ([]store.AttemptRuntimeLease, error) {
	if claim == nil || !validLeaseClaim(claim.NodeID, claim.Lifetime) || claim.Limit < 1 || claim.Limit > 1000 {
		return nil, store.NewErrInvalidInput("attempt_runtime_lease", "claim", nil)
	}
	rows, readErr := runSQLTransaction(ctx, s.GetMaster().Begin, "claim available attempt runtime leases", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) ([]attemptRuntimeLeaseRow, error) {
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var ids []string
		var after environmentLeaseCandidate
		for len(ids) < claim.Limit {
			var candidates []environmentLeaseCandidate
			remaining := claim.Limit - len(ids)
			batch := max(32, remaining)
			if err := tx.Select(ctx, &candidates, `SELECT `+environmentLeaseColumns+`
				FROM exam_attempt_environments environment JOIN exam_attempts attempt ON attempt.id = environment.exam_attempt_id
				`+environmentLeaseJoins+`
				WHERE NOT (environment.desired = 'ended' AND environment.state = 'ended')
					AND (environment.created_at, attempt.id) > (?, ?)
					AND NOT EXISTS (SELECT 1 FROM attempt_runtime_leases held
						WHERE held.exam_attempt_id = attempt.id AND held.expires_at > ?)
				ORDER BY environment.created_at, attempt.id LIMIT ?`,
				after.CreatedAt, after.ID, at, batch); err != nil {
				return nil, err
			}
			var chosen []string
			consumed := 0
			for _, candidate := range candidates {
				after = candidate
				consumed++
				if candidate.eligible() {
					chosen = append(chosen, candidate.ID)
				}
				if len(chosen) == remaining {
					break
				}
			}
			if len(chosen) != 0 {
				eligible, err := lockEligibleEnvironmentAttempts(ctx, tx, chosen)
				if err != nil {
					return nil, err
				}
				ids = append(ids, eligible...)
			}
			if consumed == len(candidates) && consumed < batch {
				break
			}
		}
		return claimLockedAttemptRuntimeLeases(ctx, tx, ids, claim.NodeID, claim.Lifetime)
	})
	if readErr != nil {
		return nil, fmt.Errorf("claim available attempt runtime leases: %w", readErr)
	}
	leases := make([]store.AttemptRuntimeLease, 0, len(rows))
	for _, row := range rows {
		lease, err := row.model()
		if err != nil {
			return nil, err
		}
		leases = append(leases, lease)
	}
	return leases, nil
}

// The scan does not lock rows. Read the authority again in a separate
// statement after taking the Attempt locks, so a change since the scan wins.
func lockEligibleEnvironmentAttempts(ctx context.Context, tx *sqlxTxWrapper, chosen []string) ([]string, error) {
	var locked []string
	if err := tx.Select(ctx, &locked, `SELECT id FROM exam_attempts
		WHERE id = ANY(?) ORDER BY id FOR NO KEY UPDATE SKIP LOCKED`, pq.Array(chosen)); err != nil {
		return nil, err
	}
	if len(locked) == 0 {
		return nil, nil
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	var candidates []environmentLeaseCandidate
	if err := tx.Select(ctx, &candidates, `SELECT `+environmentLeaseColumns+`
		FROM exam_attempts attempt JOIN exam_attempt_environments environment ON environment.exam_attempt_id = attempt.id
		`+environmentLeaseJoins+`
		WHERE attempt.id = ANY(?)
			AND NOT EXISTS (SELECT 1 FROM attempt_runtime_leases held
				WHERE held.exam_attempt_id = attempt.id AND held.expires_at > ?)`, pq.Array(locked), at); err != nil {
		return nil, err
	}
	var eligible []string
	for _, candidate := range candidates {
		if candidate.eligible() {
			eligible = append(eligible, candidate.ID)
		}
	}
	return eligible, nil
}

// Renew extends the lease its exact node and fence still hold, from the
// database's now. It decides nothing from the time: a lease that expired but
// that no other node has taken is still the holder's, and a takeover changes
// the fence, which a renewal waiting on the row lock rechecks.
func (s SQLAttemptRuntimeLeaseStore) Renew(
	ctx context.Context,
	renewal *store.AttemptRuntimeLeaseRenewal,
) (*store.AttemptRuntimeLease, error) {
	if renewal == nil {
		return nil, store.NewErrInvalidInput("attempt_runtime_lease", "renew", nil)
	}
	lease, lifetime := renewal.Lease, renewal.Lifetime
	if !lease.AttemptID.IsValid() || lease.Fence < 1 || !validLeaseClaim(lease.NodeID, lifetime) {
		return nil, store.NewErrInvalidInput("attempt_runtime_lease", "renew", nil)
	}
	var row attemptRuntimeLeaseRow
	err := s.GetMaster().Get(ctx, &row, `
		WITH now AS (SELECT `+sqlClockNow+` AS at)
		UPDATE attempt_runtime_leases AS lease
		SET renewed_at = GREATEST(lease.renewed_at, now.at),
			expires_at = GREATEST(lease.renewed_at, now.at) + ?::double precision * interval '1 millisecond'
		FROM now
		WHERE lease.exam_attempt_id = ? AND lease.node_id = ? AND lease.fence = ?
		RETURNING lease.exam_attempt_id, lease.node_id, lease.fence, lease.expires_at`,
		s.GetMaster().clock().offsetMicroseconds(), lifetime.Milliseconds(), lease.AttemptID.String(), lease.NodeID, lease.Fence)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrAttemptRuntimeLeaseLost
	}
	if err != nil {
		return nil, fmt.Errorf("renew attempt runtime lease: %w", err)
	}
	renewed, err := row.model()
	if err != nil {
		return nil, err
	}
	return &renewed, nil
}

// Release deletes the holder's lease, expired or not.
func (s SQLAttemptRuntimeLeaseStore) Release(ctx context.Context, release *store.AttemptRuntimeLeaseRelease) error {
	if release == nil {
		return store.NewErrInvalidInput("attempt_runtime_lease", "release", nil)
	}
	lease := release.Lease
	if !lease.AttemptID.IsValid() || lease.Fence < 1 || lease.NodeID == "" {
		return store.NewErrInvalidInput("attempt_runtime_lease", "release", nil)
	}
	if _, err := s.GetMaster().Exec(ctx, `DELETE FROM attempt_runtime_leases
		WHERE exam_attempt_id = ? AND node_id = ? AND fence = ?`, lease.AttemptID.String(), lease.NodeID, lease.Fence); err != nil {
		return fmt.Errorf("release attempt runtime lease: %w", err)
	}
	return nil
}

var _ store.AttemptRuntimeLeaseStore = (*SQLAttemptRuntimeLeaseStore)(nil)
