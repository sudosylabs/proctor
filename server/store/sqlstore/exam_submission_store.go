// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLExamSubmissionStore is the PostgreSQL adapter for voluntary terminal
// sealing and immutable manager inspection.
type SQLExamSubmissionStore struct{ *SQLStore }

// NewSQLExamSubmissionStore constructs an independently usable submission
// adapter for root registration and multi-node conformance tests.
func NewSQLExamSubmissionStore(sqlStore *SQLStore) store.ExamSubmissionStore {
	return &SQLExamSubmissionStore{SQLStore: sqlStore}
}

type examSubmissionSealAccessRow struct {
	candidateAttemptRow
	RetainedRevisionID     sql.NullString `db:"retained_revision_id"`
	RetainedProvenance     sql.NullString `db:"retained_provenance"`
	SittingEndAt           time.Time      `db:"sitting_end_at"`
	SubmitAdmittedAt       sql.NullTime   `db:"submit_admitted_at"`
	SubmitAdmissionDigest  []byte         `db:"submit_admission_digest"`
	AttemptCreatedAt       time.Time      `db:"attempt_created_at"`
	AttemptUpdatedAt       time.Time      `db:"attempt_updated_at"`
	AttemptSubmittedAt     sql.NullTime   `db:"attempt_submitted_at"`
	WorkRetiredAt          sql.NullTime   `db:"work_retired_at"`
	AttemptRevision        int64          `db:"attempt_revision"`
	WorkspaceCursor        int64          `db:"workspace_cursor"`
	RenewalSequence        int64          `db:"renewal_sequence"`
	ParticipationStartedAt time.Time      `db:"participation_started_at"`
	ParticipationUpdatedAt time.Time      `db:"participation_updated_at"`
	ParticipationEndedAt   sql.NullTime   `db:"participation_ended_at"`
	ParticipationEndReason sql.NullString `db:"participation_end_reason"`
	ConnectionOpenedAt     time.Time      `db:"connection_opened_at"`
	ConnectionClosedAt     sql.NullTime   `db:"connection_closed_at"`
	ConnectionCloseReason  sql.NullString `db:"connection_close_reason"`
}

const candidateAttemptSubmissionSelect = `SELECT ` + candidateAttemptColumns + candidateAttemptAcademicColumns + `,
			retained.exam_revision_id AS retained_revision_id, retained.provenance AS retained_provenance,
			retained.work_retired_at, ` + effectiveSittingEnd + ` AS sitting_end_at,
			a.submit_admitted_at, a.submit_admission_digest,
			a.created_at AS attempt_created_at, a.updated_at AS attempt_updated_at,
			a.submitted_at AS attempt_submitted_at, a.revision AS attempt_revision,
			w.id AS workspace_id, w.cursor AS workspace_cursor, p.renewal_sequence,
			p.started_at AS participation_started_at, p.updated_at AS participation_updated_at,
			p.ended_at AS participation_ended_at, p.end_reason AS participation_end_reason,
			c.opened_at AS connection_opened_at, c.closed_at AS connection_closed_at,
			c.close_reason AS connection_close_reason
		` + attemptSittingFrom + `
		LEFT JOIN exam_submissions retained ON retained.exam_attempt_id = a.id
			AND retained.sealed = true
		JOIN exam_attempt_workspaces w ON w.exam_attempt_id = a.id` + candidateAttemptConnectionJoins +
	attemptCandidateJoin + candidateAttemptAcademicJoins + attemptCandidateWhere + `
		FOR UPDATE OF a, p, c, w
		FOR SHARE OF s, se, u, cl, pl, pr, au, ap`

func (row examSubmissionSealAccessRow) currentRevisionID() string {
	if row.RetainedRevisionID.Valid {
		return row.RetainedRevisionID.String
	}
	return row.RevisionID
}

func validExamSubmissionSealAccess(access store.ExamSubmissionSealAccess) bool {
	return access.AttemptID.IsValid() &&
		access.ParticipationID.IsValid() &&
		access.Generation > 0 &&
		access.ConnectionID.IsValid() &&
		access.CandidateUserID.IsValid() &&
		access.SessionID.IsValid() &&
		model.IsValidTokenHash(access.ContinuityCredentialHash) &&
		access.ExpectedWorkspaceCursor >= 0 &&
		access.ExpectedCurrentRevisionID.IsValid() &&
		access.FinalFocusLossSequence >= 0
}

func (s *SQLExamSubmissionStore) ResolveSealTarget(
	ctx context.Context,
	access store.ExamSubmissionSealAccess,
) (*store.ExamSubmissionSealTarget, error) {
	if !validExamSubmissionSealAccess(access) {
		return nil, store.NewErrInvalidInput("exam_submission", "seal_access", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "resolve Exam Submission seal target", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.ExamSubmissionSealTarget, error) {
		row, _, databaseNow, err := lockExamSubmissionSealAccess(ctx, tx, access, true)
		if err != nil {
			return nil, err
		}

		target, targetErr := examSubmissionSealTarget(row)
		if targetErr != nil {
			return nil, targetErr
		}

		target.Replayed = row.AttemptState == string(model.ExamAttemptSubmitted)
		target.SealAt = actionMillis(databaseNow)
		if target.Replayed {
			return target, nil
		}
		// Past the cutoff only the admission earned before it can seal.
		if !row.openBeforeEnd(databaseNow) {
			target.SealAt = row.currentSubmitAdmission(access)
			return target, nil
		}
		if access.KeyDigest == ([sha256.Size]byte{}) {
			return target, nil
		}
		digest := submitAdmissionDigest(access)
		if _, err = tx.Exec(ctx, `UPDATE exam_attempts SET submit_admitted_at = ?, submit_admission_digest = ? WHERE id = ?`,
			target.SealAt, digest[:], access.AttemptID.String()); err != nil {
			return nil, fmt.Errorf("record Exam Submission admission: %w", err)
		}
		return target, nil
	})
}

func lockExamSubmissionSealAccess(
	ctx context.Context,
	tx *sqlxTxWrapper,
	access store.ExamSubmissionSealAccess,
	allowCommittedCausal bool,
) (examSubmissionSealAccessRow, examSubmissionIntegrityTail, time.Time, error) {
	var zero examSubmissionSealAccessRow
	if !validExamSubmissionSealAccess(access) {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, store.NewErrInvalidInput("exam_submission", "seal_access", nil)
	}
	var row examSubmissionSealAccessRow
	if _, _, err := lockCandidateAttempt(ctx, tx, access.CandidateAttemptProof, candidateAttemptSubmission, &row); err != nil {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, err
	}
	if row.WorkRetiredAt.Valid {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, store.NewErrNotFound("exam_submission_access", access.AttemptID.String())
	}

	memberships, err := lockCandidateAttemptMembershipHistory(ctx, tx, row.ClassID, access.CandidateUserID)
	if err != nil {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, fmt.Errorf("lock Exam Submission membership history: %w", err)
	}

	integrityTail, err := lockExamSubmissionIntegrityTail(ctx, tx, access)
	if err != nil {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, err
	}
	var interaction securityInteractionState
	if row.AttemptState == string(model.ExamAttemptActive) && row.ParticipationState == string(model.AttemptParticipationActive) &&
		row.ConnectionState == string(model.AttemptConnectionOpen) {
		if interaction, err = lockSecurityInteractionState(ctx, tx, access.AttemptID); err != nil {
			return zero, examSubmissionIntegrityTail{}, time.Time{}, err
		}
	}

	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, fmt.Errorf("read Exam Submission decision time: %w", err)
	}

	databaseNow = model.TimeUTC(databaseNow)
	if err = verifyExamSubmissionCandidateAccess(row, memberships, access, databaseNow); err != nil {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, err
	}

	if row.AttemptState == string(model.ExamAttemptSubmitted) {
		if !allowCommittedCausal || row.RetainedProvenance.String == string(model.ExamSubmissionSittingClosed) {
			return zero, examSubmissionIntegrityTail{}, time.Time{}, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
		}
		if err = verifyCommittedExamSubmissionCausal(ctx, tx, row, access); err != nil {
			return zero, examSubmissionIntegrityTail{}, time.Time{}, err
		}
		return row, integrityTail, databaseNow, nil
	}

	if err = verifyActiveExamSubmissionSealAccess(ctx, tx, row, access, interaction, databaseNow); err != nil {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, err
	}
	if access.FinalFocusLossSequence < integrityTail.AcceptedSequence ||
		access.FinalFocusLossSequence-integrityTail.AcceptedSequence > math.MaxInt64-integrityTail.TotalUnresolved {
		return zero, examSubmissionIntegrityTail{}, time.Time{}, store.NewErrConflict("focus_loss_signal", "focus_loss_sequence", nil)
	}

	return row, integrityTail, databaseNow, nil
}

// verifyExamSubmissionCandidateAccess requires exactly one current membership,
// a live session and academic chain, and the presented participation credential.
func verifyExamSubmissionCandidateAccess(
	row examSubmissionSealAccessRow,
	memberships []candidateAttemptMembershipRow,
	access store.ExamSubmissionSealAccess,
	databaseNow time.Time,
) error {
	if currentCandidateAttemptMemberships(memberships, databaseNow) != 1 ||
		!row.hasCurrentSession(databaseNow) ||
		row.UserArchivedAt.Valid ||
		row.UserDisabledAt.Valid ||
		row.ClassArchived.Valid ||
		row.LevelArchived.Valid ||
		row.ProgrammeArchived.Valid ||
		row.UnitArchived.Valid ||
		row.PeriodArchived.Valid {
		return store.NewErrNotFound("exam_submission_access", access.AttemptID.String())
	}

	if row.Generation != access.Generation {
		return store.NewErrConflict("attempt_participation", "attempt_participation_generation", nil)
	}
	if !row.matchesCredential(access.CandidateAttemptProof) {
		return store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
	}

	return nil
}

// verifyCommittedExamSubmissionCausal locks the sealed submission of an
// already submitted attempt and requires it to match the presented causal access.
func verifyCommittedExamSubmissionCausal(
	ctx context.Context,
	tx *sqlxTxWrapper,
	row examSubmissionSealAccessRow,
	access store.ExamSubmissionSealAccess,
) error {
	var causal struct {
		ExamRevisionID         string `db:"exam_revision_id"`
		WorkspaceCursor        int64  `db:"workspace_cursor"`
		FinalFocusLossSequence int64  `db:"final_focus_loss_sequence"`
		ParticipationID        string `db:"participation_id"`
		Generation             int64  `db:"generation"`
		ConnectionID           string `db:"connection_id"`
		Sealed                 bool   `db:"sealed"`
	}
	if causalErr := tx.Get(ctx, &causal, `SELECT exam_revision_id, workspace_cursor,
			final_focus_loss_sequence, participation_id, generation, connection_id, sealed
		FROM exam_submissions
		WHERE exam_attempt_id = ?
		FOR UPDATE`, access.AttemptID.String()); causalErr != nil {
		return translateError("exam_submission", access.AttemptID.String(), causalErr)
	}

	if causal.ParticipationID != access.ParticipationID.String() || causal.Generation != access.Generation {
		return store.NewErrConflict("attempt_participation", "attempt_participation_generation", nil)
	}

	if causal.ConnectionID != access.ConnectionID.String() ||
		row.ConnectionState != string(model.AttemptConnectionClosed) ||
		row.ConnectionCloseReason.String != string(model.AttemptConnectionCloseSubmitted) {
		return store.NewErrConflict("attempt_connection", "attempt_connection_closed", nil)
	}

	if err := requireNoCandidateChangesAfter(ctx, tx, row.WorkspaceID, access.ExpectedWorkspaceCursor,
		causal.WorkspaceCursor); err != nil {
		return err
	}
	if causal.FinalFocusLossSequence != access.FinalFocusLossSequence {
		return store.NewErrConflict("focus_loss_signal", "focus_loss_sequence", nil)
	}
	if causal.ExamRevisionID != access.ExpectedCurrentRevisionID.String() {
		return store.NewErrConflict("exam_submission", "exam_submission_causal_selector", nil)
	}

	if !causal.Sealed ||
		row.ParticipationState != string(model.AttemptParticipationEnded) ||
		row.ParticipationEndReason.String != string(model.AttemptParticipationEndSubmitted) {
		return store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}

	return nil
}

// actionMillis is the millisecond action time every seal path records.
func actionMillis(at time.Time) time.Time {
	return model.TimeFromMillis(model.MillisFromTime(at))
}

func (row examSubmissionSealAccessRow) openBeforeEnd(databaseNow time.Time) bool {
	return row.SittingState == string(model.ExamSittingOpen) && databaseNow.Before(row.SittingEndAt)
}

// Both phases derive this from the actual selector. Only validated IDs,
// integers and the key digest enter the fixed, versioned encoding. The
// environment may advance the stored workspace cursor during settlement.
func submitAdmissionDigest(access store.ExamSubmissionSealAccess) [sha256.Size]byte {
	return sha256.Sum256([]byte(fmt.Sprintf("submit/v1/%x/%s/%s/%s/%s/%d/%s/%s/%d/%d",
		access.KeyDigest, access.CandidateUserID.String(), access.SessionID.String(),
		access.AttemptID.String(), access.ParticipationID.String(), access.Generation,
		access.ConnectionID.String(), access.ExpectedCurrentRevisionID.String(),
		access.ExpectedWorkspaceCursor, access.FinalFocusLossSequence)))
}

func (row examSubmissionSealAccessRow) currentSubmitAdmission(access store.ExamSubmissionSealAccess) time.Time {
	digest := submitAdmissionDigest(access)
	at := model.TimeUTC(row.SubmitAdmittedAt.Time)
	if !row.SubmitAdmittedAt.Valid || !bytes.Equal(row.SubmitAdmissionDigest, digest[:]) ||
		at.Before(actionMillis(row.ParticipationStartedAt)) ||
		at.Before(actionMillis(row.ConnectionOpenedAt)) || !at.Before(row.SittingEndAt) {
		return time.Time{}
	}
	return at
}

// verifyActiveExamSubmissionSealAccess checks the open connection, live
// participation, sitting cutoff, revision and acknowledged workspace.
func verifyActiveExamSubmissionSealAccess(
	ctx context.Context,
	tx *sqlxTxWrapper,
	row examSubmissionSealAccessRow,
	access store.ExamSubmissionSealAccess,
	interaction securityInteractionState,
	databaseNow time.Time,
) error {
	if row.ConnectionState != string(model.AttemptConnectionOpen) {
		return store.NewErrConflict("attempt_connection", "attempt_connection_closed", nil)
	}
	// Past the cutoff, an admitted submit is judged at its admission instant.
	leaseAt := databaseNow
	if !row.openBeforeEnd(databaseNow) {
		admission := row.currentSubmitAdmission(access)
		if admission.IsZero() || (row.SittingState != string(model.ExamSittingOpen) && row.SittingState != string(model.ExamSittingClosing)) {
			return store.NewErrConflict("exam_sitting", "exam_sitting_state", nil)
		}
		leaseAt = admission
	}
	if row.ParticipationState != string(model.AttemptParticipationActive) || !leaseAt.Before(row.LeaseExpiresAt) {
		return store.NewErrConflict("attempt_participation", "attempt_participation_expired", nil)
	}
	if row.AttemptState != string(model.ExamAttemptActive) {
		return store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}
	if err := interaction.verify(leaseAt); err != nil {
		return err
	}
	if row.currentRevisionID() != access.ExpectedCurrentRevisionID.String() {
		return store.NewErrConflict("exam_sitting", "exam_sitting_revision_selection", nil)
	}

	var pendingAcknowledgements int
	if err := tx.Get(
		ctx,
		&pendingAcknowledgements,
		`SELECT COUNT(*)
		FROM exam_sitting_live_corrections live
		JOIN exam_revisions correction ON correction.id = live.correction_revision_id
			AND correction.exam_id = live.exam_id
		JOIN exam_revisions admission ON admission.id = ? AND admission.exam_id = live.exam_id
		JOIN exam_revisions current_revision ON current_revision.id = ?
			AND current_revision.exam_id = live.exam_id
		WHERE live.exam_sitting_id = ?
			AND correction.number > admission.number
			AND correction.number <= current_revision.number
			AND correction.candidate_correction_acknowledgement_required = true
			AND 'submission' = ANY(correction.candidate_correction_affected_capabilities)
			AND NOT EXISTS (
				SELECT 1
				FROM exam_attempt_correction_acknowledgements acknowledgement
				WHERE acknowledgement.exam_attempt_id = ?
					AND acknowledgement.correction_revision_id = correction.id
			)`,
		row.AdmissionRevisionID,
		row.currentRevisionID(),
		row.SittingID,
		access.AttemptID.String(),
	); err != nil {
		return err
	}

	if pendingAcknowledgements != 0 {
		return store.NewErrConflict("exam_submission", "exam_correction_acknowledgement_required", nil)
	}
	return requireNoCandidateChangesAfter(ctx, tx, row.WorkspaceID, access.ExpectedWorkspaceCursor, row.WorkspaceCursor)
}

// requireNoCandidateChangesAfter accepts a voluntary seal's expected cursor
// when every journaled change after it, up to the workspace's current
// cursor, was made by the execution environment. A candidate or assistant change after
// it, an expected cursor past the current one, or a change no longer
// journaled conflicts with attempt_workspace_cursor.
func requireNoCandidateChangesAfter(
	ctx context.Context,
	tx *sqlxTxWrapper,
	workspaceID string,
	expected int64,
	current int64,
) error {
	if expected == current {
		return nil
	}
	conflict := store.NewErrConflict("attempt_workspace", "attempt_workspace_cursor", nil)
	if expected > current {
		return conflict
	}
	var changes struct {
		Journaled   int64 `db:"journaled"`
		ByCandidate int64 `db:"by_candidate"`
	}
	if err := tx.Get(ctx, &changes, `SELECT COUNT(*) AS journaled,
			COUNT(*) FILTER (WHERE author_kind IN ('candidate', 'assistant')) AS by_candidate
		FROM exam_attempt_workspace_journal
		WHERE workspace_id = ? AND cursor > ? AND cursor <= ?`, workspaceID, expected, current); err != nil {
		return fmt.Errorf("read the Workspace changes after the seal cursor: %w", err)
	}
	if changes.Journaled != current-expected || changes.ByCandidate != 0 {
		return conflict
	}
	return nil
}

func examSubmissionSealTarget(row examSubmissionSealAccessRow) (*store.ExamSubmissionSealTarget, error) {
	examID, err := model.ParseExamID(row.ExamID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_id", err)
	}

	sittingID, err := model.ParseExamSittingID(row.SittingID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_sitting_id", err)
	}

	classID, err := model.ParseClassID(row.ClassID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "class_id", err)
	}

	candidateID, err := model.ParseUserID(row.CandidateID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "candidate_user_id", err)
	}

	workspaceID, err := model.ParseExamAttemptWorkspaceID(row.WorkspaceID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "workspace_id", err)
	}

	currentRevisionID, err := model.ParseExamRevisionID(row.currentRevisionID())
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_revision_id", err)
	}

	return &store.ExamSubmissionSealTarget{
		ExamID:            examID,
		SittingID:         sittingID,
		ClassID:           classID,
		CandidateUserID:   candidateID,
		WorkspaceID:       workspaceID,
		CurrentRevisionID: currentRevisionID,
	}, nil
}

type examSubmissionSealOutcome struct {
	Receipt          submissionReceiptDocument `json:"r"`
	ExamID           string                    `json:"e"`
	SittingID        string                    `json:"s"`
	ClassID          string                    `json:"c"`
	CandidateID      string                    `json:"u"`
	ParticipationID  string                    `json:"p"`
	Generation       int64                     `json:"g"`
	ConnectionID     string                    `json:"n"`
	ConnectionClosed bool                      `json:"x,omitempty"`
}

func (examSubmissionSealOutcome) outcomeDocument() {}

// submissionReceiptDocument spells store.ExamSubmissionReceipt inside a
// persisted outcome; the two convert directly.
type submissionReceiptDocument struct {
	BrowserActivity model.BrowserSubmissionSettlement `json:"browser_activity"`
	SubmissionID    model.SubmissionID                `json:"submission_id"`
	ReceiptCode     model.SubmissionReceiptCode       `json:"receipt_code"`
	AttemptID       model.ExamAttemptID               `json:"attempt_id"`
	ExamRevisionID  model.ExamRevisionID              `json:"exam_revision_id"`
	State           model.ExamAttemptState            `json:"state"`
	WorkspaceCursor int64                             `json:"workspace_cursor"`
	ManifestDigest  string                            `json:"manifest_digest"`
	// AssistantTranscriptDigest is read back after the insert binds it.
	AssistantTranscriptDigest string    `json:"assistant_transcript_digest"`
	SubmittedAt               time.Time `json:"submitted_at"`
}

// bindAssistantDigest names, in the receipt, the assistant inventory the
// insert of the Submission bound.
func bindAssistantDigest(ctx context.Context, tx *sqlxTxWrapper, outcome *examSubmissionSealOutcome) error {
	var digest string
	err := tx.Get(ctx, &digest, `SELECT digest FROM exam_attempt_assistant_inventories WHERE id=? AND submission_id=?`,
		outcome.Receipt.AttemptID.String(), outcome.Receipt.SubmissionID.String())
	if err != nil {
		return fmt.Errorf("read bound assistant inventory: %w", err)
	}
	outcome.Receipt.AssistantTranscriptDigest = digest
	return nil
}

func (s *SQLExamSubmissionStore) Seal(
	ctx context.Context,
	input *store.ExamSubmissionSeal,
	command *store.CommandIdempotency,
) (*store.ExamSubmissionSealResult, error) {
	if input == nil ||
		command == nil ||
		command.Operation != store.ExamSubmissionSealOperation ||
		command.UserID != input.Access.CandidateUserID ||
		!input.SubmissionID.IsValid() ||
		!input.ReceiptCode.IsValid() ||
		!validExamSubmissionSealAccess(input.Access) ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("exam_submission", "seal", nil)
	}

	prepared := *input
	// Never rely on the caller's copy of the key when consuming admission.
	prepared.Access.KeyDigest = command.KeyDigest
	result, err := runIdempotentMutation(ctx, s.SQLStore, "seal voluntary Exam Submission", idempotentMutation[examSubmissionSealOutcome]{
		command:      command,
		auditEventID: prepared.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (examSubmissionSealOutcome, error) {
			return sealExamSubmission(ctx, tx, &prepared)
		},
		encode: func(outcome examSubmissionSealOutcome) ([]byte, error) { return encodeOutcome(outcome) },
		decode: func(data []byte) (examSubmissionSealOutcome, error) {
			var outcome examSubmissionSealOutcome
			if err := decodeOutcome(data, &outcome); err != nil {
				return outcome, err
			}
			if _, err := examSubmissionSealResult(outcome); err != nil {
				return outcome, err
			}

			return outcome, nil
		},
		hydrateReplay: func(ctx context.Context, tx *sqlxTxWrapper, outcome examSubmissionSealOutcome) (examSubmissionSealOutcome, error) {
			if _, _, _, err := lockExamSubmissionSealAccess(ctx, tx, prepared.Access, true); err != nil {
				return outcome, err
			}

			value, err := browserSubmissionSettlement(ctx, tx, prepared.Access.AttemptID)
			if err != nil {
				return outcome, err
			}

			outcome.Receipt.BrowserActivity = value
			return outcome, nil
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, outcome examSubmissionSealOutcome, originalAuditID string) error {
			row, _, _, lockErr := lockExamSubmissionSealAccess(ctx, tx, prepared.Access, true)
			if lockErr != nil {
				return lockErr
			}

			target, targetErr := examSubmissionSealTarget(row)
			if targetErr != nil {
				return targetErr
			}

			if target.ExamID.String() != outcome.ExamID ||
				target.SittingID.String() != outcome.SittingID ||
				target.ClassID.String() != outcome.ClassID ||
				target.CandidateUserID.String() != outcome.CandidateID ||
				outcome.Receipt.AttemptID != prepared.Access.AttemptID ||
				outcome.ParticipationID != prepared.Access.ParticipationID.String() ||
				outcome.Generation != prepared.Access.Generation ||
				outcome.ConnectionID != prepared.Access.ConnectionID.String() {
				return store.NewErrNotFound("exam_submission_access", prepared.Access.AttemptID.String())
			}

			return completeCommandAudit(ctx, tx, prepared.AuditEventID, prepared.AuditAt,
				examSubmissionAudit(outcome, true, originalAuditID),
			)
		},
	})
	if err != nil {
		return nil, err
	}

	response, err := examSubmissionSealResult(result.Value)
	if err != nil {
		return nil, err
	}

	response.Replayed = result.Replayed
	return response, nil
}

type examSubmissionManifestPersistenceRow struct {
	EntryID           string         `db:"entry_id"`
	Kind              string         `db:"kind"`
	Path              string         `db:"path"`
	WorkspaceObjectID sql.NullString `db:"workspace_object_id"`
	ContentVersion    sql.NullString `db:"content_version"`
	MediaType         sql.NullString `db:"media_type"`
	SizeBytes         sql.NullInt64  `db:"size_bytes"`
	SHA256            sql.NullString `db:"sha256"`
	StorageOrigin     sql.NullString `db:"storage_origin"`
	StarterObjectID   sql.NullString `db:"starter_object_id"`
	AttemptObjectID   sql.NullString `db:"attempt_object_id"`
	AuthorKind        sql.NullString `db:"author_kind"`
	AuthorRef         sql.NullString `db:"author_ref"`
}

func sealExamSubmission(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamSubmissionSeal) (examSubmissionSealOutcome, error) {
	var zero examSubmissionSealOutcome
	recipient, err := lockMailRecipientUser(ctx, tx, input.Access.CandidateUserID)
	if err != nil {
		return zero, err
	}

	row, integrityTail, databaseNow, err := lockExamSubmissionSealAccess(ctx, tx, input.Access, false)
	if err != nil {
		return zero, err
	}

	// Before the cutoff a concurrent submit may refresh the admission, so
	// only a seal past the cutoff must carry the admission it was earned at.
	var admittedAt time.Time
	if !row.openBeforeEnd(databaseNow) {
		admittedAt = row.currentSubmitAdmission(input.Access)
	}
	sealAt, payloadKeyID, err := checkExamSubmissionSealPreconditions(ctx, tx, input, recipient, admittedAt, databaseNow)
	if err != nil {
		return zero, err
	}
	events := domainEventIdentities{EventID: input.DomainEventID, JobID: input.DomainEventJobID}
	if !events.valid() {
		return zero, store.NewErrInvalidInput("exam_submission", "domain_event", nil)
	}

	tail := input.Access.FinalFocusLossSequence - integrityTail.AcceptedSequence
	unresolved := integrityTail.TotalUnresolved + tail
	focusUnresolved := unresolved
	browserUnresolved, browserActivity, err := settleVoluntaryBrowserActivity(ctx, tx, input.Access, databaseNow)
	if err != nil {
		return zero, err
	}
	if browserUnresolved > math.MaxInt64-unresolved {
		return zero, store.NewErrConflict("browser_activity", "browser_activity_accounting", nil)
	}

	unresolved += browserUnresolved
	entries, err := loadAuthoritativeExamSubmissionManifest(ctx, tx, row.WorkspaceID)
	if err != nil {
		return zero, err
	}

	manifest, err := model.NewExamSubmissionManifest(row.WorkspaceCursor, entries)
	if err != nil {
		return zero, invalidPersistedState("exam_submission_manifest", "value", err)
	}

	attempt, participation, connection, err := row.activeDomain(input.Access)
	if err != nil {
		return zero, err
	}
	if err = model.SubmitExamAttempt(attempt, participation, connection, sealAt); err != nil {
		return zero, store.NewErrConflict("exam_attempt", "exam_attempt_state", err)
	}

	workspaceID, err := model.ParseExamAttemptWorkspaceID(row.WorkspaceID)
	if err != nil {
		return zero, invalidPersistedState("exam_submission", "workspace_id", err)
	}

	submission, err := model.NewExamSubmission(model.ExamSubmissionSpecification{
		ID:                       input.SubmissionID,
		ReceiptCode:              input.ReceiptCode,
		AttemptID:                input.Access.AttemptID,
		ExamRevisionID:           input.Access.ExpectedCurrentRevisionID,
		WorkspaceID:              workspaceID,
		Manifest:                 manifest,
		FinalFocusLossSequence:   input.Access.FinalFocusLossSequence,
		UnresolvedIntegrityCount: unresolved,
		BrowserActivity:          browserActivity,
		Provenance:               model.ExamSubmissionCandidateSubmitted,
		SubmittedAt:              sealAt,
	})
	if err != nil {
		return zero, store.NewErrInvalidInput("exam_submission", "value", nil).Wrap(err)
	}
	if err = insertVoluntaryExamSubmissionHeader(ctx, tx, submission, input.Access); err != nil {
		return zero, err
	}

	if err = insertTerminalIntegrityDiscrepancies(ctx, tx, submission, integrityDiscrepancyTarget{
		AttemptID:       input.Access.AttemptID,
		ParticipationID: input.Access.ParticipationID,
		Generation:      input.Access.Generation,
		ConnectionID:    input.Access.ConnectionID,
	}, terminalIntegrityDiscrepancies{FocusUnresolved: focusUnresolved,
		FocusReason:       model.IntegrityDiscrepancyFocusLossSequenceGap,
		BrowserUnresolved: browserUnresolved}); err != nil {
		return zero, err
	}

	if err = writeAndSealExamSubmissionManifest(ctx, tx, submission); err != nil {
		return zero, err
	}
	if err = settleVoluntaryExamSubmissionFocusLoss(ctx, tx, input.Access, integrityTail, tail); err != nil {
		return zero, err
	}
	if err = persistSubmittedExamAttempt(ctx, tx, attempt, participation, connection); err != nil {
		return zero, err
	}
	if err = failRequestedScreenClipsForSubmission(ctx, tx, submission.AttemptID, databaseNow); err != nil {
		return zero, err
	}

	target, err := examSubmissionSealTarget(row)
	if err != nil {
		return zero, err
	}

	outcome := examSubmissionSealOutcome{
		Receipt: submissionReceiptDocument{
			BrowserActivity: submission.BrowserActivity,
			SubmissionID:    submission.ID,
			ReceiptCode:     submission.ReceiptCode,
			AttemptID:       submission.AttemptID,
			ExamRevisionID:  submission.ExamRevisionID,
			State:           attempt.State,
			WorkspaceCursor: submission.WorkspaceCursor,
			ManifestDigest:  submission.ManifestDigest,
			SubmittedAt:     submission.SubmittedAt,
		},
		ExamID:          target.ExamID.String(),
		SittingID:       target.SittingID.String(),
		ClassID:         target.ClassID.String(),
		CandidateID:     target.CandidateUserID.String(),
		ParticipationID: participation.ID.String(),
		Generation:      participation.Generation,
		ConnectionID:    connection.ID.String(),
	}
	if err = bindAssistantDigest(ctx, tx, &outcome); err != nil {
		return zero, err
	}
	if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt,
		examSubmissionAudit(outcome, false, ""),
	); err != nil {
		return zero, err
	}
	if err = insertExamSubmissionReceiptMail(ctx, tx, input.Notice, payloadKeyID); err != nil {
		return zero, err
	}
	if err = insertExamAttemptSubmittedEvent(ctx, tx, events, submission, target.SittingID, target.ExamID, databaseNow); err != nil {
		return zero, err
	}

	return outcome, nil
}

// checkExamSubmissionSealPreconditions checks the seal time and receipt
// recipient, validates the receipt mail, and
// requires its payload key to be primary, returning the seal time and key.
func checkExamSubmissionSealPreconditions(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamSubmissionSeal,
	recipient *model.User,
	admittedAt time.Time,
	databaseNow time.Time,
) (time.Time, string, error) {
	sealAt := model.TimeUTC(input.AuditAt)
	if sealAt.After(databaseNow) || (!admittedAt.IsZero() && !sealAt.Equal(admittedAt)) {
		return time.Time{}, "", store.NewErrConflict("exam_submission", "seal_time", nil)
	}
	if !sameMailRecipient(recipient, input.Recipient) {
		return time.Time{}, "", store.NewErrConflict("exam_submission", "receipt_recipient_changed", nil)
	}

	payloadKeyID, err := validateExamSubmissionReceiptMail(
		input.Notice,
		recipient,
		input.SubmissionID,
		input.AuditAt,
		model.MailTemplateExamSubmissionReceived,
	)
	if err != nil {
		return time.Time{}, "", err
	}

	if payloadKeyID != "" {
		if err = requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
			return time.Time{}, "", err
		}
	}

	return sealAt, payloadKeyID, nil
}

// insertVoluntaryExamSubmissionHeader inserts the unsealed submission header
// bound to the presented participation generation and connection.
func insertVoluntaryExamSubmissionHeader(
	ctx context.Context,
	tx *sqlxTxWrapper,
	submission *model.ExamSubmission,
	access store.ExamSubmissionSealAccess,
) error {
	if err := sealAssistantTranscript(ctx, tx, submission.AttemptID); err != nil {
		return err
	}

	if _, err := tx.Exec(
		ctx,
		`INSERT INTO exam_submissions (
			id, receipt_code, exam_attempt_id, exam_revision_id, workspace_id, participation_id,
			generation, connection_id, manifest_schema_version, workspace_cursor, manifest_digest,
			manifest_entry_count, manifest_total_file_bytes, final_focus_loss_sequence,
			integrity_state, unresolved_integrity_count, provenance, submitted_at, sealed
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, false)`,
		submission.ID.String(),
		submission.ReceiptCode.String(),
		submission.AttemptID.String(),
		submission.ExamRevisionID.String(),
		submission.WorkspaceID.String(),
		access.ParticipationID.String(),
		access.Generation,
		access.ConnectionID.String(),
		submission.ManifestSchemaVersion,
		submission.WorkspaceCursor,
		submission.ManifestDigest,
		submission.ManifestEntryCount,
		submission.ManifestTotalFileBytes,
		submission.FinalFocusLossSequence,
		string(submission.IntegrityState),
		submission.UnresolvedIntegrityCount,
		string(submission.Provenance),
		submission.SubmittedAt,
	); err != nil {
		return fmt.Errorf("insert Exam Submission: %w", translateError("exam_submission", submission.ID.String(), err))
	}

	return bindExamSubmissionInventories(ctx, tx, submission)
}

func bindExamSubmissionInventories(ctx context.Context, tx *sqlxTxWrapper, submission *model.ExamSubmission) error {
	// Only an Attempt with an execution environment can have terminal input
	// or preview usage still on its way. Its late window runs from the seal's
	// commit, not from submitted_at, which a voluntary submit admitted before
	// the cutoff may predate.
	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return fmt.Errorf("read late execution evidence time: %w", err)
	}
	lateUntil := model.TimeUTC(databaseNow).Add(model.LateExecutionEvidence)
	result, err := tx.Exec(ctx, `INSERT INTO exam_attempt_evidence_inventories (
		exam_attempt_id, records, bytes, gaps, overflow, digest, submission_id, late_until
	) VALUES (?, 0, 0, 0, 0, ?, ?, CASE WHEN EXISTS (
		SELECT 1 FROM exam_attempt_environments WHERE exam_attempt_id = ?
	) THEN ?::timestamptz END)
	ON CONFLICT (exam_attempt_id) DO UPDATE SET submission_id = EXCLUDED.submission_id,
		late_until = EXCLUDED.late_until
	WHERE exam_attempt_evidence_inventories.submission_id IS NULL`,
		submission.AttemptID.String(), model.NewAttemptEvidenceInventory().Digest, submission.ID.String(),
		submission.AttemptID.String(), lateUntil)
	if err != nil {
		return fmt.Errorf("bind Attempt evidence inventory to Submission: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("attempt_evidence_inventory", "submission_sealed", rowsErr)
	}
	result, err = tx.Exec(ctx, `INSERT INTO exam_attempt_assistant_inventories (id, digest, submission_id) VALUES (?, ?, ?)
	ON CONFLICT (id) DO UPDATE SET submission_id = EXCLUDED.submission_id
	WHERE exam_attempt_assistant_inventories.submission_id IS NULL`,
		submission.AttemptID.String(), model.NewAssistantInventory().Digest, submission.ID.String())
	if err != nil {
		return fmt.Errorf("bind Assistant inventory to Submission: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("assistant_inventory", "submission_sealed", rowsErr)
	}
	if _, err := tx.Exec(ctx, `UPDATE exam_attempt_preview_usage SET submission_id = ?
		WHERE exam_attempt_id = ? AND submission_id IS NULL`,
		submission.ID.String(), submission.AttemptID.String()); err != nil {
		return fmt.Errorf("bind preview usage to Submission: %w", err)
	}
	return nil
}

// writeAndSealExamSubmissionManifest copies from the same locked Workspace
// that supplied the manifest digest. The returned totals fence the header.
func writeAndSealExamSubmissionManifest(ctx context.Context, tx *sqlxTxWrapper, submission *model.ExamSubmission) error {
	var copied struct {
		Entries int64 `db:"entries"`
		Bytes   int64 `db:"bytes"`
	}
	if err := tx.Get(ctx, &copied, `WITH copied AS (
		INSERT INTO exam_submission_manifest_entries (
			submission_id, workspace_id, entry_id, kind, path, content_version, media_type,
			size_bytes, sha256, storage_origin, starter_object_id, attempt_object_id,
			workspace_object_id, author_kind, author_ref
		)
		SELECT sub.id, e.workspace_id, e.id, e.kind, e.path, o.content_version, o.media_type,
			o.size_bytes, o.sha256, o.storage_origin, o.starter_object_id,
			CASE WHEN o.storage_origin = 'attempt' THEN o.id END, e.current_object_id,
			e.last_author_kind, e.last_author_ref
		FROM exam_submissions sub
		JOIN exam_attempt_workspace_entries e ON e.workspace_id = sub.workspace_id
		LEFT JOIN exam_attempt_workspace_objects o ON o.workspace_id = e.workspace_id AND o.id = e.current_object_id
		WHERE sub.id = ? AND NOT sub.sealed
		RETURNING size_bytes
	)
	SELECT count(*) AS entries, COALESCE(sum(size_bytes), 0)::bigint AS bytes FROM copied`, submission.ID.String()); err != nil {
		return fmt.Errorf("copy Exam Submission manifest: %w", err)
	}
	if copied.Entries != int64(submission.ManifestEntryCount) || copied.Bytes != submission.ManifestTotalFileBytes {
		return store.NewErrConflict("exam_submission", "exam_submission_manifest", nil)
	}
	sealed, err := tx.Exec(ctx, `UPDATE exam_submissions SET sealed = true WHERE id = ? AND NOT sealed`, submission.ID.String())
	if err != nil {
		return fmt.Errorf("seal Exam Submission header: %w", err)
	}
	if affected, rowsErr := sealed.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("exam_submission", "exam_submission_manifest", rowsErr)
	}
	return nil
}

// settleVoluntaryExamSubmissionFocusLoss charges the focus loss tail to the
// current evaluation and clears the generation's pending focus loss window.
func settleVoluntaryExamSubmissionFocusLoss(
	ctx context.Context,
	tx *sqlxTxWrapper,
	access store.ExamSubmissionSealAccess,
	integrityTail examSubmissionIntegrityTail,
	tail int64,
) error {
	if integrityTail.CurrentExists {
		if tail > math.MaxInt64-integrityTail.CurrentUnresolved {
			return store.NewErrConflict("focus_loss_signal", "focus_loss_sequence", nil)
		}

		if _, err := tx.Exec(
			ctx,
			`UPDATE exam_attempt_focus_loss_evaluations
			SET unresolved_missing_count = ?
			WHERE exam_attempt_id = ?
				AND generation = ?`,
			integrityTail.CurrentUnresolved+tail,
			access.AttemptID.String(),
			access.Generation,
		); err != nil {
			return fmt.Errorf("settle Exam Submission integrity gaps: %w", err)
		}
	}

	if _, err := tx.Exec(
		ctx,
		`DELETE FROM exam_attempt_focus_loss_pending WHERE exam_attempt_id = ? AND generation = ?`,
		access.AttemptID.String(),
		access.Generation,
	); err != nil {
		return fmt.Errorf("settle Exam Submission pending Focus Loss window: %w", err)
	}

	return nil
}

func nullableInt64Pointer(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func settleVoluntaryBrowserActivity(
	ctx context.Context,
	tx *sqlxTxWrapper,
	access store.ExamSubmissionSealAccess,
	databaseNow time.Time,
) (int64, model.BrowserSubmissionSettlement, error) {
	return settleSubmissionBrowserSources(ctx, tx, access.AttemptID, model.DeliveryClosedSubmission, databaseNow)
}

type examSubmissionIntegrityTail struct {
	AcceptedSequence  int64
	CurrentUnresolved int64
	TotalUnresolved   int64
	CurrentExists     bool
}

func lockExamSubmissionIntegrityTail(
	ctx context.Context,
	tx *sqlxTxWrapper,
	access store.ExamSubmissionSealAccess,
) (examSubmissionIntegrityTail, error) {
	var rows []struct {
		Generation       int64 `db:"generation"`
		AcceptedSequence int64 `db:"accepted_sequence"`
		Unresolved       int64 `db:"unresolved_missing_count"`
	}
	if err := tx.Select(
		ctx,
		&rows,
		`SELECT generation, accepted_sequence, unresolved_missing_count
		FROM exam_attempt_focus_loss_evaluations
		WHERE exam_attempt_id = ?
		ORDER BY generation
		FOR UPDATE`,
		access.AttemptID.String(),
	); err != nil {
		return examSubmissionIntegrityTail{}, fmt.Errorf("lock Exam Submission Focus Loss history: %w", err)
	}

	var result examSubmissionIntegrityTail
	for _, row := range rows {
		if row.Unresolved > math.MaxInt64-result.TotalUnresolved {
			return examSubmissionIntegrityTail{}, invalidPersistedState(
				"exam_submission",
				"integrity_gaps",
				errors.New("unresolved gap count overflows"),
			)
		}

		result.TotalUnresolved += row.Unresolved
		if row.Generation == access.Generation {
			result.CurrentExists = true
			result.AcceptedSequence = row.AcceptedSequence
			result.CurrentUnresolved = row.Unresolved
		}
	}

	return result, nil
}

func loadAuthoritativeExamSubmissionManifest(
	ctx context.Context,
	tx *sqlxTxWrapper,
	workspaceID string,
) ([]model.ExamSubmissionManifestEntry, error) {
	var rows []examSubmissionManifestPersistenceRow
	if err := tx.Select(ctx, &rows, `SELECT e.id AS entry_id, e.kind, e.path,
			e.current_object_id AS workspace_object_id, o.content_version, o.media_type,
			o.size_bytes, o.sha256, o.storage_origin, o.starter_object_id,
			CASE WHEN o.storage_origin = 'attempt' THEN o.id END AS attempt_object_id,
			e.last_author_kind AS author_kind, e.last_author_ref AS author_ref
		FROM exam_attempt_workspace_entries e
		LEFT JOIN exam_attempt_workspace_objects o ON o.workspace_id = e.workspace_id
			AND o.id = e.current_object_id
		WHERE e.workspace_id = ?
		ORDER BY e.id
		FOR SHARE OF e`, workspaceID); err != nil {
		return nil, fmt.Errorf("load authoritative Exam Submission manifest: %w", err)
	}

	entries := make([]model.ExamSubmissionManifestEntry, 0, len(rows))
	for _, row := range rows {
		entry, err := row.model()
		if err != nil {
			return nil, err
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

func (row examSubmissionManifestPersistenceRow) model() (model.ExamSubmissionManifestEntry, error) {
	id, err := model.ParseAttemptWorkspaceEntryID(row.EntryID)
	if err != nil {
		return model.ExamSubmissionManifestEntry{}, invalidPersistedState("exam_submission_manifest_entry", "entry_id", err)
	}

	entry := model.ExamSubmissionManifestEntry{
		EntryID:       id,
		Kind:          model.StarterWorkspaceEntryKind(row.Kind),
		Path:          row.Path,
		MediaType:     row.MediaType.String,
		SizeBytes:     row.SizeBytes.Int64,
		SHA256:        row.SHA256.String,
		StorageOrigin: model.AttemptWorkspaceObjectStorage(row.StorageOrigin.String),
		Author: model.AttemptWorkspaceAuthor{
			Kind: model.AttemptWorkspaceAuthorKind(row.AuthorKind.String),
			Ref:  row.AuthorRef.String,
		},
	}
	if row.ContentVersion.Valid {
		entry.ContentVersion, err = model.ParseWorkspaceContentVersion(row.ContentVersion.String)
		if err != nil {
			return entry, invalidPersistedState("exam_submission_manifest_entry", "content_version", err)
		}
	}

	if row.StarterObjectID.Valid {
		entry.StarterObjectID, err = model.ParseStarterWorkspaceObjectID(row.StarterObjectID.String)
		if err != nil {
			return entry, invalidPersistedState("exam_submission_manifest_entry", "starter_object_id", err)
		}
	}

	if row.AttemptObjectID.Valid {
		entry.AttemptObjectID, err = model.ParseAttemptWorkspaceObjectID(row.AttemptObjectID.String)
		if err != nil {
			return entry, invalidPersistedState("exam_submission_manifest_entry", "attempt_object_id", err)
		}
	}

	if err = entry.Validate(); err != nil {
		return entry, invalidPersistedState("exam_submission_manifest_entry", "value", err)
	}

	return entry, nil
}

func (row examSubmissionSealAccessRow) activeDomain(
	access store.ExamSubmissionSealAccess,
) (*model.ExamAttempt, *model.AttemptParticipation, *model.AttemptConnection, error) {
	examID, err := model.ParseExamID(row.ExamID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("exam_attempt", "exam_id", err)
	}

	sittingID, err := model.ParseExamSittingID(row.SittingID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("exam_attempt", "exam_sitting_id", err)
	}

	candidateID, err := model.ParseUserID(row.CandidateID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("exam_attempt", "candidate_user_id", err)
	}

	revisionID, err := model.ParseExamRevisionID(row.AdmissionRevisionID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("exam_attempt", "admission_revision_id", err)
	}

	attempt := &model.ExamAttempt{
		ID:                  access.AttemptID,
		ExamID:              examID,
		SittingID:           sittingID,
		CandidateUserID:     candidateID,
		AdmissionRevisionID: revisionID,
		State:               model.ExamAttemptState(row.AttemptState),
		CreatedAt:           model.TimeUTC(row.AttemptCreatedAt),
		UpdatedAt:           model.TimeUTC(row.AttemptUpdatedAt),
		SubmittedAt:         OptionalTimeFromNullTime(row.AttemptSubmittedAt),
		Revision:            row.AttemptRevision,
	}
	participation := &model.AttemptParticipation{
		ID:                       access.ParticipationID,
		AttemptID:                access.AttemptID,
		SessionID:                access.SessionID,
		State:                    model.AttemptParticipationState(row.ParticipationState),
		Generation:               row.Generation,
		RenewalSequence:          row.RenewalSequence,
		ContinuityCredentialHash: row.CredentialHash,
		StartedAt:                model.TimeUTC(row.ParticipationStartedAt),
		UpdatedAt:                model.TimeUTC(row.ParticipationUpdatedAt),
		LeaseExpiresAt:           model.TimeUTC(row.LeaseExpiresAt),
		EndedAt:                  OptionalTimeFromNullTime(row.ParticipationEndedAt),
		EndReason:                model.AttemptParticipationEndReason(row.ParticipationEndReason.String),
	}
	connection := &model.AttemptConnection{
		ID:              access.ConnectionID,
		AttemptID:       access.AttemptID,
		ParticipationID: access.ParticipationID,
		SessionID:       access.SessionID,
		State:           model.AttemptConnectionState(row.ConnectionState),
		OpenedAt:        model.TimeUTC(row.ConnectionOpenedAt),
		ClosedAt:        OptionalTimeFromNullTime(row.ConnectionClosedAt),
		CloseReason:     model.AttemptConnectionCloseReason(row.ConnectionCloseReason.String),
	}
	if err = attempt.Validate(); err != nil {
		return nil, nil, nil, invalidPersistedState("exam_attempt", "value", err)
	}
	if err = participation.Validate(); err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_participation", "value", err)
	}
	if err = connection.Validate(); err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_connection", "value", err)
	}

	return attempt, participation, connection, nil
}

func persistSubmittedExamAttempt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	attempt *model.ExamAttempt,
	participation *model.AttemptParticipation,
	connection *model.AttemptConnection,
) error {
	result, err := tx.Exec(
		ctx,
		`UPDATE exam_attempts
		SET state = ?, updated_at = GREATEST(updated_at, ?), submitted_at = ?, revision = ?
		WHERE id = ?
			AND state = 'active'
			AND revision = ?`,
		string(attempt.State),
		attempt.UpdatedAt,
		attempt.SubmittedAt.Time,
		attempt.Revision,
		attempt.ID.String(),
		attempt.Revision-1,
	)
	if err != nil {
		return fmt.Errorf("submit Exam Attempt: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("exam_attempt", "exam_attempt_state", rowsErr)
	}

	if err = endParticipation(ctx, tx, participation, model.DeliveryClosedSubmission, participation.EndedAt.Time); err != nil {
		return err
	}

	result, err = tx.Exec(
		ctx,
		`UPDATE exam_attempt_connections
		SET state = ?, closed_at = ?, close_reason = ?
		WHERE id = ?
			AND exam_attempt_id = ?
			AND participation_id = ?
			AND state = 'open'`,
		string(connection.State),
		connection.ClosedAt.Time,
		string(connection.CloseReason),
		connection.ID.String(),
		connection.AttemptID.String(),
		connection.ParticipationID.String(),
	)
	if err != nil {
		return fmt.Errorf("close submitted Attempt Connection: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("attempt_connection", "attempt_connection_closed", rowsErr)
	}

	return nil
}

func examSubmissionAudit(outcome examSubmissionSealOutcome, replayed bool, originalAuditID string) commandAudit {
	data := map[string]any{
		"exam_submission_id": outcome.Receipt.SubmissionID.String(),
		"exam_attempt_id":    outcome.Receipt.AttemptID.String(),
		"exam_sitting_id":    outcome.SittingID,
		"candidate_user_id":  outcome.CandidateID,
		"exam_revision_id":   outcome.Receipt.ExamRevisionID.String(),
		"workspace_cursor":   outcome.Receipt.WorkspaceCursor,
		"manifest_digest":    outcome.Receipt.ManifestDigest,
		"state":              string(outcome.Receipt.State),
		"submitted_at":       outcome.Receipt.SubmittedAt,
	}
	if replayed {
		if originalAuditID == "" {
			data["replayed"] = true
		} else {
			data["idempotency_replayed"] = true
			data["original_audit_event_id"] = originalAuditID
		}
	}
	return commandAudit{result: data, operation: "Exam Submission"}
}

func examSubmissionSealResult(outcome examSubmissionSealOutcome) (*store.ExamSubmissionSealResult, error) {
	if !outcome.Receipt.SubmissionID.IsValid() ||
		!outcome.Receipt.ReceiptCode.IsValid() ||
		!outcome.Receipt.AttemptID.IsValid() ||
		!outcome.Receipt.ExamRevisionID.IsValid() ||
		outcome.Receipt.State != model.ExamAttemptSubmitted ||
		outcome.Receipt.WorkspaceCursor < 0 ||
		len(outcome.Receipt.ManifestDigest) != 64 ||
		!model.IsValidSHA256Fingerprint(outcome.Receipt.AssistantTranscriptDigest) ||
		outcome.Receipt.SubmittedAt.IsZero() ||
		outcome.Generation < 1 {
		return nil, errors.New("invalid Exam Submission seal outcome")
	}

	examID, err := model.ParseExamID(outcome.ExamID)
	if err != nil {
		return nil, err
	}

	sittingID, err := model.ParseExamSittingID(outcome.SittingID)
	if err != nil {
		return nil, err
	}

	classID, err := model.ParseClassID(outcome.ClassID)
	if err != nil {
		return nil, err
	}

	candidateID, err := model.ParseUserID(outcome.CandidateID)
	if err != nil {
		return nil, err
	}

	participationID, err := model.ParseAttemptParticipationID(outcome.ParticipationID)
	if err != nil {
		return nil, err
	}

	connectionID, err := model.ParseAttemptConnectionID(outcome.ConnectionID)
	if err != nil {
		return nil, err
	}

	return &store.ExamSubmissionSealResult{
		Receipt:         store.ExamSubmissionReceipt(outcome.Receipt),
		ExamID:          examID,
		SittingID:       sittingID,
		ClassID:         classID,
		CandidateUserID: candidateID,
		ParticipationID: participationID,
		Generation:      outcome.Generation,
		ConnectionID:    connectionID,
	}, nil
}

type examSubmissionHeaderRow struct {
	ID                        string         `db:"id"`
	ReceiptCode               string         `db:"receipt_code"`
	AttemptID                 string         `db:"exam_attempt_id"`
	ExamRevisionID            string         `db:"exam_revision_id"`
	WorkspaceID               string         `db:"workspace_id"`
	ManifestSchemaVersion     int            `db:"manifest_schema_version"`
	WorkspaceCursor           sql.NullInt64  `db:"workspace_cursor"`
	AssistantTranscriptDigest sql.NullString `db:"assistant_transcript_digest"`
	ManifestDigest            sql.NullString `db:"manifest_digest"`
	ManifestEntryCount        sql.NullInt64  `db:"manifest_entry_count"`
	ManifestTotalFileBytes    sql.NullInt64  `db:"manifest_total_file_bytes"`
	FinalFocusLossSequence    sql.NullInt64  `db:"final_focus_loss_sequence"`
	BrowserState              string         `db:"browser_state"`
	BrowserInventoryRevision  int64          `db:"browser_inventory_revision"`
	BrowserSourceCount        int64          `db:"browser_source_count"`
	BrowserPendingCount       int64          `db:"browser_pending_count"`
	BrowserIncompleteCount    int64          `db:"browser_incomplete_count"`
	IntegrityState            string         `db:"integrity_state"`
	UnresolvedIntegrityCount  sql.NullInt64  `db:"unresolved_integrity_count"`
	WorkRetiredAt             sql.NullTime   `db:"work_retired_at"`
	IntegrityRetiredAt        sql.NullTime   `db:"integrity_retired_at"`
	Provenance                string         `db:"provenance"`
	SubmittedAt               time.Time      `db:"submitted_at"`
}

const examSubmissionHeaderSelect = `SELECT id, receipt_code, exam_attempt_id, exam_revision_id,
		workspace_id, manifest_schema_version, workspace_cursor, manifest_digest,
		manifest_entry_count, manifest_total_file_bytes, final_focus_loss_sequence, integrity_state,
		unresolved_integrity_count, work_retired_at, integrity_retired_at, provenance, submitted_at,
		(SELECT digest FROM exam_attempt_assistant_inventories WHERE submission_id=exam_submissions.id) AS assistant_transcript_digest,
		(
			SELECT browser_state
			FROM exam_attempt_delivery_budgets
			WHERE exam_attempt_id = exam_submissions.exam_attempt_id
		) AS browser_state,
		(
			SELECT browser_inventory_revision
			FROM exam_attempt_delivery_budgets
			WHERE exam_attempt_id = exam_submissions.exam_attempt_id
		) AS browser_inventory_revision,
		(
			SELECT browser_source_count
			FROM exam_attempt_delivery_budgets
			WHERE exam_attempt_id = exam_submissions.exam_attempt_id
		) AS browser_source_count,
		(
			SELECT browser_pending_count
			FROM exam_attempt_delivery_budgets
			WHERE exam_attempt_id = exam_submissions.exam_attempt_id
		) AS browser_pending_count,
		(
			SELECT browser_incomplete_count
			FROM exam_attempt_delivery_budgets
			WHERE exam_attempt_id = exam_submissions.exam_attempt_id
		) AS browser_incomplete_count
	FROM exam_submissions`

func (row examSubmissionHeaderRow) model() (*model.ExamSubmission, error) {
	// Work retirement leaves only a permanent receipt, never a readable header
	// with synthetic zero values substituted for removed manifest metadata.
	if row.WorkRetiredAt.Valid {
		return nil, store.NewErrNotFound("exam_submission", row.ID)
	}

	if !row.WorkspaceCursor.Valid ||
		!row.ManifestDigest.Valid ||
		!row.ManifestEntryCount.Valid ||
		!row.ManifestTotalFileBytes.Valid ||
		row.ManifestEntryCount.Int64 < 0 ||
		row.ManifestEntryCount.Int64 > model.AttemptWorkspaceMaximumEntries {
		return nil, invalidPersistedState("exam_submission", "manifest", errors.New("retained manifest header is incomplete"))
	}

	if row.IntegrityRetiredAt.Valid {
		if row.IntegrityState != string(model.SubmissionIntegrityRetired) ||
			row.FinalFocusLossSequence.Valid ||
			row.UnresolvedIntegrityCount.Valid {
			return nil, invalidPersistedState("exam_submission", "integrity", errors.New("retired integrity header retains private data"))
		}
	} else if !row.FinalFocusLossSequence.Valid || !row.UnresolvedIntegrityCount.Valid {
		return nil, invalidPersistedState("exam_submission", "integrity", errors.New("retained integrity header is incomplete"))
	}

	id, err := model.ParseSubmissionID(row.ID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "id", err)
	}

	attemptID, err := model.ParseExamAttemptID(row.AttemptID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_attempt_id", err)
	}

	revisionID, err := model.ParseExamRevisionID(row.ExamRevisionID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_revision_id", err)
	}

	workspaceID, err := model.ParseExamAttemptWorkspaceID(row.WorkspaceID)
	if err != nil {
		return nil, invalidPersistedState("exam_submission", "workspace_id", err)
	}

	submission := &model.ExamSubmission{
		ID:                        id,
		ReceiptCode:               model.SubmissionReceiptCode(row.ReceiptCode),
		AttemptID:                 attemptID,
		ExamRevisionID:            revisionID,
		WorkspaceID:               workspaceID,
		ManifestSchemaVersion:     row.ManifestSchemaVersion,
		WorkspaceCursor:           row.WorkspaceCursor.Int64,
		ManifestDigest:            row.ManifestDigest.String,
		AssistantTranscriptDigest: row.AssistantTranscriptDigest.String,
		ManifestEntryCount:        int(row.ManifestEntryCount.Int64),
		ManifestTotalFileBytes:    row.ManifestTotalFileBytes.Int64,
		FinalFocusLossSequence:    row.FinalFocusLossSequence.Int64,
		BrowserActivity: model.BrowserSubmissionSettlement{
			State:                 row.BrowserState,
			InventoryRevision:     row.BrowserInventoryRevision,
			SourceCount:           row.BrowserSourceCount,
			PendingSourceCount:    row.BrowserPendingCount,
			IncompleteSourceCount: row.BrowserIncompleteCount,
		},
		IntegrityState:           model.SubmissionIntegrityState(row.IntegrityState),
		UnresolvedIntegrityCount: row.UnresolvedIntegrityCount.Int64,
		Provenance:               model.ExamSubmissionProvenance(row.Provenance),
		SubmittedAt:              model.TimeUTC(row.SubmittedAt),
	}
	if row.IntegrityRetiredAt.Valid {
		submission.IntegrityRetiredAt = model.OptionalTimeFrom(row.IntegrityRetiredAt.Time)
	}
	if row.AssistantTranscriptDigest.Valid && !model.IsValidSHA256Fingerprint(submission.AssistantTranscriptDigest) {
		return nil, invalidPersistedState("exam_submission", "assistant_transcript_digest", nil)
	}
	if err = submission.Validate(); err != nil {
		return nil, invalidPersistedState("exam_submission", "value", err)
	}

	return submission, nil
}

func (s *SQLExamSubmissionStore) Resolve(ctx context.Context, submissionID model.SubmissionID) (*store.ExamSubmissionAuthorization, error) {
	if !submissionID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_submission", "id", nil)
	}
	return s.resolveSubmission(ctx, "sub.id", submissionID.String())
}

func (s *SQLExamSubmissionStore) ResolveAttempt(ctx context.Context, attemptID model.ExamAttemptID) (*store.ExamSubmissionAuthorization, error) {
	if !attemptID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_submission", "exam_attempt_id", nil)
	}
	return s.resolveSubmission(ctx, "sub.exam_attempt_id", attemptID.String())
}

// resolveSubmission reads the authorization projection of the sealed
// submission whose column equals value.
func (s *SQLExamSubmissionStore) resolveSubmission(ctx context.Context, column, value string) (*store.ExamSubmissionAuthorization, error) {
	row, err := getOne[struct {
		SubmissionID    string `db:"submission_id"`
		ExamID          string `db:"exam_id"`
		SittingID       string `db:"exam_sitting_id"`
		AttemptID       string `db:"exam_attempt_id"`
		CandidateUserID string `db:"candidate_user_id"`
		AcademicUnitID  string `db:"academic_unit_id"`
	}](ctx, s.GetMaster(), "exam_submission", value, `SELECT sub.id AS submission_id, a.exam_id,
			a.exam_sitting_id, a.id AS exam_attempt_id, a.candidate_user_id, e.academic_unit_id
		FROM exam_submissions sub
		JOIN exam_attempts a ON a.id = sub.exam_attempt_id
		JOIN exams e ON e.id = a.exam_id
		WHERE `+column+` = ?
			AND sub.sealed = true`, value)
	if err != nil {
		return nil, err
	}

	result := &store.ExamSubmissionAuthorization{}
	if result.SubmissionID, err = model.ParseSubmissionID(row.SubmissionID); err != nil {
		return nil, invalidPersistedState("exam_submission", "id", err)
	}
	if result.ExamID, err = model.ParseExamID(row.ExamID); err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_id", err)
	}
	if result.SittingID, err = model.ParseExamSittingID(row.SittingID); err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_sitting_id", err)
	}
	if result.AttemptID, err = model.ParseExamAttemptID(row.AttemptID); err != nil {
		return nil, invalidPersistedState("exam_submission", "exam_attempt_id", err)
	}
	if result.CandidateUserID, err = model.ParseUserID(row.CandidateUserID); err != nil {
		return nil, invalidPersistedState("exam_submission", "candidate_user_id", err)
	}
	if result.AcademicUnitID, err = model.ParseAcademicUnitID(row.AcademicUnitID); err != nil {
		return nil, invalidPersistedState("exam_submission", "academic_unit_id", err)
	}

	return result, nil
}

func (s *SQLExamSubmissionStore) Get(ctx context.Context, submissionID model.SubmissionID) (*model.ExamSubmission, error) {
	if !submissionID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_submission", "id", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "get immutable Exam Submission", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.ExamSubmission, error) {
		row, readErr := getOne[examSubmissionHeaderRow](ctx, tx, "exam_submission", submissionID.String(), examSubmissionHeaderSelect+`
			WHERE id = ?
				AND sealed = true
				AND work_retired_at IS NULL
			FOR SHARE`, submissionID.String())
		if readErr != nil {
			return nil, readErr
		}

		submission, err := row.model()
		if err != nil {
			return nil, err
		}

		_, entries, err := loadStoredExamSubmissionManifest(ctx, tx, submissionID)
		if err != nil {
			return nil, err
		}

		manifest, err := model.NewExamSubmissionManifest(submission.WorkspaceCursor, entries)
		if err != nil {
			return nil, invalidPersistedState("exam_submission", "manifest", err)
		}

		if manifest.SchemaVersion != submission.ManifestSchemaVersion ||
			manifest.SHA256 != submission.ManifestDigest ||
			manifest.EntryCount != submission.ManifestEntryCount ||
			manifest.TotalFileBytes != submission.ManifestTotalFileBytes {
			return nil, invalidPersistedState("exam_submission", "manifest", errors.New("manifest summary does not match immutable Entries"))
		}

		return submission, nil
	})
}

func loadStoredExamSubmissionManifest(
	ctx context.Context,
	executor sqlxExecutor,
	submissionID model.SubmissionID,
) ([]examSubmissionManifestPersistenceRow, []model.ExamSubmissionManifestEntry, error) {
	var rows []examSubmissionManifestPersistenceRow
	if err := executor.Select(ctx, &rows, `SELECT entry_id, kind, path, workspace_object_id,
			content_version, media_type, size_bytes, sha256, storage_origin, starter_object_id,
			attempt_object_id, author_kind, author_ref
		FROM exam_submission_manifest_entries
		WHERE submission_id = ?
		ORDER BY entry_id`, submissionID.String()); err != nil {
		return nil, nil, fmt.Errorf("load stored Exam Submission manifest: %w", err)
	}

	entries := make([]model.ExamSubmissionManifestEntry, 0, len(rows))
	for _, row := range rows {
		entry, err := row.model()
		if err != nil {
			return nil, nil, err
		}

		entries = append(entries, entry)
	}

	return rows, entries, nil
}

func (s *SQLExamSubmissionStore) ListManifest(
	ctx context.Context,
	options store.ExamSubmissionManifestListOptions,
) (*store.ExamSubmissionManifestPage, error) {
	if !options.SubmissionID.IsValid() ||
		options.Limit < 1 ||
		options.Limit > 200 ||
		(!options.AfterEntryID.IsZero() && !options.AfterEntryID.IsValid()) {
		return nil, store.NewErrInvalidInput("exam_submission_manifest", "list_options", nil)
	}

	header, err := s.Get(ctx, options.SubmissionID)
	if err != nil {
		return nil, err
	}

	query := `SELECT entry_id, kind, path, workspace_object_id, content_version, media_type,
			size_bytes, sha256, storage_origin, starter_object_id, attempt_object_id,
			author_kind, author_ref
		FROM exam_submission_manifest_entries
		WHERE submission_id = ?`
	args := []any{options.SubmissionID.String()}
	order := keysetOrder{first: "entry_id"}
	var cursor *keysetCursor
	if !options.AfterEntryID.IsZero() {
		cursor = &keysetCursor{options.AfterEntryID.String()}
	}
	query, args = order.appendPage(query, args, cursor, lookaheadLimit(options.Limit))
	rows, err := list[examSubmissionManifestPersistenceRow](ctx, s.GetMaster(), "exam_submission", "", query, args...)
	if err != nil {
		return nil, fmt.Errorf("list Exam Submission manifest: %w", err)
	}

	page := &store.ExamSubmissionManifestPage{
		SubmissionID:    header.ID,
		WorkspaceCursor: header.WorkspaceCursor,
		ManifestDigest:  header.ManifestDigest,
	}
	rows, page.HasMore = trimLookahead(rows, options.Limit)

	page.Items = make([]store.ExamSubmissionManifestItem, 0, len(rows))
	for _, row := range rows {
		entry, entryErr := row.model()
		if entryErr != nil {
			return nil, entryErr
		}

		page.Items = append(page.Items, submissionManifestItem(entry))
	}

	return page, nil
}

func (s *SQLExamSubmissionStore) ResolveFile(
	ctx context.Context,
	submissionID model.SubmissionID,
	entryID model.AttemptWorkspaceEntryID,
) (*store.ExamSubmissionFileSelector, error) {
	if !submissionID.IsValid() || !entryID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_submission_manifest_entry", "identity", nil)
	}
	if _, err := s.Get(ctx, submissionID); err != nil {
		return nil, err
	}

	row, readErr := getOne[examSubmissionManifestPersistenceRow](
		ctx, s.GetMaster(), "exam_submission_manifest_entry", entryID.String(),
		`SELECT entry_id, kind, path, workspace_object_id,
			content_version, media_type, size_bytes, sha256, storage_origin, starter_object_id,
			attempt_object_id, author_kind, author_ref
		FROM exam_submission_manifest_entries
		WHERE submission_id = ?
			AND entry_id = ?`, submissionID.String(), entryID.String())
	if readErr != nil {
		return nil, readErr
	}

	entry, err := row.model()
	if err != nil {
		return nil, err
	}
	if entry.Kind != model.StarterWorkspaceEntryFile {
		return nil, store.NewErrNotFound("exam_submission_manifest_entry", entryID.String())
	}

	return &store.ExamSubmissionFileSelector{
		Entry:           submissionManifestItem(entry),
		StorageOrigin:   entry.StorageOrigin,
		StarterObjectID: entry.StarterObjectID,
		AttemptObjectID: entry.AttemptObjectID,
		ContentVersion:  entry.ContentVersion,
	}, nil
}

func submissionManifestItem(entry model.ExamSubmissionManifestEntry) store.ExamSubmissionManifestItem {
	return store.ExamSubmissionManifestItem{
		EntryID:        entry.EntryID,
		Kind:           entry.Kind,
		Path:           entry.Path,
		ContentVersion: entry.ContentVersion,
		MediaType:      entry.MediaType,
		SizeBytes:      entry.SizeBytes,
		SHA256:         entry.SHA256,
		Author:         entry.Author,
	}
}

var _ store.ExamSubmissionStore = (*SQLExamSubmissionStore)(nil)
