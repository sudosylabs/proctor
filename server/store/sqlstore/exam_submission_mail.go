// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const examSubmissionReceiptMailLifetime = 72 * time.Hour

func validateExamSubmissionReceiptMail(
	prepared *store.PreparedMail,
	recipient *model.User,
	submissionID model.SubmissionID,
	at time.Time,
	key model.MailTemplateKey,
) (string, error) {
	when := model.TimeUTC(at)
	if prepared == nil ||
		prepared.Occurrence == nil ||
		prepared.Delivery == nil ||
		prepared.Job == nil ||
		recipient == nil ||
		recipient.Validate() != nil ||
		!submissionID.IsValid() ||
		prepared.Occurrence.ID != model.MailOccurrenceID(submissionID.String()) ||
		prepared.Occurrence.Kind != model.MailOccurrenceSubmissionReceipt ||
		prepared.Occurrence.TemplateKey != key ||
		prepared.Occurrence.ActorUserID != recipient.ID ||
		prepared.Delivery.TargetUserID != recipient.ID ||
		prepared.Delivery.TargetInvitationID.IsValid() ||
		prepared.Delivery.TemplateKey != key ||
		prepared.Job.Type != model.JobTypeMailDeliver ||
		!prepared.Occurrence.CreatedAt.Equal(when) ||
		prepared.Delivery.Deadline.Sub(prepared.Delivery.CreatedAt) != examSubmissionReceiptMailLifetime {
		return "", store.NewErrInvalidInput("exam_submission", "receipt_notice", nil)
	}

	ineligible := prepared.Delivery.State == model.MailDeliverySuppressed &&
		prepared.Delivery.PublicFailureCode == model.MailDeliveryRecipientIneligibleCode
	if recipient.IsActive() == ineligible {
		return "", store.NewErrConflict("exam_submission", "receipt_recipient_changed", nil)
	}
	if err := validateRecoveryMail(prepared.Occurrence, prepared.Delivery, prepared.Job); err != nil {
		return "", err
	}

	payloadKeyID, err := mailPayloadKeyID(prepared.Delivery.EncryptedPayload)
	if err != nil {
		return "", store.NewErrInvalidInput("mail_delivery", "encrypted_payload", err)
	}

	return payloadKeyID, nil
}

type submissionReceiptMail struct {
	store.PreparedMail
	payloadKeyID string
}

func (m *submissionReceiptMail) suppress() error {
	delivery, err := m.Delivery.Suppress(model.MailDeliveryDisabledCode, m.Delivery.CreatedAt)
	if err != nil {
		return err
	}
	// Suppression is the initial persisted state of this delivery.
	delivery.Revision = 1
	job, err := m.Job.RequestCancellation(delivery.CreatedAt)
	if err != nil {
		return err
	}
	if err = validateRecoveryMail(m.Occurrence, delivery, job); err != nil {
		return err
	}
	m.Delivery, m.Job, m.payloadKeyID = delivery, job, ""
	return nil
}

func (m *submissionReceiptMail) insert(ctx context.Context, tx *sqlxTxWrapper) error {
	return insertRecoveryMail(ctx, tx, m.Occurrence, m.Delivery, m.Job, m.payloadKeyID)
}
