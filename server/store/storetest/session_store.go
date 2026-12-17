// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/storetest/session_store.go.
// These tests additionally verify Proctor's split credential model, atomic
// access/refresh creation, refresh rotation, and replay revocation.

package storetest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSessionStores(t *testing.T, ss store.Store) {
	t.Run("SaveResolveAndList", func(t *testing.T) { testSessionSaveResolveAndList(t, ss) })
	t.Run("PasswordProofFencesCreationAndSurvivesRehash", func(t *testing.T) {
		testSessionPasswordProof(t, ss)
	})
	t.Run("MaximumActive", func(t *testing.T) { testSessionMaximumActive(t, ss) })
	t.Run("UpdateActivity", func(t *testing.T) { testSessionUpdateActivity(t, ss) })
	t.Run("EnforceExpiry", func(t *testing.T) { testSessionEnforceExpiry(t, ss) })
	t.Run("NativeTimeBoundaries", func(t *testing.T) { testSessionNativeTimeBoundaries(t, ss) })
	t.Run("IssuedByTheDatabaseClock", func(t *testing.T) { testSessionIssuedByTheDatabaseClock(t, ss) })
	t.Run("Revoke", func(t *testing.T) { testSessionRevoke(t, ss) })
	t.Run("Revoke", func(t *testing.T) { testSessionRevokeWithAudit(t, ss) })
	t.Run("SelfRevocationWithAudit", func(t *testing.T) { testSelfSessionRevocationsWithAudit(t, ss) })
	t.Run("RevokeAllForUser", func(t *testing.T) { testSessionRevokeAllForUser(t, ss) })
	t.Run("RevokeAllForUser", func(t *testing.T) { testSessionRevokeAllForUserWithAudit(t, ss) })
	t.Run("RevokeOtherSessionsKeepsCurrent", func(t *testing.T) { testSessionRevokeOtherSessionsKeepsCurrent(t, ss) })
	t.Run("Rename", func(t *testing.T) { testSessionRename(t, ss) })
	t.Run("DisabledMailRecordsTerminalAdministrativeNotice", func(t *testing.T) {
		testSessionDisabledMailRecordsTerminalAdministrativeNotice(t, ss)
	})
	t.Run("RotateAndDetectReplay", func(t *testing.T) { testSessionRotateAndDetectReplay(t, ss) })
	t.Run("RefreshRetryGrace", func(t *testing.T) { testSessionRefreshRetryGrace(t, ss) })
	t.Run("RotateEnforcesSessionExpiry", func(t *testing.T) { testSessionRotateEnforcesSessionExpiry(t, ss) })
	t.Run("ConcurrentRefreshReplay", func(t *testing.T) { testSessionConcurrentRefreshReplay(t, ss) })
	t.Run("ConcurrentRefreshAndRevokeAll", func(t *testing.T) {
		testSessionConcurrentRefreshAndRevokeAll(t, ss)
	})
	t.Run("ListByUserPages", func(t *testing.T) { testSessionListByUserPages(t, ss) })
	t.Run("PurgeRetired", func(t *testing.T) { testSessionPurgeRetired(t, ss) })
	t.Run("PurgeRetiredCredentialLineage", func(t *testing.T) { testSessionPurgeRetiredCredentialLineage(t, ss) })
}

func testSessionListByUserPages(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	var saved []*model.Session
	for range 3 {
		session, _, _ := saveSession(t, ctx, ss, user.ID.String(), 10)
		saved = append(saved, session)
	}
	_, err := ss.Session().Withdraw(ctx, &store.SessionWithdrawal{ID: saved[1].ID, UserID: user.ID, RevokedAt: DatabaseNow(t, ss).Add(1 * time.Millisecond), Reason: model.SessionRevocationInactiveUser})
	require.NoError(t, err)

	var paged []model.SessionID
	page := &store.SessionPageQuery{UserID: user.ID, Limit: 2}
	for {
		sessions, listErr := ss.Session().ListByUser(ctx, page)
		require.NoError(t, listErr)
		for _, session := range sessions {
			paged = append(paged, session.ID)
		}
		if len(sessions) < page.Limit {
			break
		}
		last := sessions[len(sessions)-1]
		page = &store.SessionPageQuery{UserID: user.ID, Limit: 2, BeforeCreatedAt: last.CreatedAt, BeforeID: last.ID}
	}
	require.ElementsMatch(t, []model.SessionID{saved[0].ID, saved[1].ID, saved[2].ID}, paged, "pages cover every Session once")
	require.Len(t, paged, 3)

	active, err := ss.Session().ListByUser(ctx, &store.SessionPageQuery{UserID: user.ID, Limit: 10, ActiveAt: DatabaseNow(t, ss).Add(time.Second)})
	require.NoError(t, err)
	require.Len(t, active, 2, "the active page omits the revoked Session")
	for _, session := range active {
		require.NotEqual(t, saved[1].ID, session.ID)
	}

	for _, invalid := range []*store.SessionPageQuery{
		nil, {UserID: user.ID}, {UserID: user.ID, Limit: store.MaximumSessionPageSize + 1},
		{UserID: user.ID, Limit: 1, BeforeID: saved[0].ID},
	} {
		_, err = ss.Session().ListByUser(ctx, invalid)
		require.ErrorAs(t, err, new(*store.ErrInvalidInput), "page %#v", invalid)
	}
}

// purgeRetiredUntil runs session purge passes until gone reports true. Other
// fixtures may contribute retired sessions, so it walks every pass.
func purgeRetiredUntil(t *testing.T, ctx context.Context, ss store.Store, gone func() bool) {
	t.Helper()
	for range 20 {
		_, err := ss.SessionCredential().PurgeRetired(ctx, &store.SessionCredentialPurge{Grace: time.Millisecond, Limit: store.MaximumSessionPurgeBatch})
		require.NoError(t, err)
		var after store.SessionPurgePosition
		for {
			pass, err := ss.Session().PurgeRetired(ctx, &store.SessionPurge{Grace: time.Millisecond, Limit: store.MaximumSessionPurgeBatch, After: after})
			require.NoError(t, err)
			if pass.Examined < store.MaximumSessionPurgeBatch {
				break
			}
			after = pass.Next
		}
		if gone() {
			return
		}
	}
	require.Fail(t, "retired rows were not purged")
}

func testSessionPurgeRetired(t *testing.T, ss store.Store) {
	ctx := context.Background()
	_, err := ss.Session().PurgeRetired(ctx, &store.SessionPurge{Grace: time.Hour})
	require.ErrorAs(t, err, new(*store.ErrInvalidInput), "purge without a limit")
	_, err = ss.SessionCredential().PurgeRetired(ctx, &store.SessionCredentialPurge{Limit: 1})
	require.ErrorAs(t, err, new(*store.ErrInvalidInput), "purge without a grace")

	user := saveUser(t, ctx, ss)
	retired, _, retiredRaw := saveSession(t, ctx, ss, user.ID.String(), 10)
	live, _, liveRaw := saveSession(t, ctx, ss, user.ID.String(), 10)
	_, err = ss.Session().Withdraw(ctx, &store.SessionWithdrawal{ID: retired.ID, UserID: user.ID, RevokedAt: DatabaseNow(t, ss), Reason: model.SessionRevocationInactiveUser})
	require.NoError(t, err)

	// Within the grace nothing is deleted.
	_, err = ss.SessionCredential().PurgeRetired(ctx, &store.SessionCredentialPurge{Grace: time.Hour, Limit: store.MaximumSessionPurgeBatch})
	require.NoError(t, err)
	_, err = ss.Session().PurgeRetired(ctx, &store.SessionPurge{Grace: time.Hour, Limit: store.MaximumSessionPurgeBatch})
	require.NoError(t, err)
	_, err = ss.Session().Get(ctx, retired.ID)
	require.NoError(t, err, "a Session inside its grace is kept")

	// A rotation revokes the live session's first access credential and
	// marks its refresh credential used.
	_, err = ss.SessionCredential().RotateRefresh(ctx, &store.SessionRefreshRotation{TokenHash: model.HashToken(liveRaw.refresh), Access: &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())}, Refresh: &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: time.Hour})
	require.NoError(t, err)

	AdvanceClock(t, ss, time.Second)
	purgeRetiredUntil(t, ctx, ss, func() bool {
		_, getErr := ss.Session().Get(ctx, retired.ID)
		return store.IsNotFound(getErr)
	})
	_, _, err = ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(retiredRaw.access), model.SessionCredentialAccess)
	require.True(t, store.IsNotFound(err), "a purged Session's credentials are gone: %v", err)
	_, _, err = ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(liveRaw.access), model.SessionCredentialAccess)
	require.True(t, store.IsNotFound(err), "a superseded, revoked access credential is purged: %v", err)
	_, err = ss.Session().Get(ctx, live.ID)
	require.NoError(t, err, "a live Session is kept")

	// The used refresh credential is unexpired, so replay is still detected.
	replay, err := ss.SessionCredential().RotateRefresh(ctx, &store.SessionRefreshRotation{TokenHash: model.HashToken(liveRaw.refresh), Access: &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())}, Refresh: &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: time.Hour})
	require.NoError(t, err)
	require.True(t, replay.ReplayDetected)
}

func testSessionPurgeRetiredCredentialLineage(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, credentials, raw := newSessionAt(user.ID.String(), DatabaseNow(t, ss))
	credentials[1].ExpiresAt = DatabaseNow(t, ss).Add(time.Minute)
	_, _, err := SaveSession(ctx, ss, testSessionCreation(t, ctx, ss, session, credentials, 10))
	require.NoError(t, err)
	nextRefresh := model.NewCredentialToken()
	rotation, err := ss.SessionCredential().RotateRefresh(ctx, &store.SessionRefreshRotation{TokenHash: model.HashToken(raw.refresh), Access: &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())}, Refresh: &model.SessionCredential{TokenHash: model.HashToken(nextRefresh)}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: time.Hour})
	require.NoError(t, err)
	require.False(t, rotation.RefreshCredential.ParentID.IsZero())

	AdvanceClock(t, ss, 2*time.Minute)
	purgeRetiredUntil(t, ctx, ss, func() bool {
		_, _, getErr := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(raw.refresh), model.SessionCredentialRefresh)
		return store.IsNotFound(getErr)
	})
	current, _, err := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(nextRefresh), model.SessionCredentialRefresh)
	require.NoError(t, err, "the surviving child of a purged parent stays usable")
	require.True(t, current.ParentID.IsZero(), "the purged parent is detached from its child")
}

func testSelfSessionRevocationsWithAudit(t *testing.T, ss store.Store) {
	ctx := context.Background()
	before, err := ss.Mail().ListDeliveries(ctx, store.MailDeliveryListOptions{TemplateKeys: []model.MailTemplateKey{model.MailTemplateIdentitySessionsRevokedByAdmin}, Limit: 200})
	require.NoError(t, err)
	for _, reason := range []model.SessionRevocationReason{model.SessionRevocationUserSession, model.SessionRevocationUserLogout, model.SessionRevocationUserAllSessions} {
		t.Run(string(reason), func(t *testing.T) {
			user := saveUser(t, ctx, ss)
			session, _, raw := saveSession(t, ctx, ss, user.ID.String(), 10)
			at := DatabaseNow(t, ss).Add(100 * time.Millisecond)
			revoke := func(auditID model.AuditEventID) (*store.SessionRevocationResult, bool, error) {
				if reason == model.SessionRevocationUserAllSessions {
					input := &store.UserSessionsRevocation{UserID: user.ID, RevokedAt: at, Reason: reason, AuditEventID: auditID, AuditAt: at}
					result, revokeErr := ss.Session().RevokeAllForUser(ctx, input)
					if revokeErr != nil {
						return nil, false, revokeErr
					}
					value := &store.SessionRevocationResult{}
					if len(result.Sessions) > 0 {
						value.Session = result.Sessions[0]
					}
					return value, input.NoOp, nil
				}
				result, revokeErr := ss.Session().Revoke(ctx, &store.SessionRevocation{
					SessionID: session.ID, UserID: user.ID, RevokedAt: at,
					Reason: reason, AuditEventID: auditID, AuditAt: at,
				})
				return result, result != nil && result.Session == nil, revokeErr
			}
			_, _, err = revoke(model.NewAuditEventID())
			require.Error(t, err, "self revocation committed without its audit attempt")
			credential, active, sessionErr := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(raw.access), model.SessionCredentialAccess)
			require.NoError(t, sessionErr)
			require.False(t, credential.RevokedAt.Valid, "audit failure left session or credential revoked")
			require.False(t, active.RevokedAt.Valid, "audit failure left session or credential revoked")
			attempt := saveSessionAuditAttempt(t, ctx, ss, user.ID.String())
			result, noop, sessionErr := revoke(attempt.ID)
			require.NoError(t, sessionErr)
			require.False(t, noop, "self revocation = %#v, no-op", result)
			require.NotNil(t, result.Session, "self revocation = %#v, no-op", result)
			require.True(t, at.Equal(result.Session.RevokedAt.Time), "self revocation = %#v, no-op", result)
			audit, sessionErr := ss.Audit().Get(ctx, attempt.ID)
			require.NoError(t, sessionErr)
			require.Equal(t, model.AuditStatusSuccess, audit.Status)
			credential, revoked, sessionErr := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(raw.access), model.SessionCredentialAccess)
			require.NoError(t, sessionErr)
			require.True(t, at.Equal(credential.RevokedAt.Time), "audit succeeded without atomic credential-family revocation")
			require.True(t, at.Equal(revoked.RevokedAt.Time), "audit succeeded without atomic credential-family revocation")

			repeatAttempt := saveSessionAuditAttempt(t, ctx, ss, user.ID.String())
			repeat, noop, sessionErr := revoke(repeatAttempt.ID)
			if reason == model.SessionRevocationUserSession {
				require.True(t, store.IsNotFound(sessionErr), "repeated single self revocation")
				return
			}
			require.NoError(t, sessionErr)
			require.True(t, noop, "repeated self revocation = %#v, no-op", repeat)
			require.Nil(t, repeat.Session, "repeated self revocation = %#v, no-op", repeat)
			repeatAudit, sessionErr := ss.Audit().Get(ctx, repeatAttempt.ID)
			require.NoError(t, sessionErr)
			require.Equal(t, model.AuditStatusSuccess, repeatAudit.Status)
			_, _, sessionErr = revoke(model.NewAuditEventID())
			require.Error(t, sessionErr, "self revocation no-op skipped required audit")
		})
	}
	after, err := ss.Mail().ListDeliveries(ctx, store.MailDeliveryListOptions{TemplateKeys: []model.MailTemplateKey{model.MailTemplateIdentitySessionsRevokedByAdmin}, Limit: 200})
	require.NoError(t, err)
	require.Len(t, after, len(before), "self revocation created administrator notices: before")
}

func testSessionPasswordProof(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	proof := testPasswordProof(t, ctx, ss, user.ID)
	for _, test := range []struct {
		name  string
		proof store.PasswordCredentialProof
	}{
		{name: "missing"},
		{name: "credential", proof: store.PasswordCredentialProof{ID: model.NewPasswordCredentialID(), Revision: proof.Revision}},
		{name: "revision", proof: store.PasswordCredentialProof{ID: proof.ID, Revision: proof.Revision + 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			session, credentials, _ := newSessionAt(user.ID.String(), DatabaseNow(t, ss))
			_, _, err := SaveSession(ctx, ss, &store.SessionCreation{
				Session: session, Credentials: credentials, MaximumActive: 10, PasswordProof: test.proof,
			})
			require.ErrorIs(t, err, store.ErrPasswordCredentialChanged)
		})
	}
	remaining, err := ss.Session().ListByUser(ctx, everySession(user.ID))
	require.NoError(t, err)
	require.Empty(t, remaining, "failed password proof created")
	credential, err := ss.PasswordCredential().GetByUser(ctx, user.ID)
	require.NoError(t, err)
	require.NoError(t, ss.PasswordCredential().Rehash(ctx, &store.PasswordCredentialRehash{
		ID: credential.ID, UserID: user.ID, ExpectedRevision: credential.Revision,
		ExpectedHash: credential.PasswordHash, PasswordHash: "encoded-rehashed-session-password",
	}))

	session, credentials, _ := newSessionAt(user.ID.String(), DatabaseNow(t, ss))
	_, _, err = SaveSession(ctx, ss, &store.SessionCreation{
		Session: session, Credentials: credentials, MaximumActive: 10, PasswordProof: proof,
	})
	require.NoError(t, err)
}

func testSessionEnforceExpiry(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	active, _, _ := saveSession(t, ctx, ss, user.ID.String(), 10)
	for _, invalidAt := range []time.Time{{}, time.Unix(0, 0), time.Unix(-1, 0)} {
		_, err := ss.Session().EnforceExpiry(ctx, &store.SessionExpiryEnforcement{ID: active.ID, UserID: user.ID, At: invalidAt})
		var invalid *store.ErrInvalidInput
		require.ErrorAs(t, err, &invalid, "EnforceExpiry(%v) error", invalidAt)
	}
	beforeExpiry, err := ss.Session().EnforceExpiry(
		ctx,
		&store.SessionExpiryEnforcement{ID: active.ID, UserID: user.ID, At: active.IdleExpiresAt.Add(24 * time.Hour)},
	)
	require.NoError(t, err)
	require.False(t, beforeExpiry.Expired)
	require.NotNil(t, beforeExpiry.Session)
	require.Equal(t, active.ID, beforeExpiry.Session.ID)
	require.False(t, beforeExpiry.Session.RevokedAt.Valid)

	for _, expiry := range []string{"idle", "absolute"} {
		t.Run(expiry, func(t *testing.T) {
			_, expired, raw := saveSessionTimeFixture(t, ss, expiry, DatabaseNow(t, ss).Add(time.Minute))
			AdvanceClock(t, ss, 2*time.Minute)
			at := expired.CreatedAt.AddDate(-1, 0, 0)
			result, err := ss.Session().EnforceExpiry(
				ctx,
				&store.SessionExpiryEnforcement{ID: expired.ID, UserID: expired.UserID, At: at},
			)
			require.NoError(t, err)
			require.True(t, result.Expired)
			require.NotNil(t, result.Session)
			require.True(t, result.Session.RevokedAt.Time.After(result.Session.IdleExpiresAt))
			if expiry == "absolute" {
				require.True(t, result.Session.RevokedAt.Time.After(result.Session.ExpiresAt))
			}
			at = result.Session.RevokedAt.Time
			require.Equal(t, model.SessionRevocationExpired, result.Session.RevocationReason)
			for _, token := range []struct {
				raw  string
				kind model.SessionCredentialKind
			}{{raw.access, model.SessionCredentialAccess}, {raw.refresh, model.SessionCredentialRefresh}} {
				credential, resolved, resolveErr := ss.SessionCredential().GetSessionByTokenHash(
					ctx, model.HashToken(token.raw), token.kind,
				)
				require.NoError(t, resolveErr)
				require.True(t, credential.RevokedAt.Time.Equal(at), "expired credential/session = %#v / %#v", credential, resolved)
				require.True(t, resolved.RevokedAt.Time.Equal(at), "expired credential/session = %#v / %#v", credential, resolved)
			}
			_, err = ss.Session().EnforceExpiry(ctx, &store.SessionExpiryEnforcement{ID: expired.ID, UserID: expired.UserID, At: at.Add(time.Microsecond)})
			require.True(t, store.IsNotFound(err), "repeated EnforceExpiry() error")
		})
	}
}

func testSessionSaveResolveAndList(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, credentials, raw := saveSession(t, ctx, ss, user.ID.String(), 10)
	require.Len(t, credentials, 2, "Save() session=%#v credentials", session)
	require.Equal(t, user.ID, session.UserID, "Save() session=%#v credentials", session)
	credential, resolved, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx,
		model.HashToken(raw.access),
		model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.Equal(t, session.ID, credential.SessionID, "resolved credential=%#v session=%#v", credential, resolved)
	require.Equal(t, session.ID, resolved.ID, "resolved credential=%#v session=%#v", credential, resolved)
	list, err := ss.Session().ListByUser(ctx, everySession(user.ID))
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, session.ID, list[0].ID)
	active, err := ss.Session().ListActiveByUser(ctx, user.ID, session.CreatedAt)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, session.ID, active[0].ID)
	active, err = ss.Session().ListActiveByUser(ctx, user.ID, session.ExpiresAt)
	require.NoError(t, err)
	require.Empty(t, active)
}

func testSessionMaximumActive(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	saveSession(t, ctx, ss, user.ID.String(), 1)
	session, credentials, _ := newSessionAt(user.ID.String(), DatabaseNow(t, ss))
	_, _, err := SaveSession(ctx, ss, testSessionCreation(t, ctx, ss, session, credentials, 1))
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "sessions_maximum_per_user", conflict.Constraint)
}

func testSessionUpdateActivity(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, _, _ := saveSession(t, ctx, ss, user.ID.String(), 10)
	other, _, _ := saveSession(t, ctx, ss, user.ID.String(), 10)
	user, err := ss.User().Get(ctx, user.ID)
	require.NoError(t, err)
	at := session.LastActivityAt.Add(time.Second)
	idle := at.Add(time.Hour)
	require.NoError(t, ss.Session().UpdateActivity(ctx, &store.SessionActivityUpdate{ID: session.ID, LastActivityAt: at, IdleExpiresAt: idle}))
	got, err := ss.Session().Get(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, got.LastActivityAt.Equal(at))
	require.True(t, got.IdleExpiresAt.Equal(idle))
	signedIn, err := ss.User().Get(ctx, user.ID)
	require.NoError(t, err)
	require.True(t, at.Equal(signedIn.LastActivityAt.Time), "Session activity advances the User's last activity")
	require.Equal(t, user.LastLoginAt, signedIn.LastLoginAt, "activity is not a sign-in")
	require.Equal(t, user.Revision, signedIn.Revision, "activity is not a profile change")

	// A second session reporting older activity cannot move the user backwards.
	earlier := other.LastActivityAt.Add(100 * time.Millisecond)
	require.True(t, earlier.Before(at))
	require.NoError(t, ss.Session().UpdateActivity(ctx, &store.SessionActivityUpdate{ID: other.ID, LastActivityAt: earlier, IdleExpiresAt: earlier.Add(time.Hour)}))
	unmoved, err := ss.User().Get(ctx, user.ID)
	require.NoError(t, err)
	require.True(t, at.Equal(unmoved.LastActivityAt.Time), "older activity moved the User backwards")
	require.Equal(t, user.LastLoginAt, unmoved.LastLoginAt)

	err = ss.Session().UpdateActivity(ctx, &store.SessionActivityUpdate{ID: model.SessionID(model.NewID()), LastActivityAt: at, IdleExpiresAt: idle})
	require.True(t, store.IsNotFound(err), "UpdateActivity(missing) error = %v", err)
	t.Run("CannotReviveIdleSession", func(t *testing.T) {
		_, short, _ := saveSessionTimeFixture(t, ss, "idle", DatabaseNow(t, ss).Add(time.Minute))
		activity := DatabaseNow(t, ss)
		AdvanceClock(t, ss, 2*time.Minute)
		err := ss.Session().UpdateActivity(ctx, &store.SessionActivityUpdate{
			ID: short.ID, LastActivityAt: activity, IdleExpiresAt: activity.Add(time.Hour),
		})
		require.True(t, store.IsNotFound(err), "idle-expired Session accepted activity: %v", err)
		saved, err := ss.Session().Get(ctx, short.ID)
		require.NoError(t, err)
		require.Equal(t, short.LastActivityAt, saved.LastActivityAt)
		require.Equal(t, short.IdleExpiresAt, saved.IdleExpiresAt)
	})

}

func testSessionRevoke(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	before, err := ss.Mail().ListDeliveries(ctx, store.MailDeliveryListOptions{Limit: 200})
	require.NoError(t, err)
	session, _, raw := saveSession(t, ctx, ss, user.ID.String(), 10)
	at := DatabaseNow(t, ss).Add(100 * time.Millisecond)
	other := saveUser(t, ctx, ss)
	_, err = ss.Session().Withdraw(ctx, &store.SessionWithdrawal{ID: session.ID, UserID: user.ID, RevokedAt: at, Reason: model.SessionRevocationUserLogout})
	require.ErrorAs(t, err, new(*store.ErrInvalidInput))
	_, err = ss.Session().Withdraw(ctx, &store.SessionWithdrawal{ID: session.ID, UserID: other.ID, RevokedAt: at, Reason: model.SessionRevocationInactiveUser})
	require.True(t, store.IsNotFound(err), "cross-user Revoke() error")
	unrevoked, err := ss.Session().Get(ctx, session.ID)
	require.NoError(t, err)
	require.False(t, unrevoked.RevokedAt.Valid)
	withdrawn, err := ss.Session().Withdraw(ctx, &store.SessionWithdrawal{ID: session.ID, UserID: user.ID, RevokedAt: at, Reason: model.SessionRevocationInactiveUser})
	require.NoError(t, err)
	require.Empty(t, withdrawn.FencedAttempts)
	credential, got, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx,
		model.HashToken(raw.access),
		model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.True(t, at.Equal(credential.RevokedAt.Time), "revoked credential=%#v session=%#v", credential, got)
	require.True(t, at.Equal(got.RevokedAt.Time), "revoked credential=%#v session=%#v", credential, got)
	require.Equal(t, model.SessionRevocationInactiveUser, got.RevocationReason, "revoked credential=%#v session=%#v", credential, got)
	active, err := ss.Session().ListActiveByUser(ctx, user.ID, model.TimeUTC(at))
	require.NoError(t, err)
	require.Empty(t, active)
	after, err := ss.Mail().ListDeliveries(ctx, store.MailDeliveryListOptions{Limit: 200})
	require.NoError(t, err)
	require.Len(t, after, len(before), "ordinary self/logout revocation created mail: before")
}

func testSessionRevokeWithAudit(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, _, raw := saveSession(t, ctx, ss, user.ID.String(), 10)
	at := DatabaseNow(t, ss).Add(100 * time.Millisecond)

	missingAuditCommand := sessionRevocationWithNotice(t, &store.SessionRevocation{
		SessionID: session.ID, UserID: user.ID, RevokedAt: at,
		Reason: model.SessionRevocationAdministratorSession, AuditEventID: model.NewAuditEventID(), AuditAt: at,
	})
	_, err := ss.Session().Revoke(ctx, missingAuditCommand)
	require.Error(t, err, "Revoke() succeeded without its audit attempt")
	_, getErr := ss.Mail().GetDelivery(ctx, missingAuditCommand.Delivery.ID)
	require.True(t, store.IsNotFound(getErr), "administrative Session notice survived audit rollback")
	unrevoked, err := ss.Session().Get(ctx, session.ID)
	require.NoError(t, err)
	require.False(t, unrevoked.RevokedAt.Valid)
	credential, _, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx, model.HashToken(raw.access), model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.False(t, credential.RevokedAt.Valid)

	attempt := saveSessionAuditAttempt(t, ctx, ss, user.ID.String())
	command := sessionRevocationWithNotice(t, &store.SessionRevocation{
		SessionID: session.ID, UserID: user.ID, RevokedAt: at,
		Reason: model.SessionRevocationAdministratorSession, AuditEventID: attempt.ID, AuditAt: at,
	})
	result, err := ss.Session().Revoke(ctx, command)
	require.NoError(t, err)
	require.True(t, at.Equal(result.Session.RevokedAt.Time))
	delivery, getErr := ss.Mail().GetDelivery(ctx, command.Delivery.ID)
	require.NoError(t, getErr, "administrative revoke notice = %#v", delivery)
	require.Equal(t, model.MailTemplateIdentitySessionsRevokedByAdmin, delivery.TemplateKey, "administrative revoke notice = %#v", delivery)
	audit, err := ss.Audit().Get(ctx, attempt.ID)
	require.NoError(t, err)
	require.Equal(t, model.AuditStatusSuccess, audit.Status)
	revokedCredential, got, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx, model.HashToken(raw.access), model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.True(t, at.Equal(revokedCredential.RevokedAt.Time), "revoked credential=%#v session=%#v", revokedCredential, got)
	require.True(t, at.Equal(got.RevokedAt.Time), "revoked credential=%#v session=%#v", revokedCredential, got)
}

func testSessionRevokeAllForUser(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	first, _, firstRaw := saveSession(t, ctx, ss, user.ID.String(), 10)
	second, _, secondRaw := saveSession(t, ctx, ss, user.ID.String(), 10)
	other := saveUser(t, ctx, ss)
	otherSession, _, _ := saveSession(t, ctx, ss, other.ID.String(), 10)
	at := DatabaseNow(t, ss).Add(100 * time.Millisecond)
	revocation, err := RevokeAllUserSessions(ctx, ss, user.ID, at)
	require.NoError(t, err)
	require.Len(t, revocation.Sessions, 2)
	for _, id := range []string{first.ID.String(), second.ID.String()} {
		got, getErr := ss.Session().Get(ctx, model.SessionID(id))
		require.NoError(t, getErr)
		require.True(t, at.Equal(got.RevokedAt.Time), "session %s not revoked: %#v", id, got)
	}
	for _, raw := range []rawSessionCredentials{firstRaw, secondRaw} {
		for _, token := range []struct {
			raw  string
			kind model.SessionCredentialKind
		}{{raw.access, model.SessionCredentialAccess}, {raw.refresh, model.SessionCredentialRefresh}} {
			credential, _, getErr := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(token.raw), token.kind)
			require.NoError(t, getErr)
			require.True(t, at.Equal(credential.RevokedAt.Time), "%s credential stayed live", token.kind)
		}
	}
	gotOther, err := ss.Session().Get(ctx, otherSession.ID)
	require.NoError(t, err)
	require.False(t, gotOther.RevokedAt.Valid)
}

func testSessionRevokeAllForUserWithAudit(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	first, _, firstRaw := saveSession(t, ctx, ss, user.ID.String(), 10)
	second, _, _ := saveSession(t, ctx, ss, user.ID.String(), 10)
	at := DatabaseNow(t, ss).Add(100 * time.Millisecond)

	_, err := ss.Session().RevokeAllForUser(ctx, userSessionsRevocationWithNotice(t, &store.UserSessionsRevocation{
		UserID: user.ID, RevokedAt: at, Reason: model.SessionRevocationAdministratorAllSessions,
		AuditEventID: model.NewAuditEventID(), AuditAt: at,
	}))
	require.Error(t, err, "RevokeAllForUser() succeeded without its audit attempt")
	for _, id := range []string{first.ID.String(), second.ID.String()} {
		got, getErr := ss.Session().Get(ctx, model.SessionID(id))
		require.NoError(t, getErr)
		require.False(t, got.RevokedAt.Valid, "session %s survived audit rollback: %#v", id, got)
	}
	credential, _, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx, model.HashToken(firstRaw.access), model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.False(t, credential.RevokedAt.Valid)

	attempt := saveSessionAuditAttempt(t, ctx, ss, user.ID.String())
	command := userSessionsRevocationWithNotice(t, &store.UserSessionsRevocation{
		UserID: user.ID, RevokedAt: at, Reason: model.SessionRevocationAdministratorAllSessions,
		AuditEventID: attempt.ID, AuditAt: at,
	})
	result, err := ss.Session().RevokeAllForUser(ctx, command)
	require.NoError(t, err)
	require.Len(t, result.Sessions, 2)
	revokedCredential, _, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx, model.HashToken(firstRaw.access), model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.True(t, at.Equal(revokedCredential.RevokedAt.Time), "revoke-all left a credential live")
	delivery, getErr := ss.Mail().GetDelivery(ctx, command.Delivery.ID)
	require.NoError(t, getErr, "administrative revoke-all notice = %#v", delivery)
	require.Equal(t, model.MailTemplateIdentitySessionsRevokedByAdmin, delivery.TemplateKey, "administrative revoke-all notice = %#v", delivery)
	audit, err := ss.Audit().Get(ctx, attempt.ID)
	require.NoError(t, err)
	require.Equal(t, model.AuditStatusSuccess, audit.Status)
	replayAttempt := saveSessionAuditAttempt(t, ctx, ss, user.ID.String())
	replay := userSessionsRevocationWithNotice(t, &store.UserSessionsRevocation{
		UserID: user.ID, RevokedAt: at.Add(1 * time.Millisecond), Reason: model.SessionRevocationAdministratorAllSessions,
		AuditEventID: replayAttempt.ID, AuditAt: at.Add(1 * time.Millisecond),
	})
	replayed, replayErr := ss.Session().RevokeAllForUser(ctx, replay)
	require.NoError(t, replayErr)
	require.Empty(t, replayed.Sessions)
	_, getErr = ss.Mail().GetDelivery(ctx, replay.Delivery.ID)
	require.True(t, store.IsNotFound(getErr), "replayed revoke-all persisted duplicate notice")
}

func testSessionRevokeOtherSessionsKeepsCurrent(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	kept, _, keptRaw := saveSession(t, ctx, ss, user.ID.String(), 10)
	other, _, otherRaw := saveSession(t, ctx, ss, user.ID.String(), 10)
	stranger := saveUser(t, ctx, ss)
	strangerSession, _, _ := saveSession(t, ctx, ss, stranger.ID.String(), 10)
	at := DatabaseNow(t, ss).Add(100 * time.Millisecond)
	revokeOthers := func(keep model.SessionID, reason model.SessionRevocationReason, auditID model.AuditEventID) (*store.UserSessionsRevocation, *store.UserSessionsRevocationResult, error) {
		input := &store.UserSessionsRevocation{
			UserID: user.ID, KeepSessionID: keep, RevokedAt: at, Reason: reason,
			AuditEventID: auditID, AuditAt: at,
		}
		result, err := ss.Session().RevokeAllForUser(ctx, input)
		return input, result, err
	}

	for name, test := range map[string]struct {
		keep   model.SessionID
		reason model.SessionRevocationReason
	}{
		"keep without other-sessions reason": {keep: kept.ID, reason: model.SessionRevocationUserAllSessions},
		"other-sessions reason without keep": {reason: model.SessionRevocationUserOtherSessions},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := revokeOthers(test.keep, test.reason, saveSessionAuditAttempt(t, ctx, ss, user.ID.String()).ID)
			var invalid *store.ErrInvalidInput
			require.ErrorAs(t, err, &invalid)
		})
	}
	_, _, err := revokeOthers(strangerSession.ID, model.SessionRevocationUserOtherSessions, saveSessionAuditAttempt(t, ctx, ss, user.ID.String()).ID)
	require.True(t, store.IsNotFound(err), "kept Session of another User = %v", err)

	attempt := saveSessionAuditAttempt(t, ctx, ss, user.ID.String())
	input, result, err := revokeOthers(kept.ID, model.SessionRevocationUserOtherSessions, attempt.ID)
	require.NoError(t, err)
	require.False(t, input.NoOp)
	require.Len(t, result.Sessions, 1)
	require.Equal(t, other.ID, result.Sessions[0].ID)
	require.Equal(t, model.SessionRevocationUserOtherSessions, result.Sessions[0].RevocationReason)
	_, keptSession, err := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(keptRaw.access), model.SessionCredentialAccess)
	require.NoError(t, err)
	require.False(t, keptSession.RevokedAt.Valid, "kept Session was revoked")
	otherCredential, _, err := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(otherRaw.access), model.SessionCredentialAccess)
	require.NoError(t, err)
	require.True(t, at.Equal(otherCredential.RevokedAt.Time), "other Session credential stayed live")
	untouched, err := ss.Session().Get(ctx, strangerSession.ID)
	require.NoError(t, err)
	require.False(t, untouched.RevokedAt.Valid, "another User's Session was revoked")
	audit, err := ss.Audit().Get(ctx, attempt.ID)
	require.NoError(t, err)
	require.Equal(t, model.AuditStatusSuccess, audit.Status)
	var recorded map[string]any
	require.NoError(t, json.Unmarshal(audit.Result, &recorded))
	require.Equal(t, kept.ID.String(), recorded["kept_session_id"])
	require.EqualValues(t, 1, recorded["revoked_session_count"])

	repeat, repeated, err := revokeOthers(kept.ID, model.SessionRevocationUserOtherSessions, saveSessionAuditAttempt(t, ctx, ss, user.ID.String()).ID)
	require.NoError(t, err)
	require.True(t, repeat.NoOp, "repeat = %#v", repeated)
	require.Empty(t, repeated.Sessions)

	_, _, err = revokeOthers(other.ID, model.SessionRevocationUserOtherSessions, saveSessionAuditAttempt(t, ctx, ss, user.ID.String()).ID)
	require.True(t, store.IsNotFound(err), "revoked kept Session = %v", err)
}

func testSessionDisabledMailRecordsTerminalAdministrativeNotice(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, _, _ := saveSession(t, ctx, ss, user.ID.String(), 10)
	at := DatabaseNow(t, ss).Add(100 * time.Millisecond)
	attempt := saveSessionAuditAttempt(t, ctx, ss, user.ID.String())
	command := sessionRevocationWithNotice(t, &store.SessionRevocation{
		SessionID: session.ID, UserID: user.ID, RevokedAt: at,
		Reason: model.SessionRevocationAdministratorSession, AuditEventID: attempt.ID, AuditAt: at,
	})
	command.Delivery, command.DeliveryJob = suppressSecurityNoticeForDisabledMail(t, command.Delivery, command.DeliveryJob)
	_, err := ss.Session().Revoke(ctx, command)
	require.NoError(t, err)
	delivery, err := ss.Mail().GetDelivery(ctx, command.Delivery.ID)
	require.NoError(t, err)
	require.Equal(t, model.MailDeliverySuppressed, delivery.State)
	require.Equal(t, model.MailDeliveryDisabledCode, delivery.PublicFailureCode)
	require.Empty(t, delivery.EncryptedPayload)
}

func saveSessionAuditAttempt(t *testing.T, ctx context.Context, ss store.Store, userID string) *model.AuditEvent {
	t.Helper()
	attempt, err := ss.Audit().Save(ctx, &model.AuditEvent{
		Action:    string(model.ActionSessionManage),
		Resource:  model.Resource{Type: model.ResourceUser, ID: userID},
		ScopeType: model.RoleScopeInstitution, ScopeID: model.NewID(),
		Status: model.AuditStatusAttempt, NodeID: "test-node",
	})
	require.NoError(t, err)
	return attempt
}

// testSessionRefreshRetryGrace presents a key-bound session's refresh token
// again, as a client does when the reply to its refresh was lost. Within the
// grace, and while the replacement it never received is unused, the retry
// rotates that replacement; anything else is reuse and revokes the session.
func testSessionRefreshRetryGrace(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	publicJWK, _ := storetestDesktopAuthorizationKey()
	rotate := func(refreshHash string, grace time.Duration) (*store.SessionRotation, string) {
		t.Helper()
		next := model.HashToken(model.NewCredentialToken())
		rotation, err := ss.SessionCredential().RotateRefresh(ctx, &store.SessionRefreshRotation{TokenHash: refreshHash,
			Access:    &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())},
			Refresh:   &model.SessionCredential{TokenHash: next},
			AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: time.Hour, RetryGrace: grace})
		require.NoError(t, err)
		return rotation, next
	}
	const grace = time.Minute

	t.Run("RetryRotatesTheUnreceivedReplacement", func(t *testing.T) {
		session, _, first := signInDesktopTokens(t, ctx, ss, saveUser(t, ctx, ss).ID, institution.ID, publicJWK)
		rotation, unreceived := rotate(first, grace)
		require.False(t, rotation.ReplayDetected)
		retry, received := rotate(first, grace)
		require.False(t, retry.ReplayDetected, "a retry within the grace is not reuse")
		require.Equal(t, rotation.RefreshCredential.ID, retry.RefreshCredential.ParentID, "the retry rotates the unreceived replacement")
		require.Equal(t, rotation.RefreshCredential.FamilyID, retry.RefreshCredential.FamilyID)
		unreceivedAccess, _, err := ss.SessionCredential().GetSessionByTokenHash(ctx, rotation.AccessCredential.TokenHash, model.SessionCredentialAccess)
		require.NoError(t, err)
		require.True(t, unreceivedAccess.RevokedAt.Valid, "the unreceived access token is revoked")
		replaced, _, err := ss.SessionCredential().GetSessionByTokenHash(ctx, unreceived, model.SessionCredentialRefresh)
		require.NoError(t, err)
		require.Equal(t, retry.RefreshCredential.ID, replaced.ReplacedByID)
		require.False(t, replaced.UsedAt.Valid, "the unreceived replacement is superseded, not used")
		require.False(t, replaced.RevokedAt.Valid, "a superseded token still reaches reuse detection")
		live, err := ss.Session().Get(ctx, session.ID)
		require.NoError(t, err)
		require.False(t, live.RevokedAt.Valid)

		// The client went on with what it received, so the replacement it was
		// handed earlier is spent: presenting either older token now is reuse.
		next, _ := rotate(received, grace)
		require.False(t, next.ReplayDetected)
		reuse, _ := rotate(unreceived, grace)
		require.True(t, reuse.ReplayDetected, "a replacement whose own successor was used is reuse")
	})
	t.Run("RetryAgainAfterALostRetry", func(t *testing.T) {
		session, _, first := signInDesktopTokens(t, ctx, ss, saveUser(t, ctx, ss).ID, institution.ID, publicJWK)
		rotate(first, grace)
		retry, _ := rotate(first, grace)
		require.False(t, retry.ReplayDetected)
		again, received := rotate(first, grace)
		require.False(t, again.ReplayDetected, "the reply to the retry was lost too")
		require.Equal(t, retry.RefreshCredential.ID, again.RefreshCredential.ParentID, "the second retry rotates the first retry's replacement")
		next, _ := rotate(received, grace)
		require.False(t, next.ReplayDetected, "the client goes on with what it received")
		live, err := ss.Session().Get(ctx, session.ID)
		require.NoError(t, err)
		require.False(t, live.RevokedAt.Valid)
	})
	t.Run("ACopyHoldingASupersededTokenIsCaught", func(t *testing.T) {
		// One copy refreshed and holds the replacement; another, with the
		// same key, presents the old token and supersedes it.
		session, _, first := signInDesktopTokens(t, ctx, ss, saveUser(t, ctx, ss).ID, institution.ID, publicJWK)
		_, held := rotate(first, grace)
		retry, _ := rotate(first, grace)
		require.False(t, retry.ReplayDetected)
		reuse, _ := rotate(held, grace)
		require.True(t, reuse.ReplayDetected, "the first copy's next refresh reveals the second")
		revoked, err := ss.Session().Get(ctx, session.ID)
		require.NoError(t, err)
		require.True(t, revoked.RevokedAt.Valid)
	})
	t.Run("UsedReplacementMakesTheRetryReuse", func(t *testing.T) {
		_, _, first := signInDesktopTokens(t, ctx, ss, saveUser(t, ctx, ss).ID, institution.ID, publicJWK)
		_, second := rotate(first, grace)
		rotation, _ := rotate(second, grace)
		require.False(t, rotation.ReplayDetected)
		reuse, _ := rotate(first, grace)
		require.True(t, reuse.ReplayDetected)
	})
	t.Run("AfterTheGraceItIsReuse", func(t *testing.T) {
		_, _, first := signInDesktopTokens(t, ctx, ss, saveUser(t, ctx, ss).ID, institution.ID, publicJWK)
		rotate(first, grace)
		AdvanceClock(t, ss, grace)
		reuse, _ := rotate(first, grace)
		require.True(t, reuse.ReplayDetected)
	})
	t.Run("NoGraceWithoutAKey", func(t *testing.T) {
		_, _, raw := saveSession(t, ctx, ss, saveUser(t, ctx, ss).ID.String(), 10)
		rotate(model.HashToken(raw.refresh), grace)
		reuse, _ := rotate(model.HashToken(raw.refresh), grace)
		require.True(t, reuse.ReplayDetected, "a bearer session gets no grace")
	})
	t.Run("NoGraceUnlessAsked", func(t *testing.T) {
		_, _, first := signInDesktopTokens(t, ctx, ss, saveUser(t, ctx, ss).ID, institution.ID, publicJWK)
		rotate(first, 0)
		reuse, _ := rotate(first, 0)
		require.True(t, reuse.ReplayDetected)
	})
}

func testSessionRotateAndDetectReplay(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, _, raw := saveSession(t, ctx, ss, user.ID.String(), 10)
	newAccessRaw := model.NewCredentialToken()
	newRefreshRaw := model.NewCredentialToken()
	rotation, err := ss.SessionCredential().RotateRefresh(
		ctx,
		&store.SessionRefreshRotation{TokenHash: model.HashToken(raw.refresh), Access: &model.SessionCredential{
			TokenHash: model.HashToken(newAccessRaw),
		}, Refresh: &model.SessionCredential{
			TokenHash: model.HashToken(newRefreshRaw),
		}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: 24 * time.Hour},
	)
	require.NoError(t, err)
	require.False(t, rotation.ReplayDetected)
	rotated, err := ss.Session().Get(ctx, session.ID)
	require.NoError(t, err)
	rotatedUser, err := ss.User().Get(ctx, user.ID)
	require.NoError(t, err)
	require.True(t, rotated.LastActivityAt.Equal(rotatedUser.LastActivityAt.Time), "rotation advances the User's last activity with the Session's")
	require.Equal(t, model.SessionCredentialAccess, rotation.AccessCredential.Kind)
	require.False(t, rotation.RefreshCredential.ParentID.IsZero())
	oldAccess, _, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx,
		model.HashToken(raw.access),
		model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.Equal(t, rotated.LastActivityAt, oldAccess.RevokedAt.Time)

	replayBefore := DatabaseNow(t, ss)
	replay, err := ss.SessionCredential().RotateRefresh(
		ctx,
		&store.SessionRefreshRotation{TokenHash: model.HashToken(raw.refresh), Access: &model.SessionCredential{
			TokenHash: model.HashToken(model.NewCredentialToken()),
		}, Refresh: &model.SessionCredential{
			TokenHash: model.HashToken(model.NewCredentialToken()),
		}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: 24 * time.Hour},
	)
	require.NoError(t, err)
	require.True(t, replay.ReplayDetected)
	replayAt := replay.Session.RevokedAt.Time
	require.WithinRange(t, replayAt, replayBefore, DatabaseNow(t, ss))
	newAccess, replayedSession, err := ss.SessionCredential().GetSessionByTokenHash(
		ctx,
		model.HashToken(newAccessRaw),
		model.SessionCredentialAccess,
	)
	require.NoError(t, err)
	require.True(t, newAccess.RevokedAt.Time.Equal(replayAt), "replay did not revoke family: credential=%#v session=%#v", newAccess, replayedSession)
	require.True(t, replayedSession.RevokedAt.Time.Equal(replayAt), "replay did not revoke family: credential=%#v session=%#v", newAccess, replayedSession)
}

func testSessionRotateEnforcesSessionExpiry(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, _, raw := saveSession(t, ctx, ss, user.ID.String(), 10)
	AdvanceClockPast(t, ss, session.IdleExpiresAt)
	rotation, err := ss.SessionCredential().RotateRefresh(
		ctx,
		&store.SessionRefreshRotation{TokenHash: model.HashToken(raw.refresh), Access: &model.SessionCredential{
			TokenHash: model.HashToken(model.NewCredentialToken()),
		}, Refresh: &model.SessionCredential{
			TokenHash: model.HashToken(model.NewCredentialToken()),
		}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: 24 * time.Hour},
	)
	require.NoError(t, err)
	require.True(t, rotation.Expired)
	require.False(t, rotation.ReplayDetected)
	require.NotNil(t, rotation.Session)
	require.GreaterOrEqual(t, rotation.Session.RevokedAt.Time.UnixMicro(), session.IdleExpiresAt.UnixMicro())
	require.Equal(t, model.SessionRevocationExpired, rotation.Session.RevocationReason)
	require.Nil(t, rotation.AccessCredential)
	require.Nil(t, rotation.RefreshCredential)
	access, _, err := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(raw.access), model.SessionCredentialAccess)
	require.NoError(t, err)
	require.True(t, access.RevokedAt.Valid, "expiry at rotation left the access credential live")
}

func testSessionConcurrentRefreshReplay(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, _, raw := saveSession(t, ctx, ss, user.ID.String(), 10)

	type result struct {
		rotation *store.SessionRotation
		err      error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			rotation, err := ss.SessionCredential().RotateRefresh(
				ctx,
				&store.SessionRefreshRotation{TokenHash: model.HashToken(raw.refresh), Access: &model.SessionCredential{
					TokenHash: model.HashToken(model.NewCredentialToken()),
				}, Refresh: &model.SessionCredential{
					TokenHash: model.HashToken(model.NewCredentialToken()),
				}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: 24 * time.Hour},
			)
			results <- result{rotation: rotation, err: err}
		}()
	}
	close(start)

	successes := 0
	replays := 0
	for range 2 {
		outcome := <-results
		require.NoError(t, outcome.err)
		if outcome.rotation.ReplayDetected {
			replays++
		} else {
			successes++
		}
	}
	require.Equal(t, 1, successes, "concurrent rotations: successes")
	require.Equal(t, 1, replays, "concurrent rotations: successes")
	got, err := ss.Session().Get(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, got.RevokedAt.Valid)
	require.Equal(t, model.SessionRevocationRefreshReplay, got.RevocationReason)
}

func testSessionConcurrentRefreshAndRevokeAll(t *testing.T, ss store.Store) {
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, _, raw := saveSession(t, ctx, ss, user.ID.String(), 10)
	rotateAt := session.CreatedAt.Add(time.Second)
	revokeAt := model.TimeUTC(rotateAt.Add(100 * time.Millisecond))
	newAccessRaw := model.NewCredentialToken()
	start := make(chan struct{})
	rotationResult := make(chan error, 1)
	revocationResult := make(chan error, 1)

	go func() {
		<-start
		_, err := ss.SessionCredential().RotateRefresh(
			ctx,
			&store.SessionRefreshRotation{TokenHash: model.HashToken(raw.refresh), Access: &model.SessionCredential{
				TokenHash: model.HashToken(newAccessRaw),
			}, Refresh: &model.SessionCredential{
				TokenHash: model.HashToken(model.NewCredentialToken()),
			}, AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: 24 * time.Hour},
		)
		rotationResult <- err
	}()
	go func() {
		<-start
		_, err := RevokeAllUserSessions(ctx, ss, user.ID, revokeAt)
		revocationResult <- err
	}()
	close(start)

	rotationErr := <-rotationResult
	if rotationErr != nil {
		var conflict *store.ErrConflict
		require.ErrorAs(t, rotationErr, &conflict)
	}
	require.NoError(t, <-revocationResult)

	got, err := ss.Session().Get(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, revokeAt.Equal(got.RevokedAt.Time))
	require.Equal(t, model.SessionRevocationUserAllSessions, got.RevocationReason)
	active, err := ss.Session().ListActiveByUser(ctx, user.ID, rotateAt)
	require.NoError(t, err)
	require.Empty(t, active)
	if rotationErr == nil {
		credential, _, err := ss.SessionCredential().GetSessionByTokenHash(
			ctx,
			model.HashToken(newAccessRaw),
			model.SessionCredentialAccess,
		)
		require.NoError(t, err)
		require.Equal(t, maxRevocationTime(revokeAt, credential.CreatedAt), credential.RevokedAt.Time)
	}
}

func maxRevocationTime(revokedAt, createdAt time.Time) time.Time {
	if createdAt.After(revokedAt) {
		return createdAt
	}
	return revokedAt
}

type rawSessionCredentials struct {
	access  string
	refresh string
}

func newSession(userID string) (*model.Session, []*model.SessionCredential, rawSessionCredentials) {
	now := model.NowUTC()
	session, credentials, raw := newSessionAt(userID, now)
	session.AuthenticatedAt, session.LastActivityAt = now, now
	return session, credentials, raw
}

func newSessionAt(userID string, now time.Time) (*model.Session, []*model.SessionCredential, rawSessionCredentials) {
	absolute := now.Add(30 * 24 * time.Hour)
	session := &model.Session{
		UserID:                 model.UserID(userID),
		ClientType:             model.SessionClientWeb,
		DeviceID:               "test-device",
		DeviceName:             "Test Device",
		AuthenticationMethod:   "password",
		AuthenticationStrength: model.AuthenticationSingleFactor,
		IdleExpiresAt:          now.Add(7 * 24 * time.Hour),
		ExpiresAt:              absolute,
	}
	raw := rawSessionCredentials{
		access:  model.NewCredentialToken(),
		refresh: model.NewCredentialToken(),
	}
	credentials := []*model.SessionCredential{
		{
			Kind:      model.SessionCredentialAccess,
			TokenHash: model.HashToken(raw.access),
			ExpiresAt: now.Add(15 * time.Minute),
		},
		{
			Kind:      model.SessionCredentialRefresh,
			TokenHash: model.HashToken(raw.refresh),
			ExpiresAt: absolute,
		},
	}
	return session, credentials, raw
}

func saveSession(
	t *testing.T,
	ctx context.Context,
	ss store.Store,
	userID string,
	maximum int,
) (*model.Session, []*model.SessionCredential, rawSessionCredentials) {
	t.Helper()
	// Save stamps creation on the node. Keep the proof visible to both clocks.
	at := DatabaseNow(t, ss)
	session, credentials, raw := newSessionAt(userID, at)
	session.AuthenticatedAt = model.NowUTC()
	if at.Before(session.AuthenticatedAt) {
		session.AuthenticatedAt = at
	}
	savedSession, savedCredentials, err := SaveSession(ctx, ss, testSessionCreation(t, ctx, ss, session, credentials, maximum))
	require.NoError(t, err)
	return savedSession, savedCredentials, raw
}

func testSessionCreation(t *testing.T, ctx context.Context, ss store.Store, session *model.Session,
	credentials []*model.SessionCredential, maximum int,
) *store.SessionCreation {
	t.Helper()
	input := &store.SessionCreation{Session: session, Credentials: credentials, MaximumActive: maximum}
	if session.AuthenticationMethod == "password" {
		input.PasswordProof = testPasswordProof(t, ctx, ss, session.UserID)
	}
	return input
}

func testPasswordProof(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID) store.PasswordCredentialProof {
	t.Helper()
	credential, err := ss.PasswordCredential().GetByUser(ctx, userID)
	if store.IsNotFound(err) {
		credential, err = seeder(ss).SeedPasswordCredential(ctx, &model.PasswordCredential{
			UserID: userID, PasswordHash: "encoded-session-fixture-password",
		})
	}
	require.NoError(t, err)
	return store.PasswordCredentialProof{ID: credential.ID, Revision: credential.Revision}
}

// everySession pages all of one fixture user's sessions at once.
func everySession(userID model.UserID) *store.SessionPageQuery {
	return &store.SessionPageQuery{UserID: userID, Limit: store.MaximumSessionPageSize}
}
