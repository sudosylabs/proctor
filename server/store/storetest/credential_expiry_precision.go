// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func testPersonalAccessTokenNativeExpiry(t *testing.T, ss store.Store) {
	ctx := context.Background()
	saveInstitution(t, ctx, ss)
	user, _ := saveLocalUser(t, ctx, ss)
	raw := model.NewCredentialToken()
	candidate := newPersonalAccessToken(user.ID.String(), raw, DatabaseNow(t, ss))
	deadline := DatabaseNow(t, ss).Truncate(time.Millisecond).Add(2*time.Minute + 700*time.Microsecond)
	candidate.ExpiresAt = deadline
	saved, err := createPersonalAccessTokenWithNotice(t, ctx, ss, candidate, 10)
	require.NoError(t, err)
	require.True(t, saved.ExpiresAt.Equal(deadline), "token deadline = %s", saved.ExpiresAt)
	before, err := ss.Session().DatabaseNow(ctx)
	require.NoError(t, err)
	resolved, err := ss.PersonalAccessToken().Resolve(ctx, model.HashToken(raw), deadline.Add(time.Microsecond), time.Hour)
	require.NoError(t, err)
	after, err := ss.Session().DatabaseNow(ctx)
	require.NoError(t, err)
	first := resolved.Token.LastUsedAt
	require.True(t, first.Valid)
	require.False(t, first.Time.Before(before) || first.Time.After(after))
	again, err := ss.PersonalAccessToken().Resolve(ctx, model.HashToken(raw), deadline.Add(time.Hour), time.Hour)
	require.NoError(t, err)
	require.Equal(t, first, again.Token.LastUsedAt)
	AdvanceClock(t, ss, 3*time.Minute)
	_, err = ss.PersonalAccessToken().Resolve(ctx, model.HashToken(raw), before.Add(-100*24*time.Hour), time.Hour)
	require.True(t, store.IsNotFound(err))
}

func testMFANativeExpiry(t *testing.T, ss store.Store) {
	t.Run("invalid decision instants", func(t *testing.T) {
		ctx := context.Background()
		for _, at := range []time.Time{{}, time.Unix(-1, 0), time.Unix(0, 0), time.Unix(0, 1)} {
			userID, sessionID := model.NewUserID(), model.NewSessionID()
			_, err := ss.MFA().Activate(ctx, &store.MFAActivationMutation{
				CredentialID: model.NewMFACredentialID(), UserID: userID,
				SessionID: sessionID, At: at, TimeStep: 1,
				RecoveryCodes: []*model.MFARecoveryCode{{CodeHash: model.HashToken(model.NewCredentialToken())}},
				AuditEventID:  model.NewAuditEventID(), AuditAt: DatabaseNow(t, ss),
			})
			var invalid *store.ErrInvalidInput
			require.ErrorAs(t, err, &invalid, "Activate(%s)", at)
			require.Equal(t, "mfa_credential", invalid.Entity, "Activate(%s)", at)
			require.Equal(t, "activate", invalid.Field, "Activate(%s)", at)
		}
	})
	// Activation decides at the instant it is given. A challenge decides on
	// PostgreSQL's clock, so its boundary isn't the caller's to set.
	for _, point := range []struct {
		name   string
		offset time.Duration
		valid  bool
	}{
		{name: "before", offset: -time.Microsecond, valid: true},
		{name: "nanosecond normalization", offset: -time.Nanosecond, valid: true},
		{name: "at deadline"},
		{name: "after", offset: time.Microsecond},
	} {
		t.Run("activation/"+point.name, func(t *testing.T) {
			ctx := context.Background()
			user := saveUser(t, ctx, ss)
			deadline := DatabaseNow(t, ss).Truncate(time.Millisecond).Add(time.Minute + 700*time.Microsecond)
			candidate, credentials, _ := newSessionAt(user.ID.String(), DatabaseNow(t, ss))
			session, savedCredentials, err := SaveSession(ctx, ss, testSessionCreation(t, ctx, ss, candidate, credentials, 10))
			require.NoError(t, err)
			at := deadline.Add(point.offset).In(time.FixedZone("test", 2*60*60))
			pending, saveErr := seeder(ss).SeedPendingMFA(ctx, &model.MFACredential{
				UserID: user.ID, State: model.MFAStatePending,
				EncryptedSecret: "encrypted-secret", EncryptionKeyID: "0123456789abcdef0123456789abcdef",
				CreatedAt: DatabaseNow(t, ss), PendingExpiresAt: model.OptionalTimeFrom(deadline),
			})
			require.NoError(t, saveErr)
			audit, notice := mfaSecurityNoticeFixture(t, ctx, ss, user, model.MailTemplateIdentityMFAEnabled, at)
			_, err = ss.MFA().Activate(ctx, &store.MFAActivationMutation{
				Principal: mfaSessionPrincipal(session, savedCredentials[0]), RecentAuthenticationTTL: time.Hour,
				CredentialID: pending.ID, UserID: user.ID, TimeStep: DatabaseNow(t, ss).Unix() / 30,
				RecoveryCodes: []*model.MFARecoveryCode{{CodeHash: model.HashToken(model.NewCredentialToken())}},
				SessionID:     session.ID, At: at, AuditEventID: audit.ID, AuditAt: at, Notice: notice,
			})
			if !point.valid {
				current, getErr := ss.MFA().GetByUser(ctx, user.ID)
				require.NoError(t, getErr)
				require.Equal(t, model.MFAStatePending, current.State, "expired activation changed the pending credential")
			}
			if !point.valid {
				require.True(t, store.IsNotFound(err), "expired MFA operation: %v", err)
			} else {
				require.NoError(t, err)
			}
			current, getErr := ss.Session().Get(ctx, session.ID)
			require.NoError(t, getErr)
			if point.valid {
				require.Equal(t, model.AuthenticationMultiFactor, current.AuthenticationStrength, "MFA upgrade lost its native decision instant")
				require.False(t, current.MFACompletedAt.Time.Before(session.CreatedAt) || current.MFACompletedAt.Time.After(DatabaseNow(t, ss)), "MFA upgrade lost its native decision instant")
			} else {
				require.Equal(t, session.AuthenticationStrength, current.AuthenticationStrength, "expired MFA operation changed Session assurance")
				require.False(t, current.MFACompletedAt.Valid, "expired MFA operation recorded MFA completion")
			}
		})
	}
}
