// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"sync/atomic"
	"time"

	mailpkg "github.com/sudosylabs/proctor/packages/mail"
	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/metrics"
	"github.com/sudosylabs/proctor/server/platform"
	"github.com/sudosylabs/proctor/server/secretseal"
)

// Each operation retains the transport, keys or presentation it selected when it began.
type liveMail struct {
	current atomic.Pointer[mailSettingsSnapshot]
}

type mailSettingsSnapshot struct {
	transport       platform.Mailer
	renderer        *mail.TemplateRenderer
	sealer          *secretseal.Sealer
	supportAddress  string
	messageIDDomain string
}

func (s *mailSettingsSnapshot) origin() mail.Address {
	from := s.transport.From()
	return mail.Address{Name: from.Name, Address: from.Address, MessageIDDomain: s.messageIDDomain}
}

func (m *liveMail) preparation() mail.PreparationSettings {
	s := m.current.Load()
	return mail.PreparationSettings{
		Enabled: s.transport.Enabled(), From: s.origin(), Renderer: s.renderer, Sealer: s.sealer,
	}
}

func (m *liveMail) Enabled() bool         { return m.current.Load().transport.Enabled() }
func (m *liveMail) From() mailpkg.Address { return m.current.Load().transport.From() }
func (m *liveMail) Send(ctx context.Context, msg mailpkg.Message) (mailpkg.Receipt, error) {
	return m.current.Load().transport.Send(ctx, msg)
}
func (m *liveMail) Test(ctx context.Context) error { return m.current.Load().transport.Test(ctx) }

// The initial transport belongs to infrastructure. The SMTP adapter opens a connection per operation.
func (m *liveMail) Close() error { return nil }

func bindMailSettings(capabilities constructionCapabilities, cfg config.Mail, renderer *mail.TemplateRenderer, ring *secretseal.Sealer) *liveMail {
	live := &liveMail{}
	live.current.Store(&mailSettingsSnapshot{
		transport: capabilities.mailer, renderer: renderer, sealer: ring,
		supportAddress: cfg.SupportAddress, messageIDDomain: cfg.SMTP.MessageIDDomain,
	})
	capabilities.configuration.AddCategoryListener("Mail", func(_, next config.Config) error {
		if err := renderer.CheckReceipts(next.Mail); err != nil {
			return err
		}
		transport, err := newMailer(next.Mail)
		if err != nil {
			return err
		}
		if capabilities.metrics != nil {
			transport = metrics.WrapMailer(transport, capabilities.metrics)
		}
		presentation, err := renderer.WithPresentation(next.Mail.SupportAddress, next.Mail.DisplayTimezone)
		if err != nil {
			return err
		}
		sealer, err := secretseal.NewMailSealer(next.Mail)
		if err != nil {
			return err
		}
		if next.Mail.Enabled && capabilities.settingsSealer != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err = app.ValidateActiveMailPayloadKeys(ctx, capabilities.persistence.Mail(), sealer); err != nil {
				return err
			}
		}
		live.current.Store(&mailSettingsSnapshot{
			transport: transport, renderer: presentation, sealer: sealer,
			supportAddress: next.Mail.SupportAddress, messageIDDomain: next.Mail.SMTP.MessageIDDomain,
		})
		return nil
	})
	return live
}
