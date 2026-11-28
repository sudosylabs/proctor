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

type endedFocusLossAccessRow struct {
	candidateAttemptRow
	SubmissionID           string         `db:"submission_id"`
	FinalSequence          int64          `db:"final_focus_loss_sequence"`
	ParticipationEndReason sql.NullString `db:"participation_end_reason"`
	ConnectionID           string         `db:"connection_id"`
	ConnectionCloseReason  sql.NullString `db:"connection_close_reason"`
	DatabaseNow            time.Time
}

const candidateAttemptEndedFocusLossSelect = `SELECT ` + candidateAttemptColumns + `,
			sub.id AS submission_id, sub.final_focus_loss_sequence, p.end_reason AS participation_end_reason,
			c.id AS connection_id, c.close_reason AS connection_close_reason
		FROM exam_attempts a` + candidateAttemptSittingJoin + candidateAttemptConnectionJoins + candidateAttemptUserJoin + `
		JOIN exam_submissions sub ON sub.exam_attempt_id = a.id AND sub.sealed = true AND sub.integrity_retired_at IS NULL
			AND p.id = sub.participation_id AND p.generation = sub.generation AND c.id = sub.connection_id` + candidateAttemptWhere

const candidateAttemptEndedFocusLossReadSelect = candidateAttemptEndedFocusLossSelect + `
		FOR SHARE OF a, p, c, sub, s, se, u`
const candidateAttemptEndedFocusLossWriteSelect = candidateAttemptEndedFocusLossSelect + `
		FOR UPDATE OF a, p, c, sub
		FOR SHARE OF s, se, u`

// ResolveEndedFocusLossTarget resolves the audit scope of a late report
// against a sealed submission without mutating anything. It accepts only the
// exact candidate, session, credential, generation and connection the
// submission retained.
func (s *SQLExamFocusLossStore) ResolveEndedFocusLossTarget(ctx context.Context,
	access store.CandidateAttemptProof,
) (*store.ExamAttemptFocusLossDiscrepancyTarget, error) {
	if err := validateFocusLossAccess(access); err != nil {
		return nil, err
	}
	return runSQLTransaction(
		ctx,
		s.GetMaster().Begin,
		"resolve ended Focus Loss target",
		func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamAttemptFocusLossDiscrepancyTarget, error) {
			row, err := lockEndedFocusLossAccess(ctx, tx, access, false)
			if err != nil {
				return nil, err
			}
			return endedFocusLossTarget(row)
		},
	)
}

func validateEndedFocusLoss(input *store.ExamAttemptFocusLossDiscrepancy) error {
	if input == nil ||
		validateFocusLossAccess(input.Access) != nil ||
		!input.DiscrepancyID.IsValid() ||
		!input.SignalID.IsValid() ||
		input.Sequence < 1 ||
		input.DurationMilliseconds < 1 ||
		input.DurationMilliseconds > model.FocusLossMaximumDurationMilliseconds ||
		!input.Source.IsValid() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return store.NewErrInvalidInput("integrity_discrepancy", "signal", nil)
	}
	return nil
}

// RecordEndedFocusLoss keeps a late report as a bounded discrepancy on the
// sealed submission. A matching same-sequence report is a duplicate; a
// differing one is a focus_loss_sequence conflict. It serializes on the
// submission and never changes submission integrity or a review.
func (s *SQLExamFocusLossStore) RecordEndedFocusLoss(ctx context.Context,
	input *store.ExamAttemptFocusLossDiscrepancy,
) (*store.ExamAttemptFocusLossDiscrepancyResult, error) {
	if err := validateEndedFocusLoss(input); err != nil {
		return nil, err
	}
	return runSQLTransaction(
		ctx,
		s.GetMaster().Begin,
		"record ended Focus Loss discrepancy",
		func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamAttemptFocusLossDiscrepancyResult, error) {
			access, err := lockEndedFocusLossAccess(ctx, tx, input.Access, true)
			if err != nil {
				return nil, err
			}

			target, err := endedFocusLossTarget(access)
			if err != nil {
				return nil, err
			}

			var retained integrityDiscrepancyRow
			err = tx.Get(
				ctx,
				&retained,
				integrityDiscrepancySelect+` WHERE submission_id = ? AND participation_id = ? AND generation = ? AND sequence = ?`,
				access.SubmissionID,
				access.ParticipationID,
				access.Generation,
				input.Sequence,
			)
			if err == nil {
				value, valueErr := retained.value()
				if valueErr != nil {
					return nil, valueErr
				}

				if value.DurationMilliseconds != input.DurationMilliseconds ||
					value.Source != input.Source {
					return nil, store.NewErrConflict("focus_loss", "focus_loss_sequence", nil)
				}

				result := &store.ExamAttemptFocusLossDiscrepancyResult{Target: *target, Discrepancy: value, Duplicate: true}
				if err = completeEndedFocusLossAudit(ctx, tx, result, input.AuditEventID, input.AuditAt); err != nil {
					return nil, err
				}

				return result, nil
			}

			if !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("load retained Integrity Discrepancy: %w", err)
			}

			var aggregate struct {
				Count        int           `db:"record_count"`
				LastSequence sql.NullInt64 `db:"last_sequence"`
			}
			if err = tx.Get(ctx, &aggregate, `SELECT count(*) AS record_count, max(sequence) AS last_sequence
				FROM integrity_discrepancies WHERE submission_id = ?`, access.SubmissionID); err != nil {
				return nil, fmt.Errorf("count Integrity Discrepancies: %w", err)
			}

			if aggregate.Count >= model.SubmissionReviewMaximumDiscrepancies {
				return nil, store.NewErrConflict("integrity_discrepancy", "focus_loss_discrepancy_limit", nil)
			}

			previous := access.FinalSequence
			if aggregate.LastSequence.Valid && aggregate.LastSequence.Int64 > previous {
				previous = aggregate.LastSequence.Int64
			}
			if input.Sequence <= previous {
				return nil, store.NewErrConflict("focus_loss", "focus_loss_sequence", nil)
			}

			value, err := model.NewIntegrityDiscrepancy(model.IntegrityDiscrepancySpecification{
				ID:                   input.DiscrepancyID,
				SubmissionID:         target.SubmissionID,
				AttemptID:            input.Access.AttemptID,
				ParticipationID:      input.Access.ParticipationID,
				Generation:           input.Access.Generation,
				Kind:                 model.IntegrityDiscrepancyLateFocusLoss,
				SignalID:             input.SignalID,
				Sequence:             input.Sequence,
				DurationMilliseconds: input.DurationMilliseconds,
				Source:               input.Source,
				MissingBefore:        input.Sequence - previous - 1,
				ReceivedAt:           access.DatabaseNow,
			})
			if err != nil {
				return nil, store.NewErrInvalidInput("integrity_discrepancy", "signal", err)
			}

			_, err = tx.Exec(
				ctx,
				`INSERT INTO integrity_discrepancies
				(id, submission_id, exam_attempt_id, participation_id, connection_id, generation, kind,
				 focus_loss_signal_id, sequence, duration_milliseconds, source, missing_before, received_at)
				VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				value.ID.String(),
				value.SubmissionID.String(),
				value.AttemptID.String(),
				value.ParticipationID.String(),
				input.Access.ConnectionID.String(),
				value.Generation,
				string(value.Kind),
				value.SignalID.String(),
				value.Sequence,
				value.DurationMilliseconds,
				nullableFocusLossSource(value.Source),
				value.MissingBefore,
				value.ReceivedAt,
			)
			if err != nil {
				return nil, fmt.Errorf("insert Integrity Discrepancy: %w", translateError("integrity_discrepancy", value.ID.String(), err))
			}

			// A waiver binds the accepted discrepancy count, so a new late row
			// invalidates it exactly as late Browser or native delivery does.
			// Finalized and released reviews stay unchanged by contract.
			if _, err = tx.Exec(
				ctx,
				`UPDATE submission_review_waivers SET inventory_invalidated = true WHERE submission_id = ?`,
				target.SubmissionID.String(),
			); err != nil {
				return nil, fmt.Errorf("invalidate Submission Review waiver: %w", err)
			}

			if err = invalidateSittingRecordsForIntegrity(ctx, tx, target.SittingID, access.DatabaseNow); err != nil {
				return nil, err
			}

			result := &store.ExamAttemptFocusLossDiscrepancyResult{Target: *target, Discrepancy: value}
			if err = completeEndedFocusLossAudit(ctx, tx, result, input.AuditEventID, input.AuditAt); err != nil {
				return nil, err
			}

			return result, nil
		},
	)
}

func lockEndedFocusLossAccess(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input store.CandidateAttemptProof,
	mutating bool,
) (endedFocusLossAccessRow, error) {
	var row endedFocusLossAccessRow
	// Records completion and retirement lock the sitting before its submissions.
	// Use that same order so late accepted data cannot race a completion check.
	var sittingID string
	if err := tx.Get(
		ctx,
		&sittingID,
		`SELECT exam_sitting_id FROM exam_attempts WHERE id = ? AND candidate_user_id = ?`,
		input.AttemptID.String(),
		input.CandidateUserID.String(),
	); err != nil {
		return row, translateError("exam_attempt", input.AttemptID.String(), err)
	}

	sittingLock := ` FOR SHARE`
	if mutating {
		sittingLock = ` FOR UPDATE`
	}
	if err := tx.Get(ctx, &sittingID, `SELECT id FROM exam_sittings WHERE id = ?`+sittingLock, sittingID); err != nil {
		return row, err
	}

	opts := candidateAttemptEndedFocusLossRead
	if mutating {
		opts = candidateAttemptEndedFocusLossWrite
	}
	_, now, err := lockCandidateAttempt(ctx, tx, input, opts, &row)
	if err != nil {
		return row, err
	}
	row.DatabaseNow = now
	if err = checkFocusLossProof(row.candidateAttemptRow, input, now); err != nil {
		return row, err
	}

	if row.AttemptState != string(model.ExamAttemptSubmitted) ||
		row.ParticipationState != string(model.AttemptParticipationEnded) ||
		row.ConnectionState != string(model.AttemptConnectionClosed) {
		return row, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}

	return row, nil
}

func endedFocusLossTarget(row endedFocusLossAccessRow) (*store.ExamAttemptFocusLossDiscrepancyTarget, error) {
	base, err := focusLossTarget(row.candidateAttemptRow)
	if err != nil {
		return nil, err
	}
	submissionID, err := model.ParseSubmissionID(row.SubmissionID)
	if err != nil {
		return nil, invalidPersistedState("integrity_discrepancy", "submission_id", err)
	}
	return &store.ExamAttemptFocusLossDiscrepancyTarget{ExamAttemptFocusLossTarget: *base, SubmissionID: submissionID}, nil
}

func completeEndedFocusLossAudit(
	ctx context.Context,
	tx *sqlxTxWrapper,
	result *store.ExamAttemptFocusLossDiscrepancyResult,
	auditID model.AuditEventID,
	auditAt time.Time,
) error {
	data := map[string]any{
		"submission_id":            result.Target.SubmissionID.String(),
		"exam_attempt_id":          result.Target.AttemptID.String(),
		"integrity_discrepancy_id": result.Discrepancy.ID.String(),
		"generation":               result.Discrepancy.Generation,
		"sequence":                 result.Discrepancy.Sequence,
	}
	if result.Duplicate {
		data["sequence_replayed"] = true
	}
	encoded, err := model.EncodeAuditData(data)
	if err != nil {
		return err
	}
	_, err = completeAuditEvent(ctx, tx, auditID, model.AuditStatusSuccess, "", encoded, auditAt)
	return err
}
