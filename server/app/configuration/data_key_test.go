// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

type settingsRotationStore struct {
	editStore
	copies        []store.SettingsKeyCopy
	writes        int
	keyReads      int
	fallbackReads int
	rejectDataKey bool
}

func (s *settingsRotationStore) ListKeys(context.Context) ([]store.SettingsKeyCopy, error) {
	s.keyReads++
	return s.copies, nil
}

func (s *settingsRotationStore) PreviousRevision(context.Context, string, int64) (store.SettingsRevision, error) {
	s.fallbackReads++
	return store.SettingsRevision{}, store.NewErrNotFound("settings_revision", "")
}

func (s *settingsRotationStore) Save(ctx context.Context, input *store.SettingsSave) (store.SettingsCategory, error) {
	s.writes++
	current, err := settings.CategoryUsesDataKey(config.Category(input.Category), input.Value, s.copies[0].DataKeyID)
	if err != nil {
		return store.SettingsCategory{}, err
	}
	if !current || s.rejectDataKey {
		return store.SettingsCategory{}, store.NewErrConflict("settings", "data key", nil)
	}
	return s.editStore.Save(ctx, input)
}

func TestSettingsReadAndSaveReloadStaleDataKey(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"read", "watcher", "save", "retry still conflicts"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			raw, err := settings.GenerateSettingsSecret()
			require.NoError(t, err)
			key, err := settings.NewSettingsKey(raw)
			require.NoError(t, err)
			oldID, newID := model.NewID(), model.NewID()
			oldRing, oldEnvelope, err := key.NewDataKey(oldID)
			require.NoError(t, err)
			newRing, newEnvelope, err := key.NewDataKey(newID)
			require.NoError(t, err)
			cfg := config.Default()
			cfg.Mail.SMTP.Password = "fixture-secret"
			category := config.Category("Mail")
			persistedRing := oldRing
			if name == "read" || name == "watcher" {
				persistedRing = newRing
			}
			value, err := persistedRing.SealCategory(category, cfg)
			require.NoError(t, err)
			persistence := &settingsRotationStore{
				editStore: editStore{rows: []store.SettingsCategory{{Category: string(category), Revision: 2, Value: value}}},
				copies: []store.SettingsKeyCopy{
					{KeyID: newID, DataKeyID: newRing.DataKeyID(), SettingsKeyID: key.ID(), Primary: true, Envelope: newEnvelope},
					{KeyID: oldID, DataKeyID: oldRing.DataKeyID(), SettingsKeyID: key.ID(), Envelope: oldEnvelope},
				},
				rejectDataKey: name == "retry still conflicts",
			}
			service := New(persistence, oldRing, nil, time.Now)
			inv := invocation.Operator("rotation-test")
			switch name {
			case "read":
				view, err := service.Get(ctx, inv, category)
				require.NoError(t, err)
				require.Contains(t, string(view.Value), config.SecretMask)
			case "watcher":
				snapshot, err := runtime.Load(ctx, persistence, oldRing)
				require.NoError(t, err)
				require.Empty(t, snapshot.Fallbacks)
				require.Zero(t, persistence.fallbackReads)
				require.Equal(t, cfg.Mail.SMTP.Password, snapshot.Config.Mail.SMTP.Password)
			default:
				path, err := config.ParseSettingPath("Mail.SMTP.Password")
				require.NoError(t, err)
				_, err = service.SetField(ctx, inv, path, []byte("replacement-secret"))
				if persistence.rejectDataKey {
					require.True(t, apperror.Is(err, "settings.data_key_conflict"), "%v", err)
				} else {
					require.NoError(t, err)
					require.NotNil(t, persistence.save)
				}
				require.Equal(t, 2, persistence.writes)
			}
			require.Equal(t, 1, persistence.keyReads)
		})
	}
}
