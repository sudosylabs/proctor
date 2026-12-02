// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type editStore struct {
	store.SettingsStore
	rows []store.SettingsCategory
	save *store.SettingsSave
}

func (s *editStore) ListCategories(context.Context) ([]store.SettingsCategory, error) {
	return s.rows, nil
}

func (s *editStore) Save(_ context.Context, input *store.SettingsSave) (store.SettingsCategory, error) {
	s.save = input
	return store.SettingsCategory{Category: input.Category, Revision: input.ExpectedRevision + 1, Value: input.Value}, nil
}

func TestMaskedDraftKeepsSecretOnlyAtItsDestination(t *testing.T) {
	t.Parallel()
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	cfg := config.Default()
	cfg.Mail.SMTP.Password = "secret-used-only-in-this-test"
	category := config.Category("Mail")
	stored, err := sealer.SealCategory(category, cfg)
	require.NoError(t, err)
	persistence := &editStore{rows: []store.SettingsCategory{{Category: string(category), Value: stored, Revision: 5}}}
	service := New(persistence, sealer, nil, time.Now)
	inv := invocation.Operator("test-operator")

	draft, err := category.MaskedDocument(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(draft), cfg.Mail.SMTP.Password)
	revisions := map[string]int64{string(category): 5}
	path, err := config.ParseSettingPath("Mail.SMTP.Password")
	require.NoError(t, err)
	displayed, err := service.GetField(t.Context(), inv, path)
	require.NoError(t, err)
	require.JSONEq(t, `"********"`, string(displayed))
	_, err = service.SetField(t.Context(), inv, path, []byte(config.SecretMask))
	require.Error(t, err)
	require.Nil(t, persistence.save)

	moved := bytes.Replace(draft, []byte(cfg.Mail.SMTP.Address), []byte("elsewhere.example.org:587"), 1)
	_, err = service.Save(t.Context(), inv, category, moved, revisions)
	require.ErrorContains(t, err, "supplying its secret again")
	require.Nil(t, persistence.save)

	saved, err := service.Save(t.Context(), inv, category, draft, revisions)
	require.NoError(t, err)
	require.Equal(t, revisions, persistence.save.ExpectedRevisions)
	require.Equal(t, "test-operator", persistence.save.Author.OSUser)
	require.True(t, json.Valid(saved.Value))
	require.NotContains(t, string(saved.Value), cfg.Mail.SMTP.Password)
	decoded := config.Default()
	require.NoError(t, sealer.OpenCategory(category, saved.Value, &decoded))
	require.Equal(t, cfg.Mail.SMTP.Password, decoded.Mail.SMTP.Password)
}
