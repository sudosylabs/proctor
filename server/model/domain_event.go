// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"bytes"
	"encoding/json"
	"time"
)

// DomainEventMaximumDataBytes bounds one event's Data. Events carry IDs only,
// so the bound is small.
const DomainEventMaximumDataBytes = 4 << 10

// DomainEventDispatchMaximumAttempts is the claim budget of one dispatch job.
const DomainEventDispatchMaximumAttempts = 8

// DomainEventTopic names a kind of domain event, from a closed set.
type DomainEventTopic string

// The seal operations write exam.attempt.submitted themselves. Schema
// triggers write the others on the state change they describe, so every path
// that makes the change, including the session revocation fence in SQL,
// writes its event in the same transaction.
const (
	// DomainEventTopicExamAttemptSubmitted is recorded when a seal commits a
	// new submission: the candidate submitted, a manager ended the attempt, or
	// the sitting closed.
	DomainEventTopicExamAttemptSubmitted DomainEventTopic = "exam.attempt.submitted"
	// DomainEventTopicExamAttemptParticipationStarted is recorded when a
	// participation generation becomes active at admission, including after a
	// re-allow.
	DomainEventTopicExamAttemptParticipationStarted DomainEventTopic = "exam.attempt.participation.started"
	// DomainEventTopicExamAttemptParticipationEnded is recorded on every path
	// that ends a participation generation. It freezes the attempt's execution
	// environment, or ends it with the seal.
	DomainEventTopicExamAttemptParticipationEnded DomainEventTopic = "exam.attempt.participation.ended"
	// DomainEventTopicExamSittingPaused is recorded when a sitting pauses.
	DomainEventTopicExamSittingPaused DomainEventTopic = "exam.sitting.paused"
	// DomainEventTopicExamSittingResumed is recorded when a paused sitting
	// opens again.
	DomainEventTopicExamSittingResumed DomainEventTopic = "exam.sitting.resumed"
	// DomainEventTopicExamSittingClosing is recorded when a sitting starts
	// closing, before its unfinished attempts are sealed.
	DomainEventTopicExamSittingClosing DomainEventTopic = "exam.sitting.closing"
	// DomainEventTopicExamSittingClosed is recorded when a sitting has
	// closed, after its attempts are sealed.
	DomainEventTopicExamSittingClosed DomainEventTopic = "exam.sitting.closed"
	// DomainEventTopicExamAttemptAttentionChanged is recorded when an attempt
	// starts or stops waiting on a manager: a help request is raised or
	// answered, the attempt is suspended, or an integrity flag is raised.
	DomainEventTopicExamAttemptAttentionChanged DomainEventTopic = "exam.attempt.attention.changed"
	// DomainEventTopicExamSittingContentCorrected is recorded with a live correction.
	DomainEventTopicExamSittingContentCorrected DomainEventTopic = "exam.sitting.content_corrected"
	// DomainEventTopicClassMembershipChanged is recorded with changes to Class enrollment.
	DomainEventTopicClassMembershipChanged DomainEventTopic = "class.membership.changed"
)

// A topic declares its payload once. Both standalone stores and subscribers
// validate against the same declaration.
var domainEventTopics = map[DomainEventTopic]func(json.RawMessage) bool{
	DomainEventTopicExamAttemptSubmitted:            validateEventData[examAttemptSubmittedData],
	DomainEventTopicExamAttemptParticipationStarted: validateEventData[AttemptParticipationEventData],
	DomainEventTopicExamAttemptParticipationEnded:   validateEventData[examAttemptParticipationEndedData],
	DomainEventTopicExamSittingPaused:               validateEventData[examSittingData],
	DomainEventTopicExamSittingResumed:              validateEventData[examSittingData],
	DomainEventTopicExamSittingClosing:              validateEventData[examSittingData],
	DomainEventTopicExamSittingContentCorrected:     validateEventData[examSittingData],
	DomainEventTopicExamSittingClosed:               validateEventData[examSittingData],
	DomainEventTopicExamAttemptAttentionChanged:     validateEventData[AttemptAttentionChanged],
	DomainEventTopicJobFailed:                       validateEventData[JobFailed],
	DomainEventTopicOnboardingImportFinished:        validateEventData[OnboardingImportFinished],
	DomainEventTopicDesktopBuildsRevoked:            validateEventData[DesktopBuildsRevoked],
	DomainEventTopicMailDeliveryFailed:              validateEventData[MailDeliveryOutcome],
	DomainEventTopicMailDeliveryRecovered:           validateEventData[MailDeliveryOutcome],
	DomainEventTopicDesktopRegistrationCreated:      validateEventData[DesktopRegistrationCreated],
	DomainEventTopicSessionsEnded:                   validateEventData[SessionsEnded],
	DomainEventTopicRoleBindingChanged:              validateEventData[RoleBindingChanged],
	DomainEventTopicClassMembershipChanged:          validateEventData[ClassMembershipChanged],
}

// IsValid reports whether t has a registered payload validator.
func (t DomainEventTopic) IsValid() bool { return domainEventTopics[t] != nil }

func validateEventData[T interface{ valid() bool }](raw json.RawMessage) bool {
	var data T
	return decodeStrictDomainEventData(raw, &data) && data.valid()
}

// DomainEvent is one committed fact waiting in the outbox. Data is the topic's
// canonical JSON and holds IDs only, never a candidate's identity, answers,
// workspace content or integrity evidence.
type DomainEvent struct {
	ID         DomainEventID
	Topic      DomainEventTopic
	OccurredAt time.Time
	Data       json.RawMessage
}

type examAttemptSubmittedData struct {
	SubmissionID SubmissionID  `json:"submission_id"`
	AttemptID    ExamAttemptID `json:"attempt_id"`
	SittingID    ExamSittingID `json:"sitting_id"`
	ExamID       ExamID        `json:"exam_id"`
}

func (d examAttemptSubmittedData) valid() bool {
	return d.SubmissionID.IsValid() && d.AttemptID.IsValid() && d.SittingID.IsValid() && d.ExamID.IsValid()
}

// AttemptParticipationEventData identifies a generation and its admission
// revision, whose frozen plugin sections apply.
type AttemptParticipationEventData struct {
	AttemptID       ExamAttemptID          `json:"attempt_id"`
	ParticipationID AttemptParticipationID `json:"participation_id"`
	Generation      int64                  `json:"generation"`
	SittingID       ExamSittingID          `json:"sitting_id"`
	ExamID          ExamID                 `json:"exam_id"`
	ExamRevisionID  ExamRevisionID         `json:"exam_revision_id"`
}

// NewAttemptParticipationStartedEvent identifies a newly active generation.
func NewAttemptParticipationStartedEvent(id DomainEventID, at time.Time, data AttemptParticipationEventData) (*DomainEvent, error) {
	return newDomainEvent(id, DomainEventTopicExamAttemptParticipationStarted, at, data)
}

func (d AttemptParticipationEventData) valid() bool {
	return d.AttemptID.IsValid() && d.ParticipationID.IsValid() && d.Generation > 0 && securitySafeInt(d.Generation) &&
		d.SittingID.IsValid() && d.ExamID.IsValid() && d.ExamRevisionID.IsValid()
}

type examAttemptParticipationEndedData struct {
	AttemptParticipationEventData
	Reason AttemptParticipationEndReason `json:"reason"`
}

func (d examAttemptParticipationEndedData) valid() bool {
	return d.AttemptParticipationEventData.valid() && d.Reason.IsValid()
}

// NewAttemptParticipationEndedEvent records the end of one generation.
func NewAttemptParticipationEndedEvent(id DomainEventID, at time.Time, data AttemptParticipationEventData,
	reason AttemptParticipationEndReason,
) (*DomainEvent, error) {
	return newDomainEvent(id, DomainEventTopicExamAttemptParticipationEnded, at, examAttemptParticipationEndedData{data, reason})
}

type examSittingData struct {
	SittingID ExamSittingID `json:"sitting_id"`
	ExamID    ExamID        `json:"exam_id"`
}

func (d examSittingData) valid() bool { return d.SittingID.IsValid() && d.ExamID.IsValid() }

// ExamAttemptSubmittedEvent identifies the sealed submission an
// exam.attempt.submitted event announces.
type ExamAttemptSubmittedEvent struct {
	ID           DomainEventID
	OccurredAt   time.Time
	SubmissionID SubmissionID
	AttemptID    ExamAttemptID
	SittingID    ExamSittingID
	ExamID       ExamID
}

// NewExamAttemptSubmittedEvent builds the exam.attempt.submitted event for a
// newly sealed submission.
func NewExamAttemptSubmittedEvent(spec ExamAttemptSubmittedEvent) (*DomainEvent, error) {
	data := examAttemptSubmittedData{SubmissionID: spec.SubmissionID, AttemptID: spec.AttemptID,
		SittingID: spec.SittingID, ExamID: spec.ExamID}
	return newDomainEvent(spec.ID, DomainEventTopicExamAttemptSubmitted, spec.OccurredAt, data)
}

// AttemptAttentionChange says what changed about an attempt's call on a
// manager.
type AttemptAttentionChange string

const (
	AttemptAttentionHelpRequested AttemptAttentionChange = "help_requested"
	AttemptAttentionHelpAnswered  AttemptAttentionChange = "help_answered"
	AttemptAttentionSuspended     AttemptAttentionChange = "suspended"
	AttemptAttentionFlagged       AttemptAttentionChange = "flagged"
)

// Raises reports whether the change adds to what managers are waiting on.
func (c AttemptAttentionChange) Raises() bool { return c != AttemptAttentionHelpAnswered }

// AttemptAttentionChanged names the attempt whose call on a manager changed.
type AttemptAttentionChanged struct {
	AttemptID ExamAttemptID          `json:"attempt_id"`
	SittingID ExamSittingID          `json:"sitting_id"`
	ExamID    ExamID                 `json:"exam_id"`
	Change    AttemptAttentionChange `json:"change"`
}

func (d AttemptAttentionChanged) valid() bool {
	switch d.Change {
	case AttemptAttentionHelpRequested, AttemptAttentionHelpAnswered, AttemptAttentionSuspended, AttemptAttentionFlagged:
		return d.AttemptID.IsValid() && d.SittingID.IsValid() && d.ExamID.IsValid()
	}
	return false
}

// NewAttemptAttentionChangedEvent records a change in an attempt's call on a
// manager.
func NewAttemptAttentionChangedEvent(id DomainEventID, at time.Time, data AttemptAttentionChanged) (*DomainEvent, error) {
	return newDomainEvent(id, DomainEventTopicExamAttemptAttentionChanged, at, data)
}

// AttemptAttentionChanged decodes an attention change.
func (e *DomainEvent) AttemptAttentionChanged() (AttemptAttentionChanged, error) {
	var data AttemptAttentionChanged
	if err := e.Validate(); err != nil {
		return data, err
	}
	if e.Topic != DomainEventTopicExamAttemptAttentionChanged || !decodeStrictDomainEventData(e.Data, &data) || !data.valid() {
		return data, invalidModelError("DomainEvent.AttemptAttentionChanged", "domain_event", "data", "not an attention change", "")
	}
	return data, nil
}

// NewExamSittingEvent builds a sitting lifecycle or content-correction fact.
func NewExamSittingEvent(id DomainEventID, topic DomainEventTopic, at time.Time, sittingID ExamSittingID, examID ExamID) (*DomainEvent, error) {
	return newDomainEvent(id, topic, at, examSittingData{SittingID: sittingID, ExamID: examID})
}

func newDomainEvent(id DomainEventID, topic DomainEventTopic, at time.Time, data any) (*DomainEvent, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, invalidModelError("newDomainEvent", "domain_event", "data", "cannot encode event data", "")
	}
	event := &DomainEvent{ID: id, Topic: topic, OccurredAt: TimeUTC(at), Data: encoded}
	if err = event.Validate(); err != nil {
		return nil, err
	}
	return event, nil
}

// Validate checks the event and its topic's Data, decoded strictly so an
// unknown or missing member fails.
func (e *DomainEvent) Validate() error {
	if e == nil || !e.ID.IsValid() || e.OccurredAt.IsZero() {
		return invalidModelError("DomainEvent.Validate", "domain_event", "", "invalid domain event", "")
	}
	if !e.Topic.IsValid() {
		return invalidModelError("DomainEvent.Validate", "domain_event", "topic", "is unknown", "")
	}
	if len(e.Data) == 0 || len(e.Data) > DomainEventMaximumDataBytes {
		return invalidModelError("DomainEvent.Validate", "domain_event", "data", "invalid domain event data size", "")
	}
	if !domainEventTopics[e.Topic](e.Data) {
		return invalidModelError("DomainEvent.Validate", "domain_event", "data", "invalid "+string(e.Topic)+" data", "")
	}
	return nil
}

func decodeStrictDomainEventData(raw json.RawMessage, target any) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return false
	}
	return decoder.Decode(&struct{}{}) != nil
}

// ExamLifecycleTarget is the typed scope of an exam lifecycle fact. Sitting
// facts omit AttemptID; attempt facts include both IDs.
type ExamLifecycleTarget struct {
	ExamID       ExamID        `json:"exam_id"`
	SubmissionID SubmissionID  `json:"submission_id,omitempty"`
	AttemptID    ExamAttemptID `json:"attempt_id,omitempty"`
	SittingID    ExamSittingID `json:"sitting_id"`
}

// ExamLifecycleTarget validates and reads the shared scope of an exam lifecycle fact.
func (e *DomainEvent) ExamLifecycleTarget() (ExamLifecycleTarget, error) {
	if err := e.Validate(); err != nil {
		return ExamLifecycleTarget{}, err
	}
	var target ExamLifecycleTarget
	if err := json.Unmarshal(e.Data, &target); err != nil || !target.SittingID.IsValid() {
		return ExamLifecycleTarget{}, invalidModelError("DomainEvent.ExamLifecycleTarget", "domain_event", "data", "missing exam lifecycle scope", "")
	}
	return target, nil
}

// DomainEventDispatchCommand is the payload of a domain-event dispatch job.
type DomainEventDispatchCommand struct {
	EventID DomainEventID `json:"event_id"`
}

// EncodeDomainEventDispatchCommand returns the job payload for one event.
func EncodeDomainEventDispatchCommand(command DomainEventDispatchCommand) (json.RawMessage, error) {
	if !command.EventID.IsValid() {
		return nil, invalidModelError("EncodeDomainEventDispatchCommand", "domain_event_job", "", "invalid domain event dispatch command", "")
	}
	return json.Marshal(command)
}

// DecodeDomainEventDispatchCommand decodes a dispatch job payload, rejecting
// unknown fields.
func DecodeDomainEventDispatchCommand(raw json.RawMessage) (DomainEventDispatchCommand, error) {
	var command DomainEventDispatchCommand
	if len(raw) == 0 || DecodeStrictJobDocument(raw, &command) != nil || !command.EventID.IsValid() {
		return DomainEventDispatchCommand{}, invalidModelError(
			"DecodeDomainEventDispatchCommand", "domain_event_job", "", "invalid domain event dispatch command", "")
	}
	return command, nil
}

// NewDomainEventDispatchJob builds the queued job that delivers event, deduped
// on the event ID and runnable from the event's instant.
func NewDomainEventDispatchJob(id JobID, event *DomainEvent) (*Job, error) {
	if event == nil {
		return nil, invalidModelError("NewDomainEventDispatchJob", "domain_event_job", "", "missing domain event", "")
	}
	command, err := EncodeDomainEventDispatchCommand(DomainEventDispatchCommand{EventID: event.ID})
	if err != nil {
		return nil, err
	}
	return NewJob(id, JobTypeDomainEventDispatch, command, event.ID.String(), event.OccurredAt, event.OccurredAt,
		DomainEventDispatchMaximumAttempts)
}

// DomainEventDispatchMaximumSubscriptions bounds the subscriptions one
// dispatch checkpoint records.
const DomainEventDispatchMaximumSubscriptions = 64

// DomainEventDispatchCheckpoint holds the keys of the plugin subscriptions that
// already accepted the event, so a retry offers it only to the others.
type DomainEventDispatchCheckpoint struct {
	Delivered []string `json:"delivered"`
}

// EncodeDomainEventDispatchCheckpoint returns the checkpoint document.
func EncodeDomainEventDispatchCheckpoint(checkpoint DomainEventDispatchCheckpoint) (json.RawMessage, error) {
	if !checkpoint.valid() {
		return nil, invalidModelError("EncodeDomainEventDispatchCheckpoint", "domain_event_job", "", "invalid domain event dispatch checkpoint", "")
	}
	if checkpoint.Delivered == nil {
		checkpoint.Delivered = []string{}
	}
	return json.Marshal(checkpoint)
}

// DecodeDomainEventDispatchCheckpoint decodes a dispatch checkpoint strictly;
// an absent checkpoint is an empty one.
func DecodeDomainEventDispatchCheckpoint(raw json.RawMessage) (DomainEventDispatchCheckpoint, error) {
	var checkpoint DomainEventDispatchCheckpoint
	if len(raw) == 0 {
		return checkpoint, nil
	}
	if DecodeStrictJobDocument(raw, &checkpoint) != nil || !checkpoint.valid() {
		return DomainEventDispatchCheckpoint{}, invalidModelError(
			"DecodeDomainEventDispatchCheckpoint", "domain_event_job", "", "invalid domain event dispatch checkpoint", "")
	}
	return checkpoint, nil
}

func (c DomainEventDispatchCheckpoint) valid() bool {
	if len(c.Delivered) > DomainEventDispatchMaximumSubscriptions {
		return false
	}
	seen := make(map[string]struct{}, len(c.Delivered))
	for _, key := range c.Delivered {
		if key == "" || len(key) > 192 {
			return false
		}
		if _, repeated := seen[key]; repeated {
			return false
		}
		seen[key] = struct{}{}
	}
	return true
}
