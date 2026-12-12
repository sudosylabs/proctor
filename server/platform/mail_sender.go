// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package platform

import (
	"context"
	"errors"

	mailpkg "github.com/sudosylabs/proctor/packages/mail"
	appmail "github.com/sudosylabs/proctor/server/app/mail"
)

// MailSender is the application's mail Sender over the configured Mailer. It
// attaches the inline images the HTML references and maps transport failures
// to the application's retry outcomes.
type MailSender struct {
	mailer Mailer
	assets *appmail.InlineAssets
	origin func() appmail.Address
}

// NewMailSender sends through mailer, embedding images from assets.
func NewMailSender(mailer Mailer, assets *appmail.InlineAssets) MailSender {
	return MailSender{mailer: mailer, assets: assets}
}

var _ appmail.Sender = MailSender{}

func (a MailSender) Enabled() bool {
	return a.mailer.Enabled()
}

// WithOrigin freezes the sender and Message-ID domain from one settings revision.
func (a MailSender) WithOrigin(origin func() appmail.Address) MailSender {
	a.origin = origin
	return a
}

func (a MailSender) From() appmail.Address {
	if a.origin != nil {
		return a.origin()
	}
	from := a.mailer.From()
	return appmail.Address{Name: from.Name, Address: from.Address}
}

func (a MailSender) Send(ctx context.Context, message appmail.Outbound) (appmail.TransportOutcome, error) {
	images, err := a.assets.ForHTML(message.HTML)
	if err != nil {
		return appmail.TransportPermanent, err
	}

	attachments := make([]mailpkg.Attachment, 0, len(images))
	for _, image := range images {
		attachments = append(attachments, mailpkg.Attachment{
			Filename:    image.Filename,
			ContentType: "image/png",
			ContentID:   image.ContentID,
			Inline:      true,
			Data:        image.Data,
		})
	}

	to := mailpkg.Address{Name: message.To.Name, Address: message.To.Address}
	// A user's display name may exceed the SMTP adapter's byte bound.
	// Dropping the optional label leaves the validated envelope unchanged.
	if to.Validate() != nil {
		to.Name = ""
	}
	_, err = a.mailer.Send(ctx, mailpkg.Message{
		From:         mailpkg.Address{Name: message.From.Name, Address: message.From.Address},
		EnvelopeFrom: message.EnvelopeFrom,
		To:           []mailpkg.Address{to},
		Subject:      message.Subject,
		Text:         message.Text,
		HTML:         message.HTML,
		Headers:      message.Headers,
		MessageID:    message.MessageID,
		Date:         message.Date,
		Attachments:  attachments,
	})
	if err == nil {
		return appmail.TransportUnknown, nil
	}

	return classifyMailTransportError(err), err
}

type portableMailOutcome interface {
	MailOutcome() string
}

func classifyMailTransportError(err error) appmail.TransportOutcome {
	// A relay that cannot be secured or authenticated is an outage, not a
	// property of the message: retry, and let mail health report it. This
	// holds even when an older pinned mail module annotates it permanent.
	if errors.Is(err, mailpkg.ErrTLS) || errors.Is(err, mailpkg.ErrAuthentication) {
		return appmail.TransportTemporary
	}

	var portable portableMailOutcome
	if errors.As(err, &portable) {
		switch portable.MailOutcome() {
		case "temporary":
			return appmail.TransportTemporary
		case "permanent":
			return appmail.TransportPermanent
		case "acceptance_uncertain":
			return appmail.TransportAcceptanceUncertain
		}
	}

	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, mailpkg.ErrConnection):
		return appmail.TransportTemporary
	case errors.Is(err, mailpkg.ErrInvalidMessage),
		errors.Is(err, mailpkg.ErrInvalidAddress),
		errors.Is(err, mailpkg.ErrInvalidHeader),
		errors.Is(err, mailpkg.ErrMessageTooLarge),
		errors.Is(err, mailpkg.ErrRejected),
		errors.Is(err, mailpkg.ErrUnsupported):
		return appmail.TransportPermanent
	default:
		return appmail.TransportUnknown
	}
}

// Probe checks that the mail relay answers, for mail health.
func (a MailSender) Probe(ctx context.Context) error {
	return a.mailer.Test(ctx)
}
