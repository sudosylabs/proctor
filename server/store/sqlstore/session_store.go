// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/session_store.go.
// Proctor retains a dedicated session store, indexed token resolution,
// transactional revocation, user-scoped session queries, and explicit store
// errors while separating bearer credentials from session metadata.

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLSessionStore implements store.SessionStore on sessions; revocation also
// retires the session's credentials.
type SQLSessionStore struct {
	*SQLStore
	sessionsQuery sq.SelectBuilder
}

type sessionRow struct {
	ID                       string         `db:"id"`
	CreatedAt                time.Time      `db:"created_at"`
	UpdatedAt                time.Time      `db:"updated_at"`
	ArchivedAt               sql.NullTime   `db:"archived_at"`
	UserID                   string         `db:"user_id"`
	AuthenticationGeneration int64          `db:"authentication_generation"`
	MFARecoveryRequired      bool           `db:"mfa_recovery_required"`
	MFAEnrollmentRequired    bool           `db:"mfa_enrollment_required"`
	ClientType               string         `db:"client_type"`
	DesktopRegistrationID    sql.NullString `db:"desktop_registration_id"`
	DPoPKeyThumbprint        sql.NullString `db:"dpop_key_thumbprint"`
	DesktopRelease           sql.NullString `db:"desktop_release"`
	DesktopBuildID           sql.NullString `db:"desktop_build_id"`
	DesktopPlatform          sql.NullString `db:"desktop_platform"`
	DesktopArchitecture      sql.NullString `db:"desktop_architecture"`
	DesktopRealtimeProtocol  sql.NullInt64  `db:"desktop_realtime_protocol"`
	DeviceID                 string         `db:"device_id"`
	DeviceName               string         `db:"device_name"`
	AuthenticationMethod     string         `db:"authentication_method"`
	AuthenticationProviderID string         `db:"authentication_provider_id"`
	ExternalIdentityID       sql.NullString `db:"external_identity_id"`
	AuthenticationStrength   string         `db:"authentication_strength"`
	AuthenticatedAt          sql.NullTime   `db:"authenticated_at"`
	ReauthenticatedAt        sql.NullTime   `db:"reauthenticated_at"`
	MFACompletedAt           sql.NullTime   `db:"mfa_completed_at"`
	LastActivityAt           time.Time      `db:"last_activity_at"`
	IdleExpiresAt            time.Time      `db:"idle_expires_at"`
	ExpiresAt                time.Time      `db:"expires_at"`
	RevokedAt                sql.NullTime   `db:"revoked_at"`
	RevocationReason         string         `db:"revocation_reason"`
}

type sessionSaveTransactionResult struct {
	session     *model.Session
	credentials []*model.SessionCredential
}

func sessionSliceColumns() []string {
	return []string{
		"sessions.id",
		"sessions.created_at",
		"sessions.updated_at",
		"sessions.archived_at",
		"sessions.user_id",
		"sessions.authentication_generation",
		"sessions.mfa_recovery_required",
		"sessions.mfa_enrollment_required",
		"sessions.client_type",
		"sessions.desktop_registration_id",
		"sessions.dpop_key_thumbprint",
		"sessions.desktop_release",
		"sessions.desktop_build_id",
		"sessions.desktop_platform",
		"sessions.desktop_architecture",
		"sessions.desktop_realtime_protocol",
		"sessions.device_id",
		"sessions.device_name",
		"sessions.authentication_method",
		"sessions.authentication_provider_id",
		"sessions.external_identity_id",
		"sessions.authentication_strength",
		"sessions.authenticated_at",
		"sessions.reauthenticated_at",
		"sessions.mfa_completed_at",
		"sessions.last_activity_at",
		"sessions.idle_expires_at",
		"sessions.expires_at",
		"sessions.revoked_at",
		"sessions.revocation_reason",
	}
}

func newSQLSessionStore(sqlStore *SQLStore) store.SessionStore {
	s := &SQLSessionStore{SQLStore: sqlStore}
	s.sessionsQuery = s.getQueryBuilder().Select(sessionSliceColumns()...).From("sessions")
	return s
}

// Save issues the prepared session and its initial credentials after
// rechecking the authentication method, proof, recovery state and per-user
// session limit, and completes the issuance audit.
func (s SQLSessionStore) Save(
	ctx context.Context,
	input *store.SessionCreation,
) (*model.Session, []*model.SessionCredential, error) {
	if input == nil || input.Session == nil {
		return nil, nil, store.NewErrInvalidInput("session", "value", nil)
	}
	if !input.AuditEventID.IsValid() || input.AuditAt.IsZero() {
		return nil, nil, store.NewErrInvalidInput("session", "audit", nil)
	}
	session, credentials, maximumActive := input.Session, input.Credentials, input.MaximumActive
	if session.AuthenticationMethod == "password" {
		if !input.PasswordProof.IsValid() {
			return nil, nil, store.ErrPasswordCredentialChanged
		}
	} else if input.PasswordProof != (store.PasswordCredentialProof{}) {
		return nil, nil, store.NewErrInvalidInput("session", "password_proof", nil)
	}
	if !session.ID.IsZero() {
		return nil, nil, store.NewErrInvalidInput("session", "id", session.ID.String())
	}
	if maximumActive < 1 {
		return nil, nil, store.NewErrInvalidInput("session", "maximum_active", maximumActive)
	}

	result, err := runSQLTransaction(ctx, s.GetMaster().Begin, "session save", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*sessionSaveTransactionResult, error) {
		return saveSession(ctx, tx, input, session, credentials, maximumActive)
	})
	if err != nil {
		return nil, nil, err
	}
	return result.session, result.credentials, nil
}

// prepareIssuedSession dates a new session by the database, like every later
// check of it. The node dated its proof by its own clock, so a proof the node
// says came after the issuing instant is recorded at that instant: a fresh
// session must never look authenticated in the future, which the recent
// authentication and Desktop handover checks would refuse. The deadlines come
// in with the issuing instant, as store.SessionCreation describes.
func prepareIssuedSession(
	session *model.Session,
	credentials []*model.SessionCredential,
	at time.Time,
) (*model.Session, []*model.SessionCredential, error) {
	candidate := *session
	at = UTCTime(at)
	// The caller measured the deadlines from LastActivityAt by its own clock
	// (see store.SessionCreation). A clock ahead of the database's would make
	// every lifetime longer than granted, so the deadlines come in by as much.
	var shift time.Duration
	if candidate.LastActivityAt.After(at) {
		shift = at.Sub(UTCTime(candidate.LastActivityAt))
		candidate.IdleExpiresAt = UTCTime(candidate.IdleExpiresAt.Add(shift))
		candidate.ExpiresAt = UTCTime(candidate.ExpiresAt.Add(shift))
		candidate.LastActivityAt = at
	}
	if candidate.AuthenticatedAt.After(at) {
		candidate.AuthenticatedAt = at
	}
	if candidate.MFACompletedAt.Valid && candidate.MFACompletedAt.Time.After(at) {
		candidate.MFACompletedAt = model.OptionalTimeFrom(at)
	}
	candidate.PrepareCreate(model.NewSessionID(), at)
	if err := candidate.Validate(); err != nil {
		return nil, nil, err
	}
	prepared, err := prepareInitialSessionCredentials(&candidate, credentials, at, shift)
	if err != nil {
		return nil, nil, err
	}
	return &candidate, prepared, nil
}

// applyRoleHolderMFA decides whether the access policy's role holder MFA
// rule covers a new single-factor session at its issuing instant. The caller
// holds the policy row FOR SHARE, the user's session lock and the user's row,
// and read that instant after taking them. A policy change that commits first
// is seen here, and one that commits later waits and then finds this session
// for its sweep. Every role binding change locks its user's row first, so one
// that committed while the issuance waited is seen too, starting or ending by
// then; one that commits later waits for this session, and the session's next
// refresh applies it, as for a user already signed in. A web session carries
// the enrollment restriction; any other client cannot and is refused.
func applyRoleHolderMFA(ctx context.Context, tx *sqlxTxWrapper, session *model.Session, enforceable bool) error {
	session.MFAEnrollmentRequired = false
	if !enforceable || session.AuthenticationStrength == model.AuthenticationMultiFactor {
		return nil
	}
	required, err := roleHolderMFARequired(ctx, tx, session.UserID, session.CreatedAt)
	if err != nil || !required {
		return err
	}
	if session.ClientType != model.SessionClientWeb {
		return store.ErrMFAEnrollmentRequired
	}
	session.MFAEnrollmentRequired = true
	return nil
}

// saveSession issues the session at the database's time read after every
// lock the issuance can wait for, so the session limit, the lifetimes and the
// role holder MFA rule are all judged at the instant the session is decided.
func saveSession(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.SessionCreation,
	session *model.Session,
	credentials []*model.SessionCredential,
	maximumActive int,
) (*sessionSaveTransactionResult, error) {
	if err := requireSessionIssuance(ctx, tx, input, session); err != nil {
		return nil, err
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	candidate, prepared, err := prepareIssuedSession(session, credentials, at)
	if err != nil {
		return nil, err
	}
	if err = applyRoleHolderMFA(ctx, tx, candidate, input.MFAEnforceable); err != nil {
		return nil, err
	}
	if err = insertIssuedSession(ctx, tx, candidate, prepared, maximumActive); err != nil {
		return nil, err
	}
	encoded, err := model.EncodeAuditData(candidate.Auditable())
	if err != nil {
		return nil, err
	}
	if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt); err != nil {
		return nil, fmt.Errorf("complete session issuance audit: %w", err)
	}
	return &sessionSaveTransactionResult{session: candidate, credentials: prepared}, nil
}

// requireSessionIssuance rechecks the authentication method, recovery,
// password proof, attempt lock and external identity under the session lock,
// and last locks the user's row, which every role binding change locks first.
// The checks read the requested session, not its issuing instant.
func requireSessionIssuance(ctx context.Context, tx *sqlxTxWrapper, input *store.SessionCreation, candidate *model.Session) error {
	if err := requireCurrentAuthenticationMethod(
		ctx, tx, candidate.AuthenticationMethod, candidate.AuthenticationProviderID,
	); err != nil {
		return err
	}
	if err := lockUserSessions(ctx, tx, candidate.UserID.String()); err != nil {
		return err
	}
	if err := requireSessionIssuanceRecovery(ctx, tx, candidate, input.ExternalLoginStateID); err != nil {
		return err
	}
	if candidate.AuthenticationMethod == "password" {
		if proofErr := requireCurrentPasswordProof(ctx, tx, candidate.UserID, input.PasswordProof); proofErr != nil {
			return proofErr
		}
	}
	activeAttempt, err := hasActiveAttemptSessionLock(ctx, tx, candidate.UserID)
	if err != nil {
		return err
	}
	if activeAttempt {
		return store.NewErrConflict("session", "active_attempt_session_lock", nil)
	}
	if err = requireExactExternalIdentity(ctx, tx, candidate.UserID, candidate.AuthenticationProviderID, candidate.ExternalIdentityID); err != nil {
		return err
	}
	return lockIssuingUser(ctx, tx, candidate.UserID)
}

// lockIssuingUser locks an active user's row as the login update below will,
// a lock a role binding change's FOR SHARE on the same row waits for, or
// makes this issuance wait for.
func lockIssuingUser(ctx context.Context, tx *sqlxTxWrapper, userID model.UserID) error {
	var id string
	if err := tx.Get(ctx, &id, `SELECT id FROM users
		WHERE id = ? AND archived_at IS NULL AND disabled_at IS NULL
		FOR NO KEY UPDATE`, userID.String()); err != nil {
		return translateError("user", userID.String(), err)
	}
	return nil
}

// insertIssuedSession enforces the per-user session limit at the session's
// creation instant, inserts the session and its credentials and records the
// login. Every way of issuing a session goes through it, after taking the
// user's session lock.
func insertIssuedSession(
	ctx context.Context,
	tx *sqlxTxWrapper,
	candidate *model.Session,
	prepared []*model.SessionCredential,
	maximumActive int,
) error {
	var active int
	if err := tx.Get(
		ctx,
		&active,
		`
		SELECT COUNT(*)
		  FROM sessions
		 WHERE user_id = ?
		   AND archived_at IS NULL
		   AND revoked_at IS NULL
		   AND idle_expires_at > ?
		   AND expires_at > ?`,
		candidate.UserID.String(),
		candidate.CreatedAt,
		candidate.CreatedAt,
	); err != nil {
		return fmt.Errorf("count active sessions: %w", err)
	}

	if active >= maximumActive {
		return store.NewErrConflict("session", "sessions_maximum_per_user", nil)
	}
	if err := insertSession(ctx, tx, candidate); err != nil {
		return err
	}

	for _, credential := range prepared {
		if err := insertSessionCredential(ctx, tx, credential); err != nil {
			return err
		}
	}

	userResult, err := tx.Exec(
		ctx,
		`
		UPDATE users
		   SET updated_at = GREATEST(updated_at, ?),
		       last_login_at = GREATEST(last_login_at, created_at, ?),
		       last_activity_at = GREATEST(last_activity_at, created_at, ?)
		 WHERE id = ? AND archived_at IS NULL AND disabled_at IS NULL`,
		candidate.CreatedAt,
		candidate.CreatedAt,
		candidate.CreatedAt,
		candidate.UserID.String(),
	)
	if err != nil {
		return fmt.Errorf("update user login time: %w", err)
	}

	return requireAffected(userResult, "user", candidate.UserID.String())
}

func prepareInitialSessionCredentials(
	session *model.Session,
	credentials []*model.SessionCredential,
	at time.Time,
	shift time.Duration,
) ([]*model.SessionCredential, error) {
	if len(credentials) != 2 {
		return nil, store.NewErrInvalidInput("session", "credentials", len(credentials))
	}

	prepared := make([]*model.SessionCredential, 0, 2)
	kinds := map[model.SessionCredentialKind]bool{}
	for _, credential := range credentials {
		if credential == nil {
			return nil, store.NewErrInvalidInput("session_credential", "value", nil)
		}
		if !credential.ID.IsZero() {
			return nil, store.NewErrInvalidInput("session_credential", "id", credential.ID.String())
		}

		candidate := *credential
		candidate.SessionID = session.ID
		candidate.ExpiresAt = UTCTime(candidate.ExpiresAt.Add(shift))
		candidate.PrepareCreate(model.NewSessionCredentialID(), at)
		if err := candidate.Validate(); err != nil {
			return nil, err
		}

		if candidate.ExpiresAt.After(session.ExpiresAt) {
			return nil, store.NewErrInvalidInput(
				"session_credential",
				"expires_at",
				model.MillisFromTime(candidate.ExpiresAt),
			)
		}

		if kinds[candidate.Kind] {
			return nil, store.NewErrInvalidInput("session_credential", "kind", candidate.Kind)
		}

		kinds[candidate.Kind] = true
		prepared = append(prepared, &candidate)
	}

	if !kinds[model.SessionCredentialAccess] || !kinds[model.SessionCredentialRefresh] {
		return nil, store.NewErrInvalidInput("session", "credentials", "access_and_refresh_required")
	}

	return prepared, nil
}

func insertSession(ctx context.Context, executor sqlxExecutor, session *model.Session) error {
	row := newSessionRow(session)
	if _, err := executor.NamedExec(ctx, `
		INSERT INTO sessions (
			id, created_at, updated_at, archived_at, user_id, authentication_generation,
			mfa_recovery_required, mfa_enrollment_required, client_type, desktop_registration_id,
			dpop_key_thumbprint, desktop_release, desktop_build_id, desktop_platform, desktop_architecture,
			desktop_realtime_protocol, device_id, device_name, authentication_method,
			authentication_provider_id, external_identity_id, authentication_strength, authenticated_at,
			reauthenticated_at, mfa_completed_at, last_activity_at, idle_expires_at, expires_at, revoked_at,
			revocation_reason
		)
		VALUES (
			:id, :created_at, :updated_at, :archived_at, :user_id, :authentication_generation,
			:mfa_recovery_required, :mfa_enrollment_required, :client_type, :desktop_registration_id,
			:dpop_key_thumbprint, :desktop_release, :desktop_build_id, :desktop_platform,
			:desktop_architecture, :desktop_realtime_protocol, :device_id, :device_name,
			:authentication_method, :authentication_provider_id, :external_identity_id,
			:authentication_strength, :authenticated_at, :reauthenticated_at, :mfa_completed_at,
			:last_activity_at, :idle_expires_at, :expires_at, :revoked_at, :revocation_reason
		)`, &row); err != nil {
		return fmt.Errorf("save session: %w", translateError("session", session.ID.String(), err))
	}
	return nil
}

// Get returns the unarchived session with id, revoked or expired or not, or a
// not-found error.
func (s SQLSessionStore) Get(ctx context.Context, id model.SessionID) (*model.Session, error) {

	query := s.sessionsQuery.Where(sq.Eq{
		"sessions.id":          id,
		"sessions.archived_at": nil,
	})
	row, readErr := getOneBuilder[sessionRow](ctx, s.GetMaster(), "session", id.String(), query)
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// ListByUser returns one page of the unarchived sessions of the query's user,
// newest first.
func (s SQLSessionStore) ListByUser(ctx context.Context, page *store.SessionPageQuery) ([]*model.Session, error) {
	if page == nil ||
		!page.UserID.IsValid() ||
		page.Limit < 1 ||
		page.Limit > store.MaximumSessionPageSize ||
		page.BeforeCreatedAt.IsZero() != page.BeforeID.IsZero() ||
		(!page.BeforeID.IsZero() && !page.BeforeID.IsValid()) {
		return nil, store.NewErrInvalidInput("session", "page", nil)
	}

	query := s.sessionsQuery.Where(sq.Eq{
		"sessions.user_id":     page.UserID,
		"sessions.archived_at": nil,
	})
	if !page.ActiveAt.IsZero() {
		at := model.TimeUTC(page.ActiveAt)
		query = query.Where(sq.Eq{"sessions.revoked_at": nil}).
			Where(sq.Gt{"sessions.idle_expires_at": at}).
			Where(sq.Gt{"sessions.expires_at": at})
	}

	if !page.BeforeID.IsZero() {
		before := model.TimeUTC(page.BeforeCreatedAt)
		query = query.Where(sq.Or{
			sq.Lt{"sessions.created_at": before},
			sq.And{sq.Eq{"sessions.created_at": before}, sq.Gt{"sessions.id": page.BeforeID}},
		})
	}

	query = query.OrderBy("sessions.created_at DESC", "sessions.id").Limit(uint64(page.Limit))
	rows, readErr := listBuilder[sessionRow](ctx, s.GetMaster(), "session", "", query)
	if readErr != nil {
		return nil, fmt.Errorf("list sessions by user: %w", readErr)
	}

	sessions := make([]*model.Session, 0, len(rows))
	for _, row := range rows {
		session, err := row.model()
		if err != nil {
			return nil, err
		}

		sessions = append(sessions, session)
	}

	return sessions, nil
}

// ListActiveByUser returns the user's unrevoked sessions that are neither
// idle-expired nor expired at now, most recently active first.
func (s SQLSessionStore) ListActiveByUser(ctx context.Context, userID model.UserID, now time.Time) ([]*model.Session, error) {
	at := model.TimeUTC(now)
	query := s.sessionsQuery.
		Where(sq.Eq{
			"sessions.user_id":     userID,
			"sessions.archived_at": nil,
			"sessions.revoked_at":  nil,
		}).
		Where(sq.Gt{"sessions.idle_expires_at": at}).
		Where(sq.Gt{"sessions.expires_at": at}).
		OrderBy(
			"sessions.last_activity_at DESC",
			"sessions.created_at DESC",
			"sessions.id",
		)
	rows, readErr := listBuilder[sessionRow](ctx, s.GetMaster(), "session", "", query)
	if readErr != nil {
		return nil, fmt.Errorf("list active sessions by user: %w", readErr)
	}
	sessions := make([]*model.Session, 0, len(rows))
	for _, row := range rows {
		session, err := row.model()
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, nil
}

// UpdateActivity records activity on a live session and moves its idle expiry
// to idleExpiresAt, capped at the absolute expiry. The same statement advances
// the session's user's last activity, never backwards; the user's sign-in time
// is untouched. An absent, revoked, or already expired session yields a
// not-found error.
func (s SQLSessionStore) UpdateActivity(ctx context.Context, input *store.SessionActivityUpdate) error {
	id := input.ID
	activityAt := model.TimeUTC(input.LastActivityAt)
	idleAt := model.TimeUTC(input.IdleExpiresAt)
	touched, err := runSQLTransaction(ctx, s.GetMaster().Begin, "update session activity", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (int, error) {
		// Lock the User before the Session so a candidate proof can wait
		// for activity without holding a lock activity still needs.
		if _, err := tx.Exec(ctx, `SELECT u.id FROM users u
			JOIN sessions se ON se.user_id = u.id
			WHERE se.id = ?
			FOR NO KEY UPDATE OF u`, id); err != nil {
			return 0, fmt.Errorf("lock session activity User: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM sessions WHERE id = ? FOR NO KEY UPDATE`, id); err != nil {
			return 0, fmt.Errorf("lock session activity Session: %w", err)
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return 0, err
		}
		var touched int
		err = tx.Get(
			ctx,
			&touched,
			`
			WITH touched AS (
				UPDATE sessions
				   SET updated_at = GREATEST(updated_at, ?),
				       last_activity_at = ?,
				       idle_expires_at = LEAST(?, expires_at)
				 WHERE id = ?
				   AND archived_at IS NULL
				   AND revoked_at IS NULL
				   AND idle_expires_at > GREATEST(?::timestamptz, ?::timestamptz)
				   AND expires_at > GREATEST(?::timestamptz, ?::timestamptz)
				RETURNING user_id
			), advanced AS (
				UPDATE users
				   SET last_activity_at = GREATEST(last_activity_at, created_at, ?)
				 WHERE id IN (SELECT user_id FROM touched) AND archived_at IS NULL
			)
			SELECT count(*) FROM touched`,
			activityAt,
			activityAt,
			idleAt,
			id,
			at,
			activityAt,
			at,
			activityAt,
			activityAt,
		)
		return touched, err
	})
	if err != nil {
		return fmt.Errorf("update session activity: %w", err)
	}
	if touched != 1 {
		return store.NewErrNotFound("session", id.String())
	}

	return nil
}

// Withdraw revokes one session of the user for a system withdrawal reason and
// returns the attempts it suspended for notification.
func (s SQLSessionStore) Withdraw(ctx context.Context, input *store.SessionWithdrawal) (*store.SessionWithdrawalResult, error) {
	id := input.ID
	userID := input.UserID
	revokedAt := input.RevokedAt
	reason := input.Reason
	if !reason.IsSystemWithdrawal() {
		return nil, store.NewErrInvalidInput("session", "revocation_reason", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "session revocation", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (*store.SessionWithdrawalResult, error) {
		if err := lockUserSessions(ctx, tx, userID.String()); err != nil {
			return nil, err
		}
		fenced, err := revokeOneUserSessionAt(ctx, tx, id.String(), userID.String(), model.TimeUTC(revokedAt), reason)
		if err != nil {
			return nil, err
		}
		return &store.SessionWithdrawalResult{FencedAttempts: fenced}, nil
	})
}

// EnforceExpiry checks the locked Session against the database clock and
// revokes it when either deadline has passed.
func (s SQLSessionStore) EnforceExpiry(
	ctx context.Context,
	input *store.SessionExpiryEnforcement,
) (*store.SessionExpiryEnforcementResult, error) {
	id := input.ID
	userID := input.UserID
	at := input.At
	at = model.TimeUTC(at)
	if !id.IsValid() || !userID.IsValid() || !at.After(time.Unix(0, 0)) {
		return nil, store.NewErrInvalidInput("session", "expiry", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "session expiry enforcement", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.SessionExpiryEnforcementResult, error) {
		if err := lockUserSessions(ctx, tx, userID.String()); err != nil {
			return nil, err
		}

		var row sessionRow
		if err := tx.Get(ctx, &row, `
			SELECT id, created_at, updated_at, archived_at, user_id, authentication_generation,
				mfa_recovery_required, mfa_enrollment_required, client_type, desktop_registration_id,
				dpop_key_thumbprint, desktop_release, desktop_build_id, desktop_platform,
				desktop_architecture, desktop_realtime_protocol, device_id, device_name,
				authentication_method, authentication_provider_id, external_identity_id,
				authentication_strength, authenticated_at, reauthenticated_at, mfa_completed_at,
				last_activity_at, idle_expires_at, expires_at, revoked_at, revocation_reason
			FROM sessions
			WHERE id = ?
				AND user_id = ?
				AND archived_at IS NULL
				AND revoked_at IS NULL
			FOR UPDATE`, id, userID); err != nil {
			return nil, translateError("session", id.String(), err)
		}

		session, err := row.model()
		if err != nil {
			return nil, err
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if !session.IsExpiredAt(at) {
			return &store.SessionExpiryEnforcementResult{Session: session}, nil
		}

		fenced, err := revokeOneUserSessionAt(
			ctx, tx, id.String(), userID.String(), at, model.SessionRevocationExpired,
		)
		if err != nil {
			return nil, err
		}
		if session.UpdatedAt.Before(at) {
			session.UpdatedAt = at
		}

		// Revocation SQL clamps PostgreSQL time to the node-clock creation.
		session.RevokedAt = model.OptionalTimeFrom(latestTime(session.CreatedAt, at))
		session.RevocationReason = model.SessionRevocationExpired
		return &store.SessionExpiryEnforcementResult{
			Session:        session,
			FencedAttempts: fenced,
			Expired:        true,
		}, nil
	})
}

// Revoke revokes the user's session in an audited transaction and returns it.
// Revocation by someone other than the user also enqueues the security notice
// mail; logging out of an already-revoked session is an audited no-op with an
// empty result.
func (s SQLSessionStore) Revoke(
	ctx context.Context,
	input *store.SessionRevocation,
) (*store.SessionRevocationResult, error) {
	if input == nil ||
		!input.SessionID.IsValid() ||
		!input.UserID.IsValid() ||
		input.RevokedAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("session", "revocation", nil)
	}

	reason, err := input.ValidatedReason()
	if err != nil {
		return nil, err
	}

	selfRevocation := reason == model.SessionRevocationUserSession || reason == model.SessionRevocationUserLogout
	payloadKeyID := ""
	if selfRevocation {
		if input.Occurrence != nil || input.Delivery != nil || input.DeliveryJob != nil {
			return nil, store.NewErrInvalidInput("session", "self_revocation_notice", nil)
		}
	} else {
		var err error
		payloadKeyID, err = validateSecurityNoticeMail(
			input.UserID,
			input.Occurrence,
			input.Delivery,
			input.DeliveryJob,
			model.MailTemplateIdentitySessionsRevokedByAdmin,
			input.RevokedAt,
		)
		if err != nil {
			return nil, err
		}
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "audited session revocation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.SessionRevocationResult, error) {
		if payloadKeyID != "" {
			if err := requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
				return nil, err
			}
		}

		if err := lockUserSessions(ctx, tx, input.UserID.String()); err != nil {
			return nil, err
		}

		var row sessionRow
		if err := tx.Get(
			ctx,
			&row,
			`
			SELECT id, created_at, updated_at, archived_at, user_id, authentication_generation,
				mfa_recovery_required, mfa_enrollment_required, client_type, desktop_registration_id,
				dpop_key_thumbprint, desktop_release, desktop_build_id, desktop_platform,
				desktop_architecture, desktop_realtime_protocol, device_id, device_name,
				authentication_method, authentication_provider_id, external_identity_id,
				authentication_strength, authenticated_at, reauthenticated_at, mfa_completed_at,
				last_activity_at, idle_expires_at, expires_at, revoked_at, revocation_reason
			FROM sessions
			WHERE id = ?
				AND user_id = ?
				AND archived_at IS NULL
				AND revoked_at IS NULL
			FOR UPDATE`,
			input.SessionID,
			input.UserID,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) && reason == model.SessionRevocationUserLogout {
				encoded, encodeErr := model.EncodeAuditData(map[string]any{
					"user_id":    input.UserID,
					"session_id": input.SessionID,
					"no_op":      true,
				})
				if encodeErr != nil {
					return nil, encodeErr
				}

				if _, auditErr := completeAuditEvent(
					ctx,
					tx,
					input.AuditEventID,
					model.AuditStatusSuccess,
					"",
					encoded,
					input.AuditAt,
				); auditErr != nil {
					return nil, fmt.Errorf("complete logout no-op audit: %w", auditErr)
				}

				return &store.SessionRevocationResult{}, nil
			}

			return nil, translateError("session", input.SessionID.String(), err)
		}

		fenced, err := revokeOneUserSessionAt(
			ctx, tx, input.SessionID.String(), input.UserID.String(), model.TimeUTC(input.RevokedAt), reason,
		)
		if err != nil {
			return nil, err
		}

		session, err := row.model()
		if err != nil {
			return nil, err
		}

		revokedAt := model.TimeUTC(input.RevokedAt)
		if session.UpdatedAt.Before(revokedAt) {
			session.UpdatedAt = revokedAt
		}

		// Revocation SQL clamps the instant to the session's creation.
		session.RevokedAt = model.OptionalTimeFrom(latestTime(session.CreatedAt, revokedAt))
		session.RevocationReason = reason
		if err = insertSessionsEndedEvents(ctx, tx, input.UserID, reason, revokedAt, input.ActorSessionID, session.ID); err != nil {
			return nil, err
		}
		if !selfRevocation {
			if err := insertSecurityNoticeMail(ctx, tx, input.Occurrence, input.Delivery, input.DeliveryJob, payloadKeyID); err != nil {
				return nil, err
			}
		}

		encoded, appErr := model.EncodeAuditData(session.Auditable())
		if appErr != nil {
			return nil, appErr
		}

		if _, err := completeAuditEvent(
			ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt,
		); err != nil {
			return nil, fmt.Errorf("complete session revocation audit: %w", err)
		}

		return &store.SessionRevocationResult{Session: session, FencedAttempts: fenced}, nil
	})
}

// RevokeAllForUser revokes every session of the user, enqueues the
// administrative notice mail when sessions were revoked, and completes the
// audit; under input.Command it is an idempotent mutation.
func (s SQLSessionStore) RevokeAllForUser(
	ctx context.Context,
	input *store.UserSessionsRevocation,
) (*store.UserSessionsRevocationResult, error) {
	plan, err := planUserSessionsRevocation(input)
	if err != nil {
		return nil, err
	}
	execute := func(ctx context.Context, tx *sqlxTxWrapper) (*userSessionsMutationResult, error) {
		return revokeUserSessions(ctx, tx, input, plan)
	}
	if input.Command == nil {
		result, err := runSQLTransaction(ctx, s.GetMaster().Begin, "audited user session revocation", execute)
		if err != nil {
			return nil, err
		}
		input.NoOp = result.NoOp
		return result.Value, nil
	}
	return s.revokeAllForUserIdempotently(ctx, input, execute)
}

// userSessionsRevocationPlan carries what RevokeAllForUser derives from its input before the transaction.
type userSessionsRevocationPlan struct {
	reason         model.SessionRevocationReason
	mailUnprepared bool
	selfRevocation bool
	payloadKeyID   string
}

func planUserSessionsRevocation(input *store.UserSessionsRevocation) (userSessionsRevocationPlan, error) {
	if input == nil ||
		!input.UserID.IsValid() ||
		input.RevokedAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return userSessionsRevocationPlan{}, store.NewErrInvalidInput("session", "user_revocation", nil)
	}

	reason, err := input.ValidatedReason()
	if err != nil {
		return userSessionsRevocationPlan{}, err
	}
	plan := userSessionsRevocationPlan{reason: reason}

	plan.mailUnprepared = input.Occurrence == nil && input.Delivery == nil && input.DeliveryJob == nil
	plan.selfRevocation = plan.reason == model.SessionRevocationUserAllSessions ||
		plan.reason == model.SessionRevocationUserOtherSessions
	if (plan.reason == model.SessionRevocationUserOtherSessions) != (input.KeepSessionID != "") ||
		(input.KeepSessionID != "" && !input.KeepSessionID.IsValid()) {
		return userSessionsRevocationPlan{}, store.NewErrInvalidInput("session", "keep_session_id", nil)
	}

	if plan.selfRevocation && (!plan.mailUnprepared || input.Command != nil) {
		return userSessionsRevocationPlan{}, store.NewErrInvalidInput("session", "self_revocation_notice", nil)
	}
	if !plan.selfRevocation && plan.mailUnprepared && input.Command == nil {
		return userSessionsRevocationPlan{}, store.NewErrInvalidInput("session", "user_revocation_notice", nil)
	}

	if !plan.mailUnprepared {
		var err error
		plan.payloadKeyID, err = validateSecurityNoticeMail(
			input.UserID,
			input.Occurrence,
			input.Delivery,
			input.DeliveryJob,
			model.MailTemplateIdentitySessionsRevokedByAdmin,
			input.RevokedAt,
		)
		if err != nil {
			return userSessionsRevocationPlan{}, err
		}
	}

	return plan, nil
}

func revokeUserSessions(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.UserSessionsRevocation,
	plan userSessionsRevocationPlan,
) (*userSessionsMutationResult, error) {
	if plan.payloadKeyID != "" {
		if err := requireMailPayloadPrimary(ctx, tx, plan.payloadKeyID); err != nil {
			return nil, err
		}
	}

	if err := lockUserSessions(ctx, tx, input.UserID.String()); err != nil {
		return nil, err
	}

	if input.KeepSessionID != "" {
		if err := requireLiveUserSession(ctx, tx, input.UserID, input.KeepSessionID, input.RevokedAt); err != nil {
			return nil, err
		}
	}

	rows, fenced, err := revokeUserSessionsExceptAt(
		ctx, tx, input.UserID.String(), input.KeepSessionID, input.RevokedAt, plan.reason,
	)
	if err != nil {
		return nil, err
	}

	sessions, err := revokedSessionModels(rows, input.RevokedAt, plan.reason)
	if err != nil {
		return nil, err
	}

	ended := make([]model.SessionID, 0, len(sessions))
	for _, session := range sessions {
		ended = append(ended, session.ID)
	}
	if err = insertSessionsEndedEvents(ctx, tx, input.UserID, plan.reason, input.RevokedAt, input.KeepSessionID, ended...); err != nil {
		return nil, err
	}

	if !plan.selfRevocation && len(sessions) > 0 {
		if plan.mailUnprepared {
			return nil, store.NewErrInvalidInput("session", "user_revocation_notice", nil)
		}
		if err := insertSecurityNoticeMail(ctx, tx, input.Occurrence, input.Delivery, input.DeliveryJob, plan.payloadKeyID); err != nil {
			return nil, err
		}
	}

	result := map[string]any{
		"user_id":               input.UserID,
		"revoked_session_count": len(sessions),
	}
	if input.KeepSessionID != "" {
		result["kept_session_id"] = input.KeepSessionID
	}

	encoded, appErr := model.EncodeAuditData(result)
	if appErr != nil {
		return nil, appErr
	}

	if _, err := completeAuditEvent(
		ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt,
	); err != nil {
		return nil, fmt.Errorf("complete user session revocation audit: %w", err)
	}

	return &userSessionsMutationResult{
		Value: &store.UserSessionsRevocationResult{Sessions: sessions, FencedAttempts: fenced},
		NoOp:  len(sessions) == 0,
	}, nil
}

func (s SQLSessionStore) revokeAllForUserIdempotently(
	ctx context.Context,
	input *store.UserSessionsRevocation,
	execute func(context.Context, *sqlxTxWrapper) (*userSessionsMutationResult, error),
) (*store.UserSessionsRevocationResult, error) {
	result, err := runIdempotentMutation(
		ctx,
		s.SQLStore,
		"idempotent user session revocation",
		idempotentMutation[*userSessionsMutationResult]{
			command:      input.Command,
			auditEventID: input.AuditEventID,
			execute:      execute,
			encode: func(value *userSessionsMutationResult) ([]byte, error) {
				return encodeOutcome(userSessionsCommandOutcome{UserID: input.UserID.String(), NoOp: value.NoOp})
			},
			decode: func(data []byte) (*userSessionsMutationResult, error) {
				var outcome userSessionsCommandOutcome
				if decodeErr := decodeOutcome(data, &outcome); decodeErr != nil {
					return nil, decodeErr
				}
				if !model.UserID(outcome.UserID).IsValid() {
					return nil, invalidPersistedState("command_outcome", "user_id", nil)
				}

				return &userSessionsMutationResult{
					Value:  &store.UserSessionsRevocationResult{Sessions: []*model.Session{}},
					NoOp:   outcome.NoOp,
					UserID: outcome.UserID,
				}, nil
			},
			onboardingOutcome: func(value *userSessionsMutationResult) (onboardingImportCommandResult, error) {
				return administrativeOnboardingOutcome(input.UserID.String(), value.NoOp)
			},
			completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, value *userSessionsMutationResult, original string) error {
				return completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt,
					administrativeReplayAudit("user_id", value.UserID, value.NoOp, original),
				)
			},
		},
	)
	if err != nil {
		return nil, err
	}

	input.Replayed, input.NoOp = result.Replayed, result.Value.NoOp
	return result.Value.Value, nil
}

type userSessionsMutationResult struct {
	Value  *store.UserSessionsRevocationResult
	UserID string
	NoOp   bool
}

type userSessionsCommandOutcome struct {
	UserID string `json:"user_id"`
	NoOp   bool   `json:"no_op,omitempty"`
}

func (userSessionsCommandOutcome) outcomeDocument() {}

func revokeOneUserSessionAt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	id string,
	userID string,
	at time.Time,
	reason model.SessionRevocationReason,
) ([]model.SessionFencedAttempt, error) {
	at = model.TimeUTC(at)
	var matchedSessionID string
	if err := tx.Get(
		ctx,
		&matchedSessionID,
		`
		SELECT id
		  FROM sessions
		 WHERE id = ? AND user_id = ? AND archived_at IS NULL AND revoked_at IS NULL
		 FOR UPDATE`,
		id,
		userID,
	); err != nil {
		return nil, translateError("session", id, err)
	}

	revoked, fenced, err := revokeSessionsFencingAttempts(ctx, tx, reason, at, "id = ? AND user_id = ? AND archived_at IS NULL", id, userID)
	if err != nil {
		return nil, err
	}
	if len(revoked) != 1 {
		return nil, store.NewErrNotFound("session", id)
	}

	if _, err := tx.Exec(
		ctx,
		`
		UPDATE session_credentials
		   SET updated_at = GREATEST(updated_at, ?), revoked_at = GREATEST(created_at, ?)
		 WHERE session_id = ? AND archived_at IS NULL AND revoked_at IS NULL`,
		at,
		at,
		id,
	); err != nil {
		return nil, fmt.Errorf("revoke session credentials: %w", err)
	}

	return fenced, nil
}

func revokeAllUserSessions(
	ctx context.Context,
	executor *sqlxTxWrapper,
	userID string,
	revokedAt time.Time,
	reason model.SessionRevocationReason,
) ([]sessionRow, []model.SessionFencedAttempt, error) {
	return revokeAllUserSessionsAt(ctx, executor, userID, model.TimeUTC(revokedAt), reason)
}

func revokeAllUserSessionsAt(
	ctx context.Context,
	executor *sqlxTxWrapper,
	userID string,
	at time.Time,
	reason model.SessionRevocationReason,
) ([]sessionRow, []model.SessionFencedAttempt, error) {
	return revokeUserSessionsExceptAt(ctx, executor, userID, "", at, reason)
}

// revokeUserSessionsExceptAt revokes every live session of the user except
// keep (none when keep is empty) and their live credentials at at.
func revokeUserSessionsExceptAt(
	ctx context.Context,
	executor *sqlxTxWrapper,
	userID string,
	keep model.SessionID,
	at time.Time,
	reason model.SessionRevocationReason,
) ([]sessionRow, []model.SessionFencedAttempt, error) {
	at = model.TimeUTC(at)
	kept := keep.String()
	rows := []sessionRow{}
	if err := executor.Select(
		ctx,
		&rows,
		`
		SELECT id, created_at, updated_at, archived_at, user_id, authentication_generation,
			mfa_recovery_required, mfa_enrollment_required, client_type, desktop_registration_id,
			dpop_key_thumbprint, desktop_release, desktop_build_id, desktop_platform, desktop_architecture,
			desktop_realtime_protocol, device_id, device_name, authentication_method,
			authentication_provider_id, external_identity_id, authentication_strength, authenticated_at,
			reauthenticated_at, mfa_completed_at, last_activity_at, idle_expires_at, expires_at, revoked_at,
			revocation_reason
		FROM sessions
		WHERE user_id = ?
			AND archived_at IS NULL
			AND revoked_at IS NULL
			AND (? = '' OR id <> ?)
		ORDER BY id FOR UPDATE`,
		userID,
		kept,
		kept,
	); err != nil {
		return nil, nil, fmt.Errorf("select user sessions: %w", err)
	}

	if _, err := executor.Exec(
		ctx,
		`
		UPDATE session_credentials credential
		   SET updated_at = GREATEST(credential.updated_at, ?), revoked_at = GREATEST(credential.created_at, ?)
		  FROM sessions session
		 WHERE session.id = credential.session_id
		   AND session.user_id = ?
		   AND session.archived_at IS NULL
		   AND session.revoked_at IS NULL
		   AND credential.archived_at IS NULL
		   AND credential.revoked_at IS NULL
		   AND (? = '' OR session.id <> ?)`,
		at,
		at,
		userID,
		kept,
		kept,
	); err != nil {
		return nil, nil, fmt.Errorf("revoke user session credentials: %w", err)
	}

	_, fenced, err := revokeSessionsFencingAttempts(ctx, executor, reason, at,
		"user_id = ? AND archived_at IS NULL AND (? = '' OR id <> ?)", userID, kept, kept)
	if err != nil {
		return nil, nil, err
	}
	return rows, fenced, nil
}

func revokedSessionModels(
	rows []sessionRow,
	revokedAt time.Time,
	reason model.SessionRevocationReason,
) ([]*model.Session, error) {
	return revokedSessionModelsAt(rows, model.TimeUTC(revokedAt), reason)
}

func revokedSessionModelsAt(
	rows []sessionRow,
	at time.Time,
	reason model.SessionRevocationReason,
) ([]*model.Session, error) {
	sessions := make([]*model.Session, 0, len(rows))
	at = model.TimeUTC(at)
	for _, row := range rows {
		session, err := row.model()
		if err != nil {
			return nil, err
		}
		if session.UpdatedAt.Before(at) {
			session.UpdatedAt = at
		}
		// Revocation SQL clamps PostgreSQL time to the node-clock creation.
		session.RevokedAt = model.OptionalTimeFrom(latestTime(session.CreatedAt, at))
		session.RevocationReason = reason
		sessions = append(sessions, session)
	}
	return sessions, nil
}

// requireLiveUserSession confirms under the per-user session lock that id is
// an unrevoked, unexpired session of the user at the UTC instant at.
func requireLiveUserSession(ctx context.Context, executor sqlxExecutor, userID model.UserID, id model.SessionID, at time.Time) error {
	at = model.TimeUTC(at)
	var matched string
	if err := executor.Get(
		ctx,
		&matched,
		`
		SELECT id
		  FROM sessions
		 WHERE id = ? AND user_id = ? AND archived_at IS NULL AND revoked_at IS NULL
		   AND idle_expires_at > ? AND expires_at > ?`,
		id.String(),
		userID.String(),
		at,
		at,
	); err != nil {
		return translateError("session", id.String(), err)
	}
	return nil
}

// lockUserSessions takes the per-user lock that every session issuer and
// attempt activation share. Any path that can create a session must take it
// and recheck for an active attempt inside the same transaction, or a session
// could be issued after the attempt started.
func lockUserSessions(
	ctx context.Context,
	executor sqlxExecutor,
	userID string,
) error {
	lockKey := advisoryLockKey("session-user", userID)
	if err := lockAdvisory(ctx, executor, lockKey); err != nil {
		return fmt.Errorf("lock user sessions: %w", err)
	}
	return nil
}

func newSessionRow(session *model.Session) sessionRow {
	return sessionRow{
		ID:                       session.ID.String(),
		CreatedAt:                UTCTime(session.CreatedAt),
		UpdatedAt:                UTCTime(session.UpdatedAt),
		ArchivedAt:               NullTimeFromOptional(session.ArchivedAt),
		UserID:                   session.UserID.String(),
		AuthenticationGeneration: session.AuthenticationGeneration,
		MFARecoveryRequired:      session.MFARecoveryRequired,
		MFAEnrollmentRequired:    session.MFAEnrollmentRequired,
		ClientType:               string(session.ClientType),
		DesktopRegistrationID:    sql.NullString{String: session.DesktopRegistrationID.String(), Valid: !session.DesktopRegistrationID.IsZero()},
		DPoPKeyThumbprint:        sql.NullString{String: session.DPoPKeyThumbprint, Valid: session.DPoPKeyThumbprint != ""},
		DesktopRelease:           sql.NullString{String: session.DesktopRelease, Valid: session.DesktopRelease != ""},
		DesktopBuildID:           sql.NullString{String: session.DesktopBuildID, Valid: session.DesktopBuildID != ""},
		DesktopPlatform:          sql.NullString{String: string(session.DesktopPlatform), Valid: session.DesktopPlatform != ""},
		DesktopArchitecture:      sql.NullString{String: string(session.DesktopArchitecture), Valid: session.DesktopArchitecture != ""},
		DesktopRealtimeProtocol:  sql.NullInt64{Int64: int64(session.DesktopRealtimeProtocol), Valid: session.DesktopRealtimeProtocol > 0},
		DeviceID:                 session.DeviceID,
		DeviceName:               session.DeviceName,
		AuthenticationMethod:     session.AuthenticationMethod,
		AuthenticationProviderID: session.AuthenticationProviderID,
		ExternalIdentityID:       sql.NullString{String: session.ExternalIdentityID.String(), Valid: !session.ExternalIdentityID.IsZero()},
		AuthenticationStrength:   string(session.AuthenticationStrength),
		AuthenticatedAt:          NullTimeFromTime(session.AuthenticatedAt),
		ReauthenticatedAt:        NullTimeFromOptional(session.ReauthenticatedAt),
		MFACompletedAt:           NullTimeFromOptional(session.MFACompletedAt),
		LastActivityAt:           UTCTime(session.LastActivityAt),
		IdleExpiresAt:            UTCTime(session.IdleExpiresAt),
		ExpiresAt:                UTCTime(session.ExpiresAt),
		RevokedAt:                NullTimeFromOptional(session.RevokedAt),
		RevocationReason:         string(session.RevocationReason),
	}
}

func (row sessionRow) model() (*model.Session, error) {
	id, err := parsePersistedID("session", "id", row.ID, model.ParseSessionID)
	if err != nil {
		return nil, err
	}

	userID, err := parsePersistedID("session", "user_id", row.UserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	session := &model.Session{
		ID:                       id,
		CreatedAt:                row.CreatedAt.UTC(),
		UpdatedAt:                row.UpdatedAt.UTC(),
		ArchivedAt:               OptionalTimeFromNullTime(row.ArchivedAt),
		UserID:                   userID,
		AuthenticationGeneration: row.AuthenticationGeneration,
		MFARecoveryRequired:      row.MFARecoveryRequired,
		MFAEnrollmentRequired:    row.MFAEnrollmentRequired,
		ClientType:               model.SessionClientType(row.ClientType),
		DPoPKeyThumbprint:        row.DPoPKeyThumbprint.String,
		DesktopRelease:           row.DesktopRelease.String,
		DesktopBuildID:           row.DesktopBuildID.String,
		DesktopPlatform:          model.DesktopPlatform(row.DesktopPlatform.String),
		DesktopArchitecture:      model.DesktopArchitecture(row.DesktopArchitecture.String),
		DesktopRealtimeProtocol:  int(row.DesktopRealtimeProtocol.Int64),
		DeviceID:                 row.DeviceID,
		DeviceName:               row.DeviceName,
		AuthenticationMethod:     row.AuthenticationMethod,
		AuthenticationProviderID: row.AuthenticationProviderID,
		AuthenticationStrength:   model.AuthenticationStrength(row.AuthenticationStrength),
		AuthenticatedAt:          TimeFromNullTime(row.AuthenticatedAt),
		ReauthenticatedAt:        OptionalTimeFromNullTime(row.ReauthenticatedAt),
		MFACompletedAt:           OptionalTimeFromNullTime(row.MFACompletedAt),
		LastActivityAt:           row.LastActivityAt.UTC(),
		IdleExpiresAt:            row.IdleExpiresAt.UTC(),
		ExpiresAt:                row.ExpiresAt.UTC(),
		RevokedAt:                OptionalTimeFromNullTime(row.RevokedAt),
		RevocationReason:         model.SessionRevocationReason(row.RevocationReason),
	}
	if row.DesktopRegistrationID.Valid {
		session.DesktopRegistrationID, err = model.ParseDesktopRegistrationID(row.DesktopRegistrationID.String)
		if err != nil {
			return nil, store.NewErrInvalidInput("session", "desktop_registration_id", row.DesktopRegistrationID.String)
		}
	}

	if row.ExternalIdentityID.Valid {
		session.ExternalIdentityID, err = model.ParseExternalIdentityID(row.ExternalIdentityID.String)
		if err != nil {
			return nil, store.NewErrInvalidInput("session", "external_identity_id", row.ExternalIdentityID.String)
		}
	}

	if err := validatePersistedModel("session", session); err != nil {
		return nil, err
	}

	return session, nil
}

var _ store.SessionStore = (*SQLSessionStore)(nil)

// insertSessionsEndedEvents records what a revocation tells the account's
// owner; model.SessionsEndedEvents decides which revocations those are.
func insertSessionsEndedEvents(
	ctx context.Context,
	tx *sqlxTxWrapper,
	userID model.UserID,
	reason model.SessionRevocationReason,
	at time.Time,
	actor model.SessionID,
	sessions ...model.SessionID,
) error {
	for _, ended := range model.SessionsEndedEvents(userID, reason, actor, sessions) {
		if err := insertDomainEventAt(ctx, tx, model.DomainEventTopicSessionsEnded, at, ended); err != nil {
			return err
		}
	}
	return nil
}
