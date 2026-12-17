// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/session_store.go.
// Proctor stores only SHA-256 token hashes and adds refresh-family lineage,
// row locking, atomic rotation, and replay-triggered session revocation.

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

// SQLSessionCredentialStore implements store.SessionCredentialStore on
// session_credentials, locking the presented credential row while a refresh
// credential rotates, so a replayed refresh token is seen as used.
type SQLSessionCredentialStore struct {
	*SQLStore
	credentialsQuery sq.SelectBuilder
}

type sessionCredentialRow struct {
	ID           string         `db:"id"`
	CreatedAt    time.Time      `db:"created_at"`
	UpdatedAt    time.Time      `db:"updated_at"`
	ArchivedAt   sql.NullTime   `db:"archived_at"`
	SessionID    string         `db:"session_id"`
	Kind         string         `db:"kind"`
	TokenHash    string         `db:"token_hash"`
	FamilyID     sql.NullString `db:"family_id"`
	ParentID     sql.NullString `db:"parent_id"`
	ReplacedByID sql.NullString `db:"replaced_by_id"`
	ExpiresAt    time.Time      `db:"expires_at"`
	UsedAt       sql.NullTime   `db:"used_at"`
	RevokedAt    sql.NullTime   `db:"revoked_at"`
}

func sessionCredentialSliceColumns() []string {
	return []string{
		"session_credentials.id",
		"session_credentials.created_at",
		"session_credentials.updated_at",
		"session_credentials.archived_at",
		"session_credentials.session_id",
		"session_credentials.kind",
		"session_credentials.token_hash",
		"session_credentials.family_id",
		"session_credentials.parent_id",
		"session_credentials.replaced_by_id",
		"session_credentials.expires_at",
		"session_credentials.used_at",
		"session_credentials.revoked_at",
	}
}

func newSQLSessionCredentialStore(sqlStore *SQLStore) store.SessionCredentialStore {
	s := &SQLSessionCredentialStore{SQLStore: sqlStore}
	s.credentialsQuery = s.getQueryBuilder().
		Select(sessionCredentialSliceColumns()...).
		From("session_credentials")
	return s
}

func insertSessionCredential(
	ctx context.Context,
	executor sqlxExecutor,
	credential *model.SessionCredential,
) error {
	row := newSessionCredentialRow(credential)
	if _, err := executor.NamedExec(ctx, `
		INSERT INTO session_credentials (
			id, created_at, updated_at, archived_at, session_id, kind,
			token_hash, family_id, parent_id, replaced_by_id, expires_at,
			used_at, revoked_at
		)
		VALUES (
			:id, :created_at, :updated_at, :archived_at, :session_id, :kind,
			:token_hash, :family_id, :parent_id, :replaced_by_id, :expires_at,
			:used_at, :revoked_at
		)`, &row); err != nil {
		return fmt.Errorf(
			"save session credential: %w",
			translateError("session_credential", credential.ID.String(), err),
		)
	}
	return nil
}

func (s SQLSessionCredentialStore) GetSessionByTokenHash(
	ctx context.Context,
	tokenHash string,
	kind model.SessionCredentialKind,
) (*model.SessionCredential, *model.Session, error) {

	query := s.credentialsQuery.Where(sq.Eq{
		"session_credentials.token_hash":  tokenHash,
		"session_credentials.kind":        string(kind),
		"session_credentials.archived_at": nil,
	})
	credentialRow, readErr := getOneBuilder[sessionCredentialRow](ctx, s.GetMaster(), "session_credential", tokenHash, query)
	if readErr != nil {
		return nil, nil, readErr
	}

	sessionQuery := s.getQueryBuilder().
		Select(sessionSliceColumns()...).
		From("sessions").
		Where(sq.Eq{
			"sessions.id":          credentialRow.SessionID,
			"sessions.archived_at": nil,
		}).Where(currentSessionRecoveryPredicate)
	lockedSessionRow, sessionErr := getOneBuilder[sessionRow](ctx, s.GetMaster(), "session", credentialRow.SessionID, sessionQuery)
	if sessionErr != nil {
		return nil, nil, sessionErr
	}
	credential, err := credentialRow.model()
	if err != nil {
		return nil, nil, err
	}
	session, err := lockedSessionRow.model()
	if err != nil {
		return nil, nil, err
	}
	return credential, session, nil
}

// RotateRefresh replaces the refresh credential named by the input token hash with the input access and refresh credentials, detecting replay of a used refresh token.
func (s SQLSessionCredentialStore) RotateRefresh(ctx context.Context, input *store.SessionRefreshRotation) (*store.SessionRotation, error) {
	access := input.Access
	refresh := input.Refresh
	if access == nil || refresh == nil || input.AccessTTL <= 0 || input.RefreshTTL <= 0 || input.IdleTTL <= 0 {
		return nil, store.NewErrInvalidInput("session_credential", "rotation", nil)
	}
	if !access.ID.IsZero() || !refresh.ID.IsZero() {
		return nil, store.NewErrInvalidInput("session_credential", "id", "must_be_empty")
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "refresh rotation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.SessionRotation, error) {
		return rotateRefreshCredential(ctx, tx, input)
	})
}

// rotateRefreshCredential restricts a single-factor web session to MFA
// enrollment when the access policy requires two-step verification, and
// refuses any other single-factor session with store.ErrMFAEnrollmentRequired.
func rotateRefreshCredential(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.SessionRefreshRotation,
) (*store.SessionRotation, error) {
	current, session, userActive, err := lockRefreshCredentialSession(ctx, tx, input.TokenHash)
	if err != nil {
		return nil, err
	}
	if err = requireSessionAuthenticationGeneration(ctx, tx, session); err != nil {
		return nil, err
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}

	retried := false
	if current.UsedAt.Valid || !current.ReplacedByID.IsZero() {
		live, retryErr := lockRetriedRefreshCredential(ctx, tx, session, current, now, input.RetryGrace)
		if retryErr != nil {
			return nil, retryErr
		}
		if live != nil {
			current, retried = live, true
		}
	}
	if current.UsedAt.Valid || !current.ReplacedByID.IsZero() {
		hashes, fenced, revokeErr := revokeReplayedSession(ctx, tx, session, now)
		if revokeErr != nil {
			return nil, revokeErr
		}

		return &store.SessionRotation{
			Session:             session,
			RevokedAccessHashes: hashes,
			FencedAttempts:      fenced,
			ReplayDetected:      true,
		}, nil
	}

	if session.RevokedAt.Valid {
		return nil, store.NewErrConflict("session_credential", "session_credentials_inactive", nil)
	}
	if !userActive {
		return revokeRotatingSession(ctx, tx, session, now, model.SessionRevocationInactiveUser)
	}
	if !now.Before(session.IdleExpiresAt) || !now.Before(session.ExpiresAt) {
		return revokeRotatingSession(ctx, tx, session, now, model.SessionRevocationExpired)
	}
	if current.IsExpiredAt(now) {
		return nil, store.NewErrConflict("session_credential", "session_credentials_inactive", nil)
	}

	restrict := input.MFARequiredByPolicy && session.AuthenticationStrength != model.AuthenticationMultiFactor
	if restrict && session.ClientType != model.SessionClientWeb {
		return nil, store.ErrMFAEnrollmentRequired
	}

	// The Store clock owns deadlines. Activity must still follow the
	// Session's recorded lifecycle when its issuing node's clock led ours.
	activityAt := transitionInstant(now, session.LastActivityAt)
	idleExpiresAt := model.TimeUTC(now.Add(input.IdleTTL))
	if !idleExpiresAt.After(activityAt) {
		return nil, store.NewErrConflict("session_credential", "session_credentials_inactive", nil)
	}

	newAccess, newRefresh, err := prepareRotatedSessionCredentials(input, current, session, now)
	if err != nil {
		return nil, err
	}

	revokedHashes, err := replaceRefreshCredential(ctx, tx, session, current, newAccess, newRefresh, now, retried)
	if err != nil {
		return nil, err
	}
	if err := touchRotatedSession(ctx, tx, session, idleExpiresAt, activityAt, restrict); err != nil {
		return nil, err
	}

	return &store.SessionRotation{
		Session:             session,
		AccessCredential:    newAccess,
		RefreshCredential:   newRefresh,
		RevokedAccessHashes: revokedHashes,
	}, nil
}

// maximumRefreshRetries bounds how many retries of one refresh are answered.
const maximumRefreshRetries = 8

// lockRetriedRefreshCredential answers a refresh token presented again within
// grace of its use, by a client that never received the reply. It follows the
// rotation from current past every credential an earlier retry superseded
// (replaced, never used) to the one still live, and returns that live
// credential for the retry to rotate. It returns nil, making the presentation
// reuse, when current was not itself used by a rotation, the grace has run,
// the session's tokens are not key-bound, or any credential on the way was
// used or revoked: the client did receive a reply and went on with it.
//
// A credential superseded by a retry is left replaced and unused, never
// revoked, so presenting it reaches reuse detection rather than an ordinary
// refusal: a client still holding it is a second copy of the session.
func lockRetriedRefreshCredential(
	ctx context.Context,
	tx *sqlxTxWrapper,
	session *model.Session,
	current *model.SessionCredential,
	now time.Time,
	grace time.Duration,
) (*model.SessionCredential, error) {
	if grace <= 0 || !current.UsedAt.Valid || current.ReplacedByID.IsZero() || current.RevokedAt.Valid ||
		!now.Before(current.UsedAt.Time.Add(grace)) || !model.IsValidDPoPKeyThumbprint(session.DPoPKeyThumbprint) {
		return nil, nil
	}

	parent := current
	for range maximumRefreshRetries {
		var row sessionCredentialRow
		err := tx.Get(ctx, &row, `SELECT id, created_at, updated_at, archived_at, session_id, kind,
				token_hash, family_id, parent_id, replaced_by_id, expires_at, used_at, revoked_at
			FROM session_credentials
			WHERE id = ? AND session_id = ? AND kind = ? AND parent_id = ? AND archived_at IS NULL
			FOR UPDATE`, parent.ReplacedByID.String(), session.ID.String(), string(model.SessionCredentialRefresh), parent.ID.String())
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("lock refresh successor: %w", err)
		}
		successor, err := row.model()
		if err != nil {
			return nil, err
		}
		if successor.UsedAt.Valid || successor.RevokedAt.Valid {
			return nil, nil
		}
		if successor.ReplacedByID.IsZero() {
			return successor, nil
		}
		parent = successor
	}
	return nil, nil
}

// lockRefreshCredentialSession takes the per-user fence, then locks the User,
// Session and refresh credential in revocation order.
func lockRefreshCredentialSession(
	ctx context.Context,
	tx *sqlxTxWrapper,
	tokenHash string,
) (*model.SessionCredential, *model.Session, bool, error) {
	var userID string
	if err := tx.Get(
		ctx,
		&userID,
		`
		SELECT session.user_id
		  FROM session_credentials credential
		  JOIN sessions session ON session.id = credential.session_id
		 WHERE credential.token_hash = ?
		   AND credential.kind = ?
		   AND credential.archived_at IS NULL
		   AND session.archived_at IS NULL`,
		tokenHash,
		string(model.SessionCredentialRefresh),
	); err != nil {
		return nil, nil, false, translateError("session_credential", tokenHash, err)
	}
	if err := lockUserSessions(ctx, tx, userID); err != nil {
		return nil, nil, false, err
	}

	var sessionID string
	if err := tx.Get(
		ctx,
		&sessionID,
		`SELECT session_id FROM session_credentials
		WHERE token_hash = ? AND kind = ? AND archived_at IS NULL`,
		tokenHash,
		string(model.SessionCredentialRefresh),
	); err != nil {
		return nil, nil, false, translateError("session_credential", tokenHash, err)
	}
	// Successful rotation updates User activity after updating the Session.
	var userActive bool
	if err := tx.Get(ctx, &userActive, `SELECT archived_at IS NULL AND disabled_at IS NULL FROM users
		WHERE id = ? FOR NO KEY UPDATE`, userID); err != nil {
		return nil, nil, false, fmt.Errorf("lock refresh User: %w", err)
	}

	var lockedSessionRow sessionRow
	if err := tx.Get(
		ctx,
		&lockedSessionRow,
		`
		SELECT id, created_at, updated_at, archived_at, user_id, authentication_generation,
			mfa_recovery_required, mfa_enrollment_required, client_type, desktop_registration_id,
			dpop_key_thumbprint, desktop_release, desktop_build_id, desktop_platform, desktop_architecture,
			desktop_realtime_protocol, device_id, device_name, authentication_method,
			authentication_provider_id, external_identity_id, authentication_strength, authenticated_at,
			reauthenticated_at, mfa_completed_at, last_activity_at, idle_expires_at, expires_at, revoked_at,
			revocation_reason
		FROM sessions
		WHERE id = ?
			AND user_id = ?
			AND archived_at IS NULL
		FOR UPDATE`,
		sessionID,
		userID,
	); err != nil {
		return nil, nil, false, translateError("session", sessionID, err)
	}

	var currentRow sessionCredentialRow
	if err := tx.Get(ctx, &currentRow, `SELECT id, created_at, updated_at, archived_at, session_id, kind,
			token_hash, family_id, parent_id, replaced_by_id, expires_at, used_at, revoked_at
		FROM session_credentials
		WHERE token_hash = ? AND kind = ? AND session_id = ? AND archived_at IS NULL
		FOR UPDATE`, tokenHash, string(model.SessionCredentialRefresh), sessionID); err != nil {
		return nil, nil, false, translateError("session_credential", tokenHash, err)
	}
	current, err := currentRow.model()
	if err != nil {
		return nil, nil, false, err
	}
	session, err := lockedSessionRow.model()
	if err != nil {
		return nil, nil, false, err
	}
	return current, session, userActive, nil
}

func revokeRotatingSession(
	ctx context.Context,
	tx *sqlxTxWrapper,
	session *model.Session,
	now time.Time,
	reason model.SessionRevocationReason,
) (*store.SessionRotation, error) {
	hashes, fenced, revokeErr := revokeOneUserSessionAt(
		ctx,
		tx,
		session.ID.String(),
		session.UserID.String(),
		now,
		reason,
	)
	if revokeErr != nil {
		return nil, revokeErr
	}
	if session.UpdatedAt.Before(now) {
		session.UpdatedAt = now
	}
	session.RevokedAt = model.OptionalTimeFrom(latestTime(session.CreatedAt, now))
	session.RevocationReason = reason
	return &store.SessionRotation{
		Session:             session,
		RevokedAccessHashes: hashes,
		FencedAttempts:      fenced,
		Expired:             reason == model.SessionRevocationExpired,
		InactiveUser:        reason == model.SessionRevocationInactiveUser,
	}, nil
}

// prepareRotatedSessionCredentials builds the replacement access and refresh credentials bounded by the session lifetime.
func prepareRotatedSessionCredentials(
	input *store.SessionRefreshRotation,
	current *model.SessionCredential,
	session *model.Session,
	now time.Time,
) (*model.SessionCredential, *model.SessionCredential, error) {
	newAccess := *input.Access
	newAccess.ExpiresAt = model.TimeUTC(now.Add(input.AccessTTL))
	newAccess.SessionID = session.ID
	newAccess.Kind = model.SessionCredentialAccess
	if newAccess.ExpiresAt.After(session.ExpiresAt) {
		newAccess.ExpiresAt = session.ExpiresAt
	}
	newAccess.PrepareCreate(model.NewSessionCredentialID(), now)
	if err := newAccess.Validate(); err != nil {
		return nil, nil, err
	}
	newRefresh := *input.Refresh
	newRefresh.ExpiresAt = model.TimeUTC(now.Add(input.RefreshTTL))
	newRefresh.SessionID = session.ID
	newRefresh.Kind = model.SessionCredentialRefresh
	newRefresh.FamilyID = current.FamilyID
	newRefresh.ParentID = current.ID
	if newRefresh.ExpiresAt.After(session.ExpiresAt) {
		newRefresh.ExpiresAt = session.ExpiresAt
	}
	newRefresh.PrepareCreate(model.NewSessionCredentialID(), now)
	if err := newRefresh.Validate(); err != nil {
		return nil, nil, err
	}
	return &newAccess, &newRefresh, nil
}

// replaceRefreshCredential revokes the session's access credentials, inserts
// the replacements and marks the current refresh credential replaced: used,
// or, when a retry supersedes a credential its client never received, left
// unused (see lockRetriedRefreshCredential).
func replaceRefreshCredential(
	ctx context.Context,
	tx *sqlxTxWrapper,
	session *model.Session,
	current, newAccess, newRefresh *model.SessionCredential,
	now time.Time,
	superseded bool,
) ([]string, error) {
	revokedHashes, err := selectActiveAccessHashes(ctx, tx, session.ID.String())
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(
		ctx,
		`
		UPDATE session_credentials
		   SET updated_at = GREATEST(updated_at, ?), revoked_at = GREATEST(created_at, ?)
		 WHERE session_id = ?
		   AND kind = ?
		   AND archived_at IS NULL
		   AND revoked_at IS NULL`,
		now,
		now,
		session.ID.String(),
		string(model.SessionCredentialAccess),
	); err != nil {
		return nil, fmt.Errorf("revoke replaced access credentials: %w", err)
	}

	if err := insertSessionCredential(ctx, tx, newAccess); err != nil {
		return nil, err
	}
	if err := insertSessionCredential(ctx, tx, newRefresh); err != nil {
		return nil, err
	}

	if _, err := tx.Exec(
		ctx,
		`
		UPDATE session_credentials
		   SET updated_at = GREATEST(updated_at, ?),
		       used_at = CASE WHEN ? THEN NULL ELSE GREATEST(created_at, ?) END,
		       replaced_by_id = ?
		 WHERE id = ? AND used_at IS NULL AND replaced_by_id IS NULL`,
		now,
		superseded,
		now,
		newRefresh.ID.String(),
		current.ID.String(),
	); err != nil {
		return nil, fmt.Errorf("mark refresh credential used: %w", err)
	}

	return revokedHashes, nil
}

// touchRotatedSession records the rotation as session activity, extends its
// idle expiry within the absolute lifetime, and, when restrict is set, limits
// the web session to MFA enrollment. A restriction is never lifted here.
func touchRotatedSession(
	ctx context.Context,
	tx *sqlxTxWrapper,
	session *model.Session,
	idleExpiresAt, now time.Time,
	restrict bool,
) error {
	idleAt := idleExpiresAt
	if idleAt.After(session.ExpiresAt) {
		idleAt = session.ExpiresAt
	}
	session.LastActivityAt = now
	session.IdleExpiresAt = idleAt
	if session.UpdatedAt.Before(now) {
		session.UpdatedAt = now
	}
	session.MFAEnrollmentRequired = session.MFAEnrollmentRequired || restrict
	if _, err := tx.Exec(
		ctx,
		`
		UPDATE sessions
		   SET updated_at = ?, last_activity_at = ?, idle_expires_at = ?, mfa_enrollment_required = ?
		 WHERE id = ? AND revoked_at IS NULL`,
		session.UpdatedAt,
		session.LastActivityAt,
		session.IdleExpiresAt,
		session.MFAEnrollmentRequired,
		session.ID.String(),
	); err != nil {
		return fmt.Errorf("update rotated session: %w", err)
	}
	return advanceUserActivity(ctx, tx, session.UserID, session.LastActivityAt)
}

// advanceUserActivity moves a user's last activity forward to at, never
// backwards. It is not a profile change, so it bumps neither updated_at nor
// the revision.
func advanceUserActivity(ctx context.Context, executor sqlxExecutor, userID model.UserID, at time.Time) error {
	if _, err := executor.Exec(
		ctx,
		`
		UPDATE users
		   SET last_activity_at = GREATEST(last_activity_at, created_at, ?)
		 WHERE id = ? AND archived_at IS NULL`,
		model.TimeUTC(at),
		userID.String(),
	); err != nil {
		return fmt.Errorf("advance user activity: %w", err)
	}
	return nil
}

func revokeReplayedSession(
	ctx context.Context,
	executor *sqlxTxWrapper,
	session *model.Session,
	now time.Time,
) ([]string, []model.SessionFencedAttempt, error) {
	hashes, err := selectActiveAccessHashes(ctx, executor, session.ID.String())
	if err != nil {
		return nil, nil, err
	}

	if _, err = executor.Exec(
		ctx,
		`
		UPDATE session_credentials
		   SET updated_at = GREATEST(updated_at, ?), revoked_at = GREATEST(created_at, ?)
		 WHERE session_id = ? AND archived_at IS NULL AND revoked_at IS NULL`,
		now,
		now,
		session.ID.String(),
	); err != nil {
		return nil, nil, fmt.Errorf("revoke replayed credential family: %w", err)
	}

	_, fenced, err := revokeSessionsFencingAttempts(ctx, executor, model.SessionRevocationRefreshReplay, now,
		"id = ? AND archived_at IS NULL", session.ID.String())
	if err != nil {
		return nil, nil, err
	}

	if session.UpdatedAt.Before(now) {
		session.UpdatedAt = now
	}

	session.RevokedAt = model.OptionalTimeFrom(latestTime(session.CreatedAt, now))
	session.RevocationReason = model.SessionRevocationRefreshReplay
	return hashes, fenced, nil
}

func selectActiveAccessHashes(
	ctx context.Context,
	executor sqlxExecutor,
	sessionID string,
) ([]string, error) {
	hashes := []string{}
	if err := executor.Select(
		ctx,
		&hashes,
		`
		SELECT token_hash
		  FROM session_credentials
		 WHERE session_id = ?
		   AND kind = ?
		   AND archived_at IS NULL
		   AND revoked_at IS NULL
		 FOR UPDATE`,
		sessionID,
		string(model.SessionCredentialAccess),
	); err != nil {
		return nil, fmt.Errorf("select access credential hashes: %w", err)
	}
	return hashes, nil
}

func newSessionCredentialRow(credential *model.SessionCredential) sessionCredentialRow {
	return sessionCredentialRow{
		ID:           credential.ID.String(),
		CreatedAt:    UTCTime(credential.CreatedAt),
		UpdatedAt:    UTCTime(credential.UpdatedAt),
		ArchivedAt:   NullTimeFromOptional(credential.ArchivedAt),
		SessionID:    credential.SessionID.String(),
		Kind:         string(credential.Kind),
		TokenHash:    credential.TokenHash,
		FamilyID:     nullableString(credential.FamilyID),
		ParentID:     nullableString(credential.ParentID.String()),
		ReplacedByID: nullableString(credential.ReplacedByID.String()),
		ExpiresAt:    UTCTime(credential.ExpiresAt),
		UsedAt:       NullTimeFromOptional(credential.UsedAt),
		RevokedAt:    NullTimeFromOptional(credential.RevokedAt),
	}
}

func (row sessionCredentialRow) model() (*model.SessionCredential, error) {
	id, err := parsePersistedID("session_credential", "id", row.ID, model.ParseSessionCredentialID)
	if err != nil {
		return nil, err
	}

	sessionID, err := parsePersistedID("session_credential", "session_id", row.SessionID, model.ParseSessionID)
	if err != nil {
		return nil, err
	}

	parentID, err := parseNullablePersistedID("session_credential", "parent_id", row.ParentID, model.ParseSessionCredentialID)
	if err != nil {
		return nil, err
	}

	replacedByID, err := parseNullablePersistedID("session_credential", "replaced_by_id", row.ReplacedByID, model.ParseSessionCredentialID)
	if err != nil {
		return nil, err
	}

	credential := &model.SessionCredential{
		ID:           id,
		CreatedAt:    row.CreatedAt.UTC(),
		UpdatedAt:    row.UpdatedAt.UTC(),
		ArchivedAt:   OptionalTimeFromNullTime(row.ArchivedAt),
		SessionID:    sessionID,
		Kind:         model.SessionCredentialKind(row.Kind),
		TokenHash:    row.TokenHash,
		FamilyID:     row.FamilyID.String,
		ParentID:     parentID,
		ReplacedByID: replacedByID,
		ExpiresAt:    row.ExpiresAt.UTC(),
		UsedAt:       OptionalTimeFromNullTime(row.UsedAt),
		RevokedAt:    OptionalTimeFromNullTime(row.RevokedAt),
	}
	if err := validatePersistedModel("session_credential", credential); err != nil {
		return nil, err
	}

	return credential, nil
}

var _ store.SessionCredentialStore = (*SQLSessionCredentialStore)(nil)
