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
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// All three seals hydrate the same locked Attempt, Participation, Connection
// and Workspace. Only voluntary requests additionally load the candidate's
// academic chain and session for authorization.
type terminalSubmissionRow struct {
	candidateAttemptRow
	ConnectionID           string         `db:"connection_id"`
	SessionID              string         `db:"session_id"`
	SittingEndAt           time.Time      `db:"sitting_end_at"`
	SubmitAdmittedAt       sql.NullTime   `db:"submit_admitted_at"`
	SubmitAdmissionDigest  []byte         `db:"submit_admission_digest"`
	AttemptCreatedAt       time.Time      `db:"attempt_created_at"`
	AttemptUpdatedAt       time.Time      `db:"attempt_updated_at"`
	AttemptSubmittedAt     sql.NullTime   `db:"attempt_submitted_at"`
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

const terminalSubmissionColumns = effectiveSittingEnd + ` AS sitting_end_at,
			a.submit_admitted_at, a.submit_admission_digest,
			a.created_at AS attempt_created_at, a.updated_at AS attempt_updated_at,
			a.submitted_at AS attempt_submitted_at, a.revision AS attempt_revision,
			w.id AS workspace_id, w.cursor AS workspace_cursor, p.renewal_sequence,
			p.started_at AS participation_started_at, p.updated_at AS participation_updated_at,
			p.ended_at AS participation_ended_at, p.end_reason AS participation_end_reason,
			c.opened_at AS connection_opened_at, c.closed_at AS connection_closed_at,
			c.close_reason AS connection_close_reason, c.id AS connection_id, c.session_id`

// A decision lives only inside the sealing transaction, after authority and
// replay checks. The action time may precede the database clock if the owner
// spent time settling execution before the seal.
type terminalSubmissionDecision struct {
	*terminalSubmissionRow
	databaseNow time.Time
	sealAt      time.Time
	provenance  model.ExamSubmissionProvenance
}

func (row *terminalSubmissionRow) terminalDecision(now, at time.Time, provenance model.ExamSubmissionProvenance,
	access *store.ExamSubmissionSealAccess,
) (terminalSubmissionDecision, error) {
	var zero terminalSubmissionDecision
	at = model.TimeUTC(at)
	if provenance == model.ExamSubmissionManagerEndedAttempt && (at.After(now) || !now.Before(row.SittingEndAt)) {
		return zero, store.NewErrConflict("exam_sitting", "exam_sitting_deadline_reached", nil)
	}
	if at.After(now) {
		return zero, store.NewErrConflict("exam_submission", "seal_time", nil)
	}
	// Before the cutoff a concurrent submit can refresh admission. Past it,
	// only the matching command may use its recorded pre-cutoff instant.
	if provenance == model.ExamSubmissionCandidateSubmitted && !row.openBeforeEnd(now) &&
		(access == nil || !at.Equal(row.currentSubmitAdmission(*access))) {
		return zero, store.NewErrConflict("exam_submission", "seal_time", nil)
	}
	return terminalSubmissionDecision{terminalSubmissionRow: row, databaseNow: now, sealAt: at, provenance: provenance}, nil
}

func (row terminalSubmissionRow) openBeforeEnd(databaseNow time.Time) bool {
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

func (row terminalSubmissionRow) currentSubmitAdmission(access store.ExamSubmissionSealAccess) time.Time {
	digest := submitAdmissionDigest(access)
	at := model.TimeUTC(row.SubmitAdmittedAt.Time)
	if !row.SubmitAdmittedAt.Valid || !bytes.Equal(row.SubmitAdmissionDigest, digest[:]) ||
		at.Before(actionMillis(row.ParticipationStartedAt)) ||
		at.Before(actionMillis(row.ConnectionOpenedAt)) || !at.Before(row.SittingEndAt) {
		return time.Time{}
	}
	return at
}

// manifest selects the entries under the same Workspace lock as its cursor,
// including any environment writes admitted during the settle.
func (d terminalSubmissionDecision) manifest(ctx context.Context, tx *sqlxTxWrapper) (model.ExamSubmissionManifest, error) {
	entries, err := loadAuthoritativeExamSubmissionManifest(ctx, tx, d.WorkspaceID)
	if err != nil {
		return model.ExamSubmissionManifest{}, err
	}
	manifest, err := model.NewExamSubmissionManifest(d.WorkspaceCursor, entries)
	if err != nil {
		return model.ExamSubmissionManifest{}, invalidPersistedState("exam_submission_manifest", "value", err)
	}
	return manifest, nil
}

func (d terminalSubmissionDecision) episode(ctx context.Context, tx *sqlxTxWrapper) (
	*model.ExamAttempt, *model.AttemptParticipation, *model.AttemptConnection, error,
) {
	row := d.terminalSubmissionRow
	attemptID, err := model.ParseExamAttemptID(row.AttemptID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("exam_attempt", "id", err)
	}
	participationID, err := model.ParseAttemptParticipationID(row.ParticipationID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_participation", "id", err)
	}
	connectionID, err := model.ParseAttemptConnectionID(row.ConnectionID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_connection", "id", err)
	}
	sessionID, err := model.ParseSessionID(row.SessionID)
	if err != nil {
		return nil, nil, nil, invalidPersistedState("attempt_connection", "session_id", err)
	}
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
		ID:                  attemptID,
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
		ID:                       participationID,
		AttemptID:                attemptID,
		SessionID:                sessionID,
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
		ID:              connectionID,
		AttemptID:       attemptID,
		ParticipationID: participationID,
		SessionID:       sessionID,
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

	if err = d.resolvePrecedingLoss(ctx, tx, attempt, participation, connection); err != nil {
		return nil, nil, nil, err
	}
	return attempt, participation, connection, nil
}

func (d terminalSubmissionDecision) resolvePrecedingLoss(ctx context.Context, tx *sqlxTxWrapper,
	attempt *model.ExamAttempt, participation *model.AttemptParticipation, connection *model.AttemptConnection,
) error {
	// A voluntary seal already proved a live lease at its admission. A
	// manager or deadline seal must resolve any earlier lapse in this
	// generation unless the worker already ended it.
	if d.provenance == model.ExamSubmissionCandidateSubmitted || participation.State != model.AttemptParticipationActive ||
		!participation.LeaseExpiresAt.Before(d.SittingEndAt) || !participation.LeaseExpiresAt.Before(d.sealAt) {
		return nil
	}

	// Both effects share the command's single new revision. Record the
	// suspension against that revision without publishing a transient
	// suspended state or consuming an extra manager revision.
	suspended := *attempt
	change, err := buildParticipationExpiry(&store.ExamAttemptParticipationExpiry{
		AttemptID: attempt.ID, ParticipationID: participation.ID, Generation: participation.Generation,
		FlagID: model.NewIntegrityFlagID(), EvidenceID: model.NewIntegrityEvidenceID(), SuspensionID: model.NewAttemptSuspensionID(),
	}, &suspended, participation, d.sealAt)
	if err != nil {
		return err
	}
	if connection.State == model.AttemptConnectionOpen {
		if err = connection.Close(model.AttemptConnectionCloseLeaseExpired, d.sealAt); err != nil {
			return err
		}
	}
	return persistParticipationLoss(ctx, tx, change)
}

// prepareExamSubmissionReceipt locks the payload key through the terminal
// commit. A concurrent disable turns the intent into an ordinary suppressed
// receipt. The caller's prepared input remains intact across rollbacks.
func prepareExamSubmissionReceipt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	notice *store.PreparedMail,
	recipient *model.User,
	prepared *model.User,
	submissionID model.SubmissionID,
	auditAt time.Time,
	template model.MailTemplateKey,
) (*submissionReceiptMail, error) {
	if !sameMailRecipient(recipient, prepared) {
		return nil, store.NewErrConflict("exam_submission", "receipt_recipient_changed", nil)
	}
	payloadKeyID, err := validateExamSubmissionReceiptMail(notice, recipient, submissionID, auditAt, template)
	if err != nil {
		return nil, err
	}
	receipt := &submissionReceiptMail{PreparedMail: *notice, payloadKeyID: payloadKeyID}
	if payloadKeyID == "" {
		return receipt, nil
	}
	disabled, err := lockMailPayloadPrimary(ctx, tx, payloadKeyID)
	if err != nil {
		return nil, err
	}
	if disabled {
		if err = receipt.suppress(); err != nil {
			return nil, err
		}
	}
	return receipt, nil
}
