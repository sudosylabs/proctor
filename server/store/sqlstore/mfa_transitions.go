// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// MFA mutations take the user session fence before the factor fence, matching
// assisted reset. Every operation then uses a post-lock database instant.
func lockMFASessionUser(ctx context.Context, tx *sqlxTxWrapper, userID string) error {
	if err := lockUserSessions(ctx, tx, userID); err != nil {
		return err
	}
	return lockMFAUser(ctx, tx, userID)
}

func currentMFASession(
	ctx context.Context,
	tx *sqlxTxWrapper,
	principal model.Principal,
	recoveryAllowed bool,
	recentTTL time.Duration,
	strong bool,
) (*model.Session, time.Time, error) {
	if principal.ValidateMFARecovery() != nil ||
		principal.CredentialType != model.CredentialSessionAccess ||
		(!recoveryAllowed && principal.MFARecoveryRequired) {
		return nil, time.Time{}, store.ErrMFAReenrollmentRequired
	}

	// This read filters candidates. Recheck liveness after the Session lock.
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, at, err
	}

	var row sessionRow
	query := sq.Select(sessionSliceColumns()...).From("sessions").PlaceholderFormat(sq.Question).
		Where(sq.Eq{
			"sessions.id":          principal.SessionID.String(),
			"sessions.user_id":     principal.UserID.String(),
			"sessions.archived_at": nil,
			"sessions.revoked_at":  nil,
		}).
		Where(sq.Gt{"sessions.idle_expires_at": at, "sessions.expires_at": at}).
		Where(
			`EXISTS(
				SELECT 1
				FROM session_credentials
				WHERE id = ?
					AND session_id = sessions.id
					AND kind = 'access'
					AND archived_at IS NULL
					AND revoked_at IS NULL
					AND expires_at > ?
			)`,
			principal.CredentialID.String(),
			at,
		).Suffix("FOR UPDATE")
	if err = tx.GetBuilder(ctx, &row, query); err != nil {
		return nil, at, translateError("session", principal.SessionID.String(), err)
	}

	session, err := row.model()
	if err != nil {
		return nil, at, err
	}
	// Other operations can hold the session row without taking the MFA fence.
	// Its lock may have waited past any of the deadlines used by the SELECT.
	at, err = databaseWallTime(ctx, tx)
	if err != nil {
		return nil, at, err
	}

	at = model.TimeUTC(at)
	if session.IsExpiredAt(at) {
		return nil, at, store.NewErrConflict("session", "expired", nil)
	}

	var credentialActive bool
	if err = tx.Get(
		ctx,
		&credentialActive,
		`SELECT EXISTS(
			SELECT 1
			FROM session_credentials
			WHERE id = ?
				AND session_id = ?
				AND kind = 'access'
				AND archived_at IS NULL
				AND revoked_at IS NULL
				AND expires_at > ?
		)`,
		principal.CredentialID.String(),
		session.ID.String(),
		at,
	); err != nil {
		return nil, at, err
	}

	if !credentialActive {
		return nil, at, store.NewErrConflict("session", "credential", nil)
	}
	if err := requireSessionAuthenticationGeneration(ctx, tx, session); err != nil {
		return nil, at, err
	}

	if session.AuthenticationGeneration != principal.AuthenticationGeneration ||
		session.MFARecoveryRequired != principal.MFARecoveryRequired ||
		(!recoveryAllowed && session.MFARecoveryRequired) {
		return nil, at, store.ErrAuthenticationGenerationChanged
	}

	current := principal
	current.AuthenticatedAt = session.AuthenticatedAt
	current.ReauthenticatedAt = session.ReauthenticatedAt
	current.MFACompletedAt = session.MFACompletedAt
	current.AuthenticationStrength = session.AuthenticationStrength
	if (recentTTL > 0 && !current.IsRecentlyAuthenticated(at, recentTTL)) || (strong && !current.HasStrongAuthentication()) {
		return nil, at, store.NewErrConflict("session", "assurance", nil)
	}

	return session, at, nil
}

// SavePending replaces any pending MFA credential of the recently authenticated
// user with input.Credential, expiring after input.Lifetime (at most an hour)
// from database time. A user with active MFA gets an mfa_already_enabled
// conflict.
func (s SQLMFAStore) SavePending(ctx context.Context, input *store.MFAPendingEnrollment) (*model.MFACredential, error) {
	if input == nil ||
		input.Credential == nil ||
		!input.Credential.ID.IsZero() ||
		input.Credential.UserID != input.Principal.UserID ||
		input.Lifetime <= 0 ||
		input.Lifetime > time.Hour ||
		input.RecentAuthenticationTTL <= 0 ||
		!input.AuditEventID.IsValid() {
		return nil, store.NewErrInvalidInput("mfa_credential", "enrollment", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "MFA enrollment", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.MFACredential, error) {
		if err := lockMFASessionUser(ctx, tx, input.Principal.UserID.String()); err != nil {
			return nil, err
		}

		_, at, err := currentMFASession(ctx, tx, input.Principal, true, input.RecentAuthenticationTTL, false)
		if err != nil {
			return nil, err
		}

		var active bool
		if getErr := tx.Get(
			ctx,
			&active,
			`SELECT EXISTS(
				SELECT 1
				FROM mfa_credentials
				WHERE user_id = ?
					AND archived_at IS NULL
					AND state = 'active'
			)`,
			input.Principal.UserID.String(),
		); getErr != nil {
			return nil, getErr
		}

		if active {
			return nil, store.NewErrConflict("mfa_credential", "mfa_already_enabled", nil)
		}

		candidate := *input.Credential
		candidate.PendingExpiresAt = model.OptionalTimeFrom(at.Add(input.Lifetime))
		candidate.PrepareCreate(model.NewMFACredentialID(), at)
		if validateErr := candidate.Validate(); validateErr != nil {
			return nil, validateErr
		}

		if _, execErr := tx.Exec(
			ctx,
			`UPDATE mfa_credentials
			SET updated_at = GREATEST(updated_at, ?), archived_at = ?
			WHERE user_id = ?
				AND archived_at IS NULL`,
			at,
			at,
			candidate.UserID.String(),
		); execErr != nil {
			return nil, execErr
		}

		if insertErr := insertMFACredential(ctx, tx, &candidate); insertErr != nil {
			return nil, insertErr
		}

		encoded, err := model.EncodeAuditData(candidate.Auditable())
		if err != nil {
			return nil, err
		}
		if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, at); err != nil {
			return nil, err
		}

		return &candidate, nil
	})
}

// Challenge verifies and consumes exactly one TOTP time step or recovery code
// of the active MFA credential, upgrades the caller's session to multi-factor,
// and returns the session. VerifiedAt more than a minute from database time is
// a verification_expired conflict.
func (s SQLMFAStore) Challenge(ctx context.Context, input *store.MFAChallenge) (*store.SessionReauthenticationResult, error) {
	if input == nil ||
		!input.CredentialID.IsValid() ||
		!input.AuditEventID.IsValid() ||
		input.VerifiedAt.IsZero() ||
		((input.TimeStep <= 0) == (input.RecoveryCodeHash == "")) ||
		(input.RecoveryCodeHash != "" && !model.IsValidTokenHash(input.RecoveryCodeHash)) {
		return nil, store.NewErrInvalidInput("mfa_credential", "challenge", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "MFA challenge", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.SessionReauthenticationResult, error) {
		if err := lockMFASessionUser(ctx, tx, input.Principal.UserID.String()); err != nil {
			return nil, err
		}

		_, at, err := currentMFASession(ctx, tx, input.Principal, false, 0, false)
		if err != nil {
			return nil, err
		}
		if input.VerifiedAt.After(at.Add(time.Minute)) || input.VerifiedAt.Before(at.Add(-time.Minute)) {
			return nil, store.NewErrConflict("mfa_credential", "verification_expired", nil)
		}

		if consumeErr := consumeExactMFAFactor(
			ctx,
			tx,
			input.Principal.UserID,
			input.CredentialID,
			input.TimeStep,
			input.RecoveryCodeHash,
			at,
		); consumeErr != nil {
			return nil, consumeErr
		}

		session, err := upgradeSessionAuthentication(ctx, tx, input.Principal.SessionID.String(), input.Principal.UserID.String(), at)
		if err != nil {
			return nil, err
		}

		encoded, err := model.EncodeAuditData(session.Auditable())
		if err != nil {
			return nil, err
		}
		if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, at); err != nil {
			return nil, err
		}

		return &store.SessionReauthenticationResult{Session: session}, nil
	})
}

func consumeExactMFAFactor(
	ctx context.Context,
	tx *sqlxTxWrapper,
	userID model.UserID,
	credentialID model.MFACredentialID,
	step int64,
	recoveryHash string,
	at time.Time,
) error {
	if step > 0 {
		// The replay guard below, not this window, is what makes a step
		// usable once.
		if !totpStepCurrent(step, at) {
			return store.NewErrConflict("mfa_credential", "verification_expired", nil)
		}

		result, err := tx.Exec(
			ctx,
			`UPDATE mfa_credentials
			SET updated_at = GREATEST(updated_at, ?), last_used_time_step = ?
			WHERE id = ?
				AND user_id = ?
				AND archived_at IS NULL
				AND state = 'active'
				AND last_used_time_step < ?`,
			at,
			step,
			credentialID.String(),
			userID.String(),
			step,
		)
		if err != nil {
			return err
		}

		return requireAffected(result, "mfa_credential", credentialID.String())
	}

	var active bool
	if err := tx.Get(
		ctx,
		&active,
		`SELECT true
		FROM mfa_credentials
		WHERE id = ?
			AND user_id = ?
			AND archived_at IS NULL
			AND state = 'active'
		FOR UPDATE`,
		credentialID.String(),
		userID.String(),
	); err != nil {
		return translateError("mfa_credential", credentialID.String(), err)
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE mfa_recovery_codes
		SET updated_at = GREATEST(updated_at, ?), consumed_at = GREATEST(created_at, ?)
		WHERE user_id = ?
			AND code_hash = ?
			AND archived_at IS NULL
			AND consumed_at IS NULL`,
		at,
		at,
		userID.String(),
		recoveryHash,
	)
	if err != nil {
		return err
	}

	return requireAffected(result, "mfa_recovery_code", "")
}

// totpStepCurrent reports whether a TOTP time step the node verified is still
// current by the database's clock at. The node accepts a code within one step
// of its own clock; one more step here absorbs node-database skew, so a code
// verified just across a step boundary is not refused.
func totpStepCurrent(step int64, at time.Time) bool {
	currentStep := at.Unix() / 30
	return step >= currentStep-2 && step <= currentStep+2
}
