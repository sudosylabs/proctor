// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package mail

import (
	"time"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
)

type draftOrigin struct{ from Address }

func (o draftOrigin) Enabled() bool { return true }
func (o draftOrigin) From() Address { return o.from }

// CheckReceipts runs each sealing path through the real templates, encryption
// and delivery model. No database or relay is involved.
func (r *TemplateRenderer) CheckReceipts(cfg config.Mail) error {
	if !cfg.Enabled {
		return nil
	}
	renderer, err := r.WithPresentation(cfg.SupportAddress, cfg.DisplayTimezone)
	if err != nil {
		return err
	}
	sealer, err := secretseal.NewMailSealer(cfg)
	if err != nil {
		return err
	}
	composer, err := NewComposer(ComposerDependencies{Renderer: renderer, Sealer: sealer, Sender: draftOrigin{Address{
		Name: cfg.FromName, Address: cfg.FromAddress, MessageIDDomain: cfg.SMTP.MessageIDDomain,
	}}})
	if err != nil {
		return err
	}
	at := time.Now().UTC()
	user := &model.User{Username: "candidate", Email: "candidate@example.test", DisplayName: "Candidate"}
	user.PrepareCreate(model.NewUserID(), at)
	for _, key := range []model.MailTemplateKey{
		model.MailTemplateExamSubmissionReceived, model.MailTemplateExamSubmissionAutomaticallySealed, model.MailTemplateExamSubmissionManagerEnded,
	} {
		id := model.NewSubmissionID()
		_, err = composer.PrepareSubmissionReceiptMail(SubmissionReceiptPreparation{
			Recipient: user, OccurrenceID: model.MailOccurrenceID(id.String()), TemplateKey: key, ActionAt: at,
			Details: SubmissionReceiptDetails{ExamTitle: "Mail settings check", SittingID: model.NewExamSittingID(), SubmissionID: id,
				ReceiptCode: model.NewSubmissionReceiptCode(), SealedAt: at},
		})
		if err != nil {
			return err
		}
	}
	return nil
}
