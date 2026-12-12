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

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type attemptParticipationRenewalRow struct {
	State                string         `db:"state"`
	SessionID            string         `db:"session_id"`
	RegistrationID       string         `db:"desktop_registration_id"`
	KeyThumbprint        string         `db:"dpop_key_thumbprint"`
	Generation           int64          `db:"generation"`
	RenewalSequence      int64          `db:"renewal_sequence"`
	CredentialHash       string         `db:"continuity_credential_hash"`
	StartedAt            time.Time      `db:"started_at"`
	UpdatedAt            time.Time      `db:"updated_at"`
	LeaseExpiresAt       time.Time      `db:"lease_expires_at"`
	EndedAt              sql.NullTime   `db:"ended_at"`
	EndReason            sql.NullString `db:"end_reason"`
	DatabaseNow          time.Time      `db:"database_now"`
	SessionIdleExpiresAt time.Time      `db:"session_idle_expires_at"`
	SessionExpiresAt     time.Time      `db:"session_expires_at"`
}

// RenewParticipation extends the active generation's lease to the earlier of
// database time plus 20 seconds and the sitting end. An equal sequence is a
// duplicate and an older one conflicts. An expired lease returns the
// attempt_participation_expired conflict and is never revived.
func (s *SQLExamAttemptParticipationStore) RenewParticipation(
	ctx context.Context,
	input *store.ExamAttemptParticipationRenewal,
) (*store.ExamAttemptParticipationRenewalResult, error) {
	return s.changeParticipationControl(ctx, input, true)
}

// participationRenewalAttemptRow is the attempt and sitting state a
// participation renewal locks before the participation itself.
type participationRenewalProofRow struct {
	candidateAttemptRow
	examID    model.ExamID
	sittingID model.ExamSittingID
	renewal   attemptParticipationRenewalRow
}

func (s *SQLExamAttemptParticipationStore) changeParticipationControl(
	ctx context.Context,
	input *store.ExamAttemptParticipationRenewal,
	renew bool,
) (*store.ExamAttemptParticipationRenewalResult, error) {
	if !validParticipationControl(input, renew) {
		return nil, store.NewErrInvalidInput("attempt_participation", "renewal", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "renew Attempt Participation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.ExamAttemptParticipationRenewalResult, error) {
		return s.changeParticipationControlInTx(ctx, tx, input, renew)
	})
}

// validParticipationControl reports whether input is a well-formed renewal,
// or with renew false a well-formed sequence-zero control check.
func validParticipationControl(input *store.ExamAttemptParticipationRenewal, renew bool) bool {
	if input == nil ||
		!input.CandidateAttemptProof.Valid() ||
		renew && input.Sequence < 1 ||
		!renew && input.Sequence != 0 ||
		input.DesktopCompatibilityPolicyRevision < 1 ||
		input.DesktopBuild.Validate() != nil ||
		input.DesktopBuild.NativeAgreement == nil ||
		input.Security.Validate() != nil {
		return false
	}

	return true
}

// changeParticipationControlInTx locks and checks the attempt, participation,
// session and connection, processes the security control, and advances the lease
// when renew carries a new sequence.
func (s *SQLExamAttemptParticipationStore) changeParticipationControlInTx(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptParticipationRenewal,
	renew bool,
) (*store.ExamAttemptParticipationRenewalResult, error) {
	if err := requireDesktopCompatibilityPolicyRevision(ctx, tx, input.DesktopCompatibilityPolicyRevision); err != nil {
		return nil, err
	}

	var proof participationRenewalProofRow
	attempt, _, err := lockCandidateAttempt(ctx, tx, input.CandidateAttemptProof, candidateAttemptRenewal, &proof)
	if err != nil {
		return nil, err
	}
	examID, sittingID, row := proof.examID, proof.sittingID, proof.renewal
	if attempt.SittingState != string(model.ExamSittingOpen) && attempt.SittingState != string(model.ExamSittingPaused) {
		return nil, store.NewErrConflict("exam_sitting", "exam_sitting_state", nil)
	}
	if err = checkParticipationRenewalTime(ctx, tx, input, &row, attempt.ScheduledEndAt, renew); err != nil {
		return nil, err
	}

	control, err := s.processSecurityControl(ctx, tx, input, attempt.SittingState == string(model.ExamSittingOpen), row.DatabaseNow)
	if err != nil {
		return nil, err
	}

	if !renew || input.Sequence == row.RenewalSequence {
		return &store.ExamAttemptParticipationRenewalResult{
			Security:         control,
			AttemptID:        input.AttemptID,
			ExamID:           examID,
			SittingID:        sittingID,
			CandidateUserID:  input.CandidateUserID,
			ParticipationID:  input.ParticipationID,
			Generation:       row.Generation,
			AcceptedSequence: row.RenewalSequence,
			DatabaseTime:     model.TimeUTC(row.UpdatedAt),
			LeaseExpiresAt:   model.TimeUTC(row.LeaseExpiresAt),
			Duplicate:        true,
		}, nil
	}

	participation, err := applyParticipationRenewal(ctx, tx, input, row, attempt.ScheduledEndAt)
	if err != nil {
		return nil, err
	}

	return &store.ExamAttemptParticipationRenewalResult{
		Security:         control,
		AttemptID:        input.AttemptID,
		ExamID:           examID,
		SittingID:        sittingID,
		CandidateUserID:  input.CandidateUserID,
		ParticipationID:  input.ParticipationID,
		Generation:       participation.Generation,
		AcceptedSequence: participation.RenewalSequence,
		DatabaseTime:     participation.UpdatedAt,
		LeaseExpiresAt:   participation.LeaseExpiresAt,
	}, nil
}

// checkParticipationRenewalTime reads the decision time into row and checks
// the session, sitting deadline, lease and renewal sequence against it.
func checkParticipationRenewalTime(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptParticipationRenewal,
	row *attemptParticipationRenewalRow,
	scheduledEndAt time.Time,
	renew bool,
) error {
	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return fmt.Errorf("read Attempt Participation renewal decision time: %w", err)
	}
	row.DatabaseNow = databaseNow
	if !row.DatabaseNow.Before(row.SessionIdleExpiresAt) || !row.DatabaseNow.Before(row.SessionExpiresAt) {
		return store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
	}
	if !row.DatabaseNow.Before(scheduledEndAt) || !row.DatabaseNow.Before(row.LeaseExpiresAt) {
		return store.NewErrConflict("attempt_participation", "attempt_participation_expired", nil)
	}
	if renew && input.Sequence < row.RenewalSequence {
		return store.NewErrConflict("attempt_participation", "attempt_participation_sequence", nil)
	}

	return nil
}

// applyParticipationRenewal renews the participation domain state, bounds the
// lease by the sitting end, and writes it fenced on the prior sequence.
func applyParticipationRenewal(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptParticipationRenewal,
	row attemptParticipationRenewalRow,
	scheduledEndAt time.Time,
) (*model.AttemptParticipation, error) {
	participation := &model.AttemptParticipation{
		ID:                       input.ParticipationID,
		AttemptID:                input.AttemptID,
		SessionID:                input.SessionID,
		State:                    model.AttemptParticipationActive,
		Generation:               row.Generation,
		RenewalSequence:          row.RenewalSequence,
		ContinuityCredentialHash: row.CredentialHash,
		StartedAt:                model.TimeUTC(row.StartedAt),
		UpdatedAt:                model.TimeUTC(row.UpdatedAt),
		LeaseExpiresAt:           model.TimeUTC(row.LeaseExpiresAt),
		EndedAt:                  OptionalTimeFromNullTime(row.EndedAt),
		EndReason:                model.AttemptParticipationEndReason(row.EndReason.String),
	}
	if err := participation.Validate(); err != nil {
		return nil, invalidPersistedState("attempt_participation", "value", err)
	}
	if _, err := participation.Renew(input.Generation, input.Sequence, row.DatabaseNow); err != nil {
		return nil, fmt.Errorf("renew Attempt Participation domain state: %w", err)
	}
	if participation.LeaseExpiresAt.After(scheduledEndAt) {
		participation.LeaseExpiresAt = model.TimeUTC(scheduledEndAt)
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE exam_attempt_participations
		SET renewal_sequence = ?, updated_at = ?, lease_expires_at = ?
		WHERE id = ?
			AND exam_attempt_id = ?
			AND state = 'active'
			AND renewal_sequence = ?
			AND updated_at <= ?
			AND lease_expires_at <= ?`,
		participation.RenewalSequence,
		participation.UpdatedAt,
		participation.LeaseExpiresAt,
		input.ParticipationID.String(),
		input.AttemptID.String(),
		row.RenewalSequence,
		participation.UpdatedAt,
		participation.LeaseExpiresAt,
	)
	if err != nil {
		return nil, fmt.Errorf("renew Attempt Participation: %w", err)
	}

	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		if rowsErr != nil {
			return nil, fmt.Errorf("inspect Attempt Participation renewal: %w", rowsErr)
		}
		return nil, store.NewErrConflict("attempt_participation", "attempt_participation_sequence", nil)
	}

	return participation, nil
}

// The sitting lock serializes extension with admission and renewal. For
// active generations updated_at is the original grant time. Moving the cap
// must neither count as a renewal nor revive an independently expired lease.
func restoreCappedParticipationLeases(
	ctx context.Context,
	tx *sqlxTxWrapper,
	sitting *model.ExamSitting,
	previousEnd time.Time,
) error {
	_, err := tx.Exec(ctx, `UPDATE exam_attempt_participations p
		SET lease_expires_at = LEAST(?::timestamptz, p.updated_at + ? * interval '1 microsecond')
		FROM exam_attempts a
		WHERE a.id = p.exam_attempt_id AND a.exam_sitting_id = ?
			AND a.state = 'active' AND p.state = 'active'
			AND p.lease_expires_at = ? AND p.updated_at > ?`,
		sitting.ScheduledEndAt, model.AttemptParticipationInitialLease.Microseconds(), sitting.ID.String(),
		previousEnd, previousEnd.Add(-model.AttemptParticipationInitialLease))
	if err != nil {
		return fmt.Errorf("restore participation leases capped by the previous sitting end: %w", err)
	}
	return nil
}

type participationExpiryDueRow struct {
	ExamID          string    `db:"exam_id"`
	SittingID       string    `db:"exam_sitting_id"`
	ClassID         string    `db:"class_id"`
	CandidateID     string    `db:"candidate_user_id"`
	AttemptID       string    `db:"attempt_id"`
	ParticipationID string    `db:"participation_id"`
	Generation      int64     `db:"generation"`
	LeaseExpiresAt  time.Time `db:"lease_expires_at"`
}

const participationExpiryDueSelect = `SELECT a.exam_id, a.exam_sitting_id, s.class_id,
		a.candidate_user_id, a.id AS attempt_id, p.id AS participation_id, p.generation,
		p.lease_expires_at
	FROM exam_attempt_participations p
	JOIN exam_attempts a ON a.id = p.exam_attempt_id
	JOIN exam_sittings s ON s.id = a.exam_sitting_id
		AND s.exam_id = a.exam_id`

// ResolveParticipationExpiry returns the active generation only when its lease
// has expired by the database clock, so a late renewal can begin audit before
// ExpireParticipation. It never performs the transition.
func (s *SQLExamAttemptParticipationStore) ResolveParticipationExpiry(
	ctx context.Context,
	attemptID model.ExamAttemptID,
	participationID model.AttemptParticipationID,
	generation int64,
) (*store.ExamAttemptParticipationExpiryDue, error) {
	if !attemptID.IsValid() || !participationID.IsValid() || generation < 1 {
		return nil, store.NewErrInvalidInput("attempt_participation", "expiry_identity", nil)
	}

	now, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	var row participationExpiryDueRow
	err = s.GetMaster().Get(
		ctx,
		&row,
		participationExpiryDueSelect+`
			WHERE a.id = ?
				AND p.id = ?
				AND p.generation = ?
				AND p.state = 'active'
				AND p.lease_expires_at <= ?
				AND p.lease_expires_at < `+effectiveSittingEnd,
		attemptID.String(),
		participationID.String(),
		generation, now,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.NewErrConflict("attempt_participation", "attempt_participation_expired", nil)
	}
	if err != nil {
		return nil, fmt.Errorf("resolve expired Attempt Participation: %w", err)
	}

	return row.expiryDue()
}

// ListExpiredParticipations returns up to limit (1..200) active participation
// generations whose leases expired before their sitting ended, oldest first.
func (s *SQLExamAttemptParticipationStore) ListExpiredParticipations(ctx context.Context, limit int) ([]store.ExamAttemptParticipationExpiryDue, error) {
	if limit < 1 || limit > 200 {
		return nil, store.NewErrInvalidInput("attempt_participation", "expiry_limit", limit)
	}

	now, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return nil, err
	}
	rows, readErr := list[participationExpiryDueRow](ctx, s.GetMaster(), "exam_attempt_participation", "", participationExpiryDueSelect+`
		WHERE p.state = 'active'
			AND p.lease_expires_at <= ?
			AND p.lease_expires_at < `+effectiveSittingEnd+`
		ORDER BY p.lease_expires_at, p.id
		LIMIT ?`, now, limit)
	if readErr != nil {
		return nil, fmt.Errorf("list expired Attempt Participations: %w", readErr)
	}

	result := make([]store.ExamAttemptParticipationExpiryDue, 0, len(rows))
	for _, row := range rows {
		due, err := row.expiryDue()
		if err != nil {
			return nil, err
		}

		result = append(result, *due)
	}

	return result, nil
}

func (row participationExpiryDueRow) expiryDue() (*store.ExamAttemptParticipationExpiryDue, error) {
	examID, err := model.ParseExamID(row.ExamID)
	if err != nil {
		return nil, invalidPersistedState("attempt_participation", "exam_id", err)
	}

	sittingID, err := model.ParseExamSittingID(row.SittingID)
	if err != nil {
		return nil, invalidPersistedState("attempt_participation", "exam_sitting_id", err)
	}

	classID, err := model.ParseClassID(row.ClassID)
	if err != nil {
		return nil, invalidPersistedState("attempt_participation", "class_id", err)
	}

	candidateID, err := model.ParseUserID(row.CandidateID)
	if err != nil {
		return nil, invalidPersistedState("attempt_participation", "candidate_user_id", err)
	}

	attemptID, err := model.ParseExamAttemptID(row.AttemptID)
	if err != nil {
		return nil, invalidPersistedState("attempt_participation", "exam_attempt_id", err)
	}

	participationID, err := model.ParseAttemptParticipationID(row.ParticipationID)
	if err != nil {
		return nil, invalidPersistedState("attempt_participation", "id", err)
	}

	return &store.ExamAttemptParticipationExpiryDue{
		ExamID:          examID,
		SittingID:       sittingID,
		ClassID:         classID,
		CandidateUserID: candidateID,
		AttemptID:       attemptID,
		ParticipationID: participationID,
		Generation:      row.Generation,
		LeaseExpiresAt:  model.TimeUTC(row.LeaseExpiresAt),
	}, nil
}

type participationExpiryLockRow struct {
	participationExpiryDueRow
	AttemptState           string         `db:"attempt_state"`
	AdmissionRevisionID    string         `db:"admission_revision_id"`
	ParticipationState     string         `db:"participation_state"`
	SessionID              string         `db:"session_id"`
	CredentialHash         string         `db:"continuity_credential_hash"`
	AttemptCreatedAt       time.Time      `db:"attempt_created_at"`
	AttemptUpdatedAt       time.Time      `db:"attempt_updated_at"`
	StartedAt              time.Time      `db:"started_at"`
	ParticipationUpdatedAt time.Time      `db:"participation_updated_at"`
	SubmittedAt            sql.NullTime   `db:"submitted_at"`
	EndedAt                sql.NullTime   `db:"ended_at"`
	AttemptRevision        int64          `db:"attempt_revision"`
	RenewalSequence        int64          `db:"renewal_sequence"`
	EndReason              sql.NullString `db:"end_reason"`
	DatabaseNow            time.Time      `db:"database_now"`
	SittingEndAt           time.Time      `db:"sitting_end_at"`
}

// ExpireParticipation ends an expired generation as lease_expired, closes its
// connection, records connection loss with a flag and suspends the attempt in
// one transaction; a later call returns the retained outcome. Late renewal and
// the recurring scan share it. A generation renewed before the lock conflicts
// as attempt_participation_not_expired.
func (s *SQLExamAttemptParticipationStore) ExpireParticipation(
	ctx context.Context,
	input *store.ExamAttemptParticipationExpiry,
) (*store.ExamAttemptParticipationExpiryResult, error) {
	if input == nil ||
		!input.AttemptID.IsValid() ||
		!input.ParticipationID.IsValid() ||
		input.Generation < 1 ||
		!input.EvidenceID.IsValid() ||
		!input.FlagID.IsValid() ||
		!input.SuspensionID.IsValid() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("attempt_participation", "expiry", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "expire Attempt Participation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.ExamAttemptParticipationExpiryResult, error) {
		return expireParticipation(ctx, tx, input)
	})
}

type participationExpiryChange struct {
	attempt       *model.ExamAttempt
	participation *model.AttemptParticipation
	flag          *model.IntegrityFlag
	evidence      *model.IntegrityEvidence
	suspension    *model.AttemptSuspension
}

// expireParticipation ends the expired participation generation inside tx,
// or replays the retained outcome when it already ended as lease_expired.
func expireParticipation(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptParticipationExpiry,
) (*store.ExamAttemptParticipationExpiryResult, error) {
	row, err := lockParticipationExpiry(ctx, tx, input.AttemptID, input.ParticipationID)
	if err != nil {
		return nil, err
	}
	if row.Generation != input.Generation {
		return nil, store.NewErrConflict("attempt_participation", "attempt_participation_generation", nil)
	}

	if row.ParticipationState == string(model.AttemptParticipationEnded) &&
		row.EndReason.String == string(model.AttemptParticipationEndLeaseExpired) {
		return finishParticipationExpiry(ctx, tx, input, row, true)
	}

	change, err := prepareParticipationExpiry(ctx, tx, input, &row)
	if err != nil {
		return nil, err
	}
	if err = persistParticipationExpiry(ctx, tx, row.AttemptRevision, change); err != nil {
		return nil, err
	}

	attempt, participation := change.attempt, change.participation
	row.AttemptState, row.AttemptUpdatedAt, row.AttemptRevision = string(attempt.State), attempt.UpdatedAt, attempt.Revision
	row.ParticipationState, row.ParticipationUpdatedAt = string(participation.State), participation.UpdatedAt
	row.EndedAt, row.EndReason = sql.NullTime{
		Time:  participation.EndedAt.Time,
		Valid: true,
	}, sql.NullString{String: string(participation.EndReason), Valid: true}
	return finishParticipationExpiry(ctx, tx, input, row, false)
}

func finishParticipationExpiry(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptParticipationExpiry,
	row participationExpiryLockRow,
	replayed bool,
) (*store.ExamAttemptParticipationExpiryResult, error) {
	result, err := loadParticipationExpiryResult(ctx, tx, row, replayed)
	if err != nil {
		return nil, err
	}
	if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt, participationExpiryAudit(result)); err != nil {
		return nil, err
	}

	return result, nil
}

// prepareParticipationExpiry locks the open connection, reads the decision
// time into row, checks the lease has expired, and builds the suspended
// attempt, ended participation, flag, evidence and suspension.
func prepareParticipationExpiry(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptParticipationExpiry,
	row *participationExpiryLockRow,
) (participationExpiryChange, error) {
	var change participationExpiryChange
	var connectionID sql.NullString
	if err := tx.Get(ctx, &connectionID, `SELECT id
		FROM exam_attempt_connections
		WHERE exam_attempt_id = ?
			AND participation_id = ?
			AND state = 'open'
		FOR UPDATE`, input.AttemptID.String(), input.ParticipationID.String()); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return change, fmt.Errorf("lock expired Attempt Connection: %w", err)
	}

	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return change, fmt.Errorf("read Attempt Participation expiry decision time: %w", err)
	}
	row.DatabaseNow = databaseNow
	// The seal ends participation when the sitting itself cuts the lease short.
	if row.ParticipationState != string(model.AttemptParticipationActive) || row.DatabaseNow.Before(row.LeaseExpiresAt) ||
		!row.LeaseExpiresAt.Before(row.SittingEndAt) {
		return change, store.NewErrConflict("attempt_participation", "attempt_participation_not_expired", nil)
	}
	if row.AttemptState != string(model.ExamAttemptActive) {
		return change, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}

	attempt, participation, err := row.domain()
	if err != nil {
		return change, err
	}
	return buildParticipationExpiry(input, attempt, participation, model.TimeUTC(databaseNow))
}

func buildParticipationExpiry(
	input *store.ExamAttemptParticipationExpiry,
	attempt *model.ExamAttempt,
	participation *model.AttemptParticipation,
	recordedAt time.Time,
) (participationExpiryChange, error) {
	var change participationExpiryChange
	var err error
	if err = attempt.Suspend(recordedAt); err != nil {
		return change, fmt.Errorf("suspend Exam Attempt: %w", err)
	}
	if err = participation.End(model.AttemptParticipationEndLeaseExpired, recordedAt); err != nil {
		return change, fmt.Errorf("end expired Attempt Participation: %w", err)
	}

	change.attempt, change.participation = attempt, participation
	if change.flag, err = model.NewIntegrityFlag(
		input.FlagID,
		input.AttemptID,
		input.Generation,
		model.IntegrityPolicyConnectionLoss,
		recordedAt,
	); err != nil {
		return change, err
	}

	if change.evidence, err = model.NewConnectionLossEvidence(
		input.EvidenceID,
		input.AttemptID,
		input.ParticipationID,
		input.FlagID,
		input.Generation,
		participation.LeaseExpiresAt,
		recordedAt,
	); err != nil {
		return change, err
	}

	if change.suspension, err = model.NewIntegrityPolicySuspension(
		input.SuspensionID,
		input.AttemptID,
		input.ParticipationID,
		input.FlagID,
		input.Generation,
		model.IntegrityPolicyConnectionLoss,
		recordedAt,
	); err != nil {
		return change, err
	}

	return change, nil
}

// endParticipation persists a validated end transition and closes its native
// delivery in the caller's transaction. Lease expiry closes delivery at the
// lease boundary even when the worker records the end later.
func endParticipation(
	ctx context.Context,
	tx *sqlxTxWrapper,
	participation *model.AttemptParticipation,
	deliveryReason model.DeliveryCloseReason,
	deliveryAt time.Time,
) error {
	result, err := tx.Exec(ctx, `UPDATE exam_attempt_participations
		SET state = 'ended', updated_at = GREATEST(updated_at, ?), ended_at = ?, end_reason = ?
		WHERE id = ? AND exam_attempt_id = ? AND generation = ? AND state = 'active'`,
		participation.UpdatedAt, participation.EndedAt.Time, participation.EndReason,
		participation.ID.String(), participation.AttemptID.String(), participation.Generation)
	if err != nil {
		return fmt.Errorf("end Attempt Participation: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("attempt_participation", "attempt_participation_expired", rowsErr)
	}
	if closeErr := closeNativeDelivery(ctx, tx, participation.ID, deliveryReason, deliveryAt); closeErr != nil {
		return closeErr
	}
	scope, err := readParticipationEventScope(ctx, tx, participation.AttemptID)
	if err != nil {
		return err
	}
	event, err := model.NewAttemptParticipationEndedEvent(model.NewDomainEventID(), participation.EndedAt.Time,
		model.AttemptParticipationEventData{AttemptID: participation.AttemptID, ParticipationID: participation.ID,
			Generation: participation.Generation, SittingID: scope.SittingID, ExamID: scope.ExamID, ExamRevisionID: scope.RevisionID},
		participation.EndReason)
	if err != nil {
		return err
	}
	return insertDomainEvent(ctx, tx, event, model.NewJobID())
}

func persistParticipationExpiry(
	ctx context.Context,
	tx *sqlxTxWrapper,
	priorRevision int64,
	change participationExpiryChange,
) error {
	if err := persistPolicySuspendedAttempt(ctx, tx, change.attempt, priorRevision); err != nil {
		return err
	}
	return persistParticipationLoss(ctx, tx, change)
}

// The expiry worker and a terminal command use the same end fence, event,
// delivery cutoff and integrity records. The attempt row is written once
// by the caller, suspended for the worker or submitted for a terminal seal.
func persistParticipationLoss(ctx context.Context, tx *sqlxTxWrapper, change participationExpiryChange) error {
	attempt, participation, flag, evidence, suspension := change.attempt, change.participation, change.flag, change.evidence, change.suspension
	if err := endParticipation(ctx, tx, participation, model.DeliveryClosedParticipation, participation.LeaseExpiresAt); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `UPDATE exam_attempt_connections
		SET state = 'closed', closed_at = ?, close_reason = 'lease_expired'
		WHERE exam_attempt_id = ?
			AND participation_id = ?
			AND state = 'open'`, participation.EndedAt.Time, attempt.ID.String(), participation.ID.String()); err != nil {
		return fmt.Errorf("close expired Attempt Connection: %w", err)
	}

	// Connection Loss asks for its clip like any flag; Desktop finds the
	// request when it reconnects.
	if _, err := insertIntegrityFlag(ctx, tx, flag); err != nil {
		return err
	}
	if err := insertIntegrityEvidence(ctx, tx, evidence); err != nil {
		return err
	}

	return insertPolicySuspension(ctx, tx, suspension, attempt.Revision)
}

func lockParticipationExpiry(
	ctx context.Context,
	tx *sqlxTxWrapper,
	attemptID model.ExamAttemptID,
	participationID model.AttemptParticipationID,
) (participationExpiryLockRow, error) {
	var row participationExpiryLockRow
	if _, err := tx.Exec(ctx, `SELECT s.id `+attemptSittingFrom+` WHERE a.id = ? FOR SHARE OF s`, attemptID.String()); err != nil {
		return row, fmt.Errorf("lock Exam Sitting for Attempt Participation expiry: %w", err)
	}
	err := tx.Get(ctx, &row, `SELECT `+attemptSittingIdentityColumns+`,
			a.id AS attempt_id, p.id AS participation_id, p.generation, p.lease_expires_at,
			a.state AS attempt_state, a.admission_revision_id, a.created_at AS attempt_created_at,
			a.updated_at AS attempt_updated_at, a.submitted_at, a.revision AS attempt_revision,
			p.state AS participation_state, p.session_id, p.renewal_sequence,
			p.continuity_credential_hash, p.started_at, p.updated_at AS participation_updated_at,
			p.ended_at, p.end_reason, `+effectiveSittingEnd+` AS sitting_end_at
		`+attemptSittingFrom+`
		JOIN exam_attempt_participations p ON p.exam_attempt_id = a.id
		WHERE a.id = ?
			AND p.id = ?
		FOR UPDATE OF a, p`, attemptID.String(), participationID.String())
	if err != nil {
		return row, translateError("attempt_participation", participationID.String(), err)
	}

	return row, nil
}

func (row participationExpiryLockRow) domain() (*model.ExamAttempt, *model.AttemptParticipation, error) {
	due, err := row.expiryDue()
	if err != nil {
		return nil, nil, err
	}

	revisionID, err := model.ParseExamRevisionID(row.AdmissionRevisionID)
	if err != nil {
		return nil, nil, invalidPersistedState("exam_attempt", "admission_revision_id", err)
	}

	attempt := &model.ExamAttempt{
		ID:                  due.AttemptID,
		ExamID:              due.ExamID,
		SittingID:           due.SittingID,
		CandidateUserID:     due.CandidateUserID,
		AdmissionRevisionID: revisionID,
		State:               model.ExamAttemptState(row.AttemptState),
		CreatedAt:           model.TimeUTC(row.AttemptCreatedAt),
		UpdatedAt:           model.TimeUTC(row.AttemptUpdatedAt),
		SubmittedAt:         OptionalTimeFromNullTime(row.SubmittedAt),
		Revision:            row.AttemptRevision,
	}
	if err = attempt.Validate(); err != nil {
		return nil, nil, invalidPersistedState("exam_attempt", "value", err)
	}

	sessionID, err := model.ParseSessionID(row.SessionID)
	if err != nil {
		return nil, nil, invalidPersistedState("attempt_participation", "session_id", err)
	}

	participation := &model.AttemptParticipation{
		ID:                       due.ParticipationID,
		AttemptID:                due.AttemptID,
		SessionID:                sessionID,
		State:                    model.AttemptParticipationState(row.ParticipationState),
		Generation:               row.Generation,
		RenewalSequence:          row.RenewalSequence,
		ContinuityCredentialHash: row.CredentialHash,
		StartedAt:                model.TimeUTC(row.StartedAt),
		UpdatedAt:                model.TimeUTC(row.ParticipationUpdatedAt),
		LeaseExpiresAt:           model.TimeUTC(row.LeaseExpiresAt),
		EndedAt:                  OptionalTimeFromNullTime(row.EndedAt),
		EndReason:                model.AttemptParticipationEndReason(row.EndReason.String),
	}
	if err = participation.Validate(); err != nil {
		return nil, nil, invalidPersistedState("attempt_participation", "value", err)
	}

	return attempt, participation, nil
}

type participationExpiryRecordRow struct {
	FlagID                    string         `db:"flag_id"`
	FlagKind                  string         `db:"flag_kind"`
	FlagState                 string         `db:"flag_state"`
	EvidenceID                string         `db:"evidence_id"`
	EvidenceKind              string         `db:"evidence_kind"`
	SuspensionID              string         `db:"suspension_id"`
	SuspensionState           string         `db:"suspension_state"`
	SuspensionAttemptRevision int64          `db:"suspension_attempt_revision"`
	SuspensionSource          string         `db:"suspension_source"`
	CandidateReason           string         `db:"candidate_reason"`
	ReallowedByUserID         string         `db:"reallowed_by_user_id"`
	FlagCreatedAt             time.Time      `db:"flag_created_at"`
	ObservedAt                time.Time      `db:"observed_at"`
	RecordedAt                time.Time      `db:"recorded_at"`
	SuspensionStartedAt       time.Time      `db:"suspension_started_at"`
	SuspensionEndedAt         sql.NullTime   `db:"ended_at"`
	PrivateReason             sql.NullString `db:"private_reason"`
}

func loadParticipationExpiryResult(
	ctx context.Context,
	tx *sqlxTxWrapper,
	row participationExpiryLockRow,
	replayed bool,
) (*store.ExamAttemptParticipationExpiryResult, error) {
	currentAttempt, participation, err := row.domain()
	if err != nil {
		return nil, err
	}

	due, err := row.expiryDue()
	if err != nil {
		return nil, err
	}

	var records participationExpiryRecordRow
	err = tx.Get(ctx, &records, `SELECT f.id AS flag_id, f.policy_kind AS flag_kind,
			f.state AS flag_state, f.created_at AS flag_created_at, e.id AS evidence_id,
			e.policy_kind AS evidence_kind, e.observed_at, e.recorded_at, su.id AS suspension_id,
			su.state AS suspension_state, su.suspension_attempt_revision,
			su.source AS suspension_source, su.candidate_reason,
			su.started_at AS suspension_started_at, su.ended_at,
			COALESCE(su.reallowed_by_user_id, '') AS reallowed_by_user_id, su.private_reason
		FROM integrity_flags f
		JOIN integrity_evidence e ON e.integrity_flag_id = f.id
		JOIN exam_attempt_suspensions su ON su.integrity_flag_id = f.id
		WHERE f.exam_attempt_id = ?
			AND f.generation = ?
			AND f.policy_kind = 'connection_loss'`, row.AttemptID, row.Generation)
	if err != nil {
		return nil, translateError("attempt_expiry", row.AttemptID, err)
	}

	flag, evidence, suspension, err := participationExpiryRecords(records, due, row.Generation)
	if err != nil {
		return nil, err
	}

	attempt := *currentAttempt
	attempt.State, attempt.UpdatedAt, attempt.SubmittedAt, attempt.Revision = model.ExamAttemptSuspended,
		model.TimeUTC(records.SuspensionStartedAt), model.OptionalTime{}, records.SuspensionAttemptRevision
	if err = attempt.Validate(); err != nil {
		return nil, invalidPersistedState("exam_attempt", "expiry_value", err)
	}

	connection, connectionClosed, err := loadExpiredAttemptConnection(ctx, tx, row, due)
	if err != nil {
		return nil, err
	}

	return &store.ExamAttemptParticipationExpiryResult{
		ExamID:          due.ExamID,
		SittingID:       due.SittingID,
		ClassID:         due.ClassID,
		CandidateUserID: due.CandidateUserID,
		Attempt:         &attempt,
		Participation: &store.ExamAttemptParticipationView{
			ID:              participation.ID,
			AttemptID:       participation.AttemptID,
			State:           participation.State,
			Generation:      participation.Generation,
			RenewalSequence: participation.RenewalSequence,
			StartedAt:       participation.StartedAt,
			UpdatedAt:       participation.UpdatedAt,
			LeaseExpiresAt:  participation.LeaseExpiresAt,
			EndedAt:         participation.EndedAt,
			EndReason:       participation.EndReason,
		},
		Connection:       connection,
		ConnectionClosed: connectionClosed,
		Evidence:         evidence,
		Flag:             flag,
		Suspension:       suspension,
		DatabaseTime:     model.TimeUTC(records.FlagCreatedAt),
		Replayed:         replayed,
	}, nil
}

// participationExpiryRecords validates the connection loss flag, evidence and
// suspension of one expiry and returns the suspension as it was recorded at
// expiry.
func participationExpiryRecords(
	records participationExpiryRecordRow,
	due *store.ExamAttemptParticipationExpiryDue,
	generation int64,
) (*model.IntegrityFlag, *model.IntegrityEvidence, *store.ExamAttemptSuspensionView, error) {
	flagID, err := model.ParseIntegrityFlagID(records.FlagID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("integrity_flag", "id", err)
	}

	evidenceID, err := model.ParseIntegrityEvidenceID(records.EvidenceID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("integrity_evidence", "id", err)
	}

	suspensionID, err := model.ParseAttemptSuspensionID(records.SuspensionID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_suspension", "id", err)
	}

	flag := &model.IntegrityFlag{
		ID:         flagID,
		AttemptID:  due.AttemptID,
		Generation: generation,
		Kind:       model.IntegrityPolicyKind(records.FlagKind),
		State:      model.IntegrityFlagState(records.FlagState),
		CreatedAt:  model.TimeUTC(records.FlagCreatedAt),
	}
	if err = flag.Validate(); err != nil {
		return nil, nil, nil, invalidPersistedState("integrity_flag", "value", err)
	}

	evidence := &model.IntegrityEvidence{
		ID:              evidenceID,
		AttemptID:       due.AttemptID,
		ParticipationID: due.ParticipationID,
		FlagID:          flagID,
		Generation:      generation,
		Kind:            model.IntegrityPolicyKind(records.EvidenceKind),
		ObservedAt:      model.TimeUTC(records.ObservedAt),
		RecordedAt:      model.TimeUTC(records.RecordedAt),
	}
	if err = evidence.Validate(); err != nil {
		return nil, nil, nil, invalidPersistedState("integrity_evidence", "value", err)
	}

	var reallowed model.UserID
	if records.ReallowedByUserID != "" {
		reallowed, err = model.ParseUserID(records.ReallowedByUserID)
		if err != nil {
			return nil, nil, nil, invalidPersistedState("attempt_suspension", "reallowed_by_user_id", err)
		}
	}

	currentSuspension := &model.AttemptSuspension{
		ID:                suspensionID,
		AttemptID:         due.AttemptID,
		ParticipationID:   due.ParticipationID,
		FlagID:            flagID,
		Generation:        generation,
		State:             model.AttemptSuspensionState(records.SuspensionState),
		Source:            model.AttemptSuspensionSource(records.SuspensionSource),
		CandidateReason:   model.AttemptSuspensionCandidateReason(records.CandidateReason),
		StartedAt:         model.TimeUTC(records.SuspensionStartedAt),
		EndedAt:           OptionalTimeFromNullTime(records.SuspensionEndedAt),
		ReallowedByUserID: reallowed,
		PrivateReason:     records.PrivateReason.String,
	}
	if err = currentSuspension.Validate(); err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_suspension", "value", err)
	}

	historicalSuspension, err := model.NewPolicyAttemptSuspension(
		suspensionID,
		due.AttemptID,
		due.ParticipationID,
		flagID,
		generation,
		model.AttemptSuspensionCandidateReason(records.CandidateReason),
		records.SuspensionStartedAt,
	)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_suspension", "expiry_value", err)
	}

	suspension := &store.ExamAttemptSuspensionView{
		ID:              historicalSuspension.ID,
		AttemptID:       historicalSuspension.AttemptID,
		ParticipationID: historicalSuspension.ParticipationID,
		FlagID:          historicalSuspension.FlagID,
		Generation:      historicalSuspension.Generation,
		State:           historicalSuspension.State,
		Source:          historicalSuspension.Source,
		CandidateReason: historicalSuspension.CandidateReason,
		StartedAt:       historicalSuspension.StartedAt,
	}
	return flag, evidence, suspension, nil
}

// loadExpiredAttemptConnection loads the participation's latest connection,
// if any, and reports whether lease expiry closed it.
func loadExpiredAttemptConnection(
	ctx context.Context,
	tx *sqlxTxWrapper,
	row participationExpiryLockRow,
	due *store.ExamAttemptParticipationExpiryDue,
) (*store.ExamAttemptManagerConnection, bool, error) {
	var connectionRow attemptConnectionRow
	err := tx.Get(ctx, &connectionRow, `SELECT id, exam_attempt_id, participation_id, session_id,
			state, opened_at, closed_at, close_reason
		FROM exam_attempt_connections
		WHERE participation_id = ?
		ORDER BY opened_at DESC, id DESC
		LIMIT 1`, row.ParticipationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load expired Attempt Connection: %w", err)
	}

	id, err := model.ParseAttemptConnectionID(connectionRow.ID)
	if err != nil {
		return nil, false, invalidPersistedState("attempt_connection", "id", err)
	}

	attemptID, err := model.ParseExamAttemptID(connectionRow.AttemptID)
	if err != nil {
		return nil, false, invalidPersistedState("attempt_connection", "exam_attempt_id", err)
	}

	participationID, err := model.ParseAttemptParticipationID(connectionRow.ParticipationID)
	if err != nil {
		return nil, false, invalidPersistedState("attempt_connection", "participation_id", err)
	}

	sessionID, err := model.ParseSessionID(connectionRow.SessionID)
	if err != nil {
		return nil, false, invalidPersistedState("attempt_connection", "session_id", err)
	}

	domainConnection := &model.AttemptConnection{
		ID:              id,
		AttemptID:       attemptID,
		ParticipationID: participationID,
		SessionID:       sessionID,
		State:           model.AttemptConnectionState(connectionRow.State),
		OpenedAt:        model.TimeUTC(connectionRow.OpenedAt),
		ClosedAt:        OptionalTimeFromNullTime(connectionRow.ClosedAt),
		CloseReason:     model.AttemptConnectionCloseReason(connectionRow.CloseReason.String),
	}
	if attemptID != due.AttemptID || participationID != due.ParticipationID {
		return nil, false, invalidPersistedState("attempt_connection", "ownership", errors.New("mismatched Attempt Connection ownership"))
	}
	if err = domainConnection.Validate(); err != nil {
		return nil, false, invalidPersistedState("attempt_connection", "value", err)
	}

	return &store.ExamAttemptManagerConnection{
			ID:          id,
			State:       domainConnection.State,
			OpenedAt:    domainConnection.OpenedAt,
			ClosedAt:    domainConnection.ClosedAt,
			CloseReason: domainConnection.CloseReason,
		},
		domainConnection.CloseReason == model.AttemptConnectionCloseLeaseExpired, nil
}

func participationExpiryAudit(result *store.ExamAttemptParticipationExpiryResult) commandAudit {
	return commandAudit{result: map[string]any{
		"exam_id":               result.ExamID.String(),
		"exam_sitting_id":       result.SittingID.String(),
		"exam_attempt_id":       result.Attempt.ID.String(),
		"participation_id":      result.Participation.ID.String(),
		"generation":            result.Participation.Generation,
		"integrity_evidence_id": result.Evidence.ID.String(),
		"integrity_flag_id":     result.Flag.ID.String(),
		"suspension_id":         result.Suspension.ID.String(),
		"replayed":              result.Replayed,
	}, operation: "Attempt Participation expiry"}
}
