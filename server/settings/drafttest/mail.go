// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"net"

	"github.com/sudosylabs/proctor/packages/mail"
	"github.com/sudosylabs/proctor/packages/mail/smtp"
	"github.com/sudosylabs/proctor/server/config"
)

// Mail establishes an SMTP session with the proposed security and credentials.
func Mail(ctx context.Context, cfg config.Config) []Check {
	return testSMTP(ctx, cfg, "")
}

// MailTo sends one draft test message to the verified address supplied by the use case.
func MailTo(ctx context.Context, cfg config.Config, address string) []Check {
	if address == "" {
		return []Check{{Code: "settings.check.verified_address"}}
	}
	return testSMTP(ctx, cfg, address)
}

func testSMTP(ctx context.Context, cfg config.Config, recipient string) []Check {
	settings := cfg.Mail.SMTP
	check := Check{Code: "settings.check.smtp"}
	if recipient != "" {
		check.Code = "settings.check.smtp_delivery"
	}
	addresses, err := Resolve(ctx, settings.Address)
	if err != nil {
		return []Check{check}
	}
	name := settings.ServerName
	if name == "" {
		name, _, _ = net.SplitHostPort(settings.Address)
	}
	for _, address := range addresses {
		if ctx.Err() != nil {
			break
		}
		sender, openErr := smtp.New(smtp.Config{
			Address: address, ServerName: name, LocalName: settings.LocalName,
			Security: smtp.Security(settings.Security), Authentication: smtp.Authentication(settings.Authentication),
			Username: settings.Username, Password: settings.Password, Timeout: settings.Timeout.Duration,
			MessageIDDomain: settings.MessageIDDomain, MaxMessageBytes: settings.MaxMessageBytes, MaxRecipients: settings.MaxRecipients,
		})
		if openErr != nil {
			continue
		}
		if recipient != "" {
			// A transport error can follow acceptance by the relay. Do not retry a send.
			_, sendErr := sender.Send(ctx, mail.Message{From: mail.Address{Name: cfg.Mail.FromName, Address: cfg.Mail.FromAddress},
				To: []mail.Address{{Address: recipient}}, Subject: "Proctor mail settings test", Text: "This message confirms delivery using your proposed mail settings."})
			check.Passed = sendErr == nil
			break
		}
		if sender.Test(ctx) == nil {
			check.Passed = true
			break
		}
	}
	return []Check{check}
}
