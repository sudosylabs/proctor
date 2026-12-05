//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/operator"
	"github.com/sudosylabs/proctor/server/settings"
	settingsruntime "github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSettingsAPISavesAndRollsBackOnAnotherNode(t *testing.T) {
	ctx := t.Context()
	environment := startupSettingsEnvironment(t, ctx)
	idA, idB := model.NewID(), model.NewID()
	first, err := composeNode(ctx, compositionInput{
		environment: environment, serviceEnvironment: ServiceEnvironmentDev, overrides: TestingOverrides{NodeID: idA, Hostname: "settings-a"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.server.Close() })
	db := openSeededConfigurationDatabase(t, ctx, environment)
	second, err := composeNode(ctx, compositionInput{
		environment: environment, serviceEnvironment: ServiceEnvironmentDev, overrides: TestingOverrides{NodeID: idB, Hostname: "settings-b"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.server.Close() })
	// The API and settings watchers are real. Use shared leases in this test
	// so they can coexist without an S3 endpoint.
	for id, node := range map[string]*Server{idA: first.server, idB: second.server} {
		node.components.settings.listenAddress = "127.0.0.1:0"
		node.components.servingLease, err = cluster.NewServingLease(db.ServingNodeLease(), id, nil, false)
		require.NoError(t, err)
		t.Cleanup(runSettingsNode(t, node))
	}
	request := func(method, path, token string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var encoded []byte
		if body != nil {
			encoded, err = json.Marshal(body)
			require.NoError(t, err)
		}
		req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(encoded))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		first.handler.ServeHTTP(w, req)
		return w
	}
	key, err := settings.NewSettingsKey(environment.SettingsKey)
	require.NoError(t, err)
	sealer, err := settingsruntime.OpenDataKey(ctx, db.Settings(), key)
	require.NoError(t, err)
	snapshot, err := settingsruntime.Load(ctx, db.Settings(), sealer)
	require.NoError(t, err)
	password := "correct horse battery staple"
	bootstrap := request(http.MethodPost, "/api/v1/bootstrap", "", map[string]any{
		"bootstrap_secret": snapshot.Config.Authentication.Bootstrap.Secret,
		"institution":      map[string]string{"name": "settings-test", "display_name": "Settings Test"},
		"administrator":    map[string]string{"username": "settings-owner", "email": "settings-owner@example.org", "display_name": "Settings Owner"},
		"password":         password,
	})
	require.Equal(t, http.StatusCreated, bootstrap.Code, bootstrap.Body.String())
	login := request(http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"login_id": "settings-owner", "password": password, "client_type": "cli", "device_id": "settings-api",
	})
	require.Equal(t, http.StatusOK, login.Code, login.Body.String())
	var credentials struct {
		Tokens struct {
			AccessToken string `json:"access_token"`
		} `json:"tokens"`
	}
	require.NoError(t, json.Unmarshal(login.Body.Bytes(), &credentials))
	token := credentials.Tokens.AccessToken

	response := request(http.MethodGet, "/api/v1/settings/schema", token, nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "Log.Targets[].Level")
	response = request(http.MethodGet, "/api/v1/settings/Authentication", token, nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), snapshot.Config.Authentication.Bootstrap.Secret)
	require.Contains(t, response.Body.String(), config.SecretMask)
	response = request(http.MethodGet, "/api/v1/settings/status", token, nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), idB)
	require.Contains(t, response.Body.String(), idA)
	require.Contains(t, response.Body.String(), `{"key":"shared_file_storage","done":false}`)

	cfg := snapshot.Config.Clone()
	cfg.Log.Targets[0].Level = "debug"
	value, err := config.Category("Log").Document(cfg)
	require.NoError(t, err)
	input := map[string]any{"value": value, "expected_revisions": snapshot.Current}
	response = request(http.MethodPost, "/api/v1/settings/Log/preview", token, input)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"path":"Log.Targets.0.Level"`)
	response = request(http.MethodPut, "/api/v1/settings/Log", token, input)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	response = request(http.MethodPut, "/api/v1/settings/Log", token, input)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"code":"settings.revision_conflict"`)
	awaitRevision := func(revision string) {
		t.Helper()
		require.Eventually(t, func() bool {
			var applied string
			err := db.GetMaster().Get(ctx, &applied, `SELECT applied_revisions ->> 'Log' FROM node_settings WHERE node_id = ?`, idB)
			return err == nil && applied == revision
		}, 3*time.Second, 15*time.Millisecond)
	}
	awaitRevision("2")
	response = request(http.MethodGet, "/api/v1/settings/Log/history?limit=1", token, nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var history struct {
		NextCursor string `json:"next_cursor"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &history))
	require.NotEmpty(t, history.NextCursor)
	response = request(http.MethodGet, "/api/v1/settings/Log/history?cursor="+history.NextCursor, token, nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"revision":1`)
	snapshot.Current["Log"] = 2
	response = request(http.MethodPost, "/api/v1/settings/Log/rollback", token, map[string]any{
		"revision": 1, "expected_revisions": snapshot.Current,
	})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var savedAudit string
	require.NoError(t, db.GetMaster().Get(ctx, &savedAudit, `SELECT result::text FROM audit_events
		WHERE action = 'configuration.change' AND status = 'success' AND (result ->> 'revision') = '2'`))
	require.JSONEq(t, `{"category":"Log","previous_revision":1,"revision":2,"changed_paths":["Log.Targets.0.Level"]}`, savedAudit)
	var failures int
	require.NoError(t, db.GetMaster().Get(ctx, &failures, `SELECT COUNT(*) FROM audit_events
		WHERE action = 'configuration.change' AND status = 'fail' AND error_code = 'settings.revision_conflict'`))
	require.Equal(t, 1, failures)
	awaitRevision("3")
}

func TestSettingsKeyRotationAcrossNodeRestart(t *testing.T) {
	ctx := t.Context()
	oldEnvironment := startupSettingsEnvironment(t, ctx)
	old, err := New(ctx, WithEnvironment(oldEnvironment))
	require.NoError(t, err)
	old.components.settings.listenAddress = "127.0.0.1:0"
	stopOld := runSettingsNode(t, old)

	newEnvironment := oldEnvironment
	newEnvironment.SettingsKey, err = settings.GenerateSettingsSecret()
	require.NoError(t, err)
	require.NoError(t, operator.RotateSettingsKey(ctx, oldEnvironment, []byte(newEnvironment.SettingsKey), false))
	require.ErrorContains(t, operator.RotateSettingsKey(ctx, newEnvironment, nil, true), "live node uses a different settings key")
	stopOld()

	restarted, err := New(ctx, WithEnvironment(newEnvironment))
	require.NoError(t, err)
	restarted.components.settings.listenAddress = "127.0.0.1:0"
	stopRestarted := runSettingsNode(t, restarted)
	defer stopRestarted()
	require.NoError(t, operator.RotateSettingsKey(ctx, newEnvironment, nil, true))
	_, err = New(ctx, WithEnvironment(oldEnvironment))
	require.ErrorIs(t, err, settings.ErrSettingsKeyMismatch)
	require.NotContains(t, err.Error(), oldEnvironment.SettingsKey)

	db := openSeededConfigurationDatabase(t, ctx, newEnvironment)
	var operations []string
	require.NoError(t, db.GetMaster().Select(ctx, &operations, `SELECT operation FROM key_rotation_settings WHERE author_os_user = ? ORDER BY created_at`,
		settingsruntime.OSUser()))
	require.Equal(t, []string{"rotate", "rotate_finish"}, operations)
}

func TestSettingsDataRotationResealsCurrentHistoryAndCertificates(t *testing.T) {
	ctx := t.Context()
	environment := startupSettingsEnvironment(t, ctx)
	seed, err := New(ctx, WithEnvironment(environment))
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	replacement, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	require.NoError(t, operator.RotateSettingsKey(ctx, environment, []byte(replacement), false))
	require.ErrorContains(t, operator.RotateSettingsDataKey(ctx, environment, false), "finish the settings-key rollout")
	environment.SettingsKey = replacement
	require.NoError(t, operator.RotateSettingsKey(ctx, environment, nil, true))

	db := openSeededConfigurationDatabase(t, ctx, environment)
	key, err := settings.NewSettingsKey(environment.SettingsKey)
	require.NoError(t, err)
	previous, err := settingsruntime.OpenDataKey(ctx, db.Settings(), key)
	require.NoError(t, err)
	path, err := config.ParseSettingPath("Mail.SMTP.Password")
	require.NoError(t, err)
	password := "test-settings-password"
	require.NoError(t, SetConfiguration(ctx, environment, path, []byte(password)))
	revision, err := db.Settings().GetRevision(ctx, "Mail", 2)
	require.NoError(t, err)

	certificates := settingsruntime.NewCertificateCache(db.Settings(), previous)
	certBytes := []byte("certificate-cache-test-data")
	require.NoError(t, certificates.Put(ctx, "test.example.org", certBytes))
	oldCertificate, err := db.Settings().GetCertificate(ctx, "test.example.org")
	require.NoError(t, err)

	node, err := New(ctx, WithEnvironment(environment))
	require.NoError(t, err)
	node.components.settings.listenAddress = "127.0.0.1:0"
	t.Cleanup(runSettingsNode(t, node))
	require.NoError(t, db.Settings().PromoteSettingsDataKey(ctx, store.SettingsDataKeyRotation{Key: key, OSUser: settingsruntime.OSUser()}))
	require.ErrorContains(t, operator.RotateSettingsDataKey(ctx, environment, true), "stored settings or certificates")
	err = db.Settings().PutCertificate(ctx, &store.SettingsCertificate{Name: "test.example.org", Envelope: oldCertificate})
	require.Error(t, err, "a node cannot write an old seal behind key promotion")
	require.NoError(t, operator.RotateSettingsDataKey(ctx, environment, false))

	activeKey, err := settingsruntime.OpenDataKey(ctx, db.Settings(), key)
	require.NoError(t, err)
	require.NotEqual(t, previous.DataKeyID(), activeKey.DataKeyID())
	require.Eventually(t, func() bool {
		var using string
		err := db.GetMaster().Get(ctx, &using, `SELECT data_key_id FROM node_settings`)
		return err == nil && using == activeKey.DataKeyID()
	}, 3*time.Second, 15*time.Millisecond)
	require.True(t, node.Ready())

	// Simulate an interrupted operator with only an old history seal left.
	_, err = db.GetMaster().Exec(ctx, `UPDATE revision_settings SET value = ?::jsonb WHERE category = 'Mail' AND revision = 2`,
		string(revision.Value))
	require.NoError(t, err)
	require.ErrorContains(t, operator.RotateSettingsDataKey(ctx, environment, true), "stored settings or certificates")
	require.NoError(t, operator.RotateSettingsDataKey(ctx, environment, false))
	require.NoError(t, operator.RotateSettingsDataKey(ctx, environment, true))
	copies, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	require.Len(t, copies, 1)

	primaryOnly, err := settingsruntime.OpenDataKey(ctx, db.Settings(), key)
	require.NoError(t, err)
	history, err := db.Settings().ListHistory(ctx, "")
	require.NoError(t, err)
	for _, entry := range history {
		saved, err := db.Settings().GetRevision(ctx, entry.Category, entry.Revision)
		require.NoError(t, err)
		cfg := config.Default()
		require.NoError(t, primaryOnly.OpenCategory(config.Category(entry.Category), saved.Value, &cfg))
		if entry.Category == "Mail" && entry.Revision == 3 {
			require.Equal(t, password, cfg.Mail.SMTP.Password)
			require.Contains(t, entry.ChangedPaths, "Mail.SMTP.Password")
		}
	}
	forwarded, err := certificates.Get(ctx, "test.example.org")
	require.NoError(t, err)
	require.Equal(t, certBytes, forwarded, "an existing cache reloads the ring when it encounters a newly sealed entry")
	cached, err := settingsruntime.NewCertificateCache(db.Settings(), primaryOnly).Get(ctx, "test.example.org")
	require.NoError(t, err)
	require.Equal(t, certBytes, cached)
	require.True(t, node.Ready())
}
