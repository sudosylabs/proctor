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

type candidateAttemptRow struct {
	ExamID              string       `db:"exam_id"`
	SittingID           string       `db:"exam_sitting_id"`
	ClassID             string       `db:"class_id"`
	CandidateID         string       `db:"candidate_user_id"`
	WorkspaceID         string       `db:"workspace_id"`
	AdmissionRevisionID string       `db:"admission_revision_id"`
	CurrentRevisionID   string       `db:"current_revision_id"`
	AttemptState        string       `db:"attempt_state"`
	SittingState        string       `db:"sitting_state"`
	ScheduledEndAt      time.Time    `db:"scheduled_end_at"`
	ParticipationState  string       `db:"participation_state"`
	Generation          int64        `db:"generation"`
	LeaseExpiresAt      time.Time    `db:"lease_expires_at"`
	UserArchivedAt      sql.NullTime `db:"user_archived_at"`
	UserDisabledAt      sql.NullTime `db:"user_disabled_at"`
	ClassArchived       sql.NullTime `db:"class_archived_at"`
	LevelArchived       sql.NullTime `db:"level_archived_at"`
	ProgrammeArchived   sql.NullTime `db:"programme_archived_at"`
	UnitArchived        sql.NullTime `db:"unit_archived_at"`
	PeriodArchived      sql.NullTime `db:"period_archived_at"`

	// The candidate's Desktop proof.
	CredentialHash    string       `db:"continuity_credential_hash"`
	ConnectionState   string       `db:"connection_state"`
	SessionArchivedAt sql.NullTime `db:"session_archived_at"`
	SessionRevokedAt  sql.NullTime `db:"session_revoked_at"`
	SessionIdleExpiry time.Time    `db:"session_idle_expires_at"`
	SessionExpiry     time.Time    `db:"session_expires_at"`
}

func (r candidateAttemptRow) matchesConnection(proof store.CandidateAttemptProof) bool {
	return r.ConnectionState == string(model.AttemptConnectionOpen) &&
		subtle.ConstantTimeCompare([]byte(r.CredentialHash), []byte(proof.ContinuityCredentialHash)) == 1
}

func (r candidateAttemptRow) hasCurrentSession(now time.Time) bool {
	return !r.SessionArchivedAt.Valid && !r.SessionRevokedAt.Valid && now.Before(r.SessionIdleExpiry) && now.Before(r.SessionExpiry)
}

type candidateAttemptLockOptions uint8

const candidateAttemptWorkspaceWrite candidateAttemptLockOptions = iota + 1

// lockCandidateAttempt locks the rows that prove control of an Attempt. For
// a workspace write, lock the candidate User and period enrollment first,
// then the Attempt, Participation, Connection and Workspace with shared
// locks on the authority rows. Check membership at database time after
// those locks. The caller owns capability-specific state and error checks.
func lockCandidateAttempt(
	ctx context.Context, tx *sqlxTxWrapper, proof store.CandidateAttemptProof, opts candidateAttemptLockOptions,
) (candidateAttemptRow, time.Time, error) {
	if opts != candidateAttemptWorkspaceWrite {
		return candidateAttemptRow{}, time.Time{}, store.NewErrInvalidInput("candidate_attempt", "lock_options", nil)
	}
	if err := lockCandidateAttemptEnrollmentFence(ctx, tx, proof.AttemptID, proof.CandidateUserID); err != nil {
		return candidateAttemptRow{}, time.Time{}, err
	}
	row, err := selectCandidateAttempt(ctx, tx, proof, candidateAttemptWorkspaceSelect)
	if err != nil {
		return row, time.Time{}, err
	}
	now, err := lockCandidateAttemptMembership(ctx, tx, proof.AttemptID, proof.CandidateUserID, row.ClassID)
	return row, now, err
}

const candidateAttemptColumns = `a.exam_id, a.exam_sitting_id, s.class_id, a.candidate_user_id,
			a.admission_revision_id, s.exam_revision_id AS current_revision_id,
			a.state AS attempt_state, s.state AS sitting_state, s.scheduled_end_at,
			p.state AS participation_state, p.generation, p.continuity_credential_hash,
			p.lease_expires_at, c.state AS connection_state, se.archived_at AS session_archived_at,
			se.revoked_at AS session_revoked_at, se.idle_expires_at AS session_idle_expires_at,
			se.expires_at AS session_expires_at, u.archived_at AS user_archived_at,
			u.disabled_at AS user_disabled_at`

const candidateAttemptJoins = `
		JOIN exam_sittings s ON s.id = a.exam_sitting_id
			AND s.exam_id = a.exam_id
		JOIN exam_attempt_participations p ON p.id = ?
			AND p.exam_attempt_id = a.id
		JOIN exam_attempt_connections c ON c.id = ?
			AND c.exam_attempt_id = a.id
			AND c.participation_id = p.id
		JOIN sessions se ON se.id = ?
			AND se.user_id = a.candidate_user_id
			AND c.session_id = se.id
			AND se.desktop_registration_id = ?
			AND se.dpop_key_thumbprint = ?
		JOIN desktop_registrations dr ON dr.id = se.desktop_registration_id
			AND dr.user_id = se.user_id
			AND dr.revoked_at IS NULL
			AND dr.key_thumbprint = ?
		JOIN users u ON u.id = a.candidate_user_id`

const candidateAttemptWhere = `
		WHERE a.id = ?
			AND a.candidate_user_id = ?`

const candidateAttemptWorkspaceSelect = `SELECT ` + candidateAttemptColumns + `, w.id AS workspace_id,
			cl.archived_at AS class_archived_at,
			pl.archived_at AS level_archived_at, pr.archived_at AS programme_archived_at,
			au.archived_at AS unit_archived_at, ap.archived_at AS period_archived_at
		FROM exam_attempts a
		JOIN exam_attempt_workspaces w ON w.exam_attempt_id = a.id` + candidateAttemptJoins + `
		JOIN classes cl ON cl.id = s.class_id
		JOIN programme_levels pl ON pl.id = cl.programme_level_id
		JOIN programmes pr ON pr.id = pl.programme_id
		JOIN academic_units au ON au.id = pr.academic_unit_id
		JOIN academic_periods ap ON ap.id = cl.academic_period_id
			AND ap.institution_id = au.institution_id` + candidateAttemptWhere + `
		FOR UPDATE OF a, p, c, w
		FOR SHARE OF s, se, dr, u, cl, pl, pr, au, ap`

// lockCandidateAttemptEnrollmentFence resolves the attempt's academic period
// and locks the candidate and their class enrollment in that period.
func lockCandidateAttemptEnrollmentFence(
	ctx context.Context,
	tx *sqlxTxWrapper,
	attemptID model.ExamAttemptID,
	candidateID model.UserID,
) error {
	var periodID string
	if err := tx.Get(
		ctx,
		&periodID,
		`SELECT cl.academic_period_id
		FROM exam_attempts a
		JOIN exam_sittings s ON s.id = a.exam_sitting_id
			AND s.exam_id = a.exam_id
		JOIN classes cl ON cl.id = s.class_id
		WHERE a.id = ?
			AND a.candidate_user_id = ?`,
		attemptID.String(),
		candidateID.String(),
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.NewErrNotFound("attempt_workspace_access", attemptID.String())
		}
		return fmt.Errorf("resolve Attempt Workspace enrollment fence: %w", err)
	}

	if err := lockCandidateUser(ctx, tx, candidateID.String()); err != nil {
		return err
	}

	return lockClassEnrollment(ctx, tx, candidateID.String(), periodID)
}

func selectCandidateAttempt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	proof store.CandidateAttemptProof,
	selection string,
) (candidateAttemptRow, error) {
	var row candidateAttemptRow
	err := tx.Get(
		ctx,
		&row,
		selection,
		proof.ParticipationID.String(),
		proof.ConnectionID.String(),
		proof.SessionID.String(),
		proof.DesktopRegistrationID.String(),
		proof.DPoPKeyThumbprint,
		proof.DPoPKeyThumbprint,
		proof.AttemptID.String(),
		proof.CandidateUserID.String(),
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return row, store.NewErrNotFound("attempt_workspace_access", proof.AttemptID.String())
		}
		return row, fmt.Errorf("lock Attempt Workspace mutation access: %w", err)
	}

	return row, nil
}

// lockCandidateAttemptMembership share-locks the candidate's class membership
// history, reads the decision instant, and requires exactly one current
// membership at that instant.
func lockCandidateAttemptMembership(
	ctx context.Context,
	tx *sqlxTxWrapper,
	attemptID model.ExamAttemptID,
	candidateID model.UserID,
	classID string,
) (time.Time, error) {
	var memberships []struct {
		StartAt    time.Time    `db:"start_at"`
		EndAt      sql.NullTime `db:"end_at"`
		ArchivedAt sql.NullTime `db:"archived_at"`
	}
	if err := tx.Select(ctx, &memberships, `SELECT start_at, end_at, archived_at
		FROM class_members
		WHERE class_id = ?
			AND user_id = ?
		ORDER BY start_at, id
		FOR SHARE`, classID, candidateID.String()); err != nil {
		return time.Time{}, fmt.Errorf("lock Attempt Workspace membership history: %w", err)
	}

	var databaseNow time.Time
	if err := tx.Get(ctx, &databaseNow, `SELECT statement_timestamp()`); err != nil {
		return time.Time{}, fmt.Errorf("read Attempt Workspace decision time: %w", err)
	}

	databaseNow = model.TimeUTC(databaseNow)
	currentMemberships := 0
	for _, membership := range memberships {
		if !membership.ArchivedAt.Valid &&
			!databaseNow.Before(membership.StartAt) &&
			(!membership.EndAt.Valid || databaseNow.Before(membership.EndAt.Time)) {
			currentMemberships++
		}
	}

	if currentMemberships != 1 {
		return time.Time{}, store.NewErrNotFound("attempt_workspace_access", attemptID.String())
	}

	return databaseNow, nil
}
