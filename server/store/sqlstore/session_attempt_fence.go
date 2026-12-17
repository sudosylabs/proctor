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

type revokedSession struct {
	ID model.SessionID `db:"id"`
	At time.Time       `db:"revoked_at"`
}

// revokeSessionsFencingAttempts runs at the caller's Session update site,
// preserving the caller's existing credential and Session locks.
func revokeSessionsFencingAttempts(ctx context.Context, tx *sqlxTxWrapper,
	reason model.SessionRevocationReason, at time.Time, predicate string, args ...any,
) ([]revokedSession, []model.SessionFencedAttempt, error) {
	var revoked []revokedSession
	params := append([]any{at, at, reason}, args...)
	if err := tx.Select(ctx, &revoked, `UPDATE sessions SET updated_at = GREATEST(updated_at, ?),
		revoked_at = GREATEST(created_at, ?), revocation_reason = ?
		WHERE revoked_at IS NULL AND (`+predicate+`)
		RETURNING id, revoked_at`, params...); err != nil {
		return nil, nil, fmt.Errorf("revoke Sessions: %w", err)
	}
	fenced, err := fenceRevokedSessionAttempts(ctx, tx, revoked)
	return revoked, fenced, err
}

type sessionBoundAttempt struct {
	ID                  model.ExamAttemptID          `db:"id"`
	ExamID              model.ExamID                 `db:"exam_id"`
	SittingID           model.ExamSittingID          `db:"exam_sitting_id"`
	CandidateID         model.UserID                 `db:"candidate_user_id"`
	AdmissionRevisionID model.ExamRevisionID         `db:"admission_revision_id"`
	CreatedAt           time.Time                    `db:"created_at"`
	UpdatedAt           time.Time                    `db:"updated_at"`
	Revision            int64                        `db:"revision"`
	ParticipationID     model.AttemptParticipationID `db:"participation_id"`
	SessionID           model.SessionID              `db:"session_id"`
}

func fenceRevokedSessionAttempts(ctx context.Context, tx *sqlxTxWrapper, revoked []revokedSession) ([]model.SessionFencedAttempt, error) {
	if len(revoked) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(revoked))
	revokedAt := make(map[model.SessionID]time.Time, len(revoked))
	for _, session := range revoked {
		ids = append(ids, session.ID.String())
		revokedAt[session.ID] = session.At
	}
	// A fresh statement sees any admission that committed while the Session
	// update was waiting for the admission's share lock.
	var attempts []sessionBoundAttempt
	if err := tx.Select(ctx, &attempts, `SELECT a.id, a.exam_id, a.exam_sitting_id, a.candidate_user_id,
		a.admission_revision_id, a.created_at, a.updated_at, a.revision, p.id AS participation_id, p.session_id
		FROM exam_attempt_participations p
		JOIN exam_attempts a ON a.id = p.exam_attempt_id
		WHERE p.session_id = ANY(?) AND p.state = 'active' AND a.state = 'active'
		ORDER BY a.id
		FOR UPDATE OF a`, pq.Array(ids)); err != nil {
		return nil, fmt.Errorf("lock Attempts bound to revoked Sessions: %w", err)
	}
	if len(attempts) == 0 {
		return nil, nil
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	fenced := make([]model.SessionFencedAttempt, 0, len(attempts))
	for _, bound := range attempts {
		result, err := fenceSessionBoundAttempt(ctx, tx, bound, latestTime(now, revokedAt[bound.SessionID]))
		if err != nil {
			return nil, err
		}
		if result != nil {
			fenced = append(fenced, *result)
		}
	}
	return fenced, nil
}

func fenceSessionBoundAttempt(ctx context.Context, tx *sqlxTxWrapper, bound sessionBoundAttempt,
	at time.Time,
) (*model.SessionFencedAttempt, error) {
	var row struct {
		Generation     int64     `db:"generation"`
		Sequence       int64     `db:"renewal_sequence"`
		CredentialHash string    `db:"continuity_credential_hash"`
		StartedAt      time.Time `db:"started_at"`
		UpdatedAt      time.Time `db:"updated_at"`
		LeaseExpiresAt time.Time `db:"lease_expires_at"`
	}
	err := tx.Get(ctx, &row, `SELECT generation, renewal_sequence, continuity_credential_hash,
		started_at, updated_at, lease_expires_at
		FROM exam_attempt_participations
		WHERE id = ? AND exam_attempt_id = ? AND session_id = ? AND state = 'active'
		FOR UPDATE`, bound.ParticipationID.String(), bound.ID.String(), bound.SessionID.String())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock Participation bound to revoked Session: %w", err)
	}
	at = transitionInstant(at, row.StartedAt, bound.UpdatedAt)
	attempt := &model.ExamAttempt{ID: bound.ID, ExamID: bound.ExamID, SittingID: bound.SittingID,
		CandidateUserID: bound.CandidateID, AdmissionRevisionID: bound.AdmissionRevisionID,
		CreatedAt: bound.CreatedAt, UpdatedAt: bound.UpdatedAt, Revision: bound.Revision, State: model.ExamAttemptActive}
	participation := &model.AttemptParticipation{ID: bound.ParticipationID, AttemptID: bound.ID, SessionID: bound.SessionID,
		State: model.AttemptParticipationActive, Generation: row.Generation, RenewalSequence: row.Sequence,
		ContinuityCredentialHash: row.CredentialHash, StartedAt: row.StartedAt, UpdatedAt: row.UpdatedAt, LeaseExpiresAt: row.LeaseExpiresAt}

	if suspendErr := attempt.Suspend(at); suspendErr != nil {
		return nil, suspendErr
	}
	if endErr := participation.End(model.AttemptParticipationEndPolicySuspended, at); endErr != nil {
		return nil, endErr
	}
	connection, err := closeParticipationConnection(ctx, tx, participation, model.AttemptConnectionClosePolicySuspended, at)
	if err != nil {
		return nil, err
	}
	if err := endParticipation(ctx, tx, participation, model.DeliveryClosedSuspension, at); err != nil {
		return nil, err
	}
	if err := persistSuspendedAttempt(ctx, tx, attempt, bound.Revision); err != nil {
		return nil, err
	}
	return recordSessionFence(ctx, tx, attempt, participation, connection, at)
}

func closeParticipationConnection(ctx context.Context, tx *sqlxTxWrapper, participation *model.AttemptParticipation,
	reason model.AttemptConnectionCloseReason, at time.Time,
) (model.AttemptConnectionID, error) {
	var id model.AttemptConnectionID
	err := tx.Get(ctx, &id, `UPDATE exam_attempt_connections
		SET state = 'closed', closed_at = GREATEST(opened_at, ?), close_reason = ?
		WHERE exam_attempt_id = ? AND participation_id = ? AND state = 'open'
		RETURNING id`, at, reason, participation.AttemptID.String(), participation.ID.String())
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// persistSuspendedAttempt writes an attempt the model has just suspended, only
// over the active row at priorRevision it was read from. Every suspension
// (manager, focus loss, session fence, policy) writes through here.
func persistSuspendedAttempt(ctx context.Context, tx *sqlxTxWrapper, attempt *model.ExamAttempt, priorRevision int64) error {
	result, err := tx.Exec(ctx, `UPDATE exam_attempts
		SET state = ?, updated_at = GREATEST(updated_at, ?), revision = ?
		WHERE id = ? AND state = 'active' AND revision = ?`,
		attempt.State, attempt.UpdatedAt, attempt.Revision, attempt.ID.String(), priorRevision)
	if err != nil {
		return fmt.Errorf("suspend Exam Attempt: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("exam_attempt", "exam_attempt_revision", rowsErr)
	}
	return nil
}

func recordSessionFence(ctx context.Context, tx *sqlxTxWrapper, attempt *model.ExamAttempt,
	participation *model.AttemptParticipation, connection model.AttemptConnectionID, at time.Time,
) (*model.SessionFencedAttempt, error) {
	flag, err := model.NewIntegrityFlag(model.NewIntegrityFlagID(), attempt.ID, participation.Generation, model.IntegrityPolicyConnectionLoss, at)
	if err != nil {
		return nil, err
	}
	evidence, err := model.NewConnectionLossEvidence(model.NewIntegrityEvidenceID(), attempt.ID, participation.ID, flag.ID, participation.Generation, at, at)
	if err != nil {
		return nil, err
	}
	suspension, err := model.NewIntegrityPolicySuspension(model.NewAttemptSuspensionID(), attempt.ID, participation.ID, flag.ID,
		participation.Generation, model.IntegrityPolicyConnectionLoss, at)
	if err != nil {
		return nil, err
	}
	if _, err := insertIntegrityFlag(ctx, tx, flag); err != nil {
		return nil, err
	}
	if err := insertIntegrityEvidence(ctx, tx, evidence); err != nil {
		return nil, err
	}
	if err := insertPolicySuspension(ctx, tx, suspension, attempt.Revision); err != nil {
		return nil, err
	}
	return &model.SessionFencedAttempt{SessionID: participation.SessionID, ExamID: attempt.ExamID, SittingID: attempt.SittingID,
		AttemptID: attempt.ID, CandidateUserID: attempt.CandidateUserID, ConnectionID: connection, FlagID: flag.ID,
		SuspensionID: suspension.ID, Revision: attempt.Revision, At: at}, nil
}
