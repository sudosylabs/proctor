//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestOnboardingUploadFencesDelayedCreator(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	imports := db.OnboardingImport()
	upload := store.OnboardingUpload{ID: model.NewOnboardingImportID(), ParseJobID: model.NewJobID()}
	require.NoError(t, imports.ReserveOnboardingUpload(ctx, upload))
	require.True(t, store.IsConflict(imports.ReserveOnboardingUpload(ctx, upload)))
	require.NoError(t, imports.ConfirmOnboardingUploadCleanup(ctx, upload))
	other := store.OnboardingUpload{ID: upload.ID, ParseJobID: model.NewJobID()}
	resolution, err := imports.ResolveOnboardingUpload(ctx, other)
	require.Error(t, err)
	require.Zero(t, resolution)

	// The creator consumes the reservation but has not committed. Even
	// after expiry, the sweep must neither claim it nor unlink its bytes.
	tx, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, consumeOnboardingUpload(ctx, tx, upload))
	require.NoError(t, db.AdvanceClock(2*time.Hour))
	used, err := imports.OnboardingFileInUse(ctx, upload.ID)
	require.NoError(t, err)
	require.True(t, used)
	cleanup, err := imports.ClaimOnboardingUploadCleanup(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, cleanup)
	require.NoError(t, tx.Rollback())

	cleanup, err = imports.ClaimOnboardingUploadCleanup(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, []store.OnboardingUpload{upload}, cleanup)
	assertFenced := func() {
		t.Helper()
		late, beginErr := db.GetMaster().Begin(ctx)
		require.NoError(t, beginErr)
		defer func() { require.NoError(t, late.Rollback()) }()
		require.True(t, store.IsConflict(consumeOnboardingUpload(ctx, late, upload)))
	}
	assertFenced()
	// Simulate process loss before the VFS deletion was acknowledged.
	require.NoError(t, db.AdvanceClock(2*time.Minute))
	cleanup, err = imports.ClaimOnboardingUploadCleanup(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, []store.OnboardingUpload{upload}, cleanup)
	require.NoError(t, imports.ConfirmOnboardingUploadCleanup(ctx, upload))
	used, err = imports.OnboardingFileInUse(ctx, upload.ID)
	require.NoError(t, err)
	require.False(t, used)
	assertFenced()
}

func TestOnboardingUploadRollbackRecordsCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	imports := db.OnboardingImport()
	upload := store.OnboardingUpload{ID: model.NewOnboardingImportID(), ParseJobID: model.NewJobID()}
	require.NoError(t, imports.ReserveOnboardingUpload(ctx, upload))
	outcome, err := imports.ResolveOnboardingUpload(ctx, upload)
	require.NoError(t, err)
	require.Equal(t, store.OnboardingUploadResolution{CleanupPending: true}, outcome)
	require.NoError(t, db.AdvanceClock(2*time.Minute))
	cleanup, err := imports.ClaimOnboardingUploadCleanup(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []store.OnboardingUpload{upload}, cleanup)
	require.NoError(t, imports.ConfirmOnboardingUploadCleanup(ctx, upload))
}
