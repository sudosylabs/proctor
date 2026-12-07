// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/drafttest"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSettingsDraftChecksRestoreSecretsAndGateEnablement(t *testing.T) {
	const category = config.Category("Mail")
	cfg := config.Default()
	cfg.Mail.SMTP.Password = "fixture-secret"
	rawKey, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(rawKey)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	sealed, err := sealer.SealCategory(category, cfg)
	require.NoError(t, err)
	persistence := &editStore{rows: []store.SettingsCategory{{Category: "Mail", Revision: 1, Value: sealed}}}
	service := New(persistence, sealer, nil, time.Now)
	inv := invocation.Operator("tester")
	tests := DraftTests{
		Node:    TestNode{ID: model.NewID(), Hostname: "node-a"},
		Account: func(context.Context, model.UserID, time.Duration, int) (bool, error) { return false, nil },
		Registry: drafttest.Registry{category: func(ctx context.Context, candidate config.Config) []drafttest.Check {
			_, timed := ctx.Deadline()
			require.True(t, timed)
			require.Equal(t, cfg.Mail.SMTP.Password, candidate.Mail.SMTP.Password)
			return []drafttest.Check{{Code: "settings.check.smtp", Passed: false}}
		}},
	}
	service.EnableDraftTests(tests)
	masked, err := category.MaskedDocument(cfg)
	require.NoError(t, err)
	result, err := service.TestDraft(t.Context(), inv, category, masked, map[string]int64{"Mail": 1}, false)
	require.NoError(t, err)
	require.Equal(t, tests.Node, result.TestedOn)
	require.Equal(t, []drafttest.Check{{Code: "settings.check.smtp"}}, result.Checks)
	output, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(output), cfg.Mail.SMTP.Password)
	draft := preparedDraft{previous: cfg, candidate: cfg.Clone()}
	draft.candidate.Mail.Enabled = true
	_, err = service.checkBeforeSave(t.Context(), inv, category, draft)
	require.True(t, apperror.Is(err, "settings.test.failed"), "%v", err)
	draft.previous.Mail.Enabled = true
	warnings, err := service.checkBeforeSave(t.Context(), inv, category, draft)
	require.NoError(t, err)
	require.Equal(t, result.Checks, warnings)
	verified := false
	sent := ""
	tests.User = func(context.Context, model.UserID) (*model.User, error) {
		return &model.User{Email: "actor@example.edu", EmailVerified: verified}, nil
	}
	tests.MailTo = func(_ context.Context, _ config.Config, address string) []drafttest.Check {
		sent = address
		return []drafttest.Check{{Code: "settings.check.smtp_delivery", Passed: true}}
	}
	service.EnableDraftTests(tests)
	report, err := service.TestDraft(t.Context(), inv, category, masked, nil, true)
	require.NoError(t, err)
	require.False(t, report.Checks[0].Passed)
	require.Empty(t, sent)
	verified = true
	report, err = service.TestDraft(t.Context(), inv, category, masked, nil, true)
	require.NoError(t, err)
	require.True(t, report.Checks[0].Passed)
	require.Equal(t, "actor@example.edu", sent)
	tests.Account = func(context.Context, model.UserID, time.Duration, int) (bool, error) { return true, nil }
	service.EnableDraftTests(tests)
	_, err = service.TestDraft(t.Context(), inv, category, masked, nil, false)
	require.True(t, apperror.Is(err, "settings.test.rate_limited"))
}

func TestRestartDraftRequiresPassingTestAndFlagsLockout(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	candidate := cfg.Clone()
	candidate.Server.ListenAddress = "127.0.0.1:8129"
	category := config.Category("Server")
	changes, err := category.Changes(cfg, candidate, nil)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	require.True(t, changes[0].LockoutRisk)
	service := New(nil, nil, nil, time.Now)
	service.EnableDraftTests(DraftTests{Registry: drafttest.Registry{category: func(context.Context, config.Config) []drafttest.Check {
		return []drafttest.Check{{Code: "settings.check.listen"}}
	}}, Account: func(context.Context, model.UserID, time.Duration, int) (bool, error) { return false, nil }})
	_, err = service.checkBeforeSave(t.Context(), invocation.Operator("test"), category, preparedDraft{previous: cfg, candidate: candidate, changes: changes})
	require.True(t, apperror.Is(err, "settings.test.failed"), "%v", err)
}

func TestInvalidDraftTestNamesTheFieldsWithoutTheirValues(t *testing.T) {
	const category = config.Category("Assistant")
	cfg := config.Default()
	rawKey, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(rawKey)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	sealed, err := sealer.SealCategory(category, cfg)
	require.NoError(t, err)
	service := New(&editStore{rows: []store.SettingsCategory{{Category: "Assistant", Revision: 1, Value: sealed}}}, sealer, nil, time.Now)
	service.EnableDraftTests(DraftTests{
		Node:    TestNode{ID: model.NewID(), Hostname: "node-a"},
		Account: func(context.Context, model.UserID, time.Duration, int) (bool, error) { return false, nil },
	})
	service.EnableAPI(Reads{Activity: &activitySpy{}}, nil)
	inv := invocation.Operator("tester")

	candidate := cfg.Clone()
	candidate.Assistant.Providers = []config.AssistantProvider{{Name: "campus", Kind: "openai_compatible",
		BaseURL: "https://models.example.test/v1", APIKey: "fixture-secret\nsecond line", Timeout: config.Duration{Duration: time.Hour},
		MaxResponseBytes: 1 << 20}}
	draft, err := category.Document(candidate)
	require.NoError(t, err)

	result, err := service.TestDraft(t.Context(), inv, category, draft, map[string]int64{"Assistant": 1}, false)
	require.NoError(t, err)
	require.Equal(t, []drafttest.Check{{Code: "settings.check.validation"}}, result.Checks)
	require.Equal(t, []FieldProblem{
		{Path: "Assistant.Providers.0.APIKey", Key: "credential"},
		{Path: "Assistant.Providers.0.Timeout", Key: "between", Values: map[string]string{"Minimum": "1s", "Maximum": "10m"}},
	}, result.Errors)
	preview, err := service.Preview(t.Context(), inv, category, draft, map[string]int64{"Assistant": 1})
	require.NoError(t, err)
	require.Equal(t, preview.Errors, result.Errors, "the test and the preview report the same problems")
	output, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(output), "fixture-secret")
}
