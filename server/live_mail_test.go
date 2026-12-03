// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"

	mailpkg "github.com/sudosylabs/proctor/packages/mail"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/platform"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type blockedTransport struct {
	platform.Mailer
	started chan struct{}
	finish  chan struct{}
}

func (b blockedTransport) From() mailpkg.Address { return mailpkg.Address{Name: "Old sender"} }

func (b blockedTransport) Send(ctx context.Context, _ mailpkg.Message) (mailpkg.Receipt, error) {
	close(b.started)
	select {
	case <-b.finish:
		return mailpkg.Receipt{MessageID: "old"}, nil
	case <-ctx.Done():
		return mailpkg.Receipt{}, ctx.Err()
	}
}

func TestMailSettingsReloadWhileSending(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	runtime, err := config.NewRuntimeStore(cfg)
	require.NoError(t, err)
	defer runtime.Close()
	old := blockedTransport{started: make(chan struct{}), finish: make(chan struct{})}
	live := bindMailSettings(constructionCapabilities{configuration: runtime, mailer: old}, cfg.Mail, &mail.TemplateRenderer{}, nil)
	result := make(chan string, 1)
	go func() {
		receipt, _ := live.Send(t.Context(), mailpkg.Message{})
		result <- receipt.MessageID
	}()
	<-old.started
	cfg.Mail.FromName = "New sender"
	cfg.Mail.SupportAddress = "help@example.edu"
	change, err := runtime.ApplyReload(cfg)
	require.NoError(t, err)
	require.Empty(t, change.RestartRequired)
	require.Equal(t, "New sender", live.From().Name)
	require.Equal(t, "help@example.edu", live.current.Load().supportAddress)
	_, err = live.Send(t.Context(), mailpkg.Message{})
	require.ErrorIs(t, err, platform.ErrMailDisabled)
	close(old.finish)
	require.Equal(t, "old", <-result)
}

type mailKeyCatalog struct{ store.Catalog }

func (mailKeyCatalog) Mail() store.MailStore { return retiredMailKey{} }

type retiredMailKey struct{ store.MailStore }

func (retiredMailKey) InspectKeyState(context.Context) (*store.MailKeyState, error) {
	return &store.MailKeyState{RequiredPrimaryKeyID: "retired"}, nil
}

func TestDisableMailAndRetirePayloadKey(t *testing.T) {
	cfg := config.Default()
	cfg.Mail.Enabled = true
	cfg.Mail.SecretSealing.EncryptionKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	runtime, err := config.NewRuntimeStore(cfg)
	require.NoError(t, err)
	defer runtime.Close()
	old, err := newMailer(cfg.Mail)
	require.NoError(t, err)
	live := bindMailSettings(constructionCapabilities{configuration: runtime, mailer: old, persistence: mailKeyCatalog{}, settingsSealer: &settings.SettingsSealer{}}, cfg.Mail, &mail.TemplateRenderer{}, nil)
	cfg.Mail.Enabled = false
	cfg.Mail.SecretSealing = config.SecretSealing{}
	_, err = runtime.ApplyReload(cfg)
	require.NoError(t, err)
	require.False(t, live.Enabled())
}
