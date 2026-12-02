// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	mailpkg "github.com/sudosylabs/proctor/packages/mail"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/platform"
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
