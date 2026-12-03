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

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSettingsStorageMoveRequiresEmptyInstallation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	persistence := db.Settings()
	seed := newSettingsSeed(t)
	_, err := persistence.Seed(ctx, seed)
	require.NoError(t, err)
	institution, err := db.SeedInstitution(ctx, &model.Institution{Name: "school", DisplayName: "School"})
	require.NoError(t, err)
	actor := saveIntegrationUser(t, ctx, db, &model.User{Username: "admin", Email: "admin@example.edu"})
	cfg := config.Default()
	keys, err := persistence.ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(keys, seed.WrappingKey)
	require.NoError(t, err)
	save := func(path string) error {
		t.Helper()
		doc, err := ring.SealCategory("VFS", cfg)
		require.NoError(t, err)
		audit, err := db.Audit().Save(ctx, &model.AuditEvent{ActorID: actor.ID, Action: string(model.ActionConfigurationChange),
			Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
			ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
			Status: model.AuditStatusAttempt, NodeID: "settings-test"})
		require.NoError(t, err)
		revisions := readSettingsRevisions(t, persistence)
		_, err = persistence.Save(ctx, &store.SettingsSave{Category: "VFS", ExpectedRevision: revisions["VFS"], ExpectedRevisions: revisions, AuditID: audit.ID,
			Value: doc, Author: store.SettingsAuthor{Kind: store.SettingsAuthorUser, UserID: actor.ID}, ChangedPaths: []string{path}})
		return err
	}
	cfg.VFS.S3.Bucket = "new-bucket"
	require.NoError(t, save("VFS.S3.Bucket"))
	node := store.SettingsNode{NodeID: model.NewID(), SettingsKeyID: seed.WrappingKey.ID(), DataKeyID: keys[0].DataKeyID, AppliedRevisions: map[string]int64{"VFS": 1}}
	lease := store.ServingNodeLeaseClaim{NodeID: node.NodeID, LeaseID: model.NewID(), Lifetime: time.Minute}
	_, err = db.ServingNodeLease().Upsert(ctx, &lease)
	require.NoError(t, err)
	require.NoError(t, persistence.UpsertNode(ctx, &node))
	second := node
	second.NodeID = model.NewID()
	lease.NodeID, lease.LeaseID = second.NodeID, model.NewID()
	_, err = db.ServingNodeLease().Upsert(ctx, &lease)
	require.NoError(t, err)
	require.NoError(t, persistence.UpsertNode(ctx, &second))
	upload := func() error {
		t.Helper()
		at := model.NowUTC()
		entry, err := model.NewFileEntry(model.NewFileEntryID(), model.FileIndexingNone, at)
		require.NoError(t, err)
		revision, err := model.NewFileRevision(model.NewFileRevisionID(), entry.ID, model.FileAvailabilityPending, model.FileIndexingNotRequired, at)
		require.NoError(t, err)
		reservation, err := model.NewUploadLease(model.NewUploadLeaseID(), revision.ID, actor.ID, at, at.Add(model.UploadLeaseMaximumLifetime))
		require.NoError(t, err)
		_, err = db.File().CreateUpload(ctx, &store.FileUploadCreation{Entry: entry, Revision: revision, Lease: reservation})
		return err
	}
	require.ErrorIs(t, persistence.CheckStorageUpload(ctx), model.ErrStorageMoving)
	require.ErrorIs(t, upload(), model.ErrStorageMoving)
	node.AppliedRevisions = map[string]int64{"VFS": 2}
	require.NoError(t, persistence.UpsertNode(ctx, &node))
	require.ErrorIs(t, upload(), model.ErrStorageMoving)
	second.AppliedRevisions = node.AppliedRevisions
	require.NoError(t, persistence.UpsertNode(ctx, &second))
	require.NoError(t, persistence.CheckStorageUpload(ctx))
	require.NoError(t, upload())
	second.AppliedRevisions = map[string]int64{"VFS": 1}
	require.NoError(t, persistence.UpsertNode(ctx, &second))
	_, err = db.GetMaster().Exec(ctx, `UPDATE serving_node_leases SET updated_at=clock_timestamp()-interval '2 minutes',
   expires_at=clock_timestamp()-interval '1 minute' WHERE node_id=?`, second.NodeID)
	require.NoError(t, err)
	require.NoError(t, upload())
	var conflict *store.ErrConflict
	cfg.VFS.Local.Root = t.TempDir()
	require.ErrorAs(t, save("VFS.Local.Root"), &conflict)
	require.Equal(t, "storage move", conflict.Constraint)
	require.Equal(t, int64(2), readSettingsRevisions(t, persistence)["VFS"])
	cfg.VFS.S3.SecretKey = "rotated-test-key"
	require.NoError(t, save("VFS.S3.SecretKey"))
	require.NoError(t, persistence.CheckStorageUpload(ctx))
	require.NoError(t, upload())
}
