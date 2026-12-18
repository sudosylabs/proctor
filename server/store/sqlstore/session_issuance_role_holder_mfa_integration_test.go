//go:build integration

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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

// roleChangeHoldingUser stands for a role grant or end that has locked its
// grantee's row, as every role binding change does, and has not committed.
type roleChangeHoldingUser struct {
	pid int
	tx  *sql.Tx
}

// holdUserForRoleChange locks the user's row FOR SHARE, as a grant does, and
// optionally changes the binding in the same transaction. Scheduled
// transitions leave the row untouched.
func holdUserForRoleChange(t *testing.T, ctx context.Context, persistence *SQLStore, userID model.UserID, change string, bindingID model.RoleBindingID) *roleChangeHoldingUser {
	t.Helper()
	tx, err := persistence.GetMaster().DB().BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	holder := &roleChangeHoldingUser{tx: tx}
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&holder.pid))
	_, err = tx.ExecContext(ctx, `SELECT 1 FROM users WHERE id = $1 FOR SHARE`, userID.String())
	require.NoError(t, err)
	if change == "" {
		return holder
	}
	result, err := tx.ExecContext(ctx, change, bindingID.String())
	require.NoError(t, err)
	affected, err := result.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), affected)
	return holder
}

const (
	roleStartsNow = `UPDATE role_bindings SET start_at = clock_timestamp() WHERE id = $1`
	roleEndsNow   = `UPDATE role_bindings SET end_at = clock_timestamp() WHERE id = $1`
)

// roleHolderMFAIssuanceFixture is a user with a password and a binding, under a
// policy that requires two-step verification of role holders.
func roleHolderMFAIssuanceFixture(t *testing.T, ctx context.Context, startsIn, endsIn time.Duration) (*SQLStore, *model.Institution, *model.User, *model.PasswordCredential, *model.RoleBinding) {
	t.Helper()
	persistence, institution, user, password := passwordProofFixture(t, ctx)
	_, err := persistence.GetMaster().Exec(ctx, `UPDATE access_policies SET role_holder_mfa_required = TRUE WHERE singleton = 1`)
	require.NoError(t, err)
	role, err := storetest.SaveRole(ctx, persistence, &model.Role{Name: "mfa-holder", DisplayName: "Holder",
		Permissions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)
	now := storetest.DatabaseNow(t, persistence)
	var end model.OptionalTime
	if endsIn != 0 {
		end = model.OptionalTimeFrom(now.Add(endsIn))
	}
	binding, err := storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{UserID: user.ID, RoleID: role.ID,
		ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
		StartsAt: now.Add(startsIn), EndsAt: end})
	require.NoError(t, err)
	return persistence, institution, user, password, binding
}

// A role can change while the session waits because a writer commits, or
// simply because the clock crosses an already stored start or end.
type roleHolderWait struct {
	name                string
	startsIn, endsIn    time.Duration
	change              string
	client              model.SessionClientType
	restricted, refused bool
}

func roleHolderWaits() []roleHolderWait {
	return []roleHolderWait{
		{name: "role starts during the wait, web", startsIn: time.Hour, change: roleStartsNow, client: model.SessionClientWeb, restricted: true},
		{name: "role starts during the wait, CLI", startsIn: time.Hour, change: roleStartsNow, client: model.SessionClientCLI, refused: true},
		{name: "role ends during the wait, web", startsIn: -time.Hour, change: roleEndsNow, client: model.SessionClientWeb},
		{name: "scheduled start, web", startsIn: time.Minute, client: model.SessionClientWeb, restricted: true},
		{name: "scheduled start, CLI", startsIn: time.Minute, client: model.SessionClientCLI, refused: true},
		{name: "scheduled end, web", startsIn: -time.Hour, endsIn: time.Minute, client: model.SessionClientWeb},
	}
}

func (w roleHolderWait) release(t *testing.T, ctx context.Context, persistence *SQLStore, holder *roleChangeHoldingUser, binding *model.RoleBinding) {
	t.Helper()
	waitForBlockedQuery(t, ctx, persistence, holder.pid, "users")
	if w.change == "" {
		boundary := binding.StartsAt
		if binding.EndsAt.Valid {
			boundary = binding.EndsAt.Time
		}
		require.True(t, storetest.DatabaseNow(t, persistence).Before(boundary), "the wait must begin before the boundary")
		storetest.AdvanceClockPast(t, persistence, boundary)
	}
	require.NoError(t, holder.tx.Commit())
}

// TestSessionIssuanceDecidesRoleHolderMFAAfterTheUserLock issues a
// single-factor session while a role change holds the user's row. The
// issuance must wait for it and decide the role holder rule after it, so a
// role that became current during the wait restricts or refuses the new
// session, and one that ended does not.
func TestSessionIssuanceDecidesRoleHolderMFAAfterTheUserLock(t *testing.T) {
	t.Parallel()
	for _, test := range roleHolderWaits() {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			persistence, _, user, _, binding := roleHolderMFAIssuanceFixture(t, ctx, test.startsIn, test.endsIn)
			holder := holdUserForRoleChange(t, ctx, persistence, user.ID, test.change, binding.ID)

			session, credentials := authenticationPolicyTestSession(user.ID, "password", "", "")
			session.ClientType = test.client
			creation := sessionCreationForSQLTest(t, ctx, persistence, session, credentials, 10)
			creation.MFAEnforceable = true
			type outcome struct {
				session *model.Session
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				saved, _, err := storetest.SaveSession(ctx, persistence, creation)
				done <- outcome{saved, err}
			}()

			test.release(t, ctx, persistence, holder, binding)
			result := <-done
			if test.refused {
				require.ErrorIs(t, result.err, store.ErrMFAEnrollmentRequired)
				return
			}
			require.NoError(t, result.err)
			require.Equal(t, test.restricted, result.session.MFAEnrollmentRequired)
		})
	}
}

// TestDesktopExchangeDecidesRoleHolderMFAAfterTheUserLock redeems a Desktop
// authorization proved with one factor while a grant that makes the user a
// role holder holds the user's row. A Desktop session cannot carry the
// enrollment restriction, so the exchange must wait for the grant and refuse.
func TestDesktopExchangeDecidesRoleHolderMFAAfterTheUserLock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	persistence, institution, user, password, binding := roleHolderMFAIssuanceFixture(t, ctx, time.Hour, 0)
	transaction, handle, browserProof, state, verifier := desktopAuthorizationTransactionForSQLTest(institution.ID)
	_, err := persistence.BrowserAuthentication().CreateDesktopAuthorization(ctx, transaction)
	require.NoError(t, err)
	browserBinding, err := bindDesktopAuthorizationForSQLTest(ctx, persistence, handle, browserProof, state)
	require.NoError(t, err)
	_, err = persistence.BrowserAuthentication().AuthenticateDesktopAuthorization(ctx, &store.DesktopAuthorizationAuthentication{
		BindingHash: model.HashToken(browserBinding), UserID: user.ID, AuthenticationMethod: "password",
		AuthenticationStrength: model.AuthenticationSingleFactor, AuthenticatedAt: model.NowUTC(),
		PasswordProof: store.PasswordCredentialProof{ID: password.ID, Revision: password.Revision},
		Capabilities:  store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}},
	})
	require.NoError(t, err)
	code := model.NewCredentialToken()
	issueAudit := saveDesktopAuthorizationAuditForSQLTest(t, ctx, persistence, institution.ID, user.ID, "issue")
	_, err = persistence.BrowserAuthentication().IssueCode(ctx, &store.DesktopAuthorizationCodeIssue{
		BindingHash: model.HashToken(browserBinding), StateHash: model.HashToken(state), CodeHash: model.HashToken(code), ExpectedUserID: user.ID,
		CodeLifetime: time.Minute, Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}},
		AuditEventID: issueAudit.ID, AuditAt: model.NowUTC(),
	})
	require.NoError(t, err)

	holder := holdUserForRoleChange(t, ctx, persistence, user.ID, roleStartsNow, binding.ID)
	exchange := desktopAuthorizationExchangeForSQLTest(code, state, verifier,
		saveDesktopAuthorizationAuditForSQLTest(t, ctx, persistence, institution.ID, user.ID, "exchange"))
	exchange.MFAEnforceable = true
	done := make(chan error, 1)
	go func() {
		_, exchangeErr := persistence.BrowserAuthentication().Exchange(ctx, exchange)
		done <- exchangeErr
	}()

	waitForBlockedQuery(t, ctx, persistence, holder.pid, "users")
	require.NoError(t, holder.tx.Commit())
	require.ErrorIs(t, <-done, store.ErrMFAEnrollmentRequired)
}

// TestRefreshDecidesRoleHolderMFAAfterTheUserLock rotates a single-factor
// session's refresh token while a role change holds the user's row. The
// rotation must wait for it and decide the role holder rule after it: a role
// that became current during the wait restricts a web session and refuses a
// CLI one, and a role that ended leaves the session as it was.
func TestRefreshDecidesRoleHolderMFAAfterTheUserLock(t *testing.T) {
	t.Parallel()
	for _, test := range roleHolderWaits() {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			persistence, _, user, _, binding := roleHolderMFAIssuanceFixture(t, ctx, test.startsIn, test.endsIn)
			// Issued while MFA is not enforced, so the session starts
			// unrestricted whatever the role's state.
			session, credentials := authenticationPolicyTestSession(user.ID, "password", "", "")
			session.ClientType = test.client
			refresh := model.NewCredentialToken()
			for _, credential := range credentials {
				if credential.Kind == model.SessionCredentialRefresh {
					credential.TokenHash = model.HashToken(refresh)
				}
			}
			saved, _, err := storetest.SaveSession(ctx, persistence, sessionCreationForSQLTest(t, ctx, persistence, session, credentials, 10))
			require.NoError(t, err)
			require.False(t, saved.MFAEnrollmentRequired)

			holder := holdUserForRoleChange(t, ctx, persistence, user.ID, test.change, binding.ID)
			type outcome struct {
				rotation *store.SessionRotation
				err      error
			}
			done := make(chan outcome, 1)
			go func() {
				rotation, rotateErr := persistence.SessionCredential().RotateRefresh(ctx, &store.SessionRefreshRotation{
					TokenHash: model.HashToken(refresh),
					Access:    &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())},
					Refresh:   &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())},
					AccessTTL: 15 * time.Minute, RefreshTTL: time.Hour, IdleTTL: time.Hour, MFAEnforceable: true,
				})
				done <- outcome{rotation, rotateErr}
			}()

			test.release(t, ctx, persistence, holder, binding)
			result := <-done
			if test.refused {
				require.ErrorIs(t, result.err, store.ErrMFAEnrollmentRequired)
				return
			}
			require.NoError(t, result.err)
			require.Equal(t, test.restricted, result.rotation.Session.MFAEnrollmentRequired)
			stored, err := persistence.Session().Get(ctx, saved.ID)
			require.NoError(t, err)
			require.Equal(t, test.restricted, stored.MFAEnrollmentRequired, "the decision is the stored one")
		})
	}
}

// TestDesktopExchangeDecidesRoleHolderMFAAtTheSessionInstant holds the
// Desktop's registration, which the exchange locks after the user's row, while
// a role scheduled to start falls due. The exchange decides the rule at the
// instant it issues the session, read after that wait, so it refuses.
func TestDesktopExchangeDecidesRoleHolderMFAAtTheSessionInstant(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	persistence, institution, user, password, binding := roleHolderMFAIssuanceFixture(t, ctx, 20*time.Second, 0)
	transaction, handle, browserProof, state, verifier := desktopAuthorizationTransactionForSQLTest(institution.ID)
	_, err := persistence.BrowserAuthentication().CreateDesktopAuthorization(ctx, transaction)
	require.NoError(t, err)
	browserBinding, err := bindDesktopAuthorizationForSQLTest(ctx, persistence, handle, browserProof, state)
	require.NoError(t, err)
	_, err = persistence.BrowserAuthentication().AuthenticateDesktopAuthorization(ctx, &store.DesktopAuthorizationAuthentication{
		BindingHash: model.HashToken(browserBinding), UserID: user.ID, AuthenticationMethod: "password",
		AuthenticationStrength: model.AuthenticationSingleFactor, AuthenticatedAt: model.NowUTC(),
		PasswordProof: store.PasswordCredentialProof{ID: password.ID, Revision: password.Revision},
		Capabilities:  store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}},
	})
	require.NoError(t, err)
	code := model.NewCredentialToken()
	issueAudit := saveDesktopAuthorizationAuditForSQLTest(t, ctx, persistence, institution.ID, user.ID, "issue")
	_, err = persistence.BrowserAuthentication().IssueCode(ctx, &store.DesktopAuthorizationCodeIssue{
		BindingHash: model.HashToken(browserBinding), StateHash: model.HashToken(state), CodeHash: model.HashToken(code), ExpectedUserID: user.ID,
		CodeLifetime: time.Minute, Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}},
		AuditEventID: issueAudit.ID, AuditAt: model.NowUTC(),
	})
	require.NoError(t, err)

	// This Desktop registered before, so the exchange locks its row.
	jwk, err := json.Marshal(transaction.ProposedPublicJWK)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO desktop_registrations (
		id, created_at, updated_at, user_id, institution_id, public_jwk, key_thumbprint, display_name,
		desktop_release, desktop_build_id, platform, architecture, realtime_protocol, last_used_at)
		VALUES (?, now(), now(), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, now())`,
		model.NewDesktopRegistrationID().String(), user.ID.String(), institution.ID.String(), string(jwk),
		transaction.ProposedKeyThumbprint, transaction.DeviceName, transaction.DesktopRelease, transaction.DesktopBuildID,
		transaction.DesktopPlatform, transaction.DesktopArchitecture, transaction.DesktopRealtimeProtocol)
	require.NoError(t, err)
	holder, err := persistence.GetMaster().DB().BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	var holderPID int
	require.NoError(t, holder.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&holderPID))
	_, err = holder.ExecContext(ctx, `SELECT 1 FROM desktop_registrations WHERE user_id = $1 FOR UPDATE`, user.ID.String())
	require.NoError(t, err)

	exchange := desktopAuthorizationExchangeForSQLTest(code, state, verifier,
		saveDesktopAuthorizationAuditForSQLTest(t, ctx, persistence, institution.ID, user.ID, "exchange"))
	exchange.MFAEnforceable = true
	done := make(chan error, 1)
	go func() {
		_, exchangeErr := persistence.BrowserAuthentication().Exchange(ctx, exchange)
		done <- exchangeErr
	}()

	waitForBlockedQuery(t, ctx, persistence, holderPID, "desktop_registrations")
	require.True(t, storetest.DatabaseNow(t, persistence).Before(binding.StartsAt), "registration must block before the role starts")
	storetest.AdvanceClockPast(t, persistence, binding.StartsAt)
	require.NoError(t, holder.Commit())
	require.ErrorIs(t, <-done, store.ErrMFAEnrollmentRequired)
}
