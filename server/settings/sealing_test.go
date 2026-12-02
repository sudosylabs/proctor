// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
)

func testSettingsSealer(t *testing.T) (*SettingsKey, *SettingsSealer, []byte) {
	t.Helper()
	raw, err := GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := NewSettingsKey(raw)
	require.NoError(t, err)
	sealer, copy, err := key.NewDataKey("test-copy")
	require.NoError(t, err)
	return key, sealer, copy
}

func TestSettingsSealingRoundTrip(t *testing.T) {
	t.Parallel()
	key, _, copy := testSettingsSealer(t)
	sealer, err := key.OpenDataKey("test-copy", copy)
	require.NoError(t, err)

	cfg := config.Default()
	cfg.Mail.SMTP.Password = "smtp-secret-for-test"
	cfg.Mail.SecretSealing.DecryptionKeys = []string{"old-mail-secret"}
	cfg.Tracing.Headers["x-test"] = "tracing-secret"
	cfg.VFS.S3.AccessKey = "s3-test-access"
	cfg.Assistant.Providers = []config.AssistantProvider{{Name: "test", APIKey: "assistant-test-key"}}
	cfg.Plugins["test"] = config.Plugin{Secrets: json.RawMessage(`{"key":"plugin-test-secret"}`)}
	decoded := config.Default()

	for _, category := range config.Categories() {
		document, err := sealer.SealCategory(category, cfg)
		require.NoError(t, err, category)
		for _, secret := range []string{"smtp-secret-for-test", "old-mail-secret", "tracing-secret", "s3-test-access", "assistant-test-key", "plugin-test-secret"} {
			require.NotContains(t, string(document), secret)
		}
		require.NoError(t, sealer.OpenCategory(category, document, &decoded), category)
	}
	require.Equal(t, cfg, decoded)
}

func TestSettingsEnvelopeCannotMoveToAnotherFieldOrDestination(t *testing.T) {
	t.Parallel()
	_, sealer, _ := testSettingsSealer(t)
	cfg := config.Default()
	cfg.VFS.S3.Endpoint = "storage.local"
	cfg.VFS.S3.AccessKey = "s3-test-access"
	raw, err := sealer.SealCategory("VFS", cfg)
	require.NoError(t, err)

	var document map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &document))
	var s3 map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(document["S3"], &s3))
	encode := func() json.RawMessage {
		t.Helper()
		value, marshalErr := json.Marshal(s3)
		require.NoError(t, marshalErr)
		document["S3"] = value
		tampered, marshalErr := json.Marshal(document)
		require.NoError(t, marshalErr)
		return tampered
	}
	s3["SecretKey"] = s3["AccessKey"]
	require.ErrorIs(t, sealer.OpenCategory("VFS", encode(), &cfg), errSettingsSecret)

	delete(s3, "SecretKey")
	s3["Endpoint"] = json.RawMessage(`"other-storage.local"`)
	require.ErrorIs(t, sealer.OpenCategory("VFS", encode(), &cfg), errSettingsSecret)

	delete(s3, "AccessKey")
	s3["accessKey"] = json.RawMessage(`"attempted-plaintext"`)
	tampered := encode()
	err = sealer.OpenCategory("VFS", tampered, &cfg)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "attempted-plaintext")
}

func TestWrongSettingsKeyCannotOpenDataKey(t *testing.T) {
	t.Parallel()
	_, _, copy := testSettingsSealer(t)
	raw, err := GenerateSettingsSecret()
	require.NoError(t, err)
	wrong, err := NewSettingsKey(raw)
	require.NoError(t, err)
	_, err = wrong.OpenDataKey("test-copy", copy)
	require.ErrorIs(t, err, ErrSettingsKeyMismatch)
	require.NotContains(t, err.Error(), raw)
	require.NotContains(t, fmt.Sprintf("%v %+v %#v", wrong, wrong, wrong), raw)
}

func TestSettingsFormattingMasksSecrets(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Mail.SMTP.Password = "smtp-format-test-secret"
	cfg.Plugins["test"] = config.Plugin{Secrets: json.RawMessage(`{"key":"plugin-format-test-secret"}`)}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("settings", "config", cfg, "mail", cfg.Mail, "smtp", cfg.Mail.SMTP)
	for _, output := range []string{fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg), fmt.Sprintf("%#v", cfg.Mail.SMTP), logs.String()} {
		require.Contains(t, output, config.SecretMask)
		require.NotContains(t, output, "smtp-format-test-secret")
		require.NotContains(t, output, "plugin-format-test-secret")
	}
}
