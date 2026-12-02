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

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestServingNodeLeaseRequiresExplicitStorageMode(t *testing.T) {
	db := openTestStore(t)
	_, err := db.GetMaster().Exec(t.Context(), `INSERT INTO serving_node_leases (node_id, lease_id, updated_at, expires_at)
		VALUES ('test-node', ?, clock_timestamp(), clock_timestamp() + interval '1 minute')`, model.NewID())
	var pgErr *pq.Error
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "23502", string(pgErr.Code))
	require.Equal(t, "requires_sole_node", pgErr.Column)
}

func TestSettingsNodeKeepsItsStartTimeAfterCleanup(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	var now time.Time
	require.NoError(t, db.GetMaster().Get(ctx, &now, "SELECT clock_timestamp()"))
	node := store.SettingsNode{NodeID: model.NewID(), StartedAt: model.TimeUTC(now.Add(-time.Hour))}
	lease := store.ServingNodeLeaseClaim{NodeID: node.NodeID, LeaseID: model.NewID(), Lifetime: time.Minute}
	_, err := db.ServingNodeLease().Upsert(ctx, &lease)
	require.NoError(t, err)
	require.NoError(t, db.Settings().UpsertNode(ctx, &node))
	_, err = db.GetMaster().Exec(ctx, `UPDATE serving_node_leases SET updated_at = ?, expires_at = ? WHERE node_id = ?`,
		now.Add(-time.Minute), now.Add(-time.Second), node.NodeID)
	require.NoError(t, err)
	require.NoError(t, db.Settings().DeleteInactiveNodes(ctx))
	var count int
	require.NoError(t, db.GetMaster().Get(ctx, &count, "SELECT count(*) FROM node_settings WHERE node_id = ?", node.NodeID))
	require.Zero(t, count)

	lease.LeaseID = model.NewID()
	_, err = db.ServingNodeLease().Upsert(ctx, &lease)
	require.NoError(t, err)
	require.NoError(t, db.Settings().UpsertNode(ctx, &node))
	var restarted time.Time
	require.NoError(t, db.GetMaster().Get(ctx, &restarted, "SELECT started_at FROM node_settings WHERE node_id = ?", node.NodeID))
	require.True(t, node.StartedAt.Equal(restarted))
}

func TestSettingsPreviousRevisionStaysInsideCategory(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	input := newSettingsSeed(t)
	_, err := persistence.Seed(ctx, input)
	require.NoError(t, err)
	revisions := readSettingsRevisions(t, persistence)
	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: input.OSUser}
	_, err = persistence.Save(ctx, &store.SettingsSave{
		Category: "Log", ExpectedRevision: 1, ExpectedRevisions: revisions, Author: author, Value: []byte(`{"MaxFieldBytes":123}`),
	})
	require.NoError(t, err)
	selected, err := persistence.PreviousRevision(ctx, "Log", 3)
	require.NoError(t, err)
	require.Equal(t, "Log", selected.Category)
	require.Equal(t, int64(2), selected.Revision)
	selected, err = persistence.PreviousRevision(ctx, "Log", selected.Revision)
	require.NoError(t, err)
	require.Equal(t, int64(1), selected.Revision)
	_, err = persistence.PreviousRevision(ctx, "Log", selected.Revision)
	require.True(t, store.IsNotFound(err))
}

func TestServingNodeLeaseReportsBlockingExpiry(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.ServingNodeLease()
	first, err := persistence.Upsert(ctx, &store.ServingNodeLeaseClaim{NodeID: model.NewID(), LeaseID: model.NewID(), Lifetime: time.Minute})
	require.NoError(t, err)
	_, err = persistence.Upsert(ctx, &store.ServingNodeLeaseClaim{
		NodeID: model.NewID(), LeaseID: model.NewID(), Lifetime: time.Minute, RequireSoleNode: true,
	})
	var blocker *store.ErrServingNodeLeaseHeld
	require.ErrorAs(t, err, &blocker)
	require.Equal(t, first.ExpiresAt, blocker.ExpiresAt)
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "cluster_requires_s3", conflict.Constraint)
}
