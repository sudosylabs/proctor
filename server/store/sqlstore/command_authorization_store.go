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
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func validCommandAuthorization(authority *store.CommandAuthorization) bool {
	if authority == nil {
		return true
	}

	if authority.Principal.Validate() != nil ||
		!authority.ScopeType.IsValid() ||
		!model.IsValidOpaqueID(authority.ScopeID) ||
		len(authority.Actions) == 0 {
		return false
	}

	if !authority.ClassMemberID.IsZero() && !authority.ClassMemberID.IsValid() ||
		!authority.RecipientUserID.IsZero() && !authority.RecipientUserID.IsValid() {
		return false
	}

	for _, action := range append(append([]model.Action(nil), authority.Actions...), authority.DelegatedActions...) {
		if _, known := model.DefinitionForAction(action); !known {
			return false
		}
	}

	return true
}

func lockCommandAuthorization(ctx context.Context, tx *sqlxTxWrapper, authority *store.CommandAuthorization) error {
	if authority == nil {
		return nil
	}

	expiresAt, err := lockPrincipalCredential(ctx, tx, authority.Principal)
	if err != nil {
		return err
	}

	at, err := checkLockedPrincipalCredential(ctx, tx, expiresAt)
	if err != nil {
		return err
	}
	var grants []effectiveWindows
	lockGrant := func(action model.Action, scopeType model.RoleScopeType, scopeID string, delegate bool) error {
		windows, lockErr := lockPrincipalActionAtScope(ctx, tx, authority.Principal, action, scopeType, scopeID, at, delegate)
		if lockErr != nil {
			return lockErr
		}
		grants = append(grants, windows)
		return nil
	}

	recipientUserID := authority.RecipientUserID
	if authority.ClassMemberID.IsValid() {
		var resolvedUserID string
		if err = tx.Get(
			ctx,
			&resolvedUserID,
			`SELECT user_id FROM class_members WHERE id = ? AND archived_at IS NULL`,
			authority.ClassMemberID.String(),
		); err != nil {
			return translateError("class_member", authority.ClassMemberID.String(), err)
		}

		resolved, parseErr := model.ParseUserID(resolvedUserID)
		if parseErr != nil {
			return invalidPersistedState("class_member", "user_id", parseErr)
		}
		if recipientUserID.IsValid() && recipientUserID != resolved {
			return store.NewErrConflict("class_member", "user", nil)
		}

		recipientUserID = resolved
	}

	if recipientUserID.IsValid() && recipientUserID != authority.Principal.UserID {
		var lockedUserID string
		if err = tx.Get(
			ctx,
			&lockedUserID,
			`SELECT id FROM users WHERE id = ? AND archived_at IS NULL FOR SHARE`,
			recipientUserID.String(),
		); err != nil {
			return translateError("user", recipientUserID.String(), err)
		}
	}

	needsHierarchy := authority.ScopeType == model.RoleScopeAcademicUnit ||
		authority.ScopeType == model.RoleScopeClass ||
		authority.ClassMemberID.IsValid()
	if needsHierarchy {
		if err = lockAcademicUnitHierarchy(ctx, tx); err != nil {
			return err
		}
	}

	if authority.ClassMemberID.IsValid() {
		var relationship struct {
			ClassID string `db:"class_id"`
			UserID  string `db:"user_id"`
		}
		if err = tx.Get(
			ctx,
			&relationship,
			`SELECT class_id, user_id FROM class_members WHERE id = ? AND archived_at IS NULL FOR SHARE`,
			authority.ClassMemberID.String(),
		); err != nil {
			return translateError("class_member", authority.ClassMemberID.String(), err)
		}

		if relationship.UserID != recipientUserID.String() {
			return store.NewErrConflict("class_member", "user", nil)
		}

		if err = lockGrant(model.ActionClassMembersManage, model.RoleScopeClass, relationship.ClassID, false); err != nil {
			return err
		}
	}

	for _, action := range authority.Actions {
		if err = lockGrant(action, authority.ScopeType, authority.ScopeID, false); err != nil {
			return err
		}
	}

	for _, action := range authority.DelegatedActions {
		if err = lockGrant(action, authority.ScopeType, authority.ScopeID, true); err != nil {
			return err
		}
	}

	at, err = checkLockedPrincipalCredential(ctx, tx, expiresAt)
	if err != nil {
		return err
	}
	for _, windows := range grants {
		if !windows.currentAt(at) {
			return store.NewErrConflict("authorization", "authority", nil)
		}
	}

	return nil
}

func lockPrincipalCredential(ctx context.Context, tx *sqlxTxWrapper, principal model.Principal) (time.Time, error) {
	if principal.Validate() != nil {
		return time.Time{}, store.NewErrInvalidInput("authorization", "principal", nil)
	}

	var active bool
	if err := tx.Get(
		ctx,
		&active,
		`SELECT true FROM users WHERE id = ? AND archived_at IS NULL AND disabled_at IS NULL FOR SHARE`,
		principal.UserID.String(),
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, store.NewErrConflict("authorization", "authority", nil)
		}
		return time.Time{}, err
	}

	state, stateErr := getMFARecoveryState(ctx, tx, principal.UserID)
	if stateErr != nil {
		return time.Time{}, stateErr
	}

	if state.ReenrollmentRequired ||
		(principal.CredentialType == model.CredentialSessionAccess && principal.AuthenticationGeneration != state.Generation) {
		return time.Time{}, store.NewErrConflict("authorization", "credential", nil)
	}

	var expiresAt time.Time
	var err error
	switch principal.CredentialType {
	case model.CredentialSessionAccess:
		if _, err = tx.Exec(ctx, `SELECT id FROM sessions WHERE id = ? AND user_id = ? FOR SHARE`,
			principal.SessionID.String(), principal.UserID.String()); err != nil {
			return time.Time{}, fmt.Errorf("lock authorization Session: %w", err)
		}
		err = tx.Get(
			ctx,
			&expiresAt,
			`SELECT LEAST(s.expires_at, s.idle_expires_at, c.expires_at)
			FROM sessions s
			JOIN session_credentials c ON c.session_id = s.id
			WHERE s.id = ?
				AND s.user_id = ?
				AND s.archived_at IS NULL
				AND s.revoked_at IS NULL
				AND s.authentication_generation = ?
				AND NOT s.mfa_recovery_required
				AND NOT s.mfa_enrollment_required
				AND c.id = ?
				AND c.kind = 'access'
				AND c.archived_at IS NULL
				AND c.revoked_at IS NULL
			FOR SHARE OF c`,
			principal.SessionID.String(),
			principal.UserID.String(),
			state.Generation,
			principal.CredentialID.String(),
		)
	case model.CredentialPersonalAccessToken:
		err = tx.Get(
			ctx,
			&expiresAt,
			`SELECT expires_at
			FROM personal_access_tokens
			WHERE id = ?
				AND user_id = ?
				AND archived_at IS NULL
				AND disabled_at IS NULL
				AND revoked_at IS NULL
				AND scopes = ?
				AND academic_unit_id IS NOT DISTINCT FROM ?
			FOR SHARE`,
			principal.CredentialID.String(),
			principal.UserID.String(),
			pq.Array(principal.CredentialScopes),
			nullableID(principal.AcademicUnitID.String()),
		)
	default:
		return time.Time{}, store.NewErrConflict("authorization", "credential", nil)
	}

	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, store.NewErrConflict("authorization", "credential", nil)
	}
	if err != nil {
		return time.Time{}, err
	}

	return expiresAt, nil
}

func requireCurrentPrincipalCredential(ctx context.Context, tx *sqlxTxWrapper, principal model.Principal) (time.Time, error) {
	expiresAt, err := lockPrincipalCredential(ctx, tx, principal)
	if err != nil {
		return time.Time{}, err
	}
	return checkLockedPrincipalCredential(ctx, tx, expiresAt)
}

func checkLockedPrincipalCredential(ctx context.Context, tx *sqlxTxWrapper, expiresAt time.Time) (time.Time, error) {
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return time.Time{}, err
	}
	if !at.Before(expiresAt) {
		return time.Time{}, store.NewErrConflict("authorization", "credential", nil)
	}
	return at, nil
}

// requirePrincipalActionAtScope rechecks, under the transaction's locks,
// that a token lists the action and a current binding grants it.
// With delegate a protected action below the institution needs a grant from
// above the scope.
func requirePrincipalActionAtScope(
	ctx context.Context,
	tx *sqlxTxWrapper,
	principal model.Principal,
	action model.Action,
	scopeType model.RoleScopeType,
	scopeID string,
	at time.Time,
	delegate bool,
) error {
	windows, err := lockPrincipalActionAtScope(ctx, tx, principal, action, scopeType, scopeID, at, delegate)
	if err != nil {
		return err
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	if !windows.currentAt(latestTime(now, at)) {
		return store.NewErrConflict("authorization", "authority", nil)
	}
	return nil
}

func lockPrincipalActionAtScope(
	ctx context.Context,
	tx *sqlxTxWrapper,
	principal model.Principal,
	action model.Action,
	scopeType model.RoleScopeType,
	scopeID string,
	at time.Time,
	delegate bool,
) (effectiveWindows, error) {
	if principal.CredentialType == model.CredentialPersonalAccessToken {
		allowed := false
		for _, scope := range principal.CredentialScopes {
			if scope == string(action) {
				allowed = true
				break
			}
		}

		if !allowed {
			return nil, store.NewErrConflict("authorization", "credential_scope", nil)
		}
	}

	rule := grantRule{
		ceiling:      principal.AcademicUnitID,
		delegate:     delegate,
		strictParent: delegate && teacherInvitationProtectedDelegationAction(action) && scopeType != model.RoleScopeInstitution,
	}

	return lockUserActionAtScope(ctx, tx, principal.UserID, action, scopeType, scopeID, at, rule)
}

func lockUserActionAtScope(
	ctx context.Context,
	tx *sqlxTxWrapper,
	userID model.UserID,
	action model.Action,
	scopeType model.RoleScopeType,
	scopeID string,
	at time.Time,
	rule grantRule,
) (effectiveWindows, error) {
	if !userID.IsValid() || !scopeType.IsValid() || !model.IsValidOpaqueID(scopeID) || at.IsZero() {
		return nil, store.NewErrInvalidInput("authorization", "scope", nil)
	}

	var err error
	var windows effectiveWindows
	switch scopeType {
	case model.RoleScopeInstitution:
		windows, err = lockActionGrantAtInstitution(ctx, tx, userID, action, scopeID, at, rule)
	case model.RoleScopeAcademicUnit:
		windows, err = lockActionGrantAtAcademicUnit(ctx, tx, userID, action, scopeID, at, rule)
	case model.RoleScopeClass:
		windows, err = lockActionGrantAtClass(ctx, tx, userID, action, scopeID, at, rule)
	default:
		return nil, store.NewErrInvalidInput("authorization", "scope_type", nil)
	}

	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.NewErrConflict("authorization", "authority", nil)
	}

	return windows, err
}
