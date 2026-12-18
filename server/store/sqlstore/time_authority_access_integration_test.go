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
	"crypto/sha256"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

// The tests in this file move rows created by the store a minute ahead of
// PostgreSQL time, as a creating node whose clock leads the database does.
// PostgreSQL time still decides validity; recorded transitions must never
// precede the lifecycles they follow, and returned models equal stored rows.

func timeAuthorityAccessLead(t *testing.T, ctx context.Context, persistence *SQLStore, query string, args ...any) {
	t.Helper()
	_, err := persistence.GetMaster().Exec(ctx, query, args...)
	require.NoError(t, err)
}

func timeAuthorityAccessCheck(t *testing.T, ctx context.Context, persistence *SQLStore, query string, args ...any) {
	t.Helper()
	var ok bool
	require.NoError(t, persistence.GetMaster().Get(ctx, &ok, query, args...), "stored lifecycle check %q", query)
	require.True(t, ok, "stored lifecycle check %q", query)
}

func timeAuthorityAccessAttempt(t *testing.T, ctx context.Context, persistence *SQLStore, userID model.UserID, action string) *model.AuditEvent {
	t.Helper()
	scopeID := model.NewID()
	event, err := persistence.Audit().Save(ctx, &model.AuditEvent{ActorID: userID, Action: action,
		Resource: model.Resource{Type: model.ResourceInstitution, ID: scopeID}, ScopeType: model.RoleScopeInstitution,
		ScopeID: scopeID, Status: model.AuditStatusAttempt, NodeID: "time-authority", ClientType: string(model.SessionClientWeb), AuthMethod: "password"})
	require.NoError(t, err)
	return event
}

func timeAuthorityAccessSession(t *testing.T, ctx context.Context, persistence *SQLStore, name string) (*model.User, *model.Session, []*model.SessionCredential) {
	t.Helper()
	user := saveIntegrationUser(t, ctx, persistence, &model.User{Username: name, Email: name + "@example.edu"})
	session, credentials := authenticationPolicyTestSession(user.ID, "password", "", "")
	saved, savedCredentials, err := storetest.SaveSession(ctx, persistence, sessionCreationForSQLTest(t, ctx, persistence, session, credentials, 10))
	require.NoError(t, err)
	return user, saved, savedCredentials
}

func TestTimeAuthorityAccessPolicyReplacementAfterLeadingPolicyClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := mfaRecoveryFixture(t, ctx)
	s := f.persistence
	timeAuthorityAccessLead(t, ctx, s, `UPDATE access_policies SET created_at=created_at+INTERVAL '1 minute', updated_at=updated_at+INTERVAL '1 minute'`)
	before, err := s.AccessPolicy().Get(ctx, model.AccessPolicyTransitionHistoryLimit)
	require.NoError(t, err)
	settings := before.Policy.Settings()
	settings.PublicRegistrationEnabled = !settings.PublicRegistrationEnabled
	audit := timeAuthorityAccessAttempt(t, ctx, s, f.actor.ID, string(model.ActionAccessPolicyManage))
	replacement := &store.AccessPolicyReplacement{Preflight: store.AccessPolicyPreflight{ExpectedRevision: before.Policy.Revision,
		Settings: settings, Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}}, CheckedAt: model.NowUTC()},
		ActorID: f.actor.ID, AuditEventID: audit.ID, AuditAt: audit.CreatedAt}
	command := &store.CommandIdempotency{UserID: f.actor.ID, Operation: "access_policy.replace",
		KeyDigest:   sha256.Sum256([]byte("time-authority-access-policy")),
		Fingerprint: sha256.Sum256([]byte("time-authority-access-policy-command")), Retention: time.Hour, Wait: time.Second}
	result, err := s.AccessPolicy().Replace(ctx, replacement, command)
	require.NoError(t, err)
	policy := result.Snapshot.Policy
	require.True(t, result.Changed)
	require.False(t, policy.UpdatedAt.Before(before.Policy.UpdatedAt))
	require.NotEmpty(t, result.Snapshot.History)
	require.True(t, result.Snapshot.History[0].ChangedAt.Equal(policy.UpdatedAt))
	stored, err := s.AccessPolicy().Get(ctx, model.AccessPolicyTransitionHistoryLimit)
	require.NoError(t, err, "stored policy = %#v, %v; want %#v", stored, err, policy)
	require.True(t, stored.Policy.UpdatedAt.Equal(policy.UpdatedAt), "stored policy = %#v, %v; want %#v", stored, err, policy)
	require.Equal(t, policy.Revision, stored.Policy.Revision, "stored policy = %#v, %v; want %#v", stored, err, policy)
}

func TestTimeAuthorityAccessPasswordReauthenticationAfterLeadingSessionClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := mfaRecoveryFixture(t, ctx)
	s := f.persistence
	leadSessionDatabaseClock(t, ctx, s, f.targetSession.ID)
	session, err := s.Session().Get(ctx, f.targetSession.ID)
	require.NoError(t, err)
	audit, _ := mfaSQLSecurityNoticeFixture(t, ctx, s, f.target, model.MailTemplateIdentityMFAEnabled, model.NowUTC())
	result, err := s.Session().ReauthenticatePassword(ctx, &store.SessionPasswordReauthentication{SessionID: session.ID,
		CredentialID: f.targetCredential.ID, UserID: f.target.ID, PasswordProof: passwordProofForSQLTest(t, ctx, s, f.target.ID), AuditEventID: audit.ID})
	require.NoError(t, err)
	require.True(t, result.Session.ReauthenticatedAt.Valid)
	require.False(t, result.Session.ReauthenticatedAt.Time.Before(session.AuthenticatedAt))
	stored, err := s.Session().Get(ctx, session.ID)
	require.NoError(t, err, "stored Session = %#v, %v; want %#v", stored, err, result.Session)
	require.True(t, stored.ReauthenticatedAt.Time.Equal(result.Session.ReauthenticatedAt.Time), "stored Session = %#v, %v; want %#v", stored, err, result.Session)
	require.True(t, stored.UpdatedAt.Equal(result.Session.UpdatedAt), "stored Session = %#v, %v; want %#v", stored, err, result.Session)
}

func TestTimeAuthorityAccessMFAUpgradeAfterLeadingSessionClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	user, enrolling, enrollingCredentials := timeAuthorityAccessSession(t, ctx, s, "time-authority-mfa-upgrade")
	pending, err := s.SeedPendingMFA(ctx, &model.MFACredential{
		UserID: user.ID, State: model.MFAStatePending,
		EncryptedSecret: "encrypted-secret", EncryptionKeyID: "0123456789abcdef0123456789abcdef",
		CreatedAt: storetest.DatabaseNow(t, s), PendingExpiresAt: model.OptionalTimeFrom(storetest.DatabaseNow(t, s).Add(time.Hour)),
	})
	require.NoError(t, err)
	at := model.NowUTC()
	audit, notice := mfaSQLSecurityNoticeFixture(t, ctx, s, user, model.MailTemplateIdentityMFAEnabled, at)
	activation, err := s.MFA().Activate(ctx, &store.MFAActivationMutation{
		Principal: mfaSQLPrincipal(enrolling, enrollingCredentials[0]), RecentAuthenticationTTL: time.Hour,
		CredentialID: pending.ID, UserID: user.ID, TimeStep: time.Now().Unix() / 30,
		RecoveryCodes: []*model.MFARecoveryCode{{CodeHash: model.HashToken(model.NewCredentialToken())}},
		SessionID:     enrolling.ID, At: at, AuditEventID: audit.ID, AuditAt: at, Notice: notice,
	})
	require.NoError(t, err)

	// A later sign-in written by a node whose clock leads proves the factor.
	candidate, credentials := authenticationPolicyTestSession(user.ID, "password", "", "")
	session, savedCredentials, err := storetest.SaveSession(ctx, s, sessionCreationForSQLTest(t, ctx, s, candidate, credentials, 10))
	require.NoError(t, err)
	leadSessionDatabaseClock(t, ctx, s, session.ID)
	session, err = s.Session().Get(ctx, session.ID)
	require.NoError(t, err)
	challengeAudit, _ := mfaSQLSecurityNoticeFixture(t, ctx, s, user, model.MailTemplateIdentityMFAEnabled, model.NowUTC())
	_, err = s.MFA().Challenge(ctx, &store.MFAChallenge{Principal: mfaSQLPrincipal(session, savedCredentials[0]),
		CredentialID: activation.Credential.ID, TimeStep: activation.Credential.LastUsedTimeStep + 1,
		VerifiedAt: model.NowUTC(), AuditEventID: challengeAudit.ID})
	require.NoError(t, err)
	stored, err := s.Session().Get(ctx, session.ID)
	require.NoError(t, err, "upgraded Session = %#v", stored)
	require.Equal(t, model.AuthenticationMultiFactor, stored.AuthenticationStrength, "upgraded Session = %#v", stored)
	require.True(t, stored.MFACompletedAt.Valid, "upgraded Session = %#v", stored)
	require.False(t, stored.MFACompletedAt.Time.Before(stored.AuthenticatedAt), "upgraded Session = %#v", stored)
}

func TestTimeAuthorityAccessRecoveryCodeConsumptionAfterLeadingCodeClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	user := saveIntegrationUser(t, ctx, s, &model.User{Username: "time-authority-recovery-code", Email: "time-authority-recovery-code@example.edu"})
	codeHash := model.HashToken(model.NewCredentialToken())
	credentialID := model.NewMFACredentialID()
	timeAuthorityAccessLead(t, ctx, s, `INSERT INTO mfa_credentials(id,created_at,updated_at,user_id,state,encrypted_secret,encryption_key_id,activated_at,last_used_time_step)
		VALUES(?,clock_timestamp()+INTERVAL '1 minute',clock_timestamp()+INTERVAL '1 minute',?,'active','encrypted-secret','0123456789abcdef0123456789abcdef',clock_timestamp()+INTERVAL '1 minute',1)`,
		credentialID.String(), user.ID.String())
	timeAuthorityAccessLead(t, ctx, s, `INSERT INTO mfa_recovery_codes(id,created_at,updated_at,user_id,code_hash)
		VALUES(?,clock_timestamp()+INTERVAL '1 minute',clock_timestamp()+INTERVAL '1 minute',?,?)`,
		model.NewMFARecoveryCodeID().String(), user.ID.String(), codeHash)
	require.NoError(t, s.MFA().ConsumeSecondFactor(ctx, &store.MFASecondFactorConsumption{UserID: user.ID, CredentialID: credentialID, RecoveryCodeHash: codeHash, VerifiedAt: storetest.DatabaseNow(t, s)}))
	timeAuthorityAccessCheck(t, ctx, s, `SELECT consumed_at >= created_at FROM mfa_recovery_codes WHERE code_hash=?`, codeHash)
}

func TestTimeAuthorityAccessMFAResetAfterLeadingNodeClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f := mfaRecoveryFixture(t, ctx)
	s := f.persistence
	leadSessionDatabaseClock(t, ctx, s, f.targetSession.ID)
	tokenID := model.NewUserTokenID()
	timeAuthorityAccessLead(t, ctx, s, `INSERT INTO user_tokens(id,created_at,updated_at,user_id,purpose,token_hash,target,expires_at)
		VALUES(?,clock_timestamp()+INTERVAL '1 minute',clock_timestamp()+INTERVAL '1 minute',?,'password_reset',?,?,clock_timestamp()+INTERVAL '1 hour')`,
		tokenID.String(), f.target.ID.String(), model.HashToken(model.NewCredentialToken()), f.target.Email)
	result, err := s.MFA().Reset(ctx, f.resetInput(t, ctx))
	require.NoError(t, err)
	require.Len(t, result.Sessions, 1)
	returned := result.Sessions[0]
	stored, err := s.Session().Get(ctx, returned.ID)
	require.NoError(t, err, "stored reset Session = %#v, %v; returned %#v", stored, err, returned)
	require.True(t, stored.RevokedAt.Valid, "stored reset Session = %#v, %v; returned %#v", stored, err, returned)
	require.True(t, stored.RevokedAt.Time.Equal(returned.RevokedAt.Time), "stored reset Session = %#v, %v; returned %#v", stored, err, returned)
	require.True(t, stored.UpdatedAt.Equal(returned.UpdatedAt), "stored reset Session = %#v, %v; returned %#v", stored, err, returned)
	timeAuthorityAccessCheck(t, ctx, s, `SELECT archived_at >= created_at FROM user_tokens WHERE id=?`, tokenID.String())
}

func TestTimeAuthorityAccessExternalIdentityUnlinkAfterLeadingIdentityClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	user := saveIntegrationUser(t, ctx, s, &model.User{Username: "time-authority-unlink", Email: "time-authority-unlink@example.edu"})
	passwordProofForSQLTest(t, ctx, s, user.ID)
	identity, err := s.SeedExternalIdentity(ctx, &model.ExternalIdentity{UserID: user.ID, Provider: "campus", Subject: "time-authority-unlink"})
	require.NoError(t, err)
	timeAuthorityAccessLead(t, ctx, s, `UPDATE external_identities SET created_at=created_at+INTERVAL '1 minute', updated_at=updated_at+INTERVAL '1 minute' WHERE id=?`, identity.ID.String())
	audit := timeAuthorityAccessAttempt(t, ctx, s, user.ID, "authentication.external_identity.unlink")
	result, err := s.ExternalIdentity().Unlink(ctx, &store.ExternalIdentityUnlink{ID: identity.ID, UserID: user.ID,
		Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}}, ChangedAt: model.NowUTC(),
		RevocationReason: model.SessionRevocationExternalIdentityUnlinked, AuditEventID: audit.ID, AuditAt: audit.CreatedAt})
	require.NoError(t, err)
	err = result.Identity.Validate()
	require.NoError(t, err, "unlinked identity = %#v", result.Identity)
	timeAuthorityAccessCheck(t, ctx, s, `SELECT archived_at=? AND updated_at=? FROM external_identities WHERE id=?`,
		result.Identity.ArchivedAt.Time, result.Identity.UpdatedAt, identity.ID.String())
}

func TestTimeAuthorityAccessDesktopRegistrationRevocationAfterLeadingNodeClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	institution, err := s.SeedInstitution(ctx, &model.Institution{Name: "time-authority-desktop", DisplayName: "Time Authority Desktop"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, s, &model.User{Username: "time-authority-desktop", Email: "time-authority-desktop@example.edu"})
	_, code, state, verifier := issueDesktopAuthorizationForSQLTest(t, ctx, s, institution.ID, user.ID)
	exchanged, err := s.BrowserAuthentication().Exchange(ctx, desktopAuthorizationExchangeForSQLTest(code, state, verifier,
		saveDesktopAuthorizationAuditForSQLTest(t, ctx, s, institution.ID, user.ID, "exchange")))
	require.NoError(t, err)
	timeAuthorityAccessLead(t, ctx, s, `UPDATE desktop_registrations SET created_at=created_at+INTERVAL '1 minute',
		updated_at=updated_at+INTERVAL '1 minute', last_used_at=last_used_at+INTERVAL '1 minute' WHERE id=?`, exchanged.Registration.ID.String())
	leadSessionDatabaseClock(t, ctx, s, exchanged.Session.ID)
	audit := saveDesktopAuthorizationAuditForSQLTest(t, ctx, s, institution.ID, user.ID, "registration-revoke")
	revoked, err := s.DesktopRegistration().Revoke(ctx, &store.DesktopRegistrationRevocation{RegistrationID: exchanged.Registration.ID,
		UserID: user.ID, RevokedAt: model.NowUTC(), AuditEventID: audit.ID, AuditAt: model.NowUTC()})
	require.NoError(t, err)
	stored, err := s.DesktopRegistration().Get(ctx, exchanged.Registration.ID)
	require.NoError(t, err, "stored registration = %#v, %v; returned %#v", stored, err, revoked.Registration)
	require.True(t, stored.RevokedAt.Valid, "stored registration = %#v, %v; returned %#v", stored, err, revoked.Registration)
	require.True(t, stored.RevokedAt.Time.Equal(revoked.Registration.RevokedAt.Time), "stored registration = %#v, %v; returned %#v", stored, err, revoked.Registration)
	require.True(t, stored.UpdatedAt.Equal(revoked.Registration.UpdatedAt), "stored registration = %#v, %v; returned %#v", stored, err, revoked.Registration)
	session, err := s.Session().Get(ctx, exchanged.Session.ID)
	require.NoError(t, err, "stored Session = %#v, %v; returned", session, err)
	require.Len(t, revoked.Sessions, 1, "stored Session = %#v, %v; returned", session, err)
	require.True(t, session.RevokedAt.Time.Equal(revoked.Sessions[0].RevokedAt.Time), "stored Session = %#v, %v; returned", session, err)
	timeAuthorityAccessCheck(t, ctx, s, `SELECT bool_and(revoked_at >= created_at) FROM session_credentials WHERE session_id=?`, exchanged.Session.ID.String())
}

func TestRefreshChecksIdleDeadlineAfterWaitingForSessionLock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	_, issued, credentials := timeAuthorityAccessSession(t, ctx, s, "refresh-wait")
	var refreshHash string
	for _, credential := range credentials {
		if credential.Kind == model.SessionCredentialRefresh {
			refreshHash = credential.TokenHash
		}
	}
	deadline := storetest.DatabaseNow(t, s).Add(time.Minute)
	_, err := s.GetMaster().Exec(ctx, "UPDATE sessions SET idle_expires_at = ? WHERE id = ?", deadline, issued.ID.String())
	require.NoError(t, err)

	blocker, err := s.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var lockedID string
	require.NoError(t, blocker.Get(ctx, &lockedID, "SELECT id FROM sessions WHERE id = ? FOR UPDATE", issued.ID.String()))
	var blockerPID int
	require.NoError(t, blocker.Get(ctx, &blockerPID, "SELECT pg_backend_pid()"))

	input := &store.SessionRefreshRotation{
		TokenHash: refreshHash,
		Access:    &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())},
		Refresh:   &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())},
		AccessTTL: 15 * time.Minute, RefreshTTL: time.Hour, IdleTTL: time.Hour,
	}
	type result struct {
		rotation *store.SessionRotation
		err      error
	}
	finished := make(chan result, 1)
	go func() {
		rotation, rotateErr := s.SessionCredential().RotateRefresh(ctx, input)
		finished <- result{rotation, rotateErr}
	}()
	waitForBlockedQuery(t, ctx, s, blockerPID, "FROM sessions")
	storetest.AdvanceClock(t, s, 2*time.Minute)
	require.NoError(t, blocker.Commit())

	select {
	case outcome := <-finished:
		require.NoError(t, outcome.err)
		require.True(t, outcome.rotation.Expired)
		require.Nil(t, outcome.rotation.AccessCredential)
		require.Nil(t, outcome.rotation.RefreshCredential)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	retired, err := s.Session().Get(ctx, issued.ID)
	require.NoError(t, err)
	require.Equal(t, deadline, retired.IdleExpiresAt)
	require.Equal(t, issued.LastActivityAt, retired.LastActivityAt)
	require.Equal(t, model.SessionRevocationExpired, retired.RevocationReason)
	var count int
	require.NoError(t, s.GetMaster().Get(ctx, &count, "SELECT count(*) FROM session_credentials WHERE session_id = ?", issued.ID.String()))
	require.Equal(t, len(credentials), count)
}

func TestTimeAuthorityAccessRefreshReplayAfterLeadingSessionClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	_, session, credentials := timeAuthorityAccessSession(t, ctx, s, "time-authority-refresh")
	var refreshHash string
	for _, credential := range credentials {
		if credential.Kind == model.SessionCredentialRefresh {
			refreshHash = credential.TokenHash
		}
	}
	rotate := func() (*store.SessionRotation, error) {
		return s.SessionCredential().RotateRefresh(ctx, &store.SessionRefreshRotation{TokenHash: refreshHash, Access: &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())}, Refresh: &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())}, AccessTTL: 10 * time.Minute, RefreshTTL: time.Hour, IdleTTL: 30 * time.Minute})
	}
	_, err := rotate()
	require.NoError(t, err)
	leadSessionDatabaseClock(t, ctx, s, session.ID)
	timeAuthorityAccessLead(t, ctx, s, `UPDATE session_credentials SET used_at=used_at+INTERVAL '1 minute',
		revoked_at=revoked_at+INTERVAL '1 minute' WHERE session_id=?`, session.ID.String())
	replay, err := rotate()
	require.NoError(t, err)
	require.True(t, replay.ReplayDetected)
	require.True(t, replay.Session.RevokedAt.Valid)
	stored, err := s.Session().Get(ctx, session.ID)
	require.NoError(t, err, "stored replayed Session = %#v, %v; returned %#v", stored, err, replay.Session)
	require.True(t, stored.RevokedAt.Time.Equal(replay.Session.RevokedAt.Time), "stored replayed Session = %#v, %v; returned %#v", stored, err, replay.Session)
	require.True(t, stored.UpdatedAt.Equal(replay.Session.UpdatedAt), "stored replayed Session = %#v, %v; returned %#v", stored, err, replay.Session)
	timeAuthorityAccessCheck(t, ctx, s, `SELECT bool_and(revoked_at >= created_at) FROM session_credentials WHERE session_id=?`, session.ID.String())
}

func TestTimeAuthorityAccessSessionRevocationModelAfterLeadingSessionClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	user, session, _ := timeAuthorityAccessSession(t, ctx, s, "time-authority-session-revoke")
	leadSessionDatabaseClock(t, ctx, s, session.ID)
	audit := timeAuthorityAccessAttempt(t, ctx, s, user.ID, "authentication.session.revoke")
	result, err := s.Session().Revoke(ctx, &store.SessionRevocation{SessionID: session.ID, UserID: user.ID, RevokedAt: model.NowUTC(),
		Reason: model.SessionRevocationUserSession, AuditEventID: audit.ID, AuditAt: audit.CreatedAt})
	require.NoError(t, err)
	stored, err := s.Session().Get(ctx, session.ID)
	require.NoError(t, err, "stored revoked Session = %#v, %v; returned %#v", stored, err, result.Session)
	require.True(t, stored.RevokedAt.Time.Equal(result.Session.RevokedAt.Time), "stored revoked Session = %#v, %v; returned %#v", stored, err, result.Session)
	require.True(t, stored.UpdatedAt.Equal(result.Session.UpdatedAt), "stored revoked Session = %#v, %v; returned %#v", stored, err, result.Session)
}

func TestTimeAuthorityAccessPersonalAccessTokenUseAfterLeadingTokenClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := openTestStore(t)
	resetTestStore(t, s)
	user := saveIntegrationUser(t, ctx, s, &model.User{Username: "time-authority-pat", Email: "time-authority-pat@example.edu"})
	tokenID, tokenHash := model.NewPersonalAccessTokenID(), model.HashToken(model.NewCredentialToken())
	timeAuthorityAccessLead(t, ctx, s, `INSERT INTO personal_access_tokens(id,created_at,updated_at,user_id,description,token_hash,scopes,expires_at)
		VALUES(?,clock_timestamp()+INTERVAL '1 minute',clock_timestamp()+INTERVAL '1 minute',?,'time authority',?,ARRAY['user.view_self'],clock_timestamp()+INTERVAL '1 hour')`,
		tokenID.String(), user.ID.String(), tokenHash)
	resolved, err := s.PersonalAccessToken().Resolve(ctx, tokenHash, model.NowUTC(), time.Minute)
	require.NoError(t, err)
	stored, err := s.PersonalAccessToken().Get(ctx, tokenID)
	require.NoError(t, err, "stored token = %#v, %v; resolved %#v", stored, err, resolved.Token)
	require.True(t, stored.LastUsedAt.Valid, "stored token = %#v, %v; resolved %#v", stored, err, resolved.Token)
	require.True(t, stored.LastUsedAt.Time.Equal(resolved.Token.LastUsedAt.Time), "stored token = %#v, %v; resolved %#v", stored, err, resolved.Token)
	require.True(t, stored.UpdatedAt.Equal(resolved.Token.UpdatedAt), "stored token = %#v, %v; resolved %#v", stored, err, resolved.Token)
}
