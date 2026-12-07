// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSettingsPermissionsAndAssurance(t *testing.T) {
	t.Parallel()
	admin, outsider := model.NewUserID(), model.NewUserID()
	fixture := accesstest.New(t, accesstest.Options{Grants: []accesstest.Grant{
		{UserID: admin, Actions: []model.Action{model.ActionSettingsView, model.ActionLogSettingsManage}},
		{UserID: outsider, Actions: []model.Action{model.ActionInstitutionManage}},
	}})
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	cfg := config.Default()
	cfg.Log.Targets[0].Type = "file"
	cfg.Log.Targets[0].File = "old.log"
	cfg.Log.Targets[0].MaxSizeMB = 1
	category := config.Category("Log")
	stored, err := sealer.SealCategory(category, cfg)
	require.NoError(t, err)
	persistence := &editStore{rows: []store.SettingsCategory{{Category: string(category), Value: stored, Revision: 5}}}
	now := model.NowUTC()
	service := New(persistence, sealer, fixture.Authorizer, func() time.Time { return now })
	service.EnableAuditAndNotices(fixture.Auditor, nil)
	oldSession := func(id model.UserID) invocation.Invocation {
		return invocation.New(model.Principal{
			UserID: id, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
			CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password",
			AuthenticationStrength: model.AuthenticationMultiFactor, AuthenticatedAt: model.NowUTC().Add(-time.Hour),
			ClientType: model.SessionClientWeb,
		}, model.RequestMetadata{})
	}
	token := invocation.New(model.Principal{
		UserID: admin, CredentialID: model.PrincipalCredentialID(model.NewID()),
		CredentialType: model.CredentialPersonalAccessToken, AuthenticationMethod: "personal_access_token",
		ClientType: model.SessionClientCLI, CredentialScopes: []string{string(model.ActionJobView)},
	}, model.RequestMetadata{})

	path, err := config.ParseSettingPath("Log.MaxFieldBytes")
	require.NoError(t, err)
	_, err = service.GetField(t.Context(), oldSession(outsider), path)
	require.True(t, apperror.Is(err, "authorization.denied"), "%v", err)
	_, err = service.GetField(t.Context(), token, path)
	require.Error(t, err)
	_, err = service.GetField(t.Context(), oldSession(admin), path)
	require.NoError(t, err)

	expected := map[string]int64{string(category): 5}
	candidate := cfg.Clone()
	candidate.Log.Targets[0].File = "new.log"
	draft, err := category.Document(candidate)
	require.NoError(t, err)
	principal := oldSession(admin).Principal()
	principal.AuthenticatedAt = now
	session := invocation.New(principal, model.RequestMetadata{})
	_, err = service.Save(t.Context(), session, category, draft, expected)
	require.NoError(t, err)
	persistence.save = nil
	now = now.Add(cfg.Authentication.RecentAuthenticationTTL.Duration + time.Second)
	_, err = service.Save(t.Context(), session, category, draft, expected)
	require.True(t, apperror.Is(err, "authentication.reauthentication_required"), "%v", err)
	require.Nil(t, persistence.save)

	invalid := cfg.Clone()
	invalid.Log.MaxFieldBytes = -1
	draft, err = category.Document(invalid)
	require.NoError(t, err)
	preview, err := service.Preview(t.Context(), oldSession(admin), category, draft, expected)
	require.NoError(t, err)
	require.Len(t, preview.Errors, 1)
	_, err = service.Save(t.Context(), oldSession(admin), category, draft, expected)
	problem, ok := apperror.As(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, "settings.invalid", problem.Code())
	var refused *InvalidDraftError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, preview.Errors, refused.Problems, "a save refuses with the problems the preview shows")
	require.Nil(t, persistence.save)

	candidate = cfg.Clone()
	candidate.Log.Targets[0].Level = "debug"
	draft, err = category.Document(candidate)
	require.NoError(t, err)
	_, err = service.Save(t.Context(), oldSession(admin), category, draft, expected)
	require.NoError(t, err)
	require.Equal(t, []string{"Log.Targets.0.Level"}, persistence.save.ChangedPaths)
	require.Equal(t, admin, persistence.save.Author.UserID)
}
