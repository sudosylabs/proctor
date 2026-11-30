// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type candidateAttemptGuard struct {
	AttemptID           string `db:"attempt_id"`
	ExamID              string `db:"exam_id"`
	SittingID           string `db:"exam_sitting_id"`
	ClassID             string `db:"class_id"`
	SittingState        string `db:"sitting_state"`
	AdmissionRevisionID string `db:"admission_revision_id"`
	RevisionID          string `db:"current_revision_id"`
	ParticipationID     string `db:"participation_id"`
	Generation          int64  `db:"generation"`
}

type candidateAttemptRow struct {
	candidateAttemptGuard
	CandidateID        string       `db:"candidate_user_id"`
	WorkspaceID        string       `db:"workspace_id"`
	AttemptState       string       `db:"attempt_state"`
	ScheduledEndAt     time.Time    `db:"scheduled_end_at"`
	ParticipationState string       `db:"participation_state"`
	LeaseExpiresAt     time.Time    `db:"lease_expires_at"`
	UserArchivedAt     sql.NullTime `db:"user_archived_at"`
	UserDisabledAt     sql.NullTime `db:"user_disabled_at"`
	ClassArchived      sql.NullTime `db:"class_archived_at"`
	LevelArchived      sql.NullTime `db:"level_archived_at"`
	ProgrammeArchived  sql.NullTime `db:"programme_archived_at"`
	UnitArchived       sql.NullTime `db:"unit_archived_at"`
	PeriodArchived     sql.NullTime `db:"period_archived_at"`

	// The candidate's Desktop proof.
	CredentialHash    string       `db:"continuity_credential_hash"`
	ConnectionState   string       `db:"connection_state"`
	SessionArchivedAt sql.NullTime `db:"session_archived_at"`
	SessionRevokedAt  sql.NullTime `db:"session_revoked_at"`
	SessionIdleExpiry time.Time    `db:"session_idle_expires_at"`
	SessionExpiry     time.Time    `db:"session_expires_at"`
}

func (r candidateAttemptRow) matchesConnection(proof store.CandidateAttemptProof) bool {
	return r.ConnectionState == string(model.AttemptConnectionOpen) && r.matchesCredential(proof)
}

func (r candidateAttemptRow) matchesCredential(proof store.CandidateAttemptProof) bool {
	return subtle.ConstantTimeCompare([]byte(r.CredentialHash), []byte(proof.ContinuityCredentialHash)) == 1
}

func (r candidateAttemptRow) hasCurrentSession(now time.Time) bool {
	return !r.SessionArchivedAt.Valid && !r.SessionRevokedAt.Valid && now.Before(r.SessionIdleExpiry) && now.Before(r.SessionExpiry)
}

type candidateAttemptProjection interface {
	candidateAttemptData() *candidateAttemptRow
}

func (r *candidateAttemptRow) candidateAttemptData() *candidateAttemptRow { return r }

type candidateAttemptLockOptions uint8

const (
	candidateAttemptWorkspaceWrite candidateAttemptLockOptions = iota + 1
	candidateAttemptRead
	candidateAttemptSubmission
	candidateAttemptFocusLoss
	candidateAttemptEndedFocusLossRead
	candidateAttemptEndedFocusLossWrite
	candidateAttemptRenewal
)

// lockCandidateAttempt locks the rows that prove control of an Attempt. For
// a workspace write, lock the candidate User and period enrollment first,
// then the Attempt, Participation, Connection and Workspace with shared
// locks on the authority rows. Check membership at database time after
// those locks. Submission uses those same write locks, then takes the
// membership history and integrity tail locks before reading database time.
// Readers share-lock the attempt, sitting, participation, connection, session
// and user together. Live focus loss takes write locks on the attempt,
// participation and connection. Ended focus loss pre-locks the sitting before
// the sealed submission, matching records completion and retirement. The
// caller owns capability-specific state and error checks. Renewal takes the
// attempt and sitting locks, then the participation, session and registration
// locks, then the connection; the caller reads time after the last lock.
func lockCandidateAttempt(
	ctx context.Context, tx *sqlxTxWrapper, proof store.CandidateAttemptProof, opts candidateAttemptLockOptions,
	projection candidateAttemptProjection,
) (candidateAttemptRow, time.Time, error) {
	var query, resource string
	registeredDesktop := true
	switch opts {
	case candidateAttemptWorkspaceWrite:
		query, resource = candidateAttemptWorkspaceSelect, "attempt_workspace_access"
		if err := lockCandidateAttemptEnrollmentFence(ctx, tx, proof.AttemptID, proof.CandidateUserID, resource); err != nil {
			return candidateAttemptRow{}, time.Time{}, err
		}
	case candidateAttemptRenewal:
		row, ok := projection.(*participationRenewalProofRow)
		if !ok || row == nil {
			return candidateAttemptRow{}, time.Time{}, store.NewErrInvalidInput("candidate_attempt", "renewal_projection", nil)
		}
		err := lockCandidateAttemptForRenewal(ctx, tx, proof, row)
		return row.candidateAttemptRow, time.Time{}, err
	case candidateAttemptRead:
		query, resource = candidateAttemptReadSelect, "exam_attempt_access"
	case candidateAttemptSubmission:
		query, resource = candidateAttemptSubmissionSelect, "exam_submission_access"
		// The seal checks the causal connection and Session on replays, too.
		// The candidate entry point has already verified the registered Desktop.
		registeredDesktop = false
		if err := lockCandidateAttemptEnrollmentFence(ctx, tx, proof.AttemptID, proof.CandidateUserID, resource); err != nil {
			return candidateAttemptRow{}, time.Time{}, err
		}
	case candidateAttemptFocusLoss:
		query, resource = candidateAttemptFocusLossSelect, "exam_attempt_access"
		registeredDesktop = false
	case candidateAttemptEndedFocusLossRead:
		query, resource = candidateAttemptEndedFocusLossReadSelect, "exam_attempt_access"
		registeredDesktop = false
	case candidateAttemptEndedFocusLossWrite:
		query, resource = candidateAttemptEndedFocusLossWriteSelect, "exam_attempt_access"
		registeredDesktop = false
	default:
		return candidateAttemptRow{}, time.Time{}, store.NewErrInvalidInput("candidate_attempt", "lock_options", nil)
	}
	if err := lockCandidateIdentity(ctx, tx, proof); err != nil {
		return candidateAttemptRow{}, time.Time{}, err
	}
	if err := lockCandidateExamRows(ctx, tx, proof, opts); err != nil {
		return candidateAttemptRow{}, time.Time{}, err
	}
	if projection == nil {
		projection = &candidateAttemptRow{}
	}
	row, err := selectCandidateAttempt(ctx, tx, proof, query, resource, projection, registeredDesktop)
	if err != nil || opts == candidateAttemptSubmission {
		return row, time.Time{}, err
	}
	if opts == candidateAttemptWorkspaceWrite {
		now, membershipErr := lockCandidateAttemptMembership(ctx, tx, proof.AttemptID, proof.CandidateUserID, row.ClassID)
		return row, now, membershipErr
	}

	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return row, time.Time{}, fmt.Errorf("read candidate Exam Attempt access time: %w", err)
	}
	return row, model.TimeUTC(now), nil
}

// lockCandidateIdentity pins the User, registration and Session in revocation
// order. The caller's proof still decides ownership and maps missing rows.
func lockCandidateIdentity(ctx context.Context, tx *sqlxTxWrapper, proof store.CandidateAttemptProof) error {
	if err := lockCandidateUser(ctx, tx, proof.CandidateUserID.String()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT dr.id FROM desktop_registrations dr
		JOIN sessions se ON se.desktop_registration_id = dr.id AND se.user_id = dr.user_id
		WHERE se.id = ? AND se.user_id = ?
		FOR SHARE OF dr`, proof.SessionID.String(), proof.CandidateUserID.String()); err != nil {
		return fmt.Errorf("lock candidate Desktop registration: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM sessions WHERE id = ? AND user_id = ? FOR SHARE`,
		proof.SessionID.String(), proof.CandidateUserID.String()); err != nil {
		return fmt.Errorf("lock candidate Session: %w", err)
	}
	return nil
}

// lockCandidateExamRows orders the exam row locks before the joined proof.
// Ended Focus Loss writes also exclude records completion for the sitting.
func lockCandidateExamRows(ctx context.Context, tx *sqlxTxWrapper, proof store.CandidateAttemptProof, opts candidateAttemptLockOptions) error {
	sittingLock, rowLock := ` FOR SHARE`, ` FOR UPDATE`
	if opts == candidateAttemptEndedFocusLossWrite {
		sittingLock = ` FOR UPDATE`
	}
	if opts == candidateAttemptRead || opts == candidateAttemptEndedFocusLossRead {
		rowLock = ` FOR SHARE`
	}
	if _, err := tx.Exec(ctx, `SELECT s.id `+attemptSittingFrom+attemptCandidateWhere+sittingLock+` OF s`,
		proof.AttemptID.String(), proof.CandidateUserID.String()); err != nil {
		return fmt.Errorf("lock candidate Exam Sitting: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM exam_attempts WHERE id = ? AND candidate_user_id = ?`+rowLock,
		proof.AttemptID.String(), proof.CandidateUserID.String()); err != nil {
		return fmt.Errorf("lock candidate Exam Attempt: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT p.id FROM exam_attempt_participations p
		JOIN exam_attempts a ON a.id = p.exam_attempt_id
		JOIN exam_attempt_connections c ON c.participation_id = p.id AND c.exam_attempt_id = p.exam_attempt_id
		WHERE c.id = ? AND c.session_id = ? AND p.exam_attempt_id = ?
			AND a.candidate_user_id = ?
			AND p.id = COALESCE(NULLIF(?, ''), p.id)`+rowLock+` OF p`,
		proof.ConnectionID.String(), proof.SessionID.String(), proof.AttemptID.String(),
		proof.CandidateUserID.String(), proof.ParticipationID.String()); err != nil {
		return fmt.Errorf("lock candidate Attempt Participation: %w", err)
	}
	return nil
}

func lockCandidateGuard(ctx context.Context, tx *sqlxTxWrapper, proof store.CandidateAttemptProof) (candidateAttemptGuard, error) {
	if !proof.ValidConnection() {
		return candidateAttemptGuard{}, store.NewErrInvalidInput("exam_attempt", "candidate_access", nil)
	}
	row, now, err := lockCandidateAttempt(ctx, tx, proof, candidateAttemptRead, nil)
	if err != nil {
		return candidateAttemptGuard{}, err
	}
	if row.AttemptState != string(model.ExamAttemptActive) ||
		row.ParticipationState != string(model.AttemptParticipationActive) ||
		!row.matchesConnection(proof) || !now.Before(row.LeaseExpiresAt) ||
		(row.SittingState != string(model.ExamSittingOpen) && row.SittingState != string(model.ExamSittingPaused)) ||
		!now.Before(row.ScheduledEndAt) || !row.hasCurrentSession(now) || row.UserArchivedAt.Valid || row.UserDisabledAt.Valid {
		return candidateAttemptGuard{}, store.NewErrNotFound("exam_attempt_access", proof.AttemptID.String())
	}
	return row.candidateAttemptGuard, nil
}

// readCandidateGuard authorizes the read-only workspace listing at the
// statement snapshot. Its lifecycle predicates deliberately keep the list's
// existing contract, which does not renew or lock a Desktop Session.
func readCandidateGuard(ctx context.Context, db sqlxExecutor, proof store.CandidateAttemptProof) (candidateAttemptGuard, error) {
	if !proof.ValidConnection() {
		return candidateAttemptGuard{}, store.NewErrInvalidInput("exam_attempt", "candidate_access", nil)
	}
	now, err := databaseWallTime(ctx, db)
	if err != nil {
		return candidateAttemptGuard{}, err
	}
	row, err := selectCandidateAttempt(ctx, db, proof, candidateAttemptSnapshotSelect, "exam_attempt_access",
		&candidateAttemptRow{}, true, proof.ContinuityCredentialHash, now, now)
	return row.candidateAttemptGuard, err
}

const candidateAttemptColumns = `a.id AS attempt_id, ` + attemptSittingIdentityColumns + `,
			a.admission_revision_id, s.exam_revision_id AS current_revision_id,
			a.state AS attempt_state, s.state AS sitting_state, s.scheduled_end_at,
			p.id AS participation_id, p.state AS participation_state, p.generation, p.continuity_credential_hash,
			p.lease_expires_at, c.state AS connection_state, se.archived_at AS session_archived_at,
			se.revoked_at AS session_revoked_at, se.idle_expires_at AS session_idle_expires_at,
			se.expires_at AS session_expires_at, u.archived_at AS user_archived_at,
			u.disabled_at AS user_disabled_at`

const candidateAttemptConnectionJoins = `
		JOIN exam_attempt_participations p ON p.exam_attempt_id = a.id
			AND p.id = COALESCE(NULLIF(?, ''), p.id)
		JOIN exam_attempt_connections c ON c.id = ?
			AND c.exam_attempt_id = a.id
			AND c.participation_id = p.id
		JOIN sessions se ON se.id = ?
			AND se.user_id = a.candidate_user_id
			AND c.session_id = se.id`

const candidateAttemptDesktopRegistrationJoin = `
		JOIN desktop_registrations dr ON dr.id = se.desktop_registration_id
			AND dr.user_id = se.user_id AND dr.revoked_at IS NULL`

const candidateAttemptDesktopJoin = candidateAttemptDesktopRegistrationJoin + `
			AND se.desktop_registration_id = ?
			AND se.dpop_key_thumbprint = ?
			AND dr.key_thumbprint = ?`

const candidateAttemptProofJoins = candidateAttemptConnectionJoins + candidateAttemptDesktopJoin + attemptCandidateJoin

const candidateAttemptAcademicJoins = `
		JOIN classes cl ON cl.id = s.class_id
		JOIN programme_levels pl ON pl.id = cl.programme_level_id
		JOIN programmes pr ON pr.id = pl.programme_id
		JOIN academic_units au ON au.id = pr.academic_unit_id
		JOIN academic_periods ap ON ap.id = cl.academic_period_id
			AND ap.institution_id = au.institution_id`

const candidateAttemptAcademicColumns = `, cl.archived_at AS class_archived_at,
			pl.archived_at AS level_archived_at, pr.archived_at AS programme_archived_at,
			au.archived_at AS unit_archived_at, ap.archived_at AS period_archived_at`

const candidateAttemptWorkspaceSelect = `SELECT ` + candidateAttemptColumns + candidateAttemptAcademicColumns + `, w.id AS workspace_id
		FROM exam_attempts a
		JOIN exam_attempt_workspaces w ON w.exam_attempt_id = a.id` +
	attemptSittingJoin + candidateAttemptProofJoins + candidateAttemptAcademicJoins + attemptCandidateWhere + `
		FOR UPDATE OF a, p, c, w
		FOR SHARE OF s, se, dr, u, cl, pl, pr, au, ap`

const candidateAttemptReadBase = `SELECT ` + candidateAttemptColumns + `
		` + attemptSittingFrom + candidateAttemptProofJoins + attemptCandidateWhere + `
			AND p.session_id = se.id`

const candidateAttemptReadSelect = candidateAttemptReadBase + `
		FOR SHARE OF a, s, p, c, se, u`

const candidateAttemptSnapshotSelect = candidateAttemptReadBase + `
			AND a.state = 'active'
			AND p.state = 'active'
			AND c.state = 'open'
			AND se.revoked_at IS NULL
			AND se.archived_at IS NULL
			AND p.continuity_credential_hash = ?
			AND p.lease_expires_at > ?
			AND s.state IN ('open', 'paused')
			AND s.scheduled_end_at > ?`

// lockCandidateAttemptEnrollmentFence resolves the attempt's academic period
// and locks the candidate and their class enrollment in that period.
func lockCandidateAttemptEnrollmentFence(
	ctx context.Context,
	tx *sqlxTxWrapper,
	attemptID model.ExamAttemptID,
	candidateID model.UserID,
	resource string,
) error {
	var periodID string
	if err := tx.Get(
		ctx,
		&periodID,
		`SELECT cl.academic_period_id
		`+attemptSittingFrom+`
		JOIN classes cl ON cl.id = s.class_id`+attemptCandidateWhere,
		attemptID.String(),
		candidateID.String(),
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.NewErrNotFound(resource, attemptID.String())
		}
		return fmt.Errorf("resolve candidate Attempt enrollment fence: %w", err)
	}

	if err := lockCandidateUser(ctx, tx, candidateID.String()); err != nil {
		return err
	}

	return lockClassEnrollment(ctx, tx, candidateID.String(), periodID)
}

func selectCandidateAttempt(
	ctx context.Context, db sqlxExecutor, proof store.CandidateAttemptProof, query, resource string,
	projection candidateAttemptProjection, registeredDesktop bool, extra ...any,
) (candidateAttemptRow, error) {
	args := []any{proof.ParticipationID.String(), proof.ConnectionID.String(), proof.SessionID.String()}
	if registeredDesktop {
		args = append(args, proof.DesktopRegistrationID.String(), proof.DPoPKeyThumbprint, proof.DPoPKeyThumbprint)
	}
	args = append(args, proof.AttemptID.String(), proof.CandidateUserID.String())
	args = append(args, extra...)
	err := db.Get(ctx, projection, query, args...)
	row := *projection.candidateAttemptData()
	if errors.Is(err, sql.ErrNoRows) {
		return row, store.NewErrNotFound(resource, proof.AttemptID.String())
	}
	if err != nil {
		return row, fmt.Errorf("select candidate Exam Attempt access: %w", err)
	}
	return row, nil
}

type candidateAttemptMembershipRow struct {
	StartAt    time.Time    `db:"start_at"`
	EndAt      sql.NullTime `db:"end_at"`
	ArchivedAt sql.NullTime `db:"archived_at"`
}

func lockCandidateAttemptMembershipHistory(
	ctx context.Context,
	tx *sqlxTxWrapper,
	classID string,
	candidateID model.UserID,
) ([]candidateAttemptMembershipRow, error) {
	var memberships []candidateAttemptMembershipRow
	err := tx.Select(ctx, &memberships, `SELECT start_at, end_at, archived_at
		FROM class_members
		WHERE class_id = ?
			AND user_id = ?
		ORDER BY start_at, id
		FOR SHARE`, classID, candidateID.String())
	return memberships, err
}

func currentCandidateAttemptMemberships(memberships []candidateAttemptMembershipRow, now time.Time) int {
	current := 0
	for _, membership := range memberships {
		if !membership.ArchivedAt.Valid && !now.Before(membership.StartAt) &&
			(!membership.EndAt.Valid || now.Before(membership.EndAt.Time)) {
			current++
		}
	}
	return current
}

// lockCandidateAttemptMembership reads the decision instant after locking
// class membership history and requires exactly one current membership.
func lockCandidateAttemptMembership(
	ctx context.Context,
	tx *sqlxTxWrapper,
	attemptID model.ExamAttemptID,
	candidateID model.UserID,
	classID string,
) (time.Time, error) {
	memberships, err := lockCandidateAttemptMembershipHistory(ctx, tx, classID, candidateID)
	if err != nil {
		return time.Time{}, fmt.Errorf("lock Attempt Workspace membership history: %w", err)
	}

	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return time.Time{}, fmt.Errorf("read Attempt Workspace decision time: %w", err)
	}

	databaseNow = model.TimeUTC(databaseNow)
	if currentCandidateAttemptMemberships(memberships, databaseNow) != 1 {
		return time.Time{}, store.NewErrNotFound("attempt_workspace_access", attemptID.String())
	}
	return databaseNow, nil
}

// lockCandidateDeliveryOwner fences delayed uploads. A new registered
// Session can finish a retained delivery after its connection ends, so the
// delivery Store must separately prove it owns the retained source. Lock the
// candidate identity before the sitting and attempt.
func lockCandidateDeliveryOwner(
	ctx context.Context, tx *sqlxTxWrapper, a store.CandidateAttemptProof, resource, resourceID string,
) error {
	if err := lockCandidateIdentity(ctx, tx, a); err != nil {
		return err
	}
	_, readErr := getOne[string](ctx, tx, resource, resourceID, `SELECT sit.id
		FROM exam_sittings sit
		JOIN exam_attempts a ON a.exam_sitting_id = sit.id
		WHERE a.id = ?
			AND a.candidate_user_id = ?
		FOR UPDATE OF sit`, a.AttemptID.String(), a.CandidateUserID.String())
	if readErr != nil {
		return readErr
	}

	var attemptID string
	if err := tx.Get(ctx, &attemptID, `SELECT id
		FROM exam_attempts
		WHERE id = ?
		FOR UPDATE`, a.AttemptID.String()); err != nil {
		return err
	}

	// lockCandidateIdentity already holds the User, registration and Session.
	clockOffset := tx.clock().offsetMicroseconds()
	_, readErr = getOne[string](ctx, tx, resource, resourceID, `SELECT se.id
		FROM sessions se
		JOIN users u ON u.id = se.user_id`+candidateAttemptDesktopJoin+`
		WHERE se.id = ?
			AND se.user_id = ?
			AND se.archived_at IS NULL
			AND se.revoked_at IS NULL
			AND LEAST(se.expires_at, se.idle_expires_at) > `+sqlClockNow+`
			AND u.archived_at IS NULL
			AND u.disabled_at IS NULL
		FOR SHARE OF se, u, dr`,
		a.DesktopRegistrationID.String(), a.DPoPKeyThumbprint, a.DPoPKeyThumbprint,
		a.SessionID.String(), a.CandidateUserID.String(), clockOffset)
	if readErr != nil {
		return readErr
	}

	return nil
}

// lockCandidateAttemptForRenewal keeps renewal's conflict order so a stale
// control message cannot be mistaken for a valid renewal of another fence.
func lockCandidateAttemptForRenewal(
	ctx context.Context, tx *sqlxTxWrapper, proof store.CandidateAttemptProof, row *participationRenewalProofRow,
) error {
	if err := lockCandidateIdentity(ctx, tx, proof); err != nil {
		return err
	}
	var err error
	row.candidateAttemptRow, row.examID, row.sittingID, err = lockParticipationRenewalAttempt(ctx, tx, proof)
	if err != nil {
		return err
	}
	row.renewal, err = lockParticipationRenewalCredential(ctx, tx, proof, row.AttemptState)
	if err != nil {
		return err
	}
	return lockParticipationRenewalConnection(ctx, tx, proof)
}

// lockParticipationRenewalAttempt shares the sitting and locks its attempt,
// requiring the input candidate to own the attempt.
func lockParticipationRenewalAttempt(ctx context.Context, tx *sqlxTxWrapper, input store.CandidateAttemptProof,
) (candidateAttemptRow, model.ExamID, model.ExamSittingID, error) {
	var attempt candidateAttemptRow
	if _, err := tx.Exec(ctx, `SELECT s.id `+attemptSittingFrom+attemptCandidateWhere+` FOR SHARE OF s`,
		input.AttemptID.String(), input.CandidateUserID.String()); err != nil {
		return attempt, "", "", fmt.Errorf("lock Exam Sitting for renewal: %w", err)
	}
	if err := tx.Get(ctx, &attempt, `SELECT a.candidate_user_id, a.exam_id, a.exam_sitting_id,
			a.state AS attempt_state, s.state AS sitting_state, s.scheduled_end_at
		`+attemptSittingFrom+`
		`+attemptCandidateWhere+`
		FOR UPDATE OF a`, input.AttemptID.String(), input.CandidateUserID.String()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return attempt, "", "", store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
		}
		return attempt, "", "", fmt.Errorf("lock Exam Attempt for renewal: %w", err)
	}

	examID, examErr := model.ParseExamID(attempt.ExamID)
	sittingID, sittingErr := model.ParseExamSittingID(attempt.SittingID)
	if examErr != nil || sittingErr != nil {
		return attempt, "", "", invalidPersistedState("exam_attempt", "ownership", errors.Join(examErr, sittingErr))
	}

	return attempt, examID, sittingID, nil
}

// lockParticipationRenewalCredential locks the participation and checks the
// credential, generation and states against the already locked identity.
func lockParticipationRenewalCredential(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input store.CandidateAttemptProof,
	attemptState string,
) (attemptParticipationRenewalRow, error) {
	var row attemptParticipationRenewalRow
	if err := tx.Get(ctx, &row, `SELECT p.state, p.session_id, se.desktop_registration_id,
			se.dpop_key_thumbprint, p.generation, p.renewal_sequence, p.continuity_credential_hash,
			p.started_at, p.updated_at, p.lease_expires_at, p.ended_at, p.end_reason,
			se.idle_expires_at AS session_idle_expires_at, se.expires_at AS session_expires_at
		FROM exam_attempt_participations p
		JOIN sessions se ON se.id = p.session_id
		`+candidateAttemptDesktopRegistrationJoin+`
		WHERE p.id = ?
			AND p.exam_attempt_id = ?
			AND se.id = ?
			AND se.user_id = ?
			AND se.archived_at IS NULL
			AND se.revoked_at IS NULL
		FOR UPDATE OF p`, input.ParticipationID.String(), input.AttemptID.String(), input.SessionID.String(), input.CandidateUserID.String()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return row, store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
		}
		return row, fmt.Errorf("lock Attempt Participation renewal: %w", err)
	}

	if row.SessionID != input.SessionID.String() ||
		row.RegistrationID != input.DesktopRegistrationID.String() ||
		row.KeyThumbprint != input.DPoPKeyThumbprint {
		return row, store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
	}

	if input.Generation != row.Generation {
		return row, store.NewErrConflict("attempt_participation", "attempt_participation_generation", nil)
	}
	if !(candidateAttemptRow{CredentialHash: row.CredentialHash}).matchesCredential(input) {
		return row, store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
	}
	if row.State != string(model.AttemptParticipationActive) {
		return row, store.NewErrConflict("attempt_participation", "attempt_participation_expired", nil)
	}
	if attemptState != string(model.ExamAttemptActive) {
		return row, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}

	return row, nil
}

// lockParticipationRenewalConnection locks the renewing connection and
// requires it to be open on the input session.
func lockParticipationRenewalConnection(ctx context.Context, tx *sqlxTxWrapper, input store.CandidateAttemptProof) error {
	var connection struct {
		SessionID string `db:"session_id"`
		State     string `db:"state"`
	}
	if err := tx.Get(ctx, &connection, `SELECT session_id, state
		FROM exam_attempt_connections
		WHERE id = ?
			AND exam_attempt_id = ?
			AND participation_id = ?
		FOR UPDATE`, input.ConnectionID.String(), input.AttemptID.String(), input.ParticipationID.String()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
		}
		return fmt.Errorf("lock Attempt Connection renewal: %w", err)
	}

	if connection.SessionID != input.SessionID.String() || connection.State != string(model.AttemptConnectionOpen) {
		return store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
	}

	return nil
}
