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
	"slices"
	"time"

	"github.com/lib/pq"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type examAttemptAdmissionGuard struct {
	ExamID         string       `db:"exam_id"`
	AcademicUnitID string       `db:"academic_unit_id"`
	RevisionID     string       `db:"exam_revision_id"`
	ClassID        string       `db:"class_id"`
	PeriodID       string       `db:"academic_period_id"`
	State          string       `db:"state"`
	ScheduledStart time.Time    `db:"scheduled_start_at"`
	ScheduledEnd   time.Time    `db:"scheduled_end_at"`
	JoinOpensAt    sql.NullTime `db:"join_opens_at"`
	JoinClosesAt   sql.NullTime `db:"join_closes_at"`
	DatabaseNow    time.Time    `db:"database_now"`
}

// joinWindow is the sitting's join window as admission read it.
func (g examAttemptAdmissionGuard) joinWindow() model.ExamSittingJoinWindow {
	return model.ExamSittingJoinWindow{
		OpensAt:  OptionalTimeFromNullTime(g.JoinOpensAt),
		ClosesAt: OptionalTimeFromNullTime(g.JoinClosesAt),
	}
}

type examAttemptStarterRow struct {
	EntryID string `db:"entry_id"`
	Kind    string `db:"kind"`
}

// examAttemptAdmissionMode says which sitting states an eligibility check
// admits besides Open.
type examAttemptAdmissionMode int

const (
	// admitOpen is every fresh connection: the sitting must be open.
	admitOpen examAttemptAdmissionMode = iota
	// admitReplay is exact replay recovery, which also admits a paused
	// sitting.
	admitReplay
	// admitPreparation is the readiness overview and the preflight, which
	// create no Attempt and so also admit the early-join phase of a
	// scheduled sitting.
	admitPreparation
)

// lockExamAttemptEligibility serializes every admission for one candidate and
// locks the candidate user, then current membership, before the exam/Sitting
// lineage. Only mode widens the states admitted beyond Open.
func lockExamAttemptEligibility(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	mode examAttemptAdmissionMode,
) (examAttemptAdmissionGuard, error) {
	initial, err := lockExamAttemptAdmissionFences(ctx, tx, input)
	if err != nil {
		return examAttemptAdmissionGuard{}, err
	}
	return lockExamAttemptEligibilityAfterFences(ctx, tx, input, mode, initial)
}

func lockExamAttemptEligibilityAfterFences(
	ctx context.Context, tx *sqlxTxWrapper, input *store.ExamAttemptConnect,
	mode examAttemptAdmissionMode, initial examAttemptAdmissionLineage,
) (examAttemptAdmissionGuard, error) {
	var zero examAttemptAdmissionGuard
	if _, err := getOne[string](ctx, tx, "exam_sitting", input.SittingID.String(), `SELECT id
		FROM exams
		WHERE id = ?
			AND archived_at IS NULL
		FOR SHARE`, initial.ExamID); err != nil {
		return zero, err
	}

	var guard examAttemptAdmissionGuard
	err := tx.Get(ctx, &guard, `SELECT s.exam_id, e.academic_unit_id, s.exam_revision_id,
			s.class_id, c.academic_period_id, s.state, s.scheduled_start_at, s.scheduled_end_at,
			s.join_opens_at, s.join_closes_at
		FROM exam_sittings s
		JOIN exams e ON e.id = s.exam_id
		JOIN classes c ON c.id = s.class_id
		WHERE s.id = ?
			AND s.exam_id = ?
		FOR SHARE OF s, c`, input.SittingID.String(), initial.ExamID)
	if err != nil {
		return zero, translateError("exam_sitting", input.SittingID.String(), err)
	}

	sittingReadAt, err := databaseWallTime(ctx, tx)
	if err != nil {
		return zero, fmt.Errorf("read Sitting admission time: %w", err)
	}

	// These rules need only the sitting and its class. A refusal skips the
	// remaining eligibility proof.
	if err = model.CheckAttemptAdmissionSitting(model.AttemptAdmissionSitting{
		PeriodMatches: guard.PeriodID == initial.PeriodID,
		State:         model.ExamSittingState(guard.State),
		AllowPaused:   mode == admitReplay,
		AllowWaiting:  mode == admitPreparation,
		Waiting:       guard.joinWindow().Waiting(model.ExamSittingState(guard.State), guard.ScheduledStart, sittingReadAt),
	}); err != nil {
		return zero, examAttemptAdmissionConflict(err)
	}

	if err = lockExamAttemptSessionEligibility(ctx, tx, input, guard.ClassID); err != nil {
		return zero, err
	}
	return decideAttemptAdmission(ctx, tx, input, guard)
}

func decideAttemptAdmission(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
) (examAttemptAdmissionGuard, error) {
	var zero examAttemptAdmissionGuard
	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return zero, fmt.Errorf("read Exam Attempt admission decision time: %w", err)
	}
	guard.DatabaseNow = databaseNow

	hasManagementAuthority, err := hasEffectiveExamManagementAuthority(
		ctx,
		tx,
		input.CandidateUserID.String(),
		guard.ExamID,
		guard.AcademicUnitID,
		guard.DatabaseNow,
	)
	if err != nil {
		return zero, err
	}

	if err = model.CheckAttemptAdmissionCandidate(model.AttemptAdmissionCandidate{
		HasManagementAuthority: hasManagementAuthority,
		DecisionTime:           guard.DatabaseNow,
		ScheduledEnd:           guard.ScheduledEnd,
	}); err != nil {
		return zero, examAttemptAdmissionConflict(err)
	}

	if err = requireExamAttemptEligibilityAtDecisionTime(ctx, tx, input, guard); err != nil {
		return zero, err
	}

	return guard, nil
}

// examAttemptAdmissionConflict names the Store conflict for each admission
// rule the model refuses.
func examAttemptAdmissionConflict(err error) error {
	switch {
	case errors.Is(err, model.ErrAttemptAdmissionMembership):
		return store.NewErrConflict("exam_attempt", "exam_attempt_membership", nil)
	case errors.Is(err, model.ErrAttemptAdmissionSittingState):
		return store.NewErrConflict("exam_sitting", "exam_sitting_state", nil)
	case errors.Is(err, model.ErrAttemptAdmissionManagementAuthority):
		return store.NewErrConflict("exam_attempt", "exam_attempt_management_authority", nil)
	case errors.Is(err, model.ErrAttemptAdmissionDeadlineReached):
		return store.NewErrConflict("exam_sitting", "exam_sitting_deadline_reached", nil)
	case errors.Is(err, model.ErrAttemptAdmissionJoinClosed):
		return store.NewErrConflict("exam_sitting", "exam_sitting_join_closed", nil)
	default:
		return fmt.Errorf("unmapped Exam Attempt admission refusal: %w", err)
	}
}

// examAttemptAdmissionLineage is the sitting's exam and academic period read
// before the admission locks the rest of the lineage.
type examAttemptAdmissionLineage struct {
	ExamID   string `db:"exam_id"`
	PeriodID string `db:"academic_period_id"`
}

// lockExamAttemptAdmissionFences locks the candidate user and admission
// advisory lock, then the candidate's class enrollment in the sitting's
// academic period.
func lockExamAttemptAdmissionFences(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
) (examAttemptAdmissionLineage, error) {
	var initial examAttemptAdmissionLineage
	if err := lockCandidateUser(ctx, tx, input.CandidateUserID.String()); err != nil {
		return initial, err
	}

	lockKey := advisoryLockKey("exam-attempt-admission", input.CandidateUserID.String())
	if err := lockAdvisory(ctx, tx, lockKey); err != nil {
		return initial, fmt.Errorf("lock Exam Attempt admission: %w", err)
	}

	if err := tx.Get(ctx, &initial, `SELECT s.exam_id, c.academic_period_id
		FROM exam_sittings s
		JOIN classes c ON c.id = s.class_id
		WHERE s.id = ?`, input.SittingID.String()); err != nil {
		return initial, translateError("exam_sitting", input.SittingID.String(), err)
	}

	if err := lockClassEnrollment(ctx, tx, input.CandidateUserID.String(), initial.PeriodID); err != nil {
		return initial, err
	}

	return initial, nil
}

// Attempt eligibility is one join used twice during admission: first to lock
// the rows it reads, then, once the decision time is known, to recheck the
// time-dependent windows. The three fragments below are that join in order.

// examAttemptEligibilitySessionSQL joins the candidate user to the desktop
// session, its registration, the class membership and the class lineage, and
// requires the user, session and registration to be current for the input
// Desktop build. Placeholders are bound by examAttemptEligibilityArgs.
const examAttemptEligibilitySessionSQL = `
	FROM users u
	JOIN sessions se ON se.id = ?
		AND se.user_id = u.id
	JOIN desktop_registrations dr ON dr.id = se.desktop_registration_id
		AND dr.user_id = se.user_id
	JOIN class_members cm ON cm.user_id = u.id
		AND cm.class_id = ?
	JOIN classes c ON c.id = cm.class_id
		AND c.academic_period_id = cm.academic_period_id
	JOIN programme_levels pl ON pl.id = c.programme_level_id
	JOIN programmes p ON p.id = pl.programme_id
	JOIN academic_units au ON au.id = p.academic_unit_id
	JOIN academic_periods ap ON ap.id = c.academic_period_id
		AND ap.institution_id = au.institution_id
	WHERE u.id = ?
		AND u.archived_at IS NULL
		AND u.disabled_at IS NULL
		AND se.archived_at IS NULL
		AND se.revoked_at IS NULL
		AND se.client_type = 'desktop'
		AND se.desktop_registration_id = ?
		AND se.dpop_key_thumbprint = ?
		AND se.desktop_release = ?
		AND se.desktop_build_id = ?
		AND se.desktop_platform = ?
		AND se.desktop_architecture = ?
		AND se.desktop_realtime_protocol = ?
		AND dr.revoked_at IS NULL
		AND dr.key_thumbprint = ?`

// examAttemptEligibilityMembershipSQL requires the class membership to be
// unarchived.
const examAttemptEligibilityMembershipSQL = `
		AND cm.archived_at IS NULL`

// examAttemptEligibilityLineageSQL requires the class and everything above it
// to be unarchived.
const examAttemptEligibilityLineageSQL = `
		AND c.archived_at IS NULL
		AND pl.archived_at IS NULL
		AND p.archived_at IS NULL
		AND au.archived_at IS NULL
		AND ap.archived_at IS NULL`

// lockExamAttemptEligibilitySQL selects the eligibility join with no time
// comparison and shares every row it read, so none can be revoked, ended or
// archived before the admission commits.
const lockExamAttemptEligibilitySQL = `SELECT true` +
	examAttemptEligibilitySessionSQL +
	examAttemptEligibilityMembershipSQL +
	examAttemptEligibilityLineageSQL + `
	FOR SHARE OF u, se, dr, cm, c, pl, p, au, ap`

// examAttemptEligibilityAtDecisionTimeSQL is the same join with the session
// expiry and class membership window compared against the decision time,
// bound four times after examAttemptEligibilityArgs. It takes no locks: the
// rows are already shared by lockExamAttemptEligibilitySQL.
const examAttemptEligibilityAtDecisionTimeSQL = `SELECT EXISTS (
	SELECT 1` +
	examAttemptEligibilitySessionSQL + `
		AND se.idle_expires_at > ?
		AND se.expires_at > ?` +
	examAttemptEligibilityMembershipSQL + `
		AND cm.start_at <= ?
		AND (cm.end_at IS NULL OR cm.end_at > ?)` +
	examAttemptEligibilityLineageSQL + `
	)`

// examAttemptEligibilityArgs binds the placeholders of
// examAttemptEligibilitySessionSQL in order.
func examAttemptEligibilityArgs(input *store.ExamAttemptConnect, classID string) []any {
	return []any{
		input.SessionID.String(),
		classID,
		input.CandidateUserID.String(),
		input.DesktopRegistrationID.String(),
		input.DPoPKeyThumbprint,
		input.DesktopBuild.DesktopRelease,
		input.DesktopBuild.DesktopBuildID,
		string(input.DesktopBuild.Platform),
		string(input.DesktopBuild.Architecture),
		input.DesktopBuild.RealtimeProtocol,
		input.DPoPKeyThumbprint,
	}
}

// lockExamAttemptSessionEligibility shares the candidate's user, desktop
// session and registration, class membership and academic lineage, requiring
// each to be current for the input Desktop build.
func lockExamAttemptSessionEligibility(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamAttemptConnect, classID string) error {
	var eligible bool
	if err := tx.Get(ctx, &eligible, lockExamAttemptEligibilitySQL, examAttemptEligibilityArgs(input, classID)...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.NewErrNotFound("exam_attempt_eligibility", input.SittingID.String())
		}
		return fmt.Errorf("validate Exam Attempt eligibility: %w", err)
	}

	if !eligible {
		return store.NewErrNotFound("exam_attempt_eligibility", input.SittingID.String())
	}

	return nil
}

// requireExamAttemptEligibilityAtDecisionTime rechecks the session expiry and
// class membership window against the guard's decision time.
func requireExamAttemptEligibilityAtDecisionTime(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
) error {
	args := append(
		examAttemptEligibilityArgs(input, guard.ClassID),
		guard.DatabaseNow,
		guard.DatabaseNow,
		guard.DatabaseNow,
		guard.DatabaseNow,
	)
	var eligible bool
	if err := tx.Get(ctx, &eligible, examAttemptEligibilityAtDecisionTimeSQL, args...); err != nil {
		return fmt.Errorf("revalidate Exam Attempt eligibility at decision time: %w", err)
	}

	if !eligible {
		return store.NewErrNotFound("exam_attempt_eligibility", input.SittingID.String())
	}

	return nil
}

// firstAdmission freezes the attempt configuration and creates the attempt,
// its workspace, the first participation and connection, revoking the
// candidate's other interactive sessions.
func (s *SQLExamAttemptParticipationStore) firstAdmission(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
) (examAttemptConnectOutcome, error) {
	var zero examAttemptConnectOutcome
	security, securityErr := s.prepareConnectSecurity(ctx, tx, input, guard, input.AttemptID, 1, true)
	if securityErr != nil {
		return zero, securityErr
	}
	if input.InitialConfiguration == nil {
		return zero, store.NewErrConflict("exam_attempt", "attempt_configuration_required", nil)
	}

	candidate := input.InitialConfiguration.Clone()
	if candidate.ValidateForBuild(input.DesktopBuild) != nil {
		return zero, store.NewErrInvalidInput("exam_attempt", "initial_configuration", nil)
	}

	settingsRevision, readErr := getOne[string](ctx, tx, "user_settings_document", input.CandidateUserID.String(), `SELECT revision
		FROM user_settings_documents
		WHERE user_id = ?
		FOR SHARE`, input.CandidateUserID.String())
	if readErr != nil {
		return zero, readErr
	}

	if settingsRevision != candidate.UserSettingsRevision.String() {
		return zero, store.NewErrConflict("exam_attempt", "attempt_configuration_stale", nil)
	}

	configuration, err := candidate.Freeze(model.NewID())
	if err != nil {
		return zero, store.NewErrInvalidInput("exam_attempt", "initial_configuration", nil)
	}

	canonicalConfiguration, err := configuration.CanonicalAdmission()
	if err != nil {
		return zero, store.NewErrInvalidInput("exam_attempt", "initial_configuration", nil)
	}

	var starter []examAttemptStarterRow
	if err = tx.Select(ctx, &starter, `SELECT entry_id, kind
		FROM exam_revision_starter_workspace_entries
		WHERE exam_revision_id = ?
		ORDER BY entry_id`, guard.RevisionID); err != nil {
		return zero, fmt.Errorf("load frozen Starter Workspace: %w", err)
	}

	if _, err = tx.Exec(
		ctx,
		`INSERT INTO exam_attempts (
			id, exam_id, exam_sitting_id, candidate_user_id, admission_revision_id,
				attempt_configuration_canonical, attempt_configuration_digest,
				initial_desktop_release, initial_desktop_build_id, initial_desktop_platform,
				initial_desktop_architecture, state, created_at, updated_at, revision
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?, 1)`,
		input.AttemptID.String(),
		guard.ExamID,
		input.SittingID.String(),
		input.CandidateUserID.String(),
		guard.RevisionID,
		canonicalConfiguration,
		configuration.Digest,
		input.DesktopBuild.DesktopRelease,
		input.DesktopBuild.DesktopBuildID,
		string(input.DesktopBuild.Platform),
		string(input.DesktopBuild.Architecture),
		guard.DatabaseNow,
		guard.DatabaseNow,
	); err != nil {
		return zero, fmt.Errorf("insert Exam Attempt: %w", translateError("exam_attempt", input.AttemptID.String(), err))
	}
	if err = freezeAttemptAssistant(ctx, tx, input.AttemptID, guard.RevisionID, guard.DatabaseNow); err != nil {
		return zero, err
	}

	if err = insertAttemptWorkspaceFromStarter(ctx, tx, input, guard, starter); err != nil {
		return zero, err
	}

	// Copying a large starter can outlast the remaining admission window.
	// Recheck the locked eligibility and start the lease after that work.
	guard, err = decideAttemptAdmission(ctx, tx, input, guard)
	if err != nil {
		return zero, err
	}
	leaseExpires := boundedParticipationLease(guard.DatabaseNow, guard.ScheduledEnd)
	if _, err = tx.Exec(
		ctx,
		`INSERT INTO exam_attempt_participations (
			id, exam_attempt_id, session_id, state, generation, renewal_sequence,
				continuity_credential_hash, started_at, updated_at, lease_expires_at
		)
		VALUES (?, ?, ?, 'active', 1, 0, ?, ?, ?, ?)`,
		input.ParticipationID.String(),
		input.AttemptID.String(),
		input.SessionID.String(),
		input.ContinuityCredentialHash,
		guard.DatabaseNow,
		guard.DatabaseNow,
		leaseExpires,
	); err != nil {
		return zero, fmt.Errorf("insert Attempt Participation: %w", translateError("attempt_participation", input.ParticipationID.String(), err))
	}

	if err = recordParticipationStarted(ctx, tx, input.AttemptID, input.ParticipationID, 1, guard.DatabaseNow); err != nil {
		return zero, err
	}

	if err = persistConnectSecurity(ctx, tx, input, security); err != nil {
		return zero, err
	}

	if _, err = tx.Exec(
		ctx,
		`INSERT INTO exam_attempt_connections (
			id, exam_attempt_id, participation_id, session_id, state, opened_at
		)
		VALUES (?, ?, ?, ?, 'open', ?)`,
		input.ConnectionID.String(),
		input.AttemptID.String(),
		input.ParticipationID.String(),
		input.SessionID.String(),
		guard.DatabaseNow,
	); err != nil {
		return zero, fmt.Errorf("insert Attempt Connection: %w", translateError("attempt_connection", input.ConnectionID.String(), err))
	}

	revokedSessionIDs, revokedTokenHashes, fenced, err := revokeOtherInteractiveSessionsForAttempt(
		ctx,
		tx,
		input.CandidateUserID.String(),
		input.SessionID.String(),
		guard.DatabaseNow,
	)
	if err != nil {
		return zero, err
	}

	outcome := examAttemptConnectOutcome{
		AttemptID:          input.AttemptID.String(),
		WorkspaceID:        input.WorkspaceID.String(),
		ParticipationID:    input.ParticipationID.String(),
		ConnectionID:       input.ConnectionID.String(),
		ExamID:             guard.ExamID,
		SittingID:          input.SittingID.String(),
		CandidateID:        input.CandidateUserID.String(),
		RevisionID:         guard.RevisionID,
		SessionID:          input.SessionID.String(),
		ClassID:            guard.ClassID,
		StartedAt:          model.TimeUTC(guard.DatabaseNow),
		LeaseExpiresAt:     model.TimeUTC(leaseExpires),
		EntryCount:         len(starter),
		Generation:         1,
		FirstAdmission:     true,
		ConnectionOpened:   true,
		RevokedSessionIDs:  revokedSessionIDs,
		RevokedTokenHashes: revokedTokenHashes,

		RevokedFencedAttempts: fenced,
	}
	if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt, examAttemptConnectAudit(outcome, false, "")); err != nil {
		return zero, err
	}

	return outcome, nil
}

// insertAttemptWorkspaceFromStarter inserts the first-admission attempt
// workspace and copies each frozen starter workspace entry, with its object
// for a file, into it.
func insertAttemptWorkspaceFromStarter(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
	starter []examAttemptStarterRow,
) error {
	for _, source := range starter {
		if source.Kind == string(model.StarterWorkspaceEntryFile) {
			if err := guardStorageUpload(ctx, tx); err != nil {
				return err
			}
			break
		}
	}
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO exam_attempt_workspaces (
			id, exam_attempt_id, admission_revision_id, cursor, created_at, updated_at
		)
		VALUES (?, ?, ?, 0, ?, ?)`,
		input.WorkspaceID.String(),
		input.AttemptID.String(),
		guard.RevisionID,
		guard.DatabaseNow,
		guard.DatabaseNow,
	); err != nil {
		return fmt.Errorf("insert Exam Attempt Workspace: %w", err)
	}

	return insertStarterMetadata(ctx, tx, input.WorkspaceID, guard, starter)
}

// Keep the frozen metadata in PostgreSQL. Only the source and generated IDs
// cross the connection, with at most two writes per 500 entries.
func insertStarterMetadata(
	ctx context.Context, tx sqlxExecutor, workspaceID model.ExamAttemptWorkspaceID,
	guard examAttemptAdmissionGuard, starter []examAttemptStarterRow,
) error {
	for batch := range slices.Chunk(starter, 500) {
		sources, entries, objects := make([]string, len(batch)), make([]string, len(batch)), make([]string, len(batch))
		files := 0
		for i, source := range batch {
			sources[i], entries[i] = source.EntryID, model.NewAttemptWorkspaceEntryID().String()
			if source.Kind == string(model.StarterWorkspaceEntryFile) {
				objects[i] = model.NewAttemptWorkspaceObjectID().String()
				files++
			}
		}

		if files != 0 {
			inserted, err := tx.Exec(ctx, `INSERT INTO exam_attempt_workspace_objects (
					id, workspace_id, admission_revision_id, source_starter_entry_id,
					storage_origin, starter_object_id, state, content_version, media_type,
					size_bytes, sha256, created_at, updated_at
				)
				SELECT ids.object_id, ?, s.exam_revision_id, s.entry_id, 'starter', s.object_id, 'current',
					s.content_version, s.media_type, s.size_bytes, s.sha256, ?, ?
				FROM unnest(?::varchar[], ?::varchar[]) AS ids(source_id, object_id)
				JOIN exam_revision_starter_workspace_entries s ON s.entry_id = ids.source_id
					AND s.exam_revision_id = ?
				WHERE s.kind = 'file'`, workspaceID.String(), guard.DatabaseNow, guard.DatabaseNow,
				pq.Array(sources), pq.Array(objects), guard.RevisionID)
			if err != nil {
				return fmt.Errorf("insert Exam Attempt Workspace objects: %w", err)
			}
			if affected, rowsErr := inserted.RowsAffected(); rowsErr != nil || affected != int64(files) {
				return store.NewErrConflict("attempt_workspace_entry", "attempt_workspace_entry_provenance", rowsErr)
			}
		}

		inserted, err := tx.Exec(ctx, `INSERT INTO exam_attempt_workspace_entries (
				id, workspace_id, admission_revision_id, source_starter_entry_id, kind, path,
				current_object_id, created_at, updated_at
			)
			SELECT ids.entry_id, ?, s.exam_revision_id, s.entry_id, s.kind, s.path, o.id, ?, ?
			FROM unnest(?::varchar[], ?::varchar[], ?::varchar[]) AS ids(source_id, entry_id, object_id)
			JOIN exam_revision_starter_workspace_entries s ON s.entry_id = ids.source_id AND s.exam_revision_id = ?
			LEFT JOIN exam_attempt_workspace_objects o ON o.id = ids.object_id AND o.workspace_id = ?
				AND o.storage_origin = 'starter' AND o.admission_revision_id = s.exam_revision_id
				AND o.source_starter_entry_id = s.entry_id AND o.starter_object_id = s.object_id
			WHERE s.kind = 'directory' OR o.id IS NOT NULL`, workspaceID.String(), guard.DatabaseNow, guard.DatabaseNow,
			pq.Array(sources), pq.Array(entries), pq.Array(objects), guard.RevisionID, workspaceID.String())
		if err != nil {
			return fmt.Errorf("insert Exam Attempt Workspace entries: %w", err)
		}
		if affected, rowsErr := inserted.RowsAffected(); rowsErr != nil || affected != int64(len(batch)) {
			return store.NewErrConflict("attempt_workspace_entry", "attempt_workspace_entry_provenance", rowsErr)
		}
	}
	return nil
}

type reconnectParticipation struct {
	ID             string    `db:"id"`
	SessionID      string    `db:"session_id"`
	CredentialHash string    `db:"continuity_credential_hash"`
	Generation     int64     `db:"generation"`
	LeaseExpiresAt time.Time `db:"lease_expires_at"`
}

// reconnect resumes the existing attempt's active participation, or starts
// its next generation when a re-allowed attempt is ready, and opens or reuses
// the attempt connection.
func (s *SQLExamAttemptParticipationStore) reconnect(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
	attemptID, workspaceID, admissionRevisionID, attemptState string,
	attemptCreatedAt time.Time,
	workspaceEntryCount int,
) (examAttemptConnectOutcome, error) {
	var zero examAttemptConnectOutcome
	if attemptState != string(model.ExamAttemptActive) && attemptState != string(model.ExamAttemptReady) {
		return zero, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}

	reactivating := attemptState == string(model.ExamAttemptReady)
	participation, err := s.lockReconnectParticipation(ctx, tx, input, guard, attemptID, reactivating)
	if err != nil {
		return zero, err
	}
	if participation.SessionID != input.SessionID.String() {
		return zero, store.NewErrConflict("attempt_participation", "attempt_participation_session", nil)
	}
	if subtle.ConstantTimeCompare([]byte(participation.CredentialHash), []byte(input.ContinuityCredentialHash)) != 1 {
		return zero, store.NewErrConflict("attempt_participation", "attempt_participation_credential", nil)
	}
	if !guard.DatabaseNow.Before(participation.LeaseExpiresAt) {
		return zero, store.NewErrConflict("attempt_participation", "attempt_participation_expired", nil)
	}

	if !reactivating {
		if err = validateSecurityResume(ctx, tx, input, participation.ID, participation.Generation); err != nil {
			return zero, err
		}
	}

	connectionID, connectionOpened, err := openReconnectConnection(ctx, tx, input, guard, attemptID, participation.ID)
	if err != nil {
		return zero, err
	}

	var revokedSessionIDs, revokedTokenHashes []string
	var fenced []model.SessionFencedAttempt
	if reactivating {
		revokedSessionIDs, revokedTokenHashes, fenced, err = activateReadyExamAttempt(ctx, tx, input, guard, attemptID)
		if err != nil {
			return zero, err
		}
	}

	outcome := examAttemptConnectOutcome{
		AttemptID:          attemptID,
		WorkspaceID:        workspaceID,
		ParticipationID:    participation.ID,
		ConnectionID:       connectionID,
		ExamID:             guard.ExamID,
		SittingID:          input.SittingID.String(),
		CandidateID:        input.CandidateUserID.String(),
		RevisionID:         admissionRevisionID,
		SessionID:          input.SessionID.String(),
		ClassID:            guard.ClassID,
		StartedAt:          model.TimeUTC(attemptCreatedAt),
		LeaseExpiresAt:     model.TimeUTC(participation.LeaseExpiresAt),
		EntryCount:         workspaceEntryCount,
		Generation:         participation.Generation,
		FirstAdmission:     false,
		ConnectionOpened:   connectionOpened,
		RevokedSessionIDs:  revokedSessionIDs,
		RevokedTokenHashes: revokedTokenHashes,

		RevokedFencedAttempts: fenced,
	}
	if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt, examAttemptConnectAudit(outcome, false, "")); err != nil {
		return zero, err
	}

	return outcome, nil
}

// lockReconnectParticipation locks the attempt's active participation; for a
// ready attempt, which must have none, it starts the next generation instead.
func (s *SQLExamAttemptParticipationStore) lockReconnectParticipation(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
	attemptID string,
	reactivating bool,
) (reconnectParticipation, error) {
	var participation reconnectParticipation
	err := tx.Get(ctx, &participation, `SELECT id, session_id, continuity_credential_hash,
			generation, lease_expires_at
		FROM exam_attempt_participations
		WHERE exam_attempt_id = ?
			AND state = 'active'
		FOR UPDATE`, attemptID)
	switch {
	case err == nil && reactivating:
		return participation, invalidPersistedState(
			"exam_attempt",
			"ready_participation",
			errors.New("ready Attempt has an active Participation"),
		)
	case err == nil:
		return participation, nil
	case errors.Is(err, sql.ErrNoRows) && reactivating:
		return s.startNextAttemptParticipation(ctx, tx, input, guard, attemptID)
	case errors.Is(err, sql.ErrNoRows):
		return participation, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	default:
		return participation, fmt.Errorf("lock active Attempt Participation: %w", err)
	}
}

// startNextAttemptParticipation prepares connect security for the next
// participation generation of a ready attempt and inserts that generation.
func (s *SQLExamAttemptParticipationStore) startNextAttemptParticipation(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
	attemptID string,
) (reconnectParticipation, error) {
	var participation reconnectParticipation
	if err := tx.Get(ctx, &participation.Generation, `SELECT COALESCE(MAX(generation), 0)+1
		FROM exam_attempt_participations
		WHERE exam_attempt_id = ?`, attemptID); err != nil {
		return participation, fmt.Errorf("select next Attempt Participation generation: %w", err)
	}

	parsedAttemptID, parseErr := model.ParseExamAttemptID(attemptID)
	if parseErr != nil {
		return participation, parseErr
	}

	security, securityErr := s.prepareConnectSecurity(ctx, tx, input, guard, parsedAttemptID, participation.Generation, false)
	if securityErr != nil {
		return participation, securityErr
	}

	participation.ID = input.ParticipationID.String()
	participation.SessionID = input.SessionID.String()
	participation.CredentialHash = input.ContinuityCredentialHash
	participation.LeaseExpiresAt = boundedParticipationLease(guard.DatabaseNow, guard.ScheduledEnd)
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO exam_attempt_participations (
			id, exam_attempt_id, session_id, state, generation, renewal_sequence,
				continuity_credential_hash, started_at, updated_at, lease_expires_at
		)
		VALUES (?, ?, ?, 'active', ?, 0, ?, ?, ?, ?)`,
		participation.ID,
		attemptID,
		participation.SessionID,
		participation.Generation,
		participation.CredentialHash,
		guard.DatabaseNow,
		guard.DatabaseNow,
		participation.LeaseExpiresAt,
	); err != nil {
		return participation, fmt.Errorf("insert next Attempt Participation: %w", translateError("attempt_participation", participation.ID, err))
	}

	if err := recordParticipationStarted(ctx, tx, parsedAttemptID, input.ParticipationID, participation.Generation, guard.DatabaseNow); err != nil {
		return participation, err
	}

	if err := persistConnectSecurity(ctx, tx, input, security); err != nil {
		return participation, err
	}

	return participation, nil
}

// openReconnectConnection reuses the attempt's open connection when it belongs
// to this participation and session, or opens the input connection when none
// is open; it returns the connection ID and whether it opened one.
func openReconnectConnection(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
	attemptID, participationID string,
) (string, bool, error) {
	connectionID := input.ConnectionID.String()
	var open struct {
		ID              string `db:"id"`
		ParticipationID string `db:"participation_id"`
		SessionID       string `db:"session_id"`
	}
	err := tx.Get(ctx, &open, `SELECT id, participation_id, session_id
		FROM exam_attempt_connections
		WHERE exam_attempt_id = ?
			AND state = 'open'
		FOR UPDATE`, attemptID)
	switch {
	case err == nil && open.ParticipationID == participationID && open.SessionID == input.SessionID.String():
		return open.ID, false, nil
	case err == nil:
		return "", false, store.NewErrConflict("attempt_connection", "attempt_connection_open", nil)
	case errors.Is(err, sql.ErrNoRows):
		if _, err = tx.Exec(
			ctx,
			`INSERT INTO exam_attempt_connections (
				id, exam_attempt_id, participation_id, session_id, state, opened_at
			)
			VALUES (?, ?, ?, ?, 'open', ?)`,
			connectionID,
			attemptID,
			participationID,
			input.SessionID.String(),
			guard.DatabaseNow,
		); err != nil {
			return "", false, fmt.Errorf("insert reconnect Attempt Connection: %w", translateError("attempt_connection", connectionID, err))
		}

		return connectionID, true, nil
	default:
		return "", false, fmt.Errorf("lock open Attempt Connection: %w", err)
	}
}

// activateReadyExamAttempt returns a ready attempt to active and revokes the
// candidate's other interactive sessions.
func activateReadyExamAttempt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
	attemptID string,
) ([]string, []string, []model.SessionFencedAttempt, error) {
	// guard.DatabaseNow is read before this attempt is locked, so a re-allow
	// committed while Connect waited may already carry a later instant.
	result, updateErr := tx.Exec(ctx, `UPDATE exam_attempts
		SET state = 'active', updated_at = GREATEST(updated_at, ?), revision = revision+1
		WHERE id = ?
			AND state = 'ready'`, guard.DatabaseNow, attemptID)
	if updateErr != nil {
		return nil, nil, nil, fmt.Errorf("activate ready Exam Attempt: %w", updateErr)
	}

	if affected, affectedErr := result.RowsAffected(); affectedErr != nil || affected != 1 {
		if affectedErr != nil {
			return nil, nil, nil, fmt.Errorf("inspect ready Exam Attempt activation: %w", affectedErr)
		}
		return nil, nil, nil, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}

	return revokeOtherInteractiveSessionsForAttempt(
		ctx,
		tx,
		input.CandidateUserID.String(),
		input.SessionID.String(),
		guard.DatabaseNow,
	)
}

func revokeOtherInteractiveSessionsForAttempt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	userID, keepSessionID string,
	at time.Time,
) ([]string, []string, []model.SessionFencedAttempt, error) {
	at = model.TimeUTC(at)
	sessionIDs := []string{}
	if err := tx.Select(ctx, &sessionIDs, `SELECT id
		FROM sessions
		WHERE user_id = ?
			AND id <> ?
			AND client_type IN ('web', 'desktop')
			AND archived_at IS NULL
			AND revoked_at IS NULL
			AND idle_expires_at > ?
			AND expires_at > ?
		ORDER BY id
		FOR UPDATE`, userID, keepSessionID, at, at); err != nil {
		return nil, nil, nil, fmt.Errorf("lock other interactive Sessions for Exam Attempt: %w", err)
	}

	if len(sessionIDs) == 0 {
		return []string{}, []string{}, nil, nil
	}

	hashes := []string{}
	if err := tx.Select(ctx, &hashes, `SELECT token_hash
		FROM session_credentials
		WHERE session_id = ANY(?) AND kind = ?
			AND archived_at IS NULL
			AND revoked_at IS NULL
		ORDER BY id
		FOR UPDATE`, pq.Array(sessionIDs), string(model.SessionCredentialAccess)); err != nil {
		return nil, nil, nil, fmt.Errorf("lock other interactive Session credentials for Exam Attempt: %w", err)
	}

	// at is PostgreSQL time while sessions carry the creating node's clock; a
	// revocation never precedes the revoked row's creation.
	if _, err := tx.Exec(ctx, `UPDATE session_credentials
		SET updated_at = GREATEST(updated_at, ?), revoked_at = GREATEST(created_at, ?)
		WHERE session_id = ANY(?)
			AND archived_at IS NULL
			AND revoked_at IS NULL`, at, at, pq.Array(sessionIDs)); err != nil {
		return nil, nil, nil, fmt.Errorf("revoke other interactive Session credentials for Exam Attempt: %w", err)
	}

	_, fenced, err := revokeSessionsFencingAttempts(ctx, tx, model.SessionRevocationAttemptSessionLock, at,
		"id = ANY(?) AND archived_at IS NULL", pq.Array(sessionIDs))
	if err != nil {
		return nil, nil, nil, err
	}

	return sessionIDs, hashes, fenced, nil
}
