// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "time"

const (
	// RetentionNoticeDeliveryPending means the notice awaits mail preparation.
	RetentionNoticeDeliveryPending = "pending"
	// RetentionNoticeDeliveryQueued means mail is queued for delivery or retry.
	RetentionNoticeDeliveryQueued = string(MailDeliveryQueued)
	// RetentionNoticeDeliverySending means mail delivery is in progress.
	RetentionNoticeDeliverySending = string(MailDeliverySending)
	// RetentionNoticeDeliveryAccepted means the mail transport accepted the notice.
	RetentionNoticeDeliveryAccepted = string(MailDeliveryAccepted)
	// RetentionNoticeDeliveryFailed means preparation or delivery failed.
	RetentionNoticeDeliveryFailed = string(MailDeliveryFailed)
	// RetentionNoticeDeliverySuppressed means delivery was skipped.
	RetentionNoticeDeliverySuppressed = string(MailDeliverySuppressed)
	// RetentionNoticeDeliveryCanceled means the notice's mail delivery was canceled.
	RetentionNoticeDeliveryCanceled = string(MailDeliveryCanceled)
)

// RetentionNotice is what one recipient is told about a scheduled category.
// Delivery status is separate from retention state and never means the notice
// was read. Besides IDs it carries only the revision's title and the sitting's
// scheduled times, which retention never removes, so every recipient sees them
// even after losing access to the exam. It holds no candidate or answer
// content.
type RetentionNotice struct {
	RetirementID      RetentionRetirementID
	RecipientUserID   UserID
	Scope             RetentionHoldScope
	ExamTitle         string
	SittingStartAt    time.Time
	SittingEndAt      time.Time
	Category          RetentionCategory
	State             RetentionRetirementState
	CreatedAt         time.Time
	RetireAfter       time.Time
	CanceledAt        OptionalTime
	DeliveryState     string
	DeliveryErrorCode string
}
