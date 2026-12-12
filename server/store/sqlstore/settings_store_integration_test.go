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

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func newSettingsSeed(t *testing.T) *store.SettingsSeed {
	t.Helper()
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	return &store.SettingsSeed{WrappingKey: key, OSUser: "test-operator"}
}

func checkSettingsRecovery(t *testing.T, db *SQLStore, seed *store.SettingsSeed, field, replacement string) {
	t.Helper()
	ctx := t.Context()
	persistence := db.Settings()
	copies, err := persistence.ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(copies, seed.WrappingKey)
	require.NoError(t, err)
	service := configuration.New(persistence, ring, nil, time.Now)
	operator := invocation.Operator(seed.OSUser)
	path, err := config.ParseSettingPath(field)
	require.NoError(t, err)
	category := string(path.Category)

	// Change only a non-secret field so both revisions use the post-retirement keys.
	previous := readSettingsRevisions(t, persistence)[category]
	original, err := service.GetField(ctx, operator, path)
	require.NoError(t, err)
	latest, err := service.SetField(ctx, operator, path, []byte(replacement))
	require.NoError(t, err)
	require.Equal(t, previous+1, latest.Revision)
	_, err = db.GetMaster().Exec(ctx, "DELETE FROM category_settings WHERE category = ?", category)
	require.NoError(t, err)

	seeded, err := persistence.Seed(ctx, seed)
	require.NoError(t, err)
	require.True(t, seeded)
	require.Equal(t, latest.Revision, readSettingsRevisions(t, persistence)[category])
	restored, err := service.GetField(ctx, operator, path)
	require.NoError(t, err)
	require.JSONEq(t, replacement, string(restored))

	rolledBack, err := service.Rollback(ctx, operator, path.Category, previous, nil)
	require.NoError(t, err)
	require.Equal(t, latest.Revision+1, rolledBack.Revision)
	current, err := service.GetField(ctx, operator, path)
	require.NoError(t, err)
	require.JSONEq(t, string(original), string(current))
}

func checkIncompatibleSettingsRecovery(t *testing.T, db *SQLStore, seed *store.SettingsSeed, category string, conflict func(error) bool) {
	t.Helper()
	ctx := t.Context()
	latest := readSettingsRevisions(t, db.Settings())[category]
	// The initial document lacks the current key. Make it the newest history
	// entry while keeping the valid revision immediately below it.
	_, err := db.GetMaster().Exec(ctx, `INSERT INTO revision_settings
		(category, revision, value, author_kind, author_os_user, changed_paths, created_at)
		SELECT category, ?, value, author_kind, author_os_user, changed_paths, now()
		FROM revision_settings WHERE category = ? AND revision = 1`, latest+1, category)
	require.NoError(t, err)
	// Server is seeded first. A conflict must roll back both restorations.
	_, err = db.GetMaster().Exec(ctx, "DELETE FROM category_settings WHERE category IN ('Server', ?)", category)
	require.NoError(t, err)
	seeded, err := db.Settings().Seed(ctx, seed)
	require.True(t, conflict(err), "expected a key conflict, got %v", err)
	require.False(t, seeded)
	current := readSettingsRevisions(t, db.Settings())
	require.NotContains(t, current, category)
	require.NotContains(t, current, "Server")
}

func TestSettingsSeedSerializesConcurrentStarters(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	input := newSettingsSeed(t)
	other := openStore(t, db.settings.DataSource, db.settings.ClockOffset)
	type result struct {
		seeded bool
		err    error
	}
	results := make(chan result, 2)
	begin := make(chan struct{})
	for _, candidate := range []store.SettingsStore{persistence, other.Settings()} {
		go func() {
			<-begin
			seeded, err := candidate.Seed(ctx, input)
			results <- result{seeded, err}
		}()
	}
	close(begin)
	first, second := <-results, <-results
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	require.NotEqual(t, first.seeded, second.seeded)

	categories, err := persistence.ListCategories(ctx)
	require.NoError(t, err)
	require.Len(t, categories, len(config.Categories()))
	history, err := persistence.ListHistory(ctx, "")
	require.NoError(t, err)
	require.Len(t, history, len(config.Categories()))
	for _, row := range history {
		require.Equal(t, int64(1), row.Revision)
		require.Equal(t, store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: input.OSUser}, row.Author)
	}
	keys, err := persistence.ListKeys(ctx)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	sealer, err := input.WrappingKey.OpenDataKey(keys[0].KeyID, keys[0].Envelope)
	require.NoError(t, err)
	cfg := config.Default()
	for _, row := range categories {
		require.NoError(t, sealer.OpenCategory(config.Category(row.Category), row.Value, &cfg))
	}
	require.NotEmpty(t, cfg.Mail.SecretSealing.EncryptionKey)
	require.NotEmpty(t, cfg.Authentication.MFA.EncryptionKey)
	require.NotEmpty(t, cfg.Cluster.Memberlist.EncryptionKey)
}

func TestSettingsSaveFencesRevisionAndNotifiesAfterCommit(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	input := newSettingsSeed(t)
	_, err := persistence.Seed(ctx, input)
	require.NoError(t, err)
	dataSource, err := listenerDataSource(db.settings.DataSource)
	require.NoError(t, err)
	listener := pq.NewListener(dataSource, time.Second, time.Second, nil)
	t.Cleanup(func() { _ = listener.Close() })
	require.NoError(t, listener.Listen(settingsNotificationChannel))

	save := &store.SettingsSave{
		Category: "Log", ExpectedRevision: 1, ExpectedRevisions: readSettingsRevisions(t, persistence), Value: json.RawMessage(`{"MaxFieldBytes":123}`),
		Author:       store.SettingsAuthor{Kind: store.SettingsAuthorUser, UserID: model.NewUserID()},
		ChangedPaths: []string{"Log.MaxFieldBytes"},
	}
	_, err = persistence.Save(ctx, save)
	require.Error(t, err, "missing user must roll back the update with the history row")
	select {
	case event := <-listener.Notify:
		t.Fatalf("failed save notified: %+v", event)
	case <-time.After(100 * time.Millisecond):
	}

	save.Author = store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: input.OSUser}
	written, err := persistence.Save(ctx, save)
	require.NoError(t, err)
	require.Equal(t, int64(2), written.Revision)
	select {
	case event := <-listener.Notify:
		require.NotNil(t, event)
		require.Equal(t, save.Category, event.Extra)
	case <-time.After(time.Second):
		t.Fatal("committed settings change did not notify")
	}
	revision, err := persistence.GetRevision(ctx, "Log", 2)
	require.NoError(t, err)
	require.JSONEq(t, string(save.Value), string(revision.Value))
	require.Equal(t, save.ChangedPaths, revision.ChangedPaths)
	require.Equal(t, save.Author, revision.Author)
	require.Equal(t, written.UpdatedAt, revision.CreatedAt)

	_, err = persistence.Save(ctx, save)
	require.ErrorAs(t, err, new(*store.ErrConflict))
	history, err := persistence.ListHistory(ctx, "Log")
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, revision.SettingsHistory, history[0])
	select {
	case event := <-listener.Notify:
		t.Fatalf("revision conflict notified: %+v", event)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestSettingsSaveFencesTheOtherValidatedCategories(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	input := newSettingsSeed(t)
	_, err := persistence.Seed(ctx, input)
	require.NoError(t, err)
	revisions := readSettingsRevisions(t, persistence)

	// Both operators finish validation against the same snapshot before either
	// saves. The target row of the second save has never changed.
	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: input.OSUser}
	first := &store.SettingsSave{
		Category: "Cache", ExpectedRevision: 1, ExpectedRevisions: revisions, Author: author,
		Value: json.RawMessage(`{"Backend":"redis"}`),
	}
	second := &store.SettingsSave{
		Category: "Cluster", ExpectedRevision: 1, ExpectedRevisions: revisions, Author: author,
		Value: json.RawMessage(`{"Backend":"memberlist"}`),
	}
	_, err = persistence.Save(ctx, first)
	require.NoError(t, err)
	_, err = persistence.Save(ctx, second)
	require.ErrorAs(t, err, new(*store.ErrConflict))
	history, err := persistence.ListHistory(ctx, "Cluster")
	require.NoError(t, err)
	require.Len(t, history, 1)
}

func readSettingsRevisions(t *testing.T, persistence store.SettingsStore) map[string]int64 {
	t.Helper()
	rows, err := persistence.ListCategories(t.Context())
	require.NoError(t, err)
	revisions := make(map[string]int64, len(rows))
	for _, row := range rows {
		revisions[row.Category] = row.Revision
	}
	return revisions
}

func TestSettingsKeyFinishRequiresNewKeyWithNoLiveNodes(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	seed := newSettingsSeed(t)
	_, err := persistence.Seed(ctx, seed)
	require.NoError(t, err)
	next := newSettingsSeed(t).WrappingKey

	require.NoError(t, persistence.RotateSettingsKey(ctx, store.SettingsKeyRotation{Current: seed.WrappingKey, Next: next, OSUser: seed.OSUser}))
	err = persistence.RotateSettingsKey(ctx, store.SettingsKeyRotation{Current: seed.WrappingKey, OSUser: seed.OSUser})
	require.ErrorContains(t, err, "run finish with the new settings key")
	copies, err := persistence.ListKeys(ctx)
	require.NoError(t, err)
	require.Len(t, copies, 2)

	require.NoError(t, persistence.RotateSettingsKey(ctx, store.SettingsKeyRotation{Current: next, OSUser: seed.OSUser}))
	copies, err = persistence.ListKeys(ctx)
	require.NoError(t, err)
	require.Len(t, copies, 1)
	require.Equal(t, next.ID(), copies[0].SettingsKeyID)
}

func TestSettingsDataKeyFinishWaitsForOldLiveNodesUsingDatabaseClock(t *testing.T) {
	db := openTestStore(t)
	ctx := t.Context()
	persistence := db.Settings()
	seed := newSettingsSeed(t)
	_, err := persistence.Seed(ctx, seed)
	require.NoError(t, err)
	copies, err := persistence.ListKeys(ctx)
	require.NoError(t, err)
	require.Len(t, copies, 1)

	node := store.SettingsNode{NodeID: model.NewID(), Hostname: "rotate-key", SettingsKeyID: seed.WrappingKey.ID(), DataKeyID: copies[0].DataKeyID}
	_, err = db.ServingNodeLease().Upsert(ctx, &store.ServingNodeLeaseClaim{NodeID: node.NodeID, LeaseID: model.NewID(), Lifetime: time.Minute})
	require.NoError(t, err)
	require.NoError(t, persistence.UpsertNode(ctx, &node))
	rotation := store.SettingsDataKeyRotation{Key: seed.WrappingKey, OSUser: seed.OSUser}
	require.NoError(t, persistence.PromoteSettingsDataKey(ctx, rotation))

	copies, err = persistence.ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(copies, seed.WrappingKey)
	require.NoError(t, err)
	rows, err := persistence.ListCategories(ctx)
	require.NoError(t, err)
	expected := readSettingsRevisions(t, persistence)
	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: seed.OSUser}
	for _, row := range rows {
		value, paths, resealErr := ring.ResealCategory(config.Category(row.Category), row.Value)
		require.NoError(t, resealErr)
		if len(paths) == 0 {
			continue
		}
		saved, saveErr := persistence.Save(ctx, &store.SettingsSave{
			Ring: ring, Category: row.Category, ExpectedRevision: row.Revision, ExpectedRevisions: expected, Value: value, ChangedPaths: paths, Author: author,
		})
		require.NoError(t, saveErr)
		expected[row.Category] = saved.Revision
	}
	require.NoError(t, persistence.ResealSettingsHistoryAndCertificates(ctx, store.SettingsHistoryReseal{Ring: ring}))
	require.ErrorContains(t, persistence.FinishSettingsDataKey(ctx, rotation), "a live node uses an earlier data key")
	live, err := persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Len(t, live, 1)

	storetest.AdvanceClock(t, db, 2*time.Minute)
	live, err = persistence.ListNodes(ctx)
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, store.SettingsNodeOffline, live[0].State)
	require.NoError(t, persistence.FinishSettingsDataKey(ctx, rotation))
}

func completeSettingsRekey(t *testing.T, db *SQLStore, descriptor job.Descriptor) json.RawMessage {
	t.Helper()
	ctx := t.Context()
	token, err := model.NewJobClaimToken()
	require.NoError(t, err)
	claim, err := db.Job().ClaimNext(ctx, &store.JobClaimRequest{Types: []model.JobType{descriptor.Type}, NodeID: "settings-rekey", ClaimToken: token, LeaseDuration: time.Minute})
	require.NoError(t, err)
	execution := job.NewExecution(claim.Job, claim.Attempt, func(ctx context.Context, value job.CheckpointValue) error {
		_, checkpointErr := db.Job().Checkpoint(ctx, &store.JobCheckpoint{
			AttemptID: claim.Attempt.ID, ClaimToken: token, Progress: value.Progress, Checkpoint: value.Document,
		})
		return checkpointErr
	}, nil)
	outcome := descriptor.Handler.Run(ctx, execution)
	require.Equal(t, job.OutcomeSucceeded, outcome.Kind, "%v", outcome.Err)
	result := outcome.Result
	_, err = db.Job().Complete(ctx, &store.JobCompletion{AttemptID: claim.Attempt.ID, ClaimToken: token, Kind: store.JobCompletionSucceeded, Result: result})
	require.NoError(t, err)
	return result
}
