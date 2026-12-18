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
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const (
	externalLoginStateRetention       = 24 * time.Hour
	externalLoginStateLifetimeMinimum = time.Minute
	externalLoginStateLifetimeMaximum = 30 * time.Minute
)

// SQLExternalLoginStateStore implements store.ExternalLoginStateStore on
// external_login_states. Consumption is one conditional UPDATE of an
// unconsumed, unexpired state, so a provider callback succeeds once.
type SQLExternalLoginStateStore struct {
	*SQLStore
	statesQuery sq.SelectBuilder
}

type externalLoginStateRow struct {
	ID                                 string         `db:"id"`
	CreatedAt                          time.Time      `db:"created_at"`
	UpdatedAt                          time.Time      `db:"updated_at"`
	Provider                           string         `db:"provider"`
	Purpose                            string         `db:"purpose"`
	TargetUserID                       sql.NullString `db:"target_user_id"`
	SessionID                          sql.NullString `db:"session_id"`
	SessionCredentialID                sql.NullString `db:"session_credential_id"`
	ExternalIdentityID                 sql.NullString `db:"external_identity_id"`
	InvitationID                       sql.NullString `db:"invitation_id"`
	BrowserAuthenticationTransactionID sql.NullString `db:"browser_authentication_transaction_id"`
	AuditEventID                       sql.NullString `db:"audit_event_id"`
	StateHash                          string         `db:"state_hash"`
	BindingHash                        string         `db:"binding_hash"`
	ReturnTo                           string         `db:"return_to"`
	ClientType                         string         `db:"client_type"`
	DeviceID                           string         `db:"device_id"`
	DeviceName                         string         `db:"device_name"`
	ExpiresAt                          time.Time      `db:"expires_at"`
	ConsumedAt                         sql.NullTime   `db:"consumed_at"`
}

func externalLoginStateSliceColumns() []string {
	return []string{
		"external_login_states.id",
		"external_login_states.created_at",
		"external_login_states.updated_at",
		"external_login_states.provider",
		"external_login_states.purpose",
		"external_login_states.target_user_id",
		"external_login_states.session_id",
		"external_login_states.session_credential_id",
		"external_login_states.external_identity_id",
		"external_login_states.invitation_id",
		"external_login_states.browser_authentication_transaction_id",
		"external_login_states.audit_event_id",
		"external_login_states.state_hash",
		"external_login_states.binding_hash",
		"external_login_states.return_to",
		"external_login_states.client_type",
		"external_login_states.device_id",
		"external_login_states.device_name",
		"external_login_states.expires_at",
		"external_login_states.consumed_at",
	}
}

func newSQLExternalLoginStateStore(sqlStore *SQLStore) store.ExternalLoginStateStore {
	s := &SQLExternalLoginStateStore{SQLStore: sqlStore}
	s.statesQuery = s.getQueryBuilder().
		Select(externalLoginStateSliceColumns()...).
		From("external_login_states")
	return s
}

// Save stores a new external login state that expires after the input lifetime.
func (s SQLExternalLoginStateStore) Save(ctx context.Context, input *store.ExternalLoginStateCreation) (*model.ExternalLoginState, error) {
	state := input.State
	lifetime := input.Lifetime
	if state != nil && state.Purpose == model.ExternalAuthenticationPurposeInvitationAdmission {
		return nil, store.NewErrInvalidInput("external_login_state", "purpose", nil)
	}
	return s.save(ctx, state, lifetime, "external login state save", nil)
}

// SaveInvitationAdmission stores a new external login state bound to the invitation claim digest in the input.
func (s SQLExternalLoginStateStore) SaveInvitationAdmission(
	ctx context.Context,
	input *store.ExternalLoginStateInvitationAdmission,
) (*model.ExternalLoginState, error) {
	state := input.State
	lifetime := input.Lifetime
	claimHash := input.ClaimHash
	if state == nil ||
		state.Purpose != model.ExternalAuthenticationPurposeInvitationAdmission ||
		!state.InvitationID.IsZero() ||
		!model.IsValidTokenHash(claimHash) {
		return nil, store.NewErrInvalidInput("external_login_state", "invitation_admission", nil)
	}

	return s.save(
		ctx,
		state,
		lifetime,
		"external invitation admission state save",
		func(ctx context.Context, tx *sqlxTxWrapper, candidate *model.ExternalLoginState) (time.Time, error) {
			var invitation struct {
				ID            string       `db:"id"`
				CreatedAt     time.Time    `db:"created_at"`
				ExpiresAt     time.Time    `db:"expires_at"`
				IntendedEndAt sql.NullTime `db:"intended_end_at"`
			}
			if err := tx.Get(ctx, &invitation, `SELECT id, created_at, expires_at, intended_end_at
				FROM invitations WHERE claim_hash = ? AND state = 'pending' FOR SHARE`, claimHash); err != nil {
				return time.Time{}, translateError("invitation", "claim", err)
			}
			at, err := databaseWallTime(ctx, tx)
			if err != nil {
				return time.Time{}, err
			}
			// Only the deadlines decide. The invitation was dated by the clock
			// of the node that issued it, so one a moment ahead of the database
			// must not read as not yet issued: it is committed and pending.
			if !at.Before(invitation.ExpiresAt) ||
				(invitation.IntendedEndAt.Valid && !at.Before(invitation.IntendedEndAt.Time)) {
				return time.Time{}, store.NewErrNotFound("invitation", "claim")
			}
			parsed, err := parsePersistedID("invitation", "id", invitation.ID, model.ParseInvitationID)
			if err != nil {
				return time.Time{}, err
			}
			candidate.InvitationID = parsed
			return at, nil
		},
	)
}

func (s SQLExternalLoginStateStore) save(
	ctx context.Context,
	state *model.ExternalLoginState,
	lifetime time.Duration,
	operation string,
	prepare func(context.Context, *sqlxTxWrapper, *model.ExternalLoginState) (time.Time, error),
) (*model.ExternalLoginState, error) {
	if state == nil ||
		lifetime < externalLoginStateLifetimeMinimum ||
		lifetime > externalLoginStateLifetimeMaximum ||
		lifetime%time.Millisecond != 0 {
		return nil, store.NewErrInvalidInput("external_login_state", "value", nil)
	}

	if !state.ID.IsZero() ||
		!state.CreatedAt.IsZero() ||
		!state.UpdatedAt.IsZero() ||
		!state.ExpiresAt.IsZero() ||
		state.ConsumedAt.Valid {
		return nil, store.NewErrInvalidInput("external_login_state", "id", state.ID.String())
	}

	candidate := *state
	return runSQLTransaction(ctx, s.GetMaster().Begin, operation, func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.ExternalLoginState, error) {
		var databaseNow time.Time
		var err error
		if prepare == nil {
			databaseNow, err = databaseWallTime(ctx, tx)
		} else {
			databaseNow, err = prepare(ctx, tx, &candidate)
		}
		if err != nil {
			return nil, fmt.Errorf("prepare external login state: %w", err)
		}
		databaseNow = model.TimeUTC(databaseNow)

		candidate.ExpiresAt = databaseNow.Add(lifetime)
		candidate.PrepareCreate(model.NewExternalLoginStateID(), databaseNow)
		if err := candidate.Validate(); err != nil {
			return nil, err
		}

		row := newExternalLoginStateRow(&candidate)
		if _, err := tx.NamedExec(ctx, `
			INSERT INTO external_login_states (
				id, created_at, updated_at, provider, purpose, target_user_id, session_id,
				session_credential_id, external_identity_id, invitation_id,
				browser_authentication_transaction_id, audit_event_id, state_hash, binding_hash,
				return_to, client_type, device_id, device_name, expires_at, consumed_at
			)
			VALUES (
				:id, :created_at, :updated_at, :provider, :purpose, :target_user_id, :session_id,
				:session_credential_id, :external_identity_id, :invitation_id,
				:browser_authentication_transaction_id, :audit_event_id, :state_hash, :binding_hash,
				:return_to, :client_type, :device_id, :device_name, :expires_at, :consumed_at
			)`, &row); err != nil {
			return nil, fmt.Errorf(
				"save external login state: %w",
				translateError("external_login_state", candidate.ID.String(), err),
			)
		}

		return &candidate, nil
	})
}

func (s SQLExternalLoginStateStore) GetByStateHash(
	ctx context.Context,
	stateHash string,
) (*model.ExternalLoginState, error) {

	query := s.statesQuery.Where(sq.Eq{
		"external_login_states.state_hash": stateHash,
	})
	row, readErr := getOneBuilder[externalLoginStateRow](ctx, s.GetMaster(), "external_login_state", "", query)
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// Consume consumes the external login state named by the input provider, state hash and browser binding hash exactly once.
func (s SQLExternalLoginStateStore) Consume(
	ctx context.Context,
	input *store.ExternalLoginStateConsumption,
) (*model.ExternalLoginState, error) {
	provider := input.Provider
	stateHash := input.StateHash
	bindingHash := input.BindingHash
	return runSQLTransaction(ctx, s.GetMaster().Begin, "consume external login state", func(
		ctx context.Context, tx *sqlxTxWrapper,
	) (*model.ExternalLoginState, error) {
		var id string
		if err := tx.Get(ctx, &id, `SELECT id FROM external_login_states
			WHERE provider = ? AND state_hash = ? AND binding_hash = ? AND consumed_at IS NULL
			FOR UPDATE`, provider, stateHash, bindingHash); err != nil {
			return nil, translateError("external_login_state", "", err)
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var row externalLoginStateRow
		err = tx.Get(
			ctx,
			&row,
			`
		UPDATE external_login_states
		SET updated_at = consumed.at, consumed_at = consumed.at
		FROM (SELECT ?::timestamptz AS at) AS consumed
		WHERE provider = ?
			AND state_hash = ?
			AND binding_hash = ?
			AND consumed_at IS NULL
			AND created_at <= consumed.at
			AND expires_at > consumed.at
		RETURNING id, created_at, updated_at, provider, purpose, target_user_id, session_id,
			session_credential_id, external_identity_id, invitation_id,
			browser_authentication_transaction_id, audit_event_id, state_hash, binding_hash,
			return_to, client_type, device_id, device_name, expires_at, consumed_at`,
			at,
			provider,
			stateHash,
			bindingHash,
		)
		if err != nil {
			return nil, translateError("external_login_state", "", err)
		}

		return row.model()
	})
}

func (s SQLExternalLoginStateStore) Maintain(ctx context.Context, limit int) (*store.ExternalLoginStateMaintenanceResult, error) {
	if limit < 1 || limit > 1000 {
		return nil, store.NewErrInvalidInput("external_login_state", "maintenance_limit", limit)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "maintain external login states", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.ExternalLoginStateMaintenanceResult, error) {
		pausesPurged, pausesTerminalized, err := sweepExternalSecondFactorStates(ctx, tx, limit)
		if err != nil {
			return nil, fmt.Errorf("sweep external second factor states: %w", err)
		}
		// Choose a bounded set without waiting on another maintenance pass.
		// The audit update and purge check their locked candidates again.
		const auditable = `state.purpose IN ('connect', 'reauthenticate') AND audit.status = 'attempt'`
		const unreferenced = `NOT EXISTS (SELECT 1 FROM external_second_factor_states pause WHERE pause.external_login_state_id = state.id)`
		retentionMS := externalLoginStateRetention.Milliseconds()
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var terminalizing []string
		if err = tx.Select(ctx, &terminalizing, `SELECT state.id FROM external_login_states state
			JOIN audit_events audit ON audit.id = state.audit_event_id
			WHERE `+auditable+` AND state.expires_at <= ?
			ORDER BY state.expires_at, state.id FOR UPDATE OF state SKIP LOCKED LIMIT ?`, at, limit); err != nil {
			return nil, fmt.Errorf("lock abandoned external login states: %w", err)
		}
		var audits []string
		if err = tx.Select(ctx, &audits, `SELECT audit.id FROM audit_events audit
			WHERE audit.status = 'attempt' AND audit.id IN (
				SELECT state.audit_event_id FROM external_login_states state WHERE state.id = ANY(?)
			) ORDER BY audit.id FOR UPDATE SKIP LOCKED`, pq.Array(terminalizing)); err != nil {
			return nil, fmt.Errorf("lock abandoned external login audits: %w", err)
		}
		at, err = databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var terminalized int
		if err = tx.Get(ctx, &terminalized, `WITH completed AS (
			UPDATE audit_events audit SET updated_at = GREATEST(audit.updated_at, ?::timestamptz), status = 'fail',
				error_code = 'authentication.external.expired'
			FROM external_login_states state
			WHERE state.id = ANY(?) AND audit.id = ANY(?) AND audit.id = state.audit_event_id
				AND `+auditable+` AND state.expires_at <= ?
			RETURNING audit.id
		) SELECT COUNT(*) FROM completed`, at, pq.Array(terminalizing), pq.Array(audits), at); err != nil {
			return nil, fmt.Errorf("terminalize abandoned external provider connections: %w", err)
		}

		var purging []string
		if err = tx.Select(ctx, &purging, `SELECT state.id FROM external_login_states state
			WHERE `+unreferenced+` AND state.expires_at <= ?::timestamptz - (? * interval '1 millisecond')
			ORDER BY state.expires_at, state.id FOR UPDATE SKIP LOCKED LIMIT ?`, at, retentionMS, limit); err != nil {
			return nil, fmt.Errorf("lock retained external login states: %w", err)
		}
		at, err = databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		var purged int
		if err = tx.Get(ctx, &purged, `WITH removed AS (
			DELETE FROM external_login_states state
			WHERE state.id = ANY(?) AND `+unreferenced+` AND state.expires_at <= ?::timestamptz - (? * interval '1 millisecond')
			RETURNING state.id
		) SELECT COUNT(*) FROM removed`, pq.Array(purging), at, retentionMS); err != nil {
			return nil, fmt.Errorf("purge retained external login states: %w", err)
		}

		var more bool
		if err = tx.Get(ctx, &more, `SELECT EXISTS (
			SELECT 1 FROM external_login_states state JOIN audit_events audit ON audit.id = state.audit_event_id
			WHERE `+auditable+` AND state.expires_at <= ?
		) OR EXISTS (
			SELECT 1 FROM external_login_states state
			WHERE `+unreferenced+` AND state.expires_at <= ?::timestamptz - (? * interval '1 millisecond')
		)`, at, at, retentionMS); err != nil {
			return nil, fmt.Errorf("inspect external login state maintenance: %w", err)
		}

		return &store.ExternalLoginStateMaintenanceResult{
			Terminalized: terminalized + pausesTerminalized,
			Purged:       purged + pausesPurged,
			More:         more || pausesPurged == limit,
		}, nil
	})
}

func newExternalLoginStateRow(
	state *model.ExternalLoginState,
) externalLoginStateRow {
	return externalLoginStateRow{
		ID:        state.ID.String(),
		CreatedAt: UTCTime(state.CreatedAt),
		UpdatedAt: UTCTime(state.UpdatedAt),
		Provider:  state.Provider,
		Purpose:   string(state.Purpose),
		SessionID: sql.NullString{String: state.SessionID.String(), Valid: !state.SessionID.IsZero()},
		SessionCredentialID: sql.NullString{
			String: state.SessionCredentialID.String(),
			Valid:  !state.SessionCredentialID.IsZero(),
		},
		ExternalIdentityID: sql.NullString{String: state.ExternalIdentityID.String(), Valid: !state.ExternalIdentityID.IsZero()},
		TargetUserID:       sql.NullString{String: state.TargetUserID.String(), Valid: !state.TargetUserID.IsZero()},
		InvitationID:       sql.NullString{String: state.InvitationID.String(), Valid: !state.InvitationID.IsZero()},
		BrowserAuthenticationTransactionID: sql.NullString{
			String: state.BrowserAuthenticationTransactionID.String(),
			Valid:  !state.BrowserAuthenticationTransactionID.IsZero(),
		},
		AuditEventID: sql.NullString{String: state.AuditEventID, Valid: state.AuditEventID != ""},
		StateHash:    state.StateHash,
		BindingHash:  state.BindingHash,
		ReturnTo:     state.ReturnTo,
		ClientType:   string(state.ClientType),
		DeviceID:     state.DeviceID,
		DeviceName:   state.DeviceName,
		ExpiresAt:    UTCTime(state.ExpiresAt),
		ConsumedAt:   NullTimeFromOptional(state.ConsumedAt),
	}
}

func (row externalLoginStateRow) model() (*model.ExternalLoginState, error) {
	id, err := parsePersistedID("external_login_state", "id", row.ID, model.ParseExternalLoginStateID)
	if err != nil {
		return nil, err
	}

	value := &model.ExternalLoginState{
		ID:           id,
		CreatedAt:    row.CreatedAt.UTC(),
		UpdatedAt:    row.UpdatedAt.UTC(),
		Provider:     row.Provider,
		Purpose:      model.ExternalAuthenticationPurpose(row.Purpose),
		AuditEventID: row.AuditEventID.String,
		StateHash:    row.StateHash,
		BindingHash:  row.BindingHash,
		ReturnTo:     row.ReturnTo,
		ClientType:   model.SessionClientType(row.ClientType),
		DeviceID:     row.DeviceID,
		DeviceName:   row.DeviceName,
		ExpiresAt:    row.ExpiresAt.UTC(),
		ConsumedAt:   OptionalTimeFromNullTime(row.ConsumedAt),
	}
	target, err := parseNullablePersistedID("external_login_state", "target_user_id", row.TargetUserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	value.SessionID, err = parseNullablePersistedID("external_login_state", "session_id", row.SessionID, model.ParseSessionID)
	if err != nil {
		return nil, err
	}

	value.SessionCredentialID, err = parseNullablePersistedID(
		"external_login_state",
		"session_credential_id",
		row.SessionCredentialID,
		model.ParseSessionCredentialID,
	)
	if err != nil {
		return nil, err
	}

	value.ExternalIdentityID, err = parseNullablePersistedID(
		"external_login_state",
		"external_identity_id",
		row.ExternalIdentityID,
		model.ParseExternalIdentityID,
	)
	if err != nil {
		return nil, err
	}

	value.TargetUserID = target
	invitationID, err := parseNullablePersistedID("external_login_state", "invitation_id", row.InvitationID, model.ParseInvitationID)
	if err != nil {
		return nil, err
	}

	value.InvitationID = invitationID
	browserTransactionID, err := parseNullablePersistedID(
		"external_login_state",
		"browser_authentication_transaction_id",
		row.BrowserAuthenticationTransactionID,
		model.ParseBrowserAuthenticationTransactionID,
	)
	if err != nil {
		return nil, err
	}

	value.BrowserAuthenticationTransactionID = browserTransactionID
	if err := validatePersistedModel("external_login_state", value); err != nil {
		return nil, err
	}

	return value, nil
}

var _ store.ExternalLoginStateStore = (*SQLExternalLoginStateStore)(nil)
