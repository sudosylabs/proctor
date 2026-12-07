// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "time"

// Administration facts that someone should hear about. Each names the people
// it concerns by ID only.
const (
	// DomainEventTopicJobFailed is recorded when a job someone started fails
	// for good.
	DomainEventTopicJobFailed DomainEventTopic = "job.failed"
	// DomainEventTopicOnboardingImportFinished is recorded when an import
	// fails or finishes with rows it could not import.
	DomainEventTopicOnboardingImportFinished DomainEventTopic = "onboarding_import.finished"
	// DomainEventTopicDesktopBuildsRevoked is recorded when a policy revision
	// revokes builds that were allowed before it.
	DomainEventTopicDesktopBuildsRevoked DomainEventTopic = "desktop_compatibility.revoked"
	// DomainEventTopicMailDeliveryFailed is recorded when a delivery fails
	// for good.
	DomainEventTopicMailDeliveryFailed DomainEventTopic = "mail.delivery.failed"
	// DomainEventTopicMailDeliveryRecovered is recorded when a delivery is
	// accepted while failing mail is still being reported.
	DomainEventTopicMailDeliveryRecovered DomainEventTopic = "mail.delivery.recovered"
)

// JobFailed names a failed job and who started it.
type JobFailed struct {
	JobID   JobID   `json:"job_id"`
	JobType JobType `json:"job_type"`
	UserID  UserID  `json:"user_id"`
}

func (d JobFailed) valid() bool { return d.JobID.IsValid() && d.JobType != "" && d.UserID.IsValid() }

// OnboardingImportFinished names an import that failed or finished with
// failed rows, and whose it is.
type OnboardingImportFinished struct {
	ImportID   OnboardingImportID    `json:"import_id"`
	UserID     UserID                `json:"user_id"`
	State      OnboardingImportState `json:"state"`
	FailedRows int                   `json:"failed_rows"`
}

func (d OnboardingImportFinished) valid() bool {
	return d.ImportID.IsValid() && d.UserID.IsValid() && d.FailedRows >= 0 &&
		(d.State == OnboardingImportFailed || d.State == OnboardingImportCompletedWithErrors)
}

// DesktopBuildsRevoked names the policy revision that revoked builds.
type DesktopBuildsRevoked struct {
	Revision    int64  `json:"revision"`
	ActorUserID UserID `json:"actor_user_id"`
	Revoked     int    `json:"revoked"`
}

func (d DesktopBuildsRevoked) valid() bool {
	return d.Revision > 0 && securitySafeInt(d.Revision) && d.ActorUserID.IsValid() && d.Revoked > 0
}

// MailDeliveryOutcome names the delivery whose outcome is reported.
type MailDeliveryOutcome struct {
	DeliveryID MailDeliveryID `json:"mail_delivery_id"`
}

func (d MailDeliveryOutcome) valid() bool { return d.DeliveryID.IsValid() }

// NewDomainEvent builds an event for a topic whose payload is decoded with
// DecodeDomainEventData; data must be the topic's payload type.
func NewDomainEvent(topic DomainEventTopic, at time.Time, data any) (*DomainEvent, error) {
	return newDomainEvent(NewDomainEventID(), topic, at, data)
}

// DecodeDomainEventData validates the event and decodes its payload into
// target, which must be the topic's payload type.
func DecodeDomainEventData[T interface{ valid() bool }](e *DomainEvent, topic DomainEventTopic) (T, error) {
	var data T
	if err := e.Validate(); err != nil {
		return data, err
	}
	if e.Topic != topic || !decodeStrictDomainEventData(e.Data, &data) || !data.valid() {
		return data, invalidModelError("DecodeDomainEventData", "domain_event", "data", "unexpected payload for "+string(topic), "")
	}
	return data, nil
}
