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
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestSettingsRefuseToRetireAKeyNeededByNewEnrollment(t *testing.T) {
	t.Parallel()
	raceMFASettingsAndEnrollment(t, false)
}

func TestSettingsRejectStaleEnrollmentAfterKeyRetirement(t *testing.T) {
	t.Parallel()
	raceMFASettingsAndEnrollment(t, true)
}

func raceMFASettingsAndEnrollment(t *testing.T, saveFirst bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	// Each case pins which write takes the key fence first.
	db := openTestStore(t).runOnce()
	resetTestStore(t, db)
	user := saveIntegrationUser(t, ctx, db, &model.User{Username: "mfa-race", Email: "mfa-race@example.edu"})
	seed := newSettingsSeed(t)
	_, err := db.Settings().Seed(ctx, seed)
	require.NoError(t, err)
	copies, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(copies, seed.WrappingKey)
	require.NoError(t, err)
	before, err := runtime.Load(ctx, db.Settings(), ring)
	require.NoError(t, err)
	old, err := secretseal.NewMFASealer(before.Config.Authentication.MFA)
	require.NoError(t, err)
	candidate := before.Config.Clone()
	candidate.Authentication.MFA.EncryptionKey, err = settings.GenerateSettingsSecret()
	require.NoError(t, err)
	value, err := ring.SealCategory("Authentication", candidate)
	require.NoError(t, err)
	input := &store.SettingsSave{
		Category: "Authentication", Ring: ring, Value: value,
		Author:           store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: seed.OSUser},
		ExpectedRevision: 1, ExpectedRevisions: before.Current, ChangedPaths: []string{"Authentication.MFA.EncryptionKey"},
	}

	// Queue the two real writes at the common fence, then release them in
	// each order. Exactly one of this incompatible pair may commit.
	gate, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = gate.Rollback() }()
	var blockerPID int
	require.NoError(t, gate.Get(ctx, &blockerPID, "SELECT pg_backend_pid() FROM mfa_key_state WHERE singleton FOR UPDATE"))
	saved, enrolled := make(chan error, 1), make(chan error, 1)
	save := func() {
		_, saveErr := db.Settings().Save(ctx, input)
		saved <- saveErr
	}
	enroll := func() {
		_, enrollErr := db.SeedPendingMFA(ctx, &model.MFACredential{
			UserID: user.ID, State: model.MFAStatePending, EncryptedSecret: "pending-secret", EncryptionKeyID: old.PrimaryKeyID(),
			CreatedAt: model.NowUTC(), PendingExpiresAt: model.OptionalTimeFrom(model.NowUTC().Add(time.Minute)),
		})
		enrolled <- enrollErr
	}
	first, second := enroll, save
	if saveFirst {
		first, second = save, enroll
	}
	go first()
	firstPID := waitForBlockedQuery(t, ctx, db, blockerPID, "FROM mfa_key_state")
	go second()
	waitForBlockedQuery(t, ctx, db, firstPID, "FROM mfa_key_state")
	require.NoError(t, gate.Commit())
	saveErr, enrollErr := <-saved, <-enrolled
	if saveFirst {
		require.NoError(t, saveErr)
		var conflict *store.ErrConflict
		require.ErrorAs(t, enrollErr, &conflict)
		require.Equal(t, "stale_primary_key", conflict.Constraint)
	} else {
		require.NoError(t, enrollErr)
		require.True(t, store.IsSettingsMFAKeyConflict(saveErr), "%v", saveErr)
	}

	after, err := runtime.Load(ctx, db.Settings(), ring)
	require.NoError(t, err)
	require.Equal(t, after.Current["Authentication"], after.Applied["Authentication"])
	persisted, err := secretseal.NewMFASealer(after.Config.Authentication.MFA)
	require.NoError(t, err)
	state, err := db.MFA().InspectKeyState(ctx)
	require.NoError(t, err)
	require.True(t, state.CoveredBy(persisted.HasKey))
	require.Equal(t, !saveFirst, persisted.HasKey(old.PrimaryKeyID()))
}

func TestAuthenticationSeedRestoresLatestRevisionAfterRetirement(t *testing.T) {
	t.Parallel()
	db, seed := retireMFAFallbacks(t)
	checkSettingsRecovery(t, db, seed, "Authentication.Password.MinimumLength", "18")
}

func TestAuthenticationSeedRejectsIncompatibleLatestRevision(t *testing.T) {
	t.Parallel()
	db, seed := retireMFAFallbacks(t)
	checkIncompatibleSettingsRecovery(t, db, seed, "Authentication", store.IsSettingsMFAKeyConflict)
}

func TestRetireMFAFallbackAfterAnotherRotation(t *testing.T) {
	t.Parallel()
	retireMFAFallbacks(t)
}

func retireMFAFallbacks(t *testing.T) (*SQLStore, *store.SettingsSeed) {
	t.Helper()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	institution, err := db.SeedInstitution(ctx, &model.Institution{Name: "mfa-rotation", DisplayName: "MFA Rotation"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, db, &model.User{Username: "mfa-rotate", Email: "mfa-rotate@example.edu"})
	seed := newSettingsSeed(t)
	_, err = db.Settings().Seed(ctx, seed)
	require.NoError(t, err)
	copies, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(copies, seed.WrappingKey)
	require.NoError(t, err)
	initial, err := runtime.Load(ctx, db.Settings(), ring)
	require.NoError(t, err)
	cfg := initial.Config.Clone()
	mfa := &cfg.Authentication.MFA
	save := func(retire string) {
		t.Helper()
		value, sealErr := ring.SealCategory("Authentication", cfg)
		require.NoError(t, sealErr)
		revs := readSettingsRevisions(t, db.Settings())
		_, saveErr := db.Settings().Save(ctx, &store.SettingsSave{
			Category: "Authentication", Ring: ring, Value: value, ExpectedRevision: revs["Authentication"], ExpectedRevisions: revs,
			Author:       store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: seed.OSUser},
			ChangedPaths: []string{"Authentication.MFA.DecryptionKeys"}, RetiringMFAKeyID: retire,
		})
		require.NoError(t, saveErr)
	}
	first, err := secretseal.NewMFASealer(*mfa)
	require.NoError(t, err)
	secret, err := first.Seal(secretseal.Binding{Purpose: jobs.MFASealingPurpose, Owner: user.ID.String()}, []byte("synthetic secret"))
	require.NoError(t, err)
	document, err := json.Marshal(secret)
	require.NoError(t, err)
	now := storetest.DatabaseNow(t, db)
	_, err = db.SeedPendingMFA(ctx, &model.MFACredential{UserID: user.ID, State: model.MFAStatePending,
		EncryptedSecret: string(document), EncryptionKeyID: first.PrimaryKeyID(), CreatedAt: now,
		PendingExpiresAt: model.OptionalTimeFrom(now.Add(10 * time.Minute))})
	require.NoError(t, err)
	rotate := func(previous *secretseal.Sealer) *secretseal.Sealer {
		t.Helper()
		mfa.DecryptionKeys = append(mfa.DecryptionKeys, mfa.EncryptionKey)
		key, keyErr := settings.GenerateSettingsSecret()
		require.NoError(t, keyErr)
		mfa.EncryptionKey = key
		save("")
		next, openErr := secretseal.NewMFASealer(*mfa)
		require.NoError(t, openErr)
		start := storetest.MFARekeyStartFixture(t, ctx, db, user, institution, next.PrimaryKeyID(), previous.PrimaryKeyID())
		_, startErr := db.MFA().StartRekey(ctx, start)
		require.NoError(t, startErr)
		result := completeSettingsRekey(t, db, jobs.NewMFARekey(db.MFA(), next).Descriptor)
		proof, proofErr := jobs.DecodeMFARekeyResult(result)
		require.NoError(t, proofErr)
		require.True(t, proof.RetirementSafe)
		require.Equal(t, int64(1), proof.Resealed)
		return next
	}
	second := rotate(first)
	third := rotate(second)
	for _, fallback := range []*secretseal.Sealer{first, second} {
		mfa.DecryptionKeys = mfa.DecryptionKeys[1:]
		save(fallback.PrimaryKeyID())
	}
	final, err := runtime.Load(ctx, db.Settings(), ring)
	require.NoError(t, err)
	require.Empty(t, final.Config.Authentication.MFA.DecryptionKeys)
	credential, err := db.MFA().GetByUser(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, third.PrimaryKeyID(), credential.EncryptionKeyID)
	return db, seed
}
