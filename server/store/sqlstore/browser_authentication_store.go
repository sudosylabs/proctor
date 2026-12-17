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
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLBrowserAuthenticationStore implements store.BrowserAuthenticationStore on
// browser_authentication_transactions, locking the authenticating user's row
// while a step records its outcome.
type SQLBrowserAuthenticationStore struct{ *SQLStore }

type browserAuthenticationRow struct {
	ID                           string         `db:"id"`
	CreatedAt                    time.Time      `db:"created_at"`
	UpdatedAt                    time.Time      `db:"updated_at"`
	Purpose                      string         `db:"purpose"`
	State                        string         `db:"state"`
	InstitutionID                string         `db:"institution_id"`
	Issuer                       string         `db:"issuer"`
	InvitationID                 sql.NullString `db:"invitation_id"`
	HandleHash                   sql.NullString `db:"handle_hash"`
	BrowserProofHash             sql.NullString `db:"browser_proof_hash"`
	InvitationClaimHash          sql.NullString `db:"invitation_claim_hash"`
	StateHash                    sql.NullString `db:"state_hash"`
	CallbackURL                  sql.NullString `db:"callback_url"`
	CodeChallenge                sql.NullString `db:"code_challenge"`
	ExpectedAuthenticationMethod string         `db:"expected_authentication_method"`
	ExpectedProviderID           sql.NullString `db:"expected_provider_id"`
	ClientType                   string         `db:"client_type"`
	DeviceID                     string         `db:"device_id"`
	DeviceName                   string         `db:"device_name"`
	ProposedPublicJWK            []byte         `db:"proposed_public_jwk"`
	ProposedKeyThumbprint        sql.NullString `db:"proposed_key_thumbprint"`
	DesktopRelease               sql.NullString `db:"desktop_release"`
	DesktopBuildID               sql.NullString `db:"desktop_build_id"`
	DesktopPlatform              sql.NullString `db:"desktop_platform"`
	DesktopArchitecture          sql.NullString `db:"desktop_architecture"`
	DesktopRealtimeProtocol      sql.NullInt64  `db:"desktop_realtime_protocol"`
	ExpiresAt                    time.Time      `db:"expires_at"`
	UserID                       sql.NullString `db:"user_id"`
	AuthenticationMethod         sql.NullString `db:"authentication_method"`
	AuthenticationProviderID     sql.NullString `db:"authentication_provider_id"`
	ExternalIdentityID           sql.NullString `db:"external_identity_id"`
	PasswordCredentialID         sql.NullString `db:"password_credential_id"`
	PasswordCredentialRevision   sql.NullInt64  `db:"password_credential_revision"`
	AuthenticationStrength       sql.NullString `db:"authentication_strength"`
	AuthenticatedAt              sql.NullTime   `db:"authenticated_at"`
	MFACompletedAt               sql.NullTime   `db:"mfa_completed_at"`
	CodeHash                     sql.NullString `db:"code_hash"`
	CodeExpiresAt                sql.NullTime   `db:"code_expires_at"`
	CanceledAt                   sql.NullTime   `db:"canceled_at"`
	DeniedAt                     sql.NullTime   `db:"denied_at"`
	DenialReason                 sql.NullString `db:"denial_reason"`
	ExchangedAt                  sql.NullTime   `db:"exchanged_at"`
	CompletedAt                  sql.NullTime   `db:"completed_at"`
	ExpiredAt                    sql.NullTime   `db:"expired_at"`
}

const browserAuthenticationColumns = `id, created_at, updated_at, purpose, state, institution_id,
		issuer, invitation_id, handle_hash, browser_proof_hash, invitation_claim_hash, state_hash,
		callback_url, code_challenge, expected_authentication_method, expected_provider_id,
		client_type, device_id, device_name, expires_at, proposed_public_jwk,
		proposed_key_thumbprint, desktop_release, desktop_build_id, desktop_platform,
		desktop_architecture, desktop_realtime_protocol, user_id, authentication_method,
		authentication_provider_id, external_identity_id, password_credential_id,
		password_credential_revision, authentication_strength, authenticated_at, mfa_completed_at,
		code_hash, code_expires_at, canceled_at, denied_at, denial_reason, exchanged_at,
		completed_at, expired_at`

func newSQLBrowserAuthenticationStore(sqlStore *SQLStore) store.BrowserAuthenticationStore {
	return &SQLBrowserAuthenticationStore{SQLStore: sqlStore}
}

func (s SQLBrowserAuthenticationStore) CreateDesktopAuthorization(
	ctx context.Context,
	input *store.DesktopAuthorizationCreation,
) (*store.DesktopAuthorizationCreated, error) {
	if err := validateDesktopAuthorizationCreation(input); err != nil {
		return nil, err
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "create browser authentication transaction", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.DesktopAuthorizationCreated, error) {
		now, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("read browser authentication creation time: %w", err)
		}

		candidate := input.TransactionAt(now)
		if err := candidate.Validate(); err != nil {
			return nil, store.NewErrInvalidInput("browser_authentication_transaction", "value", err)
		}
		if err := insertBrowserAuthenticationTransaction(ctx, tx, candidate); err != nil {
			return nil, err
		}

		return &store.DesktopAuthorizationCreated{ID: candidate.ID, ExpiresAt: candidate.ExpiresAt}, nil
	})
}

func (s SQLBrowserAuthenticationStore) BindDesktopAuthorization(
	ctx context.Context,
	input *store.DesktopAuthorizationBinding,
) (*store.DesktopAuthorizationBound, error) {
	if input == nil ||
		!model.IsValidTokenHash(input.HandleHash) ||
		!model.IsValidTokenHash(input.BrowserProofHash) ||
		!model.IsValidTokenHash(input.StateHash) ||
		!model.IsValidTokenHash(input.BindingHash) ||
		input.BindingHash == input.HandleHash ||
		input.BindingHash == input.BrowserProofHash {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "binding", nil)
	}

	return s.bindBrowserAuthentication(ctx, "desktop_authorization", input)
}

func (s SQLBrowserAuthenticationStore) bindBrowserAuthentication(
	ctx context.Context, purpose string, input *store.DesktopAuthorizationBinding,
) (*store.DesktopAuthorizationBound, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "bind browser authentication", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (*store.DesktopAuthorizationBound, error) {
		const target = `purpose = ? AND state = 'pending' AND handle_hash = ? AND browser_proof_hash = ? AND state_hash = ?`
		args := []any{purpose, input.HandleHash, input.BrowserProofHash, input.StateHash}
		at, err := lockedBrowserAuthenticationTime(ctx, tx, target, args...)
		if err != nil {
			return nil, translateError("browser_authentication_transaction", "binding", err)
		}
		var expiresAt time.Time
		err = tx.Get(ctx, &expiresAt, `UPDATE browser_authentication_transactions
			SET updated_at = bound.at, state = 'bound', handle_hash = NULL, browser_proof_hash = ?
			FROM (SELECT ?::timestamptz AS at) AS bound
			WHERE `+target+` AND created_at <= bound.at AND expires_at > bound.at
			RETURNING expires_at`, append([]any{input.BindingHash, at}, args...)...)
		if err != nil {
			return nil, translateError("browser_authentication_transaction", "binding", err)
		}
		return &store.DesktopAuthorizationBound{ExpiresAt: expiresAt.UTC()}, nil
	})
}

// lockedBrowserAuthenticationTime selects a known protocol row by proof, then
// reads the clock while holding its row lock. The caller still checks liveness.
func lockedBrowserAuthenticationTime(ctx context.Context, tx *sqlxTxWrapper, target string, args ...any) (time.Time, error) {
	var id string
	if err := tx.Get(ctx, &id, `SELECT id FROM browser_authentication_transactions WHERE `+target+` FOR UPDATE`, args...); err != nil {
		return time.Time{}, err
	}
	return databaseWallTime(ctx, tx)
}

func (s SQLBrowserAuthenticationStore) GetDesktopAuthorizationContext(
	ctx context.Context,
	bindingHash string,
) (*store.DesktopAuthorizationContext, error) {
	if !model.IsValidTokenHash(bindingHash) {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "binding", nil)
	}

	at, clockErr := databaseWallTime(ctx, s.GetMaster())
	if clockErr != nil {
		return nil, clockErr
	}
	row, readErr := getOne[struct {
		ID         string         `db:"id"`
		State      string         `db:"state"`
		UserID     sql.NullString `db:"user_id"`
		DeviceName string         `db:"device_name"`
		CreatedAt  time.Time      `db:"created_at"`
		ExpiresAt  time.Time      `db:"expires_at"`
	}](ctx, s.GetMaster(), "browser_authentication_transaction", "binding", `SELECT id,
        CASE WHEN state = 'bound' AND EXISTS (
            SELECT 1 FROM external_second_factor_states AS pause
            WHERE pause.browser_authentication_transaction_id = browser_authentication_transactions.id
                AND pause.purpose = 'desktop_authorization' AND pause.consumed_at IS NULL
                AND pause.expires_at > ?::timestamptz
        ) THEN 'second_factor_required' ELSE state END AS state,
        user_id, device_name, created_at, expires_at
        FROM browser_authentication_transactions
        WHERE purpose = 'desktop_authorization'
			AND state IN ('bound', 'authenticated')
			AND browser_proof_hash = ?
			AND created_at <= ?::timestamptz
			AND expires_at > ?::timestamptz`, at, bindingHash, at, at)
	if readErr != nil {
		return nil, readErr
	}

	id, err := model.ParseBrowserAuthenticationTransactionID(row.ID)
	if err != nil {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "id", row.ID)
	}

	result := &store.DesktopAuthorizationContext{
		ID:         id,
		State:      model.BrowserAuthenticationState(row.State),
		DeviceName: row.DeviceName,
		CreatedAt:  row.CreatedAt.UTC(),
		ExpiresAt:  row.ExpiresAt.UTC(),
	}
	if row.UserID.Valid {
		userID, err := model.ParseUserID(row.UserID.String)
		if err != nil {
			return nil, store.NewErrInvalidInput("browser_authentication_transaction", "user_id", row.UserID.String)
		}

		result.UserID = userID
	}

	return result, nil
}

// AuthenticateDesktopAuthorization records the user's fresh or session-sourced
// authentication on a bound desktop authorization, or denies it while an active
// attempt locks the user's sessions.
func (s SQLBrowserAuthenticationStore) AuthenticateDesktopAuthorization(
	ctx context.Context,
	input *store.DesktopAuthorizationAuthentication,
) (*store.DesktopAuthorizationAuthenticationResult, error) {
	if err := validateDesktopAuthorizationAuthentication(input); err != nil {
		return nil, err
	}

	candidate := *input
	input = &candidate
	selector := "browser_proof_hash"
	selectorValue := input.BindingHash
	if input.TransactionID.IsValid() {
		selector = "id"
		selectorValue = input.TransactionID.String()
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "authenticate desktop authorization", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.DesktopAuthorizationAuthenticationResult, error) {
		return authenticateDesktopAuthorization(ctx, tx, input, selector, selectorValue)
	})
}

func authenticateDesktopAuthorization(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.DesktopAuthorizationAuthentication,
	selector, selectorValue string,
) (*store.DesktopAuthorizationAuthenticationResult, error) {
	if err := requireDesktopAuthorizationAuthenticationPath(ctx, tx, input); err != nil {
		return nil, err
	}

	source, err := resolveDesktopAuthenticationProof(ctx, tx, input)
	if err != nil {
		return nil, err
	}
	if err = requireExactExternalIdentity(ctx, tx, input.UserID, input.AuthenticationProviderID, input.ExternalIdentityID); err != nil {
		return nil, err
	}

	var activeUserID string
	if err = tx.Get(
		ctx,
		&activeUserID,
		`SELECT id FROM users WHERE id = ? AND archived_at IS NULL AND disabled_at IS NULL FOR UPDATE`,
		input.UserID.String(),
	); err != nil {
		return nil, translateError("user", input.UserID.String(), err)
	}

	activeAttempt, err := hasActiveAttemptSessionLock(ctx, tx, input.UserID)
	if err != nil {
		return nil, err
	}
	at, err := lockedBrowserAuthenticationTime(ctx, tx,
		`purpose = 'desktop_authorization' AND state = 'bound' AND `+selector+` = ?`, selectorValue)
	if err != nil {
		return nil, translateError("browser_authentication_transaction", "binding", err)
	}
	if activeAttempt {
		return denyDesktopAuthorizationForActiveAttempt(ctx, tx, selector, selectorValue, at)
	}
	authenticated, err := markDesktopAuthorizationAuthenticated(ctx, tx, input, source, selector, selectorValue, at)
	if err != nil {
		return nil, err
	}
	if !input.AuditEventID.IsZero() {
		if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", nil, authenticated.UpdatedAt); err != nil {
			return nil, err
		}
	}
	return &store.DesktopAuthorizationAuthenticationResult{Context: &store.DesktopAuthorizationContext{
		ID: authenticated.ID, State: authenticated.State, UserID: authenticated.UserID,
		DeviceName: authenticated.DeviceName, CreatedAt: authenticated.CreatedAt, ExpiresAt: authenticated.ExpiresAt,
	}}, nil
}

// requireDesktopAuthorizationAuthenticationPath takes the authentication-path and session locks and rejects a user awaiting MFA re-enrollment.
func requireDesktopAuthorizationAuthenticationPath(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.DesktopAuthorizationAuthentication,
) error {
	if err := lockSystemAdministratorAuthenticationPathsShared(ctx, tx); err != nil {
		return err
	}

	if err := requireDesktopAuthenticationPath(
		ctx,
		tx,
		input.AuthenticationMethod,
		input.AuthenticationProviderID,
		input.Capabilities,
	); err != nil {
		return err
	}

	if err := lockUserSessions(ctx, tx, input.UserID.String()); err != nil {
		return err
	}

	recovery, recoveryErr := getMFARecoveryState(ctx, tx, input.UserID)
	if recoveryErr != nil {
		return recoveryErr
	}
	if recovery.ReenrollmentRequired {
		return store.ErrMFAReenrollmentRequired
	}

	return nil
}

// denyDesktopAuthorizationForActiveAttempt denies the bound desktop authorization because an active attempt locks new sessions.
func denyDesktopAuthorizationForActiveAttempt(
	ctx context.Context,
	tx *sqlxTxWrapper,
	selector, selectorValue string,
	at time.Time,
) (*store.DesktopAuthorizationAuthenticationResult, error) {
	result, err := tx.Exec(ctx, `UPDATE browser_authentication_transactions
		SET updated_at = terminal.at, state = 'denied', handle_hash = NULL,
			browser_proof_hash = NULL, state_hash = NULL, callback_url = NULL,
			code_challenge = NULL, user_id = NULL, authentication_method = NULL,
			proposed_public_jwk = NULL, proposed_key_thumbprint = NULL, desktop_release = NULL,
			desktop_build_id = NULL, desktop_platform = NULL, desktop_architecture = NULL,
			desktop_realtime_protocol = NULL, authentication_provider_id = NULL,
			external_identity_id = NULL, password_credential_id = NULL,
			password_credential_revision = NULL, authentication_strength = NULL,
			authenticated_at = NULL, mfa_completed_at = NULL, denied_at = terminal.at,
			denial_reason = 'active_attempt_session_lock'
		FROM (SELECT ?::timestamptz AS at) AS terminal
		WHERE purpose = 'desktop_authorization'
			AND state = 'bound'
			AND `+selector+`= ?
			AND created_at <= terminal.at
			AND expires_at > terminal.at`, at, selectorValue)
	if err != nil {
		return nil, translateError("browser_authentication_transaction", "binding", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("read desktop authorization denial: %w", err)
	}
	if affected != 1 {
		return nil, store.NewErrNotFound("browser_authentication_transaction", "binding")
	}

	return &store.DesktopAuthorizationAuthenticationResult{Denied: true}, nil
}

// markDesktopAuthorizationAuthenticated moves the bound desktop authorization to authenticated, rechecking every source deadline.
func markDesktopAuthorizationAuthenticated(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.DesktopAuthorizationAuthentication,
	source *model.Session,
	selector, selectorValue string,
	at time.Time,
) (*model.BrowserAuthenticationTransaction, error) {
	// Fresh local proof gets one database authentication instant. Provider
	// history can only move back to that instant. A reused session hands over
	// its latest primary proof, so a recently reauthenticated web session does
	// not give birth to a stale desktop session. An MFA completion that
	// preceded that proof is recorded at the proof instant, never later.
	authenticatedAt := model.TimeUTC(input.AuthenticatedAt)
	mfaCompletedAt := input.MFACompletedAt.UTC()
	if source != nil {
		authenticatedAt, mfaCompletedAt = source.AuthenticatedAt, source.MFACompletedAt
		if source.ReauthenticatedAt.Valid && source.ReauthenticatedAt.Time.After(authenticatedAt) {
			authenticatedAt = source.ReauthenticatedAt.Time
		}
		if mfaCompletedAt.Valid && mfaCompletedAt.Time.Before(authenticatedAt) {
			mfaCompletedAt = model.OptionalTimeFrom(authenticatedAt)
		}
	}

	freshPassword := source == nil && input.AuthenticationMethod == "password"
	// A user row lock above may outlast a previously checked source proof.
	// Recheck all source deadlines against this same transition instant.
	var authenticated browserAuthenticationRow
	err := tx.Get(
		ctx,
		&authenticated,
		`UPDATE browser_authentication_transactions
		SET updated_at = authenticated.at, state = 'authenticated', user_id = ?,
			authentication_method = ?, authentication_provider_id = NULLIF(?, ''),
			external_identity_id = NULLIF(?, ''), password_credential_id = NULLIF(?, ''),
			password_credential_revision = NULLIF(?, 0), authentication_strength = ?,
			authenticated_at = CASE
				WHEN ? THEN authenticated.at
				WHEN ? THEN ?::timestamptz
				ELSE LEAST(?::timestamptz, authenticated.at)
			END,
			mfa_completed_at = CASE
				WHEN ? THEN NULL
				WHEN ? THEN authenticated.at
				WHEN ? THEN ?::timestamptz
				ELSE LEAST(?::timestamptz, authenticated.at)
			END
		FROM (SELECT ?::timestamptz AS at) AS authenticated
		WHERE purpose = 'desktop_authorization'
			AND state = 'bound'
			AND `+selector+`= ?
			AND created_at <= authenticated.at
			AND expires_at > authenticated.at
			AND NOT EXISTS(
				SELECT 1
				FROM user_mfa_recovery r
				WHERE r.user_id = ?
					AND (
						r.reenrollment_required
						OR r.reset_at > browser_authentication_transactions.created_at
					)
			)
			AND (
				?
				OR EXISTS (
					SELECT 1
					FROM sessions source
					JOIN session_credentials credential ON credential.session_id = source.id
					WHERE source.id = ?
						AND source.user_id = ?
						AND source.client_type = 'web'
						AND source.archived_at IS NULL
						AND source.revoked_at IS NULL
						AND source.expires_at > authenticated.at
						AND source.idle_expires_at > authenticated.at
						AND credential.id = ?
						AND credential.kind = 'access'
						AND credential.archived_at IS NULL
						AND credential.revoked_at IS NULL
						AND credential.expires_at > authenticated.at
				)
			)
		RETURNING `+browserAuthenticationColumns,
		input.UserID.String(),
		input.AuthenticationMethod,
		input.AuthenticationProviderID,
		input.ExternalIdentityID.String(),
		input.PasswordProof.ID.String(),
		input.PasswordProof.Revision,
		input.AuthenticationStrength,
		freshPassword,
		source != nil || authenticatedAt.IsZero(),
		NullTimeFromTime(authenticatedAt),
		NullTimeFromTime(authenticatedAt),
		!mfaCompletedAt.Valid,
		freshPassword,
		source != nil,
		NullTimeFromOptional(mfaCompletedAt),
		NullTimeFromOptional(mfaCompletedAt),
		at,
		selectorValue,
		input.UserID.String(),
		source == nil,
		input.SourceSessionID.String(),
		input.UserID.String(),
		input.SourceCredentialID.String(),
	)
	if err != nil {
		return nil, translateError("browser_authentication_transaction", "binding", err)
	}
	return authenticated.model()
}

func (s SQLBrowserAuthenticationStore) ResetDesktopAuthorizationAccount(
	ctx context.Context,
	input *store.DesktopAuthorizationAccountReset,
) error {
	if input == nil || !model.IsValidTokenHash(input.BindingHash) {
		return store.NewErrInvalidInput("browser_authentication_transaction", "account_reset", nil)
	}

	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "reset desktop authorization", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (struct{}, error) {
		at, err := lockedBrowserAuthenticationTime(ctx, tx,
			`purpose = 'desktop_authorization' AND state = 'authenticated' AND browser_proof_hash = ?`,
			input.BindingHash)
		if err != nil {
			return struct{}{}, translateError("browser_authentication_transaction", "binding", err)
		}
		result, err := tx.Exec(ctx, `UPDATE browser_authentication_transactions
		SET updated_at = reset.at, state = 'bound', user_id = NULL, authentication_method = NULL,
			authentication_provider_id = NULL, external_identity_id = NULL,
			password_credential_id = NULL, password_credential_revision = NULL,
			authentication_strength = NULL, authenticated_at = NULL, mfa_completed_at = NULL
		FROM (SELECT ?::timestamptz AS at) AS reset
		WHERE purpose = 'desktop_authorization'
			AND state = 'authenticated'
			AND browser_proof_hash = ?
			AND created_at <= reset.at
			AND expires_at > reset.at`, at, input.BindingHash)
		if err != nil {
			return struct{}{}, translateError("browser_authentication_transaction", "binding", err)
		}

		affected, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, fmt.Errorf("read desktop authorization account reset: %w", err)
		}
		if affected != 1 {
			return struct{}{}, store.NewErrNotFound("browser_authentication_transaction", "binding")
		}

		return struct{}{}, nil
	})
	return err
}

func validateDesktopAuthorizationCreation(input *store.DesktopAuthorizationCreation) error {
	if input == nil ||
		!input.ID.IsValid() ||
		!input.InstitutionID.IsValid() ||
		model.ValidateBrowserAuthenticationIssuer(input.Issuer, true) != nil ||
		!model.IsValidTokenHash(input.HandleHash) ||
		!model.IsValidTokenHash(input.BrowserProofHash) ||
		input.HandleHash == input.BrowserProofHash ||
		!model.IsValidTokenHash(input.StateHash) ||
		model.ValidateDesktopAuthorizationCallback(input.CallbackURL) != nil ||
		!model.IsValidCredentialToken(input.CodeChallenge) ||
		input.Lifetime <= 0 ||
		input.Lifetime > model.BrowserAuthenticationTransactionLifetime ||
		len(input.DeviceID) > model.SessionDeviceIDMaxLength ||
		utf8.RuneCountInString(input.DeviceName) > model.SessionDeviceNameMaxRunes ||
		input.ProposedPublicJWK.Validate() != nil ||
		!model.IsValidDPoPKeyThumbprint(input.ProposedKeyThumbprint) ||
		!model.IsValidDesktopRelease(input.DesktopRelease) ||
		!model.IsValidDesktopBuildID(input.DesktopBuildID) ||
		!input.DesktopPlatform.IsValid() ||
		!input.DesktopArchitecture.IsValid() ||
		input.DesktopRealtimeProtocol < 1 {
		return store.NewErrInvalidInput("browser_authentication_transaction", "value", nil)
	}

	return nil
}

// CreateInvitation is the named aggregate for hosted invitation handoff. It
// locks and rechecks the invitation, derives every deadline from one
// authoritative PostgreSQL timestamp, and creates the browser transaction in
// the same commit.
func (s SQLBrowserAuthenticationStore) CreateInvitation(
	ctx context.Context,
	input *store.BrowserInvitationTransactionCreation,
) (*store.BrowserInvitationCreated, error) {
	if err := validateBrowserInvitationTransactionCreation(input); err != nil {
		return nil, err
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "create browser invitation transaction", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.BrowserInvitationCreated, error) {
		var invitationData invitationRow
		if err := tx.Get(
			ctx,
			&invitationData,
			`SELECT `+invitationColumns+` FROM invitations
			WHERE id = ?
				AND purpose = ?
				AND claim_hash = ?
			FOR UPDATE`,
			input.InvitationID.String(),
			input.InvitationPurpose,
			input.InvitationClaimHash,
		); err != nil {
			return nil, translateError("invitation", "browser_handoff", err)
		}

		invitation, err := invitationData.model()
		if err != nil {
			return nil, err
		}

		now, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("read browser invitation creation time: %w", err)
		}

		now = model.TimeUTC(now)
		if invitation.State != model.InvitationPending ||
			!now.Before(invitation.ExpiresAt) ||
			(invitation.IntendedEndsAt.Valid && !now.Before(invitation.IntendedEndsAt.Time)) {
			return nil, store.NewErrConflict("invitation", "browser_handoff_invalid", nil)
		}

		deadline := now.Add(model.BrowserAuthenticationTransactionLifetime)
		if invitation.ExpiresAt.Before(deadline) {
			deadline = invitation.ExpiresAt
		}
		if invitation.IntendedEndsAt.Valid && invitation.IntendedEndsAt.Time.Before(deadline) {
			deadline = invitation.IntendedEndsAt.Time
		}

		candidate := &model.BrowserAuthenticationTransaction{
			Purpose:             model.BrowserAuthenticationPurposeInvitationAcceptance,
			InstitutionID:       input.InstitutionID,
			Issuer:              input.Issuer,
			InvitationID:        input.InvitationID,
			HandleHash:          input.HandleHash,
			BrowserProofHash:    input.BrowserProofHash,
			InvitationClaimHash: input.InvitationClaimHash,
			ClientType:          model.SessionClientWeb,
			ExpiresAt:           deadline,
		}
		candidate.PrepareCreate(input.ID, now)
		if err = candidate.Validate(); err != nil {
			return nil, store.NewErrInvalidInput("browser_authentication_transaction", "invitation", err)
		}
		if err = insertBrowserAuthenticationTransaction(ctx, tx, candidate); err != nil {
			return nil, err
		}

		return &store.BrowserInvitationCreated{ID: candidate.ID, ExpiresAt: candidate.ExpiresAt}, nil
	})
}

func insertBrowserAuthenticationTransaction(
	ctx context.Context,
	tx *sqlxTxWrapper,
	candidate *model.BrowserAuthenticationTransaction,
) error {
	_, err := tx.Exec(
		ctx,
		`INSERT INTO browser_authentication_transactions (
			id, created_at, updated_at, purpose, state, institution_id, issuer, invitation_id,
			handle_hash, browser_proof_hash, invitation_claim_hash, state_hash, callback_url,
			code_challenge, expected_authentication_method, expected_provider_id, client_type,
			device_id, device_name, expires_at, proposed_public_jwk, proposed_key_thumbprint,
			desktop_release, desktop_build_id, desktop_platform, desktop_architecture,
			desktop_realtime_protocol
		)
		VALUES (
			?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''),
			NULLIF(?, ''), ?, NULLIF(?, ''), ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''),
			NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, 0)
		)`,
		candidate.ID.String(),
		candidate.CreatedAt,
		candidate.UpdatedAt,
		candidate.Purpose,
		candidate.State,
		candidate.InstitutionID.String(),
		candidate.Issuer,
		candidate.InvitationID.String(),
		candidate.HandleHash,
		candidate.BrowserProofHash,
		candidate.InvitationClaimHash,
		candidate.StateHash,
		candidate.CallbackURL,
		candidate.CodeChallenge,
		candidate.ExpectedAuthenticationMethod,
		candidate.ExpectedProviderID,
		candidate.ClientType,
		candidate.DeviceID,
		candidate.DeviceName,
		candidate.ExpiresAt,
		desktopJWKJSON(candidate.ProposedPublicJWK),
		candidate.ProposedKeyThumbprint,
		candidate.DesktopRelease,
		candidate.DesktopBuildID,
		candidate.DesktopPlatform,
		candidate.DesktopArchitecture,
		candidate.DesktopRealtimeProtocol,
	)
	if err != nil {
		return translateError("browser_authentication_transaction", candidate.ID.String(), err)
	}

	return nil
}

func desktopJWKJSON(jwk model.DesktopPublicJWK) any {
	if jwk == (model.DesktopPublicJWK{}) {
		return nil
	}
	encoded, err := json.Marshal(jwk)
	if err != nil {
		return nil
	}
	return string(encoded)
}

func validateBrowserInvitationTransactionCreation(input *store.BrowserInvitationTransactionCreation) error {
	if input == nil ||
		!input.ID.IsValid() ||
		!input.InstitutionID.IsValid() ||
		model.ValidateBrowserAuthenticationIssuer(input.Issuer, true) != nil ||
		!input.InvitationID.IsValid() ||
		!model.IsValidTokenHash(input.InvitationClaimHash) ||
		!model.IsValidTokenHash(input.HandleHash) ||
		!model.IsValidTokenHash(input.BrowserProofHash) ||
		input.HandleHash == input.BrowserProofHash {
		return store.NewErrInvalidInput("browser_authentication_transaction", "invitation", nil)
	}

	return input.Validate()
}

func (s SQLBrowserAuthenticationStore) ResolveInvitation(
	ctx context.Context,
	handleHash, proofHash string,
) (*store.BrowserInvitationResolution, error) {
	if !model.IsValidTokenHash(handleHash) || !model.IsValidTokenHash(proofHash) {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "invitation_proof", nil)
	}

	at, clockErr := databaseWallTime(ctx, s.GetMaster())
	if clockErr != nil {
		return nil, clockErr
	}
	row, readErr := getOne[struct {
		ID                  string `db:"id"`
		InvitationID        string `db:"invitation_id"`
		InvitationClaimHash string `db:"invitation_claim_hash"`
	}](ctx, s.GetMaster(), "browser_authentication_transaction", "invitation", `SELECT id, invitation_id, invitation_claim_hash
		FROM browser_authentication_transactions
		CROSS JOIN (SELECT ?::timestamptz AS at) AS observed
		WHERE purpose = 'invitation_acceptance'
			AND state = 'pending'
			AND handle_hash = ?
			AND browser_proof_hash = ?
			AND created_at <= observed.at
			AND expires_at > observed.at
			AND invitation_id IS NOT NULL
			AND invitation_claim_hash IS NOT NULL`, at, handleHash, proofHash)
	if readErr != nil {
		return nil, readErr
	}

	id, err := model.ParseBrowserAuthenticationTransactionID(row.ID)
	if err != nil {
		return nil, fmt.Errorf("parse browser invitation transaction id: %w", err)
	}

	invitationID, err := model.ParseInvitationID(row.InvitationID)
	if err != nil {
		return nil, fmt.Errorf("parse browser invitation id: %w", err)
	}
	if !model.IsValidTokenHash(row.InvitationClaimHash) {
		return nil, fmt.Errorf("parse browser invitation resolution: invalid claim hash")
	}

	return &store.BrowserInvitationResolution{ID: id, InvitationID: invitationID, InvitationClaimHash: row.InvitationClaimHash}, nil
}

func completeBrowserInvitationTransaction(
	ctx context.Context,
	tx *sqlxTxWrapper,
	proof *store.BrowserInvitationTransactionProof,
	invitation *model.Invitation,
	userID model.UserID,
) error {
	if proof == nil {
		return nil
	}

	if tx == nil ||
		!proof.ID.IsValid() ||
		!model.IsValidTokenHash(proof.HandleHash) ||
		!model.IsValidTokenHash(proof.BrowserProofHash) ||
		invitation == nil ||
		!invitation.ID.IsValid() ||
		!model.IsValidTokenHash(invitation.ClaimHash) ||
		!userID.IsValid() {
		return store.NewErrInvalidInput("browser_authentication_transaction", "invitation_completion", nil)
	}

	at, err := lockedBrowserAuthenticationTime(ctx, tx, `id = ?`, proof.ID.String())
	if errors.Is(err, sql.ErrNoRows) {
		return store.NewErrConflict("browser_authentication_transaction", "invitation_transaction_invalid", nil)
	}
	if err != nil {
		return fmt.Errorf("lock browser invitation transaction: %w", err)
	}
	result, err := tx.Exec(
		ctx,
		`UPDATE browser_authentication_transactions
		SET updated_at = terminal.at, state = 'completed', handle_hash = NULL,
			browser_proof_hash = NULL, invitation_claim_hash = NULL, user_id = ?,
			completed_at = terminal.at
		FROM (SELECT ?::timestamptz AS at) AS terminal
		WHERE id = ?
			AND purpose = 'invitation_acceptance'
			AND state = 'pending'
			AND invitation_id = ?
			AND invitation_claim_hash = ?
			AND handle_hash = ?
			AND browser_proof_hash = ?
			AND created_at <= terminal.at
			AND expires_at > terminal.at`,
		userID.String(),
		at,
		proof.ID.String(),
		invitation.ID.String(),
		invitation.ClaimHash,
		proof.HandleHash,
		proof.BrowserProofHash,
	)
	if err != nil {
		return translateError("browser_authentication_transaction", proof.ID.String(), err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("complete browser invitation transaction: %w", err)
	}
	if affected == 1 {
		return nil
	}

	var replay bool
	if err = tx.Get(ctx, &replay, `SELECT EXISTS(
			SELECT 1
			FROM browser_authentication_transactions
			WHERE id = ?
				AND purpose = 'invitation_acceptance'
				AND state = 'completed'
				AND invitation_id = ?
				AND user_id = ?
		)`, proof.ID.String(), invitation.ID.String(), userID.String()); err != nil {
		return fmt.Errorf("inspect browser invitation transaction completion: %w", err)
	}

	if replay {
		return nil
	}

	return store.NewErrConflict("browser_authentication_transaction", "invitation_transaction_invalid", nil)
}

func (s SQLBrowserAuthenticationStore) IssueCode(
	ctx context.Context,
	input *store.DesktopAuthorizationCodeIssue,
) (*store.DesktopAuthorizationCodeIssued, error) {
	if err := validateDesktopAuthorizationCodeIssue(input); err != nil {
		return nil, err
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "issue desktop authorization code", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.DesktopAuthorizationCodeIssued, error) {
		// Match user disablement's global-admin then per-user session lock order.
		// Whichever mutation commits first is therefore authoritative: a later
		// IssueCode observes the disabled user, while a later disablement follows
		// and invalidates the already-issued code path before exchange.
		if err := lockSystemAdministratorAuthenticationPathsShared(ctx, tx); err != nil {
			return nil, err
		}

		var current browserAuthenticationRow
		if err := tx.Get(ctx, &current, `SELECT `+browserAuthenticationColumns+` FROM browser_authentication_transactions
			WHERE purpose = 'desktop_authorization'
				AND state = 'authenticated'
				AND browser_proof_hash = ?
				AND state_hash = ?
			FOR UPDATE`, input.BindingHash, input.StateHash); err != nil {
			return nil, translateError("browser_authentication_transaction", "binding", err)
		}

		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if at.Before(current.CreatedAt) || !at.Before(current.ExpiresAt) {
			return nil, store.NewErrNotFound("browser_authentication_transaction", "binding")
		}
		transaction, err := current.model()
		if err != nil {
			return nil, err
		}
		if transaction.UserID != input.ExpectedUserID {
			return nil, store.NewErrNotFound("browser_authentication_transaction", "binding")
		}

		if err = requireDesktopAuthenticationPath(
			ctx,
			tx,
			transaction.AuthenticationMethod,
			transaction.AuthenticationProviderID,
			input.Capabilities,
		); err != nil {
			return nil, err
		}

		if err = lockUserSessions(ctx, tx, transaction.UserID.String()); err != nil {
			return nil, err
		}

		recovery, recoveryErr := getMFARecoveryState(ctx, tx, transaction.UserID)
		if recoveryErr != nil {
			return nil, recoveryErr
		}
		if recovery.ReenrollmentRequired {
			return nil, store.ErrMFAReenrollmentRequired
		}
		if recovery.ResetAt.Valid && transaction.CreatedAt.Before(recovery.ResetAt.Time) {
			return nil, store.ErrAuthenticationGenerationChanged
		}

		if transaction.AuthenticationMethod == "password" {
			if err = requireCurrentPasswordProof(
				ctx,
				tx,
				transaction.UserID,
				store.PasswordCredentialProof{ID: transaction.PasswordCredentialID, Revision: transaction.PasswordCredentialRevision},
			); err != nil {
				return nil, err
			}
		}

		if err = requireExactExternalIdentity(
			ctx,
			tx,
			transaction.UserID,
			transaction.AuthenticationProviderID,
			transaction.ExternalIdentityID,
		); err != nil {
			return nil, err
		}

		var activeUserID string
		if getErr := tx.Get(ctx, &activeUserID, `SELECT id
			FROM users
			WHERE id = ?
				AND archived_at IS NULL
				AND disabled_at IS NULL
			FOR UPDATE`, transaction.UserID.String()); getErr != nil {
			return nil, translateError("user", transaction.UserID.String(), getErr)
		}

		at, err = databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var row browserAuthenticationRow
		err = tx.Get(
			ctx,
			&row,
			`UPDATE browser_authentication_transactions
			SET updated_at = terminal.at, state = 'code_issued', handle_hash = NULL,
				browser_proof_hash = NULL, code_hash = ?,
				code_expires_at = LEAST(terminal.at + (? * interval '1 millisecond'), expires_at)
			FROM (SELECT ?::timestamptz AS at) AS terminal
			WHERE id = ?
				AND state_hash = ?
				AND state = 'authenticated'
				AND purpose = 'desktop_authorization'
				AND client_type = 'desktop'
				AND created_at <= terminal.at
				AND expires_at > terminal.at
			RETURNING `+browserAuthenticationColumns,
			input.CodeHash,
			input.CodeLifetime.Milliseconds(),
			at,
			transaction.ID.String(),
			input.StateHash,
		)
		if err != nil {
			return nil, translateError("browser_authentication_transaction", "", err)
		}

		value, err := row.model()
		if err != nil {
			return nil, err
		}

		encoded, err := model.EncodeAuditData(value.Auditable())
		if err != nil {
			return nil, err
		}
		if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt); err != nil {
			return nil, err
		}
		if model.ValidateDesktopAuthorizationCallback(value.CallbackURL) != nil || !value.CodeExpiresAt.Valid {
			return nil, fmt.Errorf("project issued desktop authorization: invalid result")
		}

		return &store.DesktopAuthorizationCodeIssued{CallbackURL: value.CallbackURL, CodeExpiresAt: value.CodeExpiresAt.Time}, nil
	})
}

func (s SQLBrowserAuthenticationStore) Cancel(ctx context.Context, input *store.DesktopAuthorizationCancellation) error {
	if input == nil ||
		!model.IsValidTokenHash(input.BindingHash) ||
		!model.IsValidTokenHash(input.StateHash) {
		return store.NewErrInvalidInput("browser_authentication_transaction", "cancellation", nil)
	}

	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "cancel desktop authorization", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (struct{}, error) {
		at, err := lockedBrowserAuthenticationTime(ctx, tx,
			`purpose = 'desktop_authorization' AND browser_proof_hash = ? AND state_hash = ? AND state IN ('bound', 'authenticated')`,
			input.BindingHash, input.StateHash)
		if err != nil {
			return struct{}{}, translateError("browser_authentication_transaction", "", err)
		}
		result, err := tx.Exec(ctx, `UPDATE browser_authentication_transactions
			SET updated_at = terminal.at, state = 'canceled', handle_hash = NULL,
				browser_proof_hash = NULL, state_hash = NULL, callback_url = NULL,
				code_challenge = NULL, proposed_public_jwk = NULL, proposed_key_thumbprint = NULL,
				desktop_release = NULL, desktop_build_id = NULL, desktop_platform = NULL,
				desktop_architecture = NULL, desktop_realtime_protocol = NULL, user_id = NULL,
				authentication_method = NULL, authentication_provider_id = NULL,
				external_identity_id = NULL, password_credential_id = NULL,
				password_credential_revision = NULL, authentication_strength = NULL,
				authenticated_at = NULL, mfa_completed_at = NULL, canceled_at = terminal.at
			FROM (SELECT ?::timestamptz AS at) AS terminal
			WHERE purpose = 'desktop_authorization'
				AND browser_proof_hash = ?
				AND state_hash = ?
				AND state IN ('bound', 'authenticated')
				AND created_at <= terminal.at
				AND expires_at > terminal.at`, at, input.BindingHash, input.StateHash)
		if err != nil {
			return struct{}{}, translateError("browser_authentication_transaction", "", err)
		}

		affected, err := result.RowsAffected()
		if err != nil {
			return struct{}{}, fmt.Errorf("read desktop authorization cancellation: %w", err)
		}
		if affected != 1 {
			return struct{}{}, store.NewErrNotFound("browser_authentication_transaction", "")
		}

		return struct{}{}, nil
	})
	return err
}

func (s SQLBrowserAuthenticationStore) ResolveDesktopAuthorizationExchange(ctx context.Context,
	input *store.DesktopAuthorizationExchangeProof,
) (*store.DesktopAuthorizationExchangeTarget, error) {
	if input == nil ||
		!model.IsValidTokenHash(input.CodeHash) ||
		!model.IsValidTokenHash(input.StateHash) ||
		!model.IsValidCredentialToken(input.CodeChallenge) ||
		input.Issuer == "" ||
		!model.IsValidDPoPKeyThumbprint(input.ExpectedKeyThumbprint) ||
		!model.IsValidDesktopRelease(input.DesktopRelease) ||
		!model.IsValidDesktopBuildID(input.DesktopBuildID) ||
		!input.DesktopPlatform.IsValid() ||
		!input.DesktopArchitecture.IsValid() ||
		input.DesktopRealtimeProtocol < 1 {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "exchange_proof", nil)
	}

	at, clockErr := databaseWallTime(ctx, s.GetMaster())
	if clockErr != nil {
		return nil, clockErr
	}
	row, err := getOne[struct {
		ID     string `db:"id"`
		UserID string `db:"user_id"`
	}](ctx, s.GetMaster(), "browser_authentication_transaction", "desktop_exchange",
		`SELECT id, user_id
		FROM browser_authentication_transactions
		WHERE code_hash = ?
			AND state_hash = ?
			AND code_challenge = ?
			AND issuer = ?
			AND proposed_key_thumbprint = ?
			AND desktop_release = ?
			AND desktop_build_id = ?
			AND desktop_platform = ?
			AND desktop_architecture = ?
			AND desktop_realtime_protocol = ?
			AND state = 'code_issued'
			AND created_at <= ?::timestamptz
			AND expires_at > ?::timestamptz
			AND code_expires_at > ?::timestamptz`,
		input.CodeHash,
		input.StateHash,
		input.CodeChallenge,
		input.Issuer,
		input.ExpectedKeyThumbprint,
		input.DesktopRelease,
		input.DesktopBuildID,
		input.DesktopPlatform,
		input.DesktopArchitecture,
		input.DesktopRealtimeProtocol,
		at, at, at,
	)
	if err != nil {
		return nil, err
	}

	id, err := model.ParseBrowserAuthenticationTransactionID(row.ID)
	if err != nil {
		return nil, invalidPersistedState("browser_authentication_transaction", "id", err)
	}

	userID, err := model.ParseUserID(row.UserID)
	if err != nil {
		return nil, invalidPersistedState("browser_authentication_transaction", "user_id", err)
	}

	return &store.DesktopAuthorizationExchangeTarget{ID: id, UserID: userID}, nil
}

// The caller holds the per-user session lock through the terminal transition.
// Session reuse derives current assurance from durable state, never a previously
// resolved Principal. Direct password authentication instead supplies the exact
// credential revision verified before entering this transaction.
func resolveDesktopAuthenticationProof(
	ctx context.Context,
	executor sqlxExecutor,
	input *store.DesktopAuthorizationAuthentication,
) (*model.Session, error) {
	var source *model.Session
	if input.SourceSessionID.IsValid() {
		at, err := databaseWallTime(ctx, executor)
		if err != nil {
			return nil, err
		}
		var row sessionRow
		if err = executor.Get(
			ctx,
			&row,
			`SELECT `+strings.Join(sessionSliceColumns(), ",")+`
			FROM sessions
			JOIN session_credentials credential ON credential.session_id = sessions.id
			WHERE sessions.id = ?
				AND sessions.user_id = ?
				AND sessions.client_type = 'web'
				AND sessions.archived_at IS NULL
				AND sessions.revoked_at IS NULL
				AND sessions.expires_at > ?::timestamptz
				AND sessions.idle_expires_at > ?::timestamptz
				AND credential.id = ?
				AND credential.kind = 'access'
				AND credential.archived_at IS NULL
				AND credential.revoked_at IS NULL
				AND credential.expires_at > ?::timestamptz`,
			input.SourceSessionID.String(),
			input.UserID.String(),
			at, at,
			input.SourceCredentialID.String(),
			at,
		); err != nil {
			return nil, translateError("session", "desktop_authentication", err)
		}

		session, err := row.model()
		if err != nil {
			return nil, err
		}
		if err := requireSessionAuthenticationGeneration(ctx, executor, session); err != nil {
			return nil, err
		}
		if session.MFARecoveryRequired {
			return nil, store.ErrMFAReenrollmentRequired
		}
		if session.MFAEnrollmentRequired {
			return nil, store.ErrMFAEnrollmentRequired
		}

		source = session
		input.AuthenticationMethod = session.AuthenticationMethod
		input.AuthenticationProviderID = session.AuthenticationProviderID
		input.ExternalIdentityID = session.ExternalIdentityID
		input.AuthenticationStrength = session.AuthenticationStrength
		if err := requireDesktopAuthenticationPath(
			ctx,
			executor,
			input.AuthenticationMethod,
			input.AuthenticationProviderID,
			input.Capabilities,
		); err != nil {
			return nil, err
		}

		if session.AuthenticationMethod == "password" {
			var current struct {
				ID       string `db:"id"`
				Revision int64  `db:"revision"`
			}
			if err := executor.Get(
				ctx,
				&current,
				`SELECT id, revision FROM password_credentials WHERE user_id = ? AND archived_at IS NULL`,
				input.UserID.String(),
			); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, store.ErrPasswordCredentialChanged
				}
				return nil, fmt.Errorf("resolve session password proof: %w", err)
			}

			input.PasswordProof = store.PasswordCredentialProof{ID: model.PasswordCredentialID(current.ID), Revision: current.Revision}
		}
	}

	if input.AuthenticationMethod == "password" {
		if err := requireCurrentPasswordProof(ctx, executor, input.UserID, input.PasswordProof); err != nil {
			return nil, err
		}
	}

	return source, nil
}

func requireDesktopAuthenticationPath(
	ctx context.Context,
	executor sqlxExecutor,
	method, providerID string,
	capabilities store.AccessDeploymentCapabilities,
) error {
	if !validAccessDeploymentCapabilities(capabilities) {
		return store.NewErrInvalidInput("browser_authentication_transaction", "capabilities", nil)
	}

	if providerID != "" {
		if _, available := capabilities.Providers[providerID]; !available {
			return store.ErrAuthenticationMethodDisabled
		}
	}

	return requireCurrentAuthenticationMethod(ctx, executor, method, providerID)
}

func validateDesktopAuthorizationAuthentication(input *store.DesktopAuthorizationAuthentication) error {
	validSelector := input != nil &&
		((model.IsValidTokenHash(input.BindingHash) && input.TransactionID.IsZero()) ||
			(input.BindingHash == "" && input.TransactionID.IsValid()))
	if !validSelector ||
		!input.UserID.IsValid() ||
		!input.AuthenticationStrength.IsValid() ||
		(input.AuthenticatedAt.IsZero() && input.AuthenticationProviderID == "") ||
		!validAccessDeploymentCapabilities(input.Capabilities) {
		return store.NewErrInvalidInput("browser_authentication_transaction", "authentication", nil)
	}

	usingSession := !input.SourceSessionID.IsZero() || !input.SourceCredentialID.IsZero()
	if usingSession {
		if !input.SourceSessionID.IsValid() || !input.SourceCredentialID.IsValid() || input.PasswordProof != (store.PasswordCredentialProof{}) {
			return store.NewErrInvalidInput("browser_authentication_transaction", "source_session", nil)
		}
	} else if input.AuthenticationMethod == "password" {
		if !input.PasswordProof.IsValid() {
			return store.ErrPasswordCredentialChanged
		}
	} else if input.PasswordProof != (store.PasswordCredentialProof{}) {
		return store.NewErrInvalidInput("browser_authentication_transaction", "password_proof", nil)
	}

	if input.AuthenticationMethod == "password" {
		if input.AuthenticationProviderID != "" || !input.ExternalIdentityID.IsZero() {
			return store.NewErrInvalidInput("browser_authentication_transaction", "authentication_path", nil)
		}
	} else if !model.IsValidIdentityProviderID(input.AuthenticationProviderID) || !input.ExternalIdentityID.IsValid() {
		return store.NewErrInvalidInput("browser_authentication_transaction", "authentication_path", nil)
	}

	if (input.AuthenticationStrength == model.AuthenticationSingleFactor && input.MFACompletedAt.Valid) ||
		(input.AuthenticationStrength == model.AuthenticationMultiFactor &&
			(!input.MFACompletedAt.Valid || input.MFACompletedAt.Time.Before(input.AuthenticatedAt))) {
		return store.NewErrInvalidInput("browser_authentication_transaction", "mfa_completed_at", nil)
	}

	return nil
}

func validateDesktopAuthorizationCodeIssue(input *store.DesktopAuthorizationCodeIssue) error {
	if input == nil ||
		!model.IsValidTokenHash(input.BindingHash) ||
		!model.IsValidTokenHash(input.StateHash) ||
		!model.IsValidTokenHash(input.CodeHash) ||
		!input.ExpectedUserID.IsValid() ||
		input.CodeLifetime <= 0 ||
		input.CodeLifetime > model.DesktopAuthorizationCodeLifetime ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() ||
		!validAccessDeploymentCapabilities(input.Capabilities) {
		return store.NewErrInvalidInput("browser_authentication_transaction", "code_issue", nil)
	}

	return nil
}

func (row browserAuthenticationRow) model() (*model.BrowserAuthenticationTransaction, error) {
	id, err := model.ParseBrowserAuthenticationTransactionID(row.ID)
	if err != nil {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "id", row.ID)
	}

	institutionID, err := model.ParseInstitutionID(row.InstitutionID)
	if err != nil {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "institution_id", row.InstitutionID)
	}

	value := &model.BrowserAuthenticationTransaction{
		ID:                           id,
		CreatedAt:                    row.CreatedAt.UTC(),
		UpdatedAt:                    row.UpdatedAt.UTC(),
		Purpose:                      model.BrowserAuthenticationPurpose(row.Purpose),
		State:                        model.BrowserAuthenticationState(row.State),
		InstitutionID:                institutionID,
		Issuer:                       row.Issuer,
		HandleHash:                   row.HandleHash.String,
		BrowserProofHash:             row.BrowserProofHash.String,
		InvitationClaimHash:          row.InvitationClaimHash.String,
		StateHash:                    row.StateHash.String,
		CallbackURL:                  row.CallbackURL.String,
		CodeChallenge:                row.CodeChallenge.String,
		ExpectedAuthenticationMethod: row.ExpectedAuthenticationMethod,
		ExpectedProviderID:           row.ExpectedProviderID.String,
		ClientType:                   model.SessionClientType(row.ClientType),
		DeviceID:                     row.DeviceID,
		DeviceName:                   row.DeviceName,
		ProposedKeyThumbprint:        row.ProposedKeyThumbprint.String,
		DesktopRelease:               row.DesktopRelease.String,
		DesktopBuildID:               row.DesktopBuildID.String,
		DesktopPlatform:              model.DesktopPlatform(row.DesktopPlatform.String),
		DesktopArchitecture:          model.DesktopArchitecture(row.DesktopArchitecture.String),
		DesktopRealtimeProtocol:      int(row.DesktopRealtimeProtocol.Int64),
		ExpiresAt:                    row.ExpiresAt.UTC(),
		AuthenticationMethod:         row.AuthenticationMethod.String,
		AuthenticationProviderID:     row.AuthenticationProviderID.String,
		ExternalIdentityID:           model.ExternalIdentityID(row.ExternalIdentityID.String),
		PasswordCredentialID:         model.PasswordCredentialID(row.PasswordCredentialID.String),
		PasswordCredentialRevision:   row.PasswordCredentialRevision.Int64,
		AuthenticationStrength:       model.AuthenticationStrength(row.AuthenticationStrength.String),
		AuthenticatedAt:              OptionalTimeFromNullTime(row.AuthenticatedAt),
		MFACompletedAt:               OptionalTimeFromNullTime(row.MFACompletedAt),
		CodeHash:                     row.CodeHash.String,
		CodeExpiresAt:                OptionalTimeFromNullTime(row.CodeExpiresAt),
		CanceledAt:                   OptionalTimeFromNullTime(row.CanceledAt),
		DeniedAt:                     OptionalTimeFromNullTime(row.DeniedAt),
		DenialReason:                 model.DesktopAuthorizationDenialReason(row.DenialReason.String),
		ExchangedAt:                  OptionalTimeFromNullTime(row.ExchangedAt),
		CompletedAt:                  OptionalTimeFromNullTime(row.CompletedAt),
		ExpiredAt:                    OptionalTimeFromNullTime(row.ExpiredAt),
	}
	if len(row.ProposedPublicJWK) != 0 {
		if err = json.Unmarshal(row.ProposedPublicJWK, &value.ProposedPublicJWK); err != nil {
			return nil, store.NewErrInvalidInput("browser_authentication_transaction", "proposed_public_jwk", nil)
		}
	}

	if row.InvitationID.Valid {
		value.InvitationID, err = model.ParseInvitationID(row.InvitationID.String)
		if err != nil {
			return nil, store.NewErrInvalidInput("browser_authentication_transaction", "invitation_id", row.InvitationID.String)
		}
	}

	if row.UserID.Valid {
		value.UserID, err = model.ParseUserID(row.UserID.String)
		if err != nil {
			return nil, store.NewErrInvalidInput("browser_authentication_transaction", "user_id", row.UserID.String)
		}
	}

	if err = validatePersistedModel("browser_authentication_transaction", value); err != nil {
		return nil, err
	}

	return value, nil
}

// Maintain runs on every node; SKIP LOCKED row claims make concurrent passes
// safe without a job or ledger. Protocol writes deliberately leave expiry and
// purge to this pass instead of scanning opportunistically.
func (s SQLBrowserAuthenticationStore) Maintain(ctx context.Context, limit int) (*store.BrowserAuthenticationMaintenanceResult, error) {
	if limit < 1 || limit > 1000 {
		return nil, store.NewErrInvalidInput("browser_authentication_transaction", "maintenance_limit", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "maintain browser authentications", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.BrowserAuthenticationMaintenanceResult, error) {
		const deadline = `CASE WHEN state = 'code_issued' THEN LEAST(expires_at, code_expires_at) ELSE expires_at END`
		const live = `state IN ('pending', 'bound', 'authenticated', 'code_issued')`
		const terminal = `state IN ('canceled', 'denied', 'exchanged', 'completed', 'expired')`
		retentionMS := model.BrowserAuthenticationRetention.Milliseconds()

		// The first read selects candidates. Recheck them after SKIP LOCKED.
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var expiring []string
		if err = tx.Select(ctx, &expiring, `SELECT id FROM browser_authentication_transactions
			WHERE `+live+` AND (`+deadline+`) <= ?
			ORDER BY `+deadline+`, id LIMIT ? FOR UPDATE SKIP LOCKED`, at, limit); err != nil {
			return nil, fmt.Errorf("lock expiring browser authentication transactions: %w", err)
		}
		at, err = databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var expired int
		if err = tx.Get(ctx, &expired, `WITH changed AS (
			UPDATE browser_authentication_transactions
			SET state = 'expired', updated_at = (`+deadline+`), handle_hash = NULL,
				browser_proof_hash = NULL, state_hash = NULL, invitation_claim_hash = NULL,
				callback_url = NULL, code_challenge = NULL, code_hash = NULL,
				proposed_public_jwk = NULL, proposed_key_thumbprint = NULL,
				desktop_release = NULL, desktop_build_id = NULL, desktop_platform = NULL,
				desktop_architecture = NULL, desktop_realtime_protocol = NULL,
				code_expires_at = NULL, expired_at = (`+deadline+`)
			WHERE id = ANY(?) AND `+live+` AND (`+deadline+`) <= ?
			RETURNING 1
		) SELECT COUNT(*) FROM changed`, pq.Array(expiring), at); err != nil {
			return nil, fmt.Errorf("expire browser authentication transactions: %w", err)
		}

		var purging []string
		if err = tx.Select(ctx, &purging, `SELECT id FROM browser_authentication_transactions
			WHERE `+terminal+` AND updated_at <= ?::timestamptz - (? * interval '1 millisecond')
			ORDER BY updated_at, id LIMIT ? FOR UPDATE SKIP LOCKED`, at, retentionMS, limit); err != nil {
			return nil, fmt.Errorf("lock retained browser authentication transactions: %w", err)
		}
		at, err = databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var purged int
		if err = tx.Get(ctx, &purged, `WITH removed AS (
			DELETE FROM browser_authentication_transactions
			WHERE id = ANY(?) AND `+terminal+` AND updated_at <= ?::timestamptz - (? * interval '1 millisecond')
			RETURNING 1
		) SELECT COUNT(*) FROM removed`, pq.Array(purging), at, retentionMS); err != nil {
			return nil, fmt.Errorf("purge browser authentication transactions: %w", err)
		}

		var more bool
		if err = tx.Get(ctx, &more, `SELECT EXISTS (
			SELECT 1 FROM browser_authentication_transactions WHERE `+live+` AND (`+deadline+`) <= ?
		) OR EXISTS (
			SELECT 1 FROM browser_authentication_transactions
			WHERE `+terminal+` AND updated_at <= ?::timestamptz - (? * interval '1 millisecond')
		)`, at, at, retentionMS); err != nil {
			return nil, fmt.Errorf("inspect remaining browser authentication maintenance: %w", err)
		}

		return &store.BrowserAuthenticationMaintenanceResult{Expired: expired, Purged: purged, More: more}, nil
	})
}

var _ store.BrowserAuthenticationStore = (*SQLBrowserAuthenticationStore)(nil)
