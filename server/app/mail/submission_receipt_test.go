// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package mail

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
)

func TestSubmissionReceiptMailPreparerCreatesBoundedReceipt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 21, 9, 30, 0, 0, time.UTC)
	recipient := &model.User{Username: "candidate", Email: "candidate@example.edu", DisplayName: "Candidate"}
	recipient.PrepareCreate(model.NewUserID(), at.Add(-time.Hour))
	preparer, err := newDirectMailPreparer(mailTestRenderer(t), &mailSenderFake{enabled: true,
		from: Address{Name: "Proctor", Address: "no-reply@example.test"}}, mailTestSealer(t), nil)
	require.NoError(t, err)
	details := SubmissionReceiptDetails{ExamTitle: "Algorithms", SittingID: model.NewExamSittingID(),
		SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), SealedAt: at}
	prepared, err := preparer.PrepareSubmissionReceiptMail(SubmissionReceiptPreparation{Recipient: recipient,
		OccurrenceID: model.MailOccurrenceID(details.SubmissionID.String()), TemplateKey: model.MailTemplateExamSubmissionReceived,
		Details: details, ActionAt: at})
	require.NoError(t, err)
	require.Equal(t, model.MailOccurrenceSubmissionReceipt, prepared.Occurrence.Kind, "prepared=%#v details", prepared)
	require.Equal(t, recipient.ID, prepared.Occurrence.ActorUserID, "prepared=%#v details", prepared)
	require.Equal(t, recipient.ID, prepared.Delivery.TargetUserID, "prepared=%#v details", prepared)
	require.Equal(t, model.MailTemplateExamSubmissionReceived, prepared.Delivery.TemplateKey, "prepared=%#v details", prepared)
	require.Equal(t, 72*time.Hour, prepared.Delivery.Deadline.Sub(prepared.Delivery.CreatedAt), "prepared=%#v details", prepared)
	require.Equal(t, model.JobTypeMailDeliver, prepared.Job.Type, "prepared=%#v details", prepared)
	opened := openedMail(t, prepared.Delivery)
	require.Contains(t, opened.Text, "Exam: "+details.ExamTitle, "the receipt names the Exam")
	require.Contains(t, opened.Text, "Receipt code: "+details.ReceiptCode.Display(), "the receipt shows its code")
	require.Contains(t, opened.Text, "Submitted: Friday 21 August 2026, 09:30:00 UTC", "the receipt shows when it was sealed")
	relevance, relevanceErr := evaluateDeliveryRelevance(context.Background(), prepared.Delivery)
	require.NoError(t, relevanceErr, "receipt relevance")
	require.Equal(t, deliveryRelevant, relevance, "receipt relevance")

	for name, code := range map[string]model.SubmissionReceiptCode{"missing": "", "display form": model.SubmissionReceiptCode(details.ReceiptCode.Display())} {
		invalid := details
		invalid.ReceiptCode = code
		_, err = preparer.PrepareSubmissionReceiptMail(SubmissionReceiptPreparation{Recipient: recipient,
			OccurrenceID: model.MailOccurrenceID(details.SubmissionID.String()), TemplateKey: model.MailTemplateExamSubmissionReceived,
			Details: invalid, ActionAt: at})
		require.Error(t, err, "%s receipt code accepted", name)
	}
}

func TestSubmissionReceiptMailPreparerSuppressesInactiveRecipient(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 21, 9, 30, 0, 0, time.UTC)
	recipient := &model.User{Username: "candidate", Email: "candidate@example.edu", DisplayName: "Candidate"}
	recipient.PrepareCreate(model.NewUserID(), at.Add(-time.Hour))
	recipient.DisabledAt = model.OptionalTimeFrom(at.Add(-time.Minute))
	preparer, err := newDirectMailPreparer(mailTestRenderer(t), &mailSenderFake{enabled: true,
		from: Address{Name: "Proctor", Address: "no-reply@example.test"}}, mailTestSealer(t), nil)
	require.NoError(t, err)
	submissionID := model.NewSubmissionID()
	prepared, err := preparer.PrepareSubmissionReceiptMail(SubmissionReceiptPreparation{Recipient: recipient,
		OccurrenceID: model.MailOccurrenceID(submissionID.String()), TemplateKey: model.MailTemplateExamSubmissionAutomaticallySealed,
		Details: SubmissionReceiptDetails{ExamTitle: "Algorithms", SittingID: model.NewExamSittingID(),
			SubmissionID: submissionID, ReceiptCode: model.NewSubmissionReceiptCode(), SealedAt: at}, ActionAt: at})
	require.NoError(t, err)
	require.Equal(t, model.MailDeliverySuppressed, prepared.Delivery.State, "suppressed=%#v", prepared.Delivery)
	require.Equal(t, model.MailDeliveryRecipientIneligibleCode, prepared.Delivery.PublicFailureCode, "suppressed=%#v", prepared.Delivery)
	require.Empty(t, prepared.Delivery.EncryptedPayload, "a suppressed receipt renders and seals nothing")
}

func TestSubmissionReceiptFreezesConfiguredDomainAndMasksStar(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 21, 9, 30, 0, 0, time.UTC)
	user := &model.User{Username: "candidate", Email: "*abc@example.edu", DisplayName: "Candidate"}
	user.PrepareCreate(model.NewUserID(), at.Add(-time.Hour))
	for _, enabled := range []bool{false, true} {
		sender := &mailSenderFake{enabled: enabled, from: Address{Address: "no-reply@[192.0.2.1]", MessageIDDomain: "mailer.example.edu"}}
		composer, err := newDirectMailPreparer(mailTestRenderer(t), sender, mailTestSealer(t), nil)
		require.NoError(t, err)
		for _, key := range []model.MailTemplateKey{model.MailTemplateExamSubmissionReceived, model.MailTemplateExamSubmissionAutomaticallySealed, model.MailTemplateExamSubmissionManagerEnded} {
			id := model.NewSubmissionID()
			result, err := composer.PrepareSubmissionReceiptMail(SubmissionReceiptPreparation{
				Recipient: user, OccurrenceID: model.MailOccurrenceID(id.String()), TemplateKey: key,
				Details: SubmissionReceiptDetails{ExamTitle: "Algorithms", SittingID: model.NewExamSittingID(), SubmissionID: id,
					ReceiptCode: model.NewSubmissionReceiptCode(), SealedAt: at}, ActionAt: at,
			})
			require.NoError(t, err)
			require.Equal(t, "***@example.edu", result.Delivery.MaskedRecipient)
			if enabled {
				require.Equal(t, "<mail."+result.Delivery.ID.String()+"@mailer.example.edu>", openedMail(t, result.Delivery).MessageID)
			} else {
				require.Equal(t, model.MailDeliverySuppressed, result.Delivery.State)
			}
		}
	}
}

func TestReceiptSettingsUseCandidatePresentation(t *testing.T) {
	t.Parallel()
	cfg := config.Default().Mail
	cfg.Enabled = true
	cfg.SecretSealing.EncryptionKey = base64.StdEncoding.EncodeToString(bytesRepeat(7, 32))
	cfg.FromAddress = "no-reply@[192.0.2.1]"
	cfg.SMTP.MessageIDDomain = "mailer.example.test"
	renderer := mailTestRenderer(t)
	require.NoError(t, renderer.CheckReceipts(cfg))
	cfg.SMTP.MessageIDDomain = "[192.0.2.1]"
	require.Error(t, renderer.CheckReceipts(cfg))
	cfg.Enabled = false
	require.NoError(t, renderer.CheckReceipts(cfg))
}

func TestSubmissionReceiptKeepsOneMailRevisionDuringReload(t *testing.T) {
	t.Parallel()
	at := model.NowUTC()
	user := &model.User{Username: "candidate", Email: "candidate@example.edu", DisplayName: "Candidate"}
	user.PrepareCreate(model.NewUserID(), at.Add(-time.Hour))
	renderer, err := mailTestRenderer(t).WithPresentation("old-support@example.edu", "UTC")
	require.NoError(t, err)
	old := PreparationSettings{
		Enabled: true, Renderer: renderer, Sealer: mailTestSealer(t),
		From: Address{Address: "old@example.edu", MessageIDDomain: "old-mail.example.edu"},
	}
	current := old
	sender := &mailSenderFake{enabled: true, from: old.From}
	// Disable sending and clear the key between rendering and encryption.
	// The next message must see this revision, the in-progress message keeps
	// the presentation, sender, Message-ID domain and key it started with.
	renderer.rendered = func(RenderRequest) {
		sender.enabled = false
		sender.from = Address{Address: "new@example.edu", MessageIDDomain: "new-mail.example.edu"}
		current = PreparationSettings{From: sender.from}
	}
	composer, err := NewComposer(ComposerDependencies{
		Sender: sender, Renderer: mailTestRenderer(t),
		Sealer:  secretseal.Live(func() *secretseal.Sealer { return current.Sealer }),
		Current: func() PreparationSettings { return current },
	})
	require.NoError(t, err)
	prepare := func() *model.MailDelivery {
		id := model.NewSubmissionID()
		result, prepareErr := composer.PrepareSubmissionReceiptMail(SubmissionReceiptPreparation{
			Recipient: user, OccurrenceID: model.MailOccurrenceID(id.String()), TemplateKey: model.MailTemplateExamSubmissionAutomaticallySealed,
			Details: SubmissionReceiptDetails{ExamTitle: "Algorithms", SittingID: model.NewExamSittingID(), SubmissionID: id,
				ReceiptCode: model.NewSubmissionReceiptCode(), SealedAt: at}, ActionAt: at,
		})
		require.NoError(t, prepareErr)
		return result.Delivery
	}
	first := prepare()
	require.Equal(t, model.MailDeliveryQueued, first.State)
	opened, err := OpenDelivery(old.Sealer, first)
	require.NoError(t, err)
	require.Equal(t, old.From.Address, opened.From.Address)
	require.Contains(t, opened.MessageID, "@old-mail.example.edu>")
	require.Contains(t, opened.Text, "old-support@example.edu")
	next := prepare()
	require.Equal(t, model.MailDeliverySuppressed, next.State)
	require.Equal(t, model.MailDeliveryDisabledCode, next.PublicFailureCode)
	require.Empty(t, next.EncryptedPayload)
}
