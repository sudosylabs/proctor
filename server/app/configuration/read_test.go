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

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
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
	s := New(persistence, sealer, nil, time.Now)
	s.EnableAPI(Reads{Activity: activity}, nil)
	inv := invocation.Operator("preview-test")
	revisions := map[string]int64{"Log": 5, "Server": 2}

	cfg.Log.MaxFieldBytes = -1
	value, err := config.Category("Log").Document(cfg)
	require.NoError(t, err)
	preview, err := s.Preview(t.Context(), inv, "Log", value, revisions)
	require.NoError(t, err)
	require.Equal(t, []FieldProblem{{Path: "Log.MaxFieldBytes", Key: "between", Values: map[string]string{"Minimum": "256", "Maximum": "1048576"}}}, preview.Errors)
	require.False(t, preview.LockoutRisk)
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
	require.True(t, preview.LockoutRisk)
	require.True(t, preview.AffectsExams)
	require.True(t, preview.Reauthenticate)
	require.Equal(t, &Activity{ActiveAttempts: 8}, preview.Activity)
	require.Equal(t, 1, activity.calls)
	require.Nil(t, persistence.save, "preview never writes")
	saved, err := s.Save(t.Context(), inv, "Server", value, revisions)
	require.NoError(t, err)
	require.True(t, saved.LockoutRisk)
}

func TestSettingsPreviewMarksAnExplicitSecretAsChanged(t *testing.T) {
	t.Parallel()
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	category := config.Category("Mail")
	cfg := config.Default()
	cfg.Mail.SMTP.Password = "fixture-secret"
	stored, err := sealer.SealCategory(category, cfg)
	require.NoError(t, err)
	s := New(&editStore{rows: []store.SettingsCategory{{Category: string(category), Revision: 1, Value: stored}}}, sealer, nil, time.Now)
	s.EnableAPI(Reads{Activity: &activitySpy{}}, nil)
	inv := invocation.Operator("preview-test")

	read := func(password string) Preview {
		t.Helper()
		draft := cfg.Clone()
		draft.Mail.SMTP.Password = password
		value, err := category.Document(draft)
		require.NoError(t, err)
		preview, err := s.Preview(t.Context(), inv, category, value, nil)
		require.NoError(t, err)
		return preview
	}

	expected := config.SettingChange{
		Path: "Mail.SMTP.Password", Apply: config.SettingsLive, AffectsExams: false, Reauthenticate: true,
	}
	current := read(cfg.Mail.SMTP.Password)
	require.Contains(t, current.Changes, expected)
	require.True(t, current.Reauthenticate)
	require.Equal(t, current.Changes, read("replacement-secret").Changes)
	require.NotContains(t, read(config.SecretMask).Changes, expected)
}

type checklistStore struct {
	editStore
	nodes int
}

func (s *checklistStore) ListPending(context.Context) ([]store.PendingSettings, error) {
	return nil, nil
}

func (s *checklistStore) ListNodes(context.Context) ([]store.SettingsNode, error) {
	nodes := make([]store.SettingsNode, s.nodes, s.nodes+2)
	for i := range nodes {
		nodes[i].State = store.SettingsNodeOnline
	}
	return append(nodes, store.SettingsNode{State: store.SettingsNodeOffline}, store.SettingsNode{State: store.SettingsNodeStopped}), nil
}

type checklistInstallation struct {
	store.InstallationStore
	closed bool
}

func (s checklistInstallation) Get(context.Context) (*model.InstallationState, error) {
	if !s.closed {
		return nil, store.NewErrNotFound("installation", "")
	}
	return &model.InstallationState{}, nil
}

type checklistAccessPolicy struct {
	store.AccessPolicyStore
	localLogin bool
}

func (s checklistAccessPolicy) Get(context.Context, int) (*store.AccessPolicySnapshot, error) {
	return &store.AccessPolicySnapshot{Policy: &model.AccessPolicy{LocalLoginEnabled: s.localLogin}}, nil
}

func TestSettingsSetupChecklist(t *testing.T) {
	t.Parallel()
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	sealer, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	for _, test := range []struct {
		name       string
		change     func(*config.Config)
		closed     bool
		localLogin bool
		nodes      int
		done       []string
	}{
		{name: "defaults"},
		{name: "public URL", change: func(cfg *config.Config) {
			cfg.Server.PublicURL = "https://proctor.example.org"
			cfg.Authentication.Bootstrap.DevelopmentMode = false
		}, done: []string{"public_url"}},
		{name: "mail enabled", change: func(cfg *config.Config) {
			cfg.Mail.Enabled = true
			cfg.Mail.SecretSealing.EncryptionKey = raw
		}, done: []string{"mail"}},
		{name: "external sign-in", change: func(cfg *config.Config) {
			cfg.Authentication.External.Providers = []config.ExternalAuthenticationProvider{{ID: "cas", Type: "cas", DisplayName: "CAS", Enabled: true, BaseURL: "https://cas.example.edu", ValidationPath: "/validate", Timeout: config.Duration{Duration: time.Second}, MaxResponseBytes: 2048, Claims: config.ClaimMapping{Subject: "user"}}}
		}, done: []string{"sign_in"}},
		{name: "setup closed with local login", closed: true, localLogin: true, done: []string{"setup_secret", "sign_in"}},
		{name: "setup closed with local login disabled", closed: true, done: []string{"setup_secret"}},
		{name: "one node may use local files", nodes: 1, done: []string{"shared_file_storage"}},
		{name: "two nodes with S3", change: func(cfg *config.Config) {
			cfg.VFS.Backend = "s3"
			cfg.VFS.S3.Endpoint = "s3.example.org"
			cfg.VFS.S3.Bucket = "fixture"
		}, done: []string{"shared_file_storage"}},
		{name: "setup secret", change: func(cfg *config.Config) {
			cfg.Authentication.Bootstrap.Secret = raw
		}, done: []string{"setup_secret"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.Default()
			if test.change != nil {
				test.change(&cfg)
			}
			require.NoError(t, cfg.Validate())
			nodes := 2
			if test.nodes != 0 {
				nodes = test.nodes
			}
			persistence := &checklistStore{nodes: nodes}
			for _, category := range []config.Category{"Server", "Mail", "Authentication", "VFS"} {
				value, err := sealer.SealCategory(category, cfg)
				require.NoError(t, err)
				persistence.rows = append(persistence.rows, store.SettingsCategory{Category: string(category), Revision: 1, Value: value})
			}
			service := New(persistence, sealer, nil, time.Now)
			service.EnableAPI(Reads{
				Installation: checklistInstallation{closed: test.closed},
				AccessPolicy: checklistAccessPolicy{localLogin: test.localLogin},
			}, nil)
			status, err := service.Status(t.Context(), invocation.Operator("checklist-test"))
			require.NoError(t, err)
			require.Len(t, status.Checklist, 5)
			var done []string
			for _, item := range status.Checklist {
				if item.Done {
					done = append(done, item.Key)
				}
			}
			require.ElementsMatch(t, test.done, done)
		})
	}
}

type inventorySpy struct {
	hosts []environment.HostStatus
	calls int
}

func (s *inventorySpy) Inventory(context.Context) []environment.HostStatus {
	s.calls++
	return s.hosts
}

func TestExecutionHostsAuthorizesAndAuditsTheRead(t *testing.T) {
	t.Parallel()
	admin, outsider := model.NewUserID(), model.NewUserID()
	fixture := accesstest.New(t, accesstest.Options{Grants: []accesstest.Grant{
		{UserID: admin, Actions: []model.Action{model.ActionSettingsView}},
		{UserID: outsider, Actions: []model.Action{model.ActionInstitutionManage}},
	}})
	session := func(id model.UserID) invocation.Invocation {
		return invocation.New(model.Principal{
			UserID: id, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
			CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password",
			AuthenticationStrength: model.AuthenticationSingleFactor, AuthenticatedAt: model.NowUTC().Add(-time.Hour),
			ClientType: model.SessionClientWeb,
		}, model.RequestMetadata{})
	}
	spy := &inventorySpy{hosts: []environment.HostStatus{
		{HostReport: environment.HostReport{Name: "exec-ready", Usable: true}, Reachable: true},
	}}
	service := New(nil, nil, fixture.Authorizer, time.Now)
	service.EnableAPI(Reads{ExecutionHosts: spy}, nil)

	_, err := service.ExecutionHosts(t.Context(), session(outsider))
	require.True(t, apperror.Is(err, "authorization.denied"), "%v", err)
	require.Zero(t, spy.calls)

	hosts, err := service.ExecutionHosts(t.Context(), session(admin))
	require.NoError(t, err)
	require.Equal(t, spy.hosts, hosts)
	require.Equal(t, 1, spy.calls)
	events := fixture.Audits.Decisions()
	require.Len(t, events, 2)
	require.Equal(t, string(model.ActionSettingsView), events[1].Action)
	require.Equal(t, model.AuditStatusSuccess, events[1].Status)
	require.Empty(t, fixture.Audits.Attempts())

	service.EnableAPI(Reads{}, nil)
	hosts, err = service.ExecutionHosts(t.Context(), session(admin))
	require.NoError(t, err)
	require.Equal(t, []environment.HostStatus{}, hosts)
}
