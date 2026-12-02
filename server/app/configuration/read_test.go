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

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type activitySpy struct{ calls int }

func (s *activitySpy) Read(context.Context) (store.SystemActivityCounts, error) {
	s.calls++
	return store.SystemActivityCounts{ActiveAttempts: 8}, nil
}

func TestSettingsPreviewUsesDraftRulesAndReadsActivityOnlyForExamChanges(t *testing.T) {
	t.Parallel()
	keyText, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(keyText)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	cfg := config.Default()
	logValue, err := sealer.SealCategory("Log", cfg)
	require.NoError(t, err)
	serverValue, err := sealer.SealCategory("Server", cfg)
	require.NoError(t, err)
	persistence := &editStore{rows: []store.SettingsCategory{
		{Category: "Log", Revision: 5, Value: logValue},
		{Category: "Server", Revision: 2, Value: serverValue},
	}}
	activity := &activitySpy{}
	s := New(persistence, sealer, nil)
	s.EnableAPI(Reads{Activity: activity}, nil)
	inv := invocation.Operator("preview-test")
	revisions := map[string]int64{"Log": 5, "Server": 2}

	cfg.Log.MaxFieldBytes = -1
	value, err := config.Category("Log").Document(cfg)
	require.NoError(t, err)
	preview, err := s.Preview(t.Context(), inv, "Log", value, revisions)
	require.NoError(t, err)
	require.Equal(t, []FieldProblem{{Path: "Log.MaxFieldBytes", Message: "must be between 256 and 1048576"}}, preview.Errors)
	require.False(t, preview.AffectsExams)
	require.False(t, preview.Reauthenticate)
	require.Nil(t, preview.Activity)
	require.Zero(t, activity.calls)

	cfg.Log.MaxFieldBytes = config.Default().Log.MaxFieldBytes
	cfg.Log.Targets[0].Level = "unknown"
	value, err = config.Category("Log").Document(cfg)
	require.NoError(t, err)
	preview, err = s.Preview(t.Context(), inv, "Log", value, revisions)
	require.NoError(t, err)
	require.Len(t, preview.Errors, 1)
	require.Equal(t, "Log.Targets.0.Level", preview.Errors[0].Path)

	cfg.Log = config.Default().Log
	cfg.Server.ListenAddress = "127.0.0.1:8123"
	value, err = config.Category("Server").Document(cfg)
	require.NoError(t, err)
	preview, err = s.Preview(t.Context(), inv, "Server", value, revisions)
	require.NoError(t, err)
	require.Empty(t, preview.Errors)
	require.True(t, preview.AffectsExams)
	require.True(t, preview.Reauthenticate)
	require.Equal(t, &Activity{ActiveAttempts: 8}, preview.Activity)
	require.Equal(t, 1, activity.calls)
	require.Nil(t, persistence.save, "preview never writes")
}
