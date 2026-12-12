//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestDeferredSettingsLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	lease, _ := storetest.NewAttemptEnvironmentOwnerFixture(t, ctx, db)
	seed := newSettingsSeed(t)
	persistence := db.Settings()
	_, err := persistence.Seed(ctx, seed)
	require.NoError(t, err)
	var actor model.UserID
	require.NoError(t, db.GetMaster().Get(ctx, &actor, "SELECT id FROM users ORDER BY id LIMIT 1"))
	var institution model.InstitutionID
	require.NoError(t, db.GetMaster().Get(ctx, &institution, "SELECT id FROM institutions WHERE archived_at IS NULL"))
	keys, err := persistence.ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(keys, seed.WrappingKey)
	require.NoError(t, err)
	cfg := config.Default()
	cfg.Authentication.Bootstrap.Secret = "deferred-fixture"
	category := config.Category("Authentication")
	pending := func() (*store.SettingsSave, string) {
		t.Helper()
		value, prepareErr := ring.SealCategory(category, cfg)
		require.NoError(t, prepareErr)
		revisions := readSettingsRevisions(t, persistence)
		attempt, prepareErr := db.Audit().Save(ctx, &model.AuditEvent{ActorID: actor, Action: string(model.ActionConfigurationChange),
			Resource: model.Resource{Type: model.ResourceInstitution, ID: institution.String()}, ScopeType: model.RoleScopeInstitution, ScopeID: institution.String(),
			Status: model.AuditStatusAttempt, NodeID: "settings-test"})
		require.NoError(t, prepareErr)
		input := &store.SettingsSave{Ring: ring, Category: string(category),
			ExpectedRevision: revisions[string(category)], ExpectedRevisions: revisions, Value: value,
			Author: store.SettingsAuthor{Kind: store.SettingsAuthorUser, UserID: actor}, ChangedPaths: []string{"Authentication.Bootstrap.Secret"}, AuditID: attempt.ID}
		jobID := model.NewJobID()
		command, prepareErr := json.Marshal(map[string]string{"id": jobID.String()})
		require.NoError(t, prepareErr)
		task, prepareErr := model.NewJob(jobID, model.JobTypeSettingsApply, command, "defer:"+jobID.String(), time.Now(), time.Now(), 8)
		require.NoError(t, prepareErr)
		scheduled, prepareErr := persistence.ScheduleSettings(ctx, input, true, task)
		require.NoError(t, prepareErr)
		_, prepareErr = persistence.ScheduleSettings(ctx, input, true, task)
		require.ErrorAs(t, prepareErr, new(*store.ErrConflict))
		input.PendingID = scheduled.ID
		input.AuditID = ""
		return input, scheduled.ID
	}
	apply, id := pending()
	visible, err := persistence.ListPending(ctx)
	require.NoError(t, err)
	require.Len(t, visible, 1)
	require.Equal(t, actor, visible[0].Author)
	_, err = db.GetMaster().Exec(ctx, "UPDATE exam_attempts SET state='active' WHERE id=?", lease.AttemptID)
	require.NoError(t, err)
	_, err = persistence.Save(ctx, apply)
	var busy *store.ErrConflict
	require.ErrorAs(t, err, &busy)
	require.Equal(t, "activity", busy.Constraint)
	_, err = db.GetMaster().Exec(ctx, "UPDATE exam_attempts SET state='submitted', submitted_at=updated_at WHERE id=?", lease.AttemptID)
	require.NoError(t, err)
	_, err = db.GetMaster().Exec(ctx, `UPDATE exam_sittings SET state='closed', opened_at=updated_at, closing_at=updated_at,
 closed_at=updated_at, paused_at=NULL, reason_code='manager_closed' WHERE id=(SELECT exam_sitting_id FROM exam_attempts WHERE id=?)`, lease.AttemptID)
	require.NoError(t, err)
	written, err := persistence.Save(ctx, apply)
	require.NoError(t, err)
	require.Equal(t, int64(2), written.Revision)
	applied, err := persistence.PendingDraft(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "applied", applied.State)
	require.Empty(t, applied.Value)

	_, id = pending()
	require.NoError(t, persistence.FinishPending(ctx, id, "canceled", "", actor, nil))
	canceled, err := persistence.PendingDraft(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "canceled", canceled.State)
	require.Empty(t, canceled.Value)

	_, id = pending()
	rotation := store.SettingsDataKeyRotation{Key: seed.WrappingKey, OSUser: seed.OSUser}
	require.NoError(t, persistence.PromoteSettingsDataKey(ctx, rotation))
	keys, err = persistence.ListKeys(ctx)
	require.NoError(t, err)
	ring, err = store.OpenSettingsKeyRing(keys, seed.WrappingKey)
	require.NoError(t, err)
	draft, err := persistence.PendingDraft(ctx, id)
	require.NoError(t, err)
	require.Error(t, ring.VerifyPrimarySeals(category, draft.Value))
	require.NoError(t, persistence.ResealSettingsHistoryAndCertificates(ctx, store.SettingsHistoryReseal{Ring: ring}))
	draft, err = persistence.PendingDraft(ctx, id)
	require.NoError(t, err)
	require.NoError(t, ring.VerifyPrimarySeals(category, draft.Value))
	require.NoError(t, ring.OpenCategory(category, draft.Value, &cfg))
	require.Equal(t, "deferred-fixture", cfg.Authentication.Bootstrap.Secret)
}
