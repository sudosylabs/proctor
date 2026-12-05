//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"crypto/sha256"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func settingsNodeFixture(t *testing.T, db *SQLStore) func(string) (store.SettingsNode, store.ServingNodeLeaseClaim) {
	t.Helper()
	ctx := t.Context()
	seed := newSettingsSeed(t)
	_, err := db.Settings().Seed(ctx, seed)
	require.NoError(t, err)
	copies, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	require.Len(t, copies, 1)
	return func(hostname string) (store.SettingsNode, store.ServingNodeLeaseClaim) {
		t.Helper()
		node := store.SettingsNode{
			Hostname: hostname, NodeID: model.NewID(), SettingsKeyID: seed.WrappingKey.ID(), DataKeyID: copies[0].DataKeyID,
		}
		claim := store.ServingNodeLeaseClaim{NodeID: node.NodeID, LeaseID: model.NewID(), Lifetime: time.Minute}
		_, err := db.ServingNodeLease().Upsert(ctx, &claim)
		require.NoError(t, err)
		return node, claim
	}
}

func TestSettingsNodeStartStopAndRestart(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	fixture := settingsNodeFixture(t, db)

	node, claim := fixture("server-a")
	node.AppliedRevisions = map[string]int64{"Log": 2}
	require.NoError(t, persistence.UpsertNode(ctx, &node))
	initialStart := node.StartedAt
	require.NotZero(t, initialStart)

	duplicate, duplicateClaim := fixture(node.Hostname)
	err := persistence.UpsertNode(ctx, &duplicate)
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, "node_settings_hostname", conflict.Constraint)
	require.ErrorContains(t, err, `another running node uses hostname "server-a"`)
	require.NoError(t, db.ServingNodeLease().Delete(ctx,
		&store.ServingNodeLeaseDeletion{NodeID: duplicate.NodeID, LeaseID: duplicateClaim.LeaseID}))

	require.NoError(t, persistence.UpsertNode(ctx, &node))
	require.Equal(t, initialStart, node.StartedAt)
	nodes, err := persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	require.Equal(t, store.SettingsNodeOnline, nodes[0].State)
	require.Equal(t, node.NodeID, nodes[0].NodeID)
	require.False(t, nodes[0].LastSeenAt.Before(initialStart))

	require.NoError(t, db.ServingNodeLease().Delete(ctx, &store.ServingNodeLeaseDeletion{NodeID: node.NodeID, LeaseID: claim.LeaseID}))
	var stoppedAt time.Time
	require.NoError(t, db.GetMaster().Get(ctx, &stoppedAt, "SELECT stopped_at FROM node_settings WHERE hostname = ?", node.Hostname))
	nodes, err = persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	require.Equal(t, store.SettingsNodeStopped, nodes[0].State)
	require.Equal(t, node.AppliedRevisions, nodes[0].AppliedRevisions)
	require.True(t, nodes[0].LastSeenAt.Equal(stoppedAt))

	storetest.AdvanceClock(t, db, time.Minute)
	restarted, _ := fixture(node.Hostname)
	restarted.AppliedRevisions = map[string]int64{"Log": 3}
	require.NoError(t, persistence.UpsertNode(ctx, &restarted))
	nodes, err = persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	require.Equal(t, store.SettingsNodeOnline, nodes[0].State)
	require.Equal(t, restarted.NodeID, nodes[0].NodeID)
	require.Equal(t, restarted.AppliedRevisions, nodes[0].AppliedRevisions)
	require.True(t, nodes[0].StartedAt.After(initialStart))
	var previouslyStopped sql.NullTime
	require.NoError(t, db.GetMaster().Get(ctx, &previouslyStopped, "SELECT stopped_at FROM node_settings WHERE hostname = ?", node.Hostname))
	require.False(t, previouslyStopped.Valid)
}

func TestSettingsNodeOfflineLastRenewalAndRetention(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	fixture := settingsNodeFixture(t, db)

	stopped, stopClaim := fixture("old-stopped")
	require.NoError(t, persistence.UpsertNode(ctx, &stopped))
	require.NoError(t, db.ServingNodeLease().Delete(ctx,
		&store.ServingNodeLeaseDeletion{NodeID: stopped.NodeID, LeaseID: stopClaim.LeaseID}))
	crashed, claim := fixture("old-offline")
	require.NoError(t, persistence.UpsertNode(ctx, &crashed))
	storetest.AdvanceClock(t, db, 5*time.Second)
	renewed, err := db.ServingNodeLease().Upsert(ctx, &claim)
	require.NoError(t, err)
	storetest.AdvanceClock(t, db, 6*24*time.Hour)

	recent, _ := fixture("recent-offline")
	require.NoError(t, persistence.UpsertNode(ctx, &recent))
	storetest.AdvanceClock(t, db, 2*time.Minute)
	online, _ := fixture("recent-online")
	require.NoError(t, persistence.UpsertNode(ctx, &online))
	nodes, err := persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Len(t, nodes, 4)
	require.Equal(t, []string{online.Hostname, recent.Hostname, crashed.Hostname, stopped.Hostname},
		[]string{nodes[0].Hostname, nodes[1].Hostname, nodes[2].Hostname, nodes[3].Hostname})
	require.Equal(t, store.SettingsNodeOffline, nodes[2].State)
	require.Equal(t, renewed.UpdatedAt, nodes[2].LastSeenAt)

	storetest.AdvanceClock(t, db, 2*24*time.Hour)
	require.NoError(t, persistence.DeleteForgottenNodes(ctx))
	var retained []string
	require.NoError(t, db.GetMaster().Select(ctx, &retained, "SELECT hostname FROM node_settings ORDER BY hostname"))
	require.Equal(t, []string{recent.Hostname, online.Hostname}, retained)

	_, err = db.ServingNodeLease().Upsert(ctx, &claim)
	var expired *store.ErrConflict
	require.ErrorAs(t, err, &expired)
	require.Equal(t, "lease_expired", expired.Constraint)
}

func TestSettingsForgetNodeRefusesOnlineAndReplaysRemoval(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	fixture := settingsNodeFixture(t, db)
	node, claim := fixture("server-a")
	require.NoError(t, persistence.UpsertNode(ctx, &node))

	institution, err := db.SeedInstitution(ctx, &model.Institution{Name: "school", DisplayName: "School"})
	require.NoError(t, err)
	actor := saveIntegrationUser(t, ctx, db, &model.User{Username: "admin", Email: "admin@example.edu"})
	forget := func(hostname string) error {
		t.Helper()
		event, saveErr := db.Audit().Save(ctx, &model.AuditEvent{
			Action: string(model.ActionClusterSettingsManage), ActorID: actor.ID,
			Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
			ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
			Status: model.AuditStatusAttempt, NodeID: "settings-test",
		})
		require.NoError(t, saveErr)
		return persistence.ForgetNode(ctx, &store.SettingsNodeForget{
			Hostname: hostname, AuditEventID: event.ID, AuditAt: storetest.DatabaseNow(t, db),
		}, &store.CommandIdempotency{
			Operation: store.SettingsForgetNodeOperation, UserID: actor.ID,
			KeyDigest: sha256.Sum256([]byte("remove-" + hostname)), Fingerprint: sha256.Sum256([]byte(hostname)),
			Retention: time.Hour, Wait: time.Second,
		})
	}
	var conflict *store.ErrConflict
	require.ErrorAs(t, forget(node.Hostname), &conflict)
	require.Equal(t, "node_online", conflict.Constraint)
	require.True(t, store.IsNotFound(forget("unknown")))

	require.NoError(t, db.ServingNodeLease().Delete(ctx, &store.ServingNodeLeaseDeletion{NodeID: node.NodeID, LeaseID: claim.LeaseID}))
	require.NoError(t, forget(node.Hostname))
	nodes, err := persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Empty(t, nodes)

	// A replay cannot delete a new server under the same hostname.
	restarted, _ := fixture(node.Hostname)
	require.NoError(t, persistence.UpsertNode(ctx, &restarted))
	require.NoError(t, forget(node.Hostname))
	nodes, err = persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	require.Equal(t, restarted.NodeID, nodes[0].NodeID)

	var successes int
	require.NoError(t, db.GetMaster().Get(ctx, &successes,
		"SELECT count(*) FROM audit_events WHERE action = ? AND status = 'success'", model.ActionClusterSettingsManage))
	require.Equal(t, 2, successes)
}
