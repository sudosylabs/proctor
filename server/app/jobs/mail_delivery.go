// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

// MailDeliveryRelevance reports whether a delivery should still be sent;
// production passes mail.DeliveryIsRelevant.
type MailDeliveryRelevance func(context.Context, *model.MailDelivery) (bool, error)

// MailDeliveryChanges hears of each committed delivery state change, so
// mail viewers can refetch. It must not block.
type MailDeliveryChanges interface {
	MailDeliveryChanged(context.Context, model.MailDeliveryID)
}

type mailDeliveryHandler struct {
	changes    MailDeliveryChanges
	deliveries store.MailStore
	sender     mail.Sender
	sealer     *secretseal.Sealer
	recorder   mail.DeliveryRecorder
	health     *mail.Health
	relevance  MailDeliveryRelevance
	class      store.MailSendClass
	now        func() time.Time
}

func (h mailDeliveryHandler) Run(ctx context.Context, execution job.Execution) job.Outcome {
	command, err := model.DecodeMailDeliveryCommand(execution.Job.Command)
	if err != nil {
		return job.PermanentFailure("job.command.invalid", err)
	}
	if h.deliveries == nil || h.sender == nil || h.now == nil {
		return job.RetryableFailure("mail.delivery.unavailable", errors.New("mail delivery dependencies are unavailable"))
	}

	outcome := h.deliver(ctx, execution, command.DeliveryID)
	if outcome.Kind != job.OutcomeRetryableFailure || ctx.Err() != nil ||
		execution.Job.AttemptCount < execution.Job.MaximumAttempts {
		return outcome
	}
	// A dependency may fail before SMTP starts. On the final Job attempt,
	// settle the current delivery if it is still reachable and unfinished.
	delivery, err := h.deliveries.GetDelivery(ctx, command.DeliveryID)
	if err != nil {
		return outcome
	}
	switch delivery.State {
	case model.MailDeliveryQueued:
		return h.fail(ctx, delivery, model.MailDeliveryUnavailableCode, outcome.Err)
	case model.MailDeliverySending:
		return h.fail(ctx, delivery, model.MailTransportAcceptanceUncertainCode, outcome.Err)
	case model.MailDeliveryAccepted, model.MailDeliverySuppressed, model.MailDeliveryCanceled:
		return mailDeliverySucceeded(delivery)
	}
	return outcome
}

func (h mailDeliveryHandler) deliver(ctx context.Context, execution job.Execution, deliveryID model.MailDeliveryID) job.Outcome {
	delivery, err := h.deliveries.GetDelivery(ctx, deliveryID)
	if err != nil {
		return mailDeliveryDependencyOutcome(err)
	}

	switch delivery.State {
	case model.MailDeliveryAccepted:
		return mailDeliverySucceeded(delivery)
	case model.MailDeliverySuppressed, model.MailDeliveryCanceled:
		return mailDeliverySucceeded(delivery)
	case model.MailDeliveryFailed:
		return job.PermanentFailure(nonemptyMailCode(delivery.PublicFailureCode, "mail.delivery.failed"), errors.New("mail delivery is failed"))
	}

	if _, outcome, settled := h.fence(ctx, delivery); settled {
		return outcome
	}
	if h.sealer == nil {
		return job.RetryableFailure("mail.delivery.unavailable", errors.New("mail payload sealing is unavailable"))
	}
	if err = h.waitForPermit(ctx); err != nil {
		return job.RetryableFailure("mail.delivery.unavailable", err)
	}

	// Rate waiting may span a concurrent operator or maintenance transition,
	// so re-read and repeat the deadline and relevance checks right before
	// Start.
	delivery, err = h.deliveries.GetDelivery(ctx, deliveryID)
	if err != nil {
		return mailDeliveryDependencyOutcome(err)
	}

	if delivery.State == model.MailDeliveryAccepted ||
		delivery.State == model.MailDeliverySuppressed ||
		delivery.State == model.MailDeliveryCanceled {
		return mailDeliverySucceeded(delivery)
	}

	if delivery.State == model.MailDeliveryFailed {
		return job.PermanentFailure(nonemptyMailCode(delivery.PublicFailureCode, "mail.delivery.failed"), errors.New("mail delivery is failed"))
	}

	now, outcome, settled := h.fence(ctx, delivery)
	if settled {
		return outcome
	}

	if delivery.State == model.MailDeliverySending {
		// The earlier worker may have submitted the message and lost the
		// acceptance write. Only an explicit operator retry may resend it.
		return h.failAt(ctx, delivery, model.MailTransportAcceptanceUncertainCode, errors.New("earlier SMTP result is unknown"), now)
	}

	sending, err := h.deliveries.StartDelivery(ctx, &store.MailDeliveryStart{ID: delivery.ID, ExpectedRevision: delivery.Revision, At: now})
	if err != nil {
		return mailDeliveryDependencyOutcome(err)
	}
	if sending.State != delivery.State {
		h.changed(ctx, sending)
	}

	if sending.State == model.MailDeliverySuppressed ||
		sending.State == model.MailDeliveryCanceled ||
		sending.State == model.MailDeliveryAccepted {
		return mailDeliverySucceeded(sending)
	}

	return h.send(ctx, execution, sending)
}

// fence expires or suppresses a delivery that must not be sent now. settled
// reports whether outcome ends the run, and now is the instant the checks
// used.
func (h mailDeliveryHandler) fence(ctx context.Context, delivery *model.MailDelivery) (now time.Time, outcome job.Outcome, settled bool) {
	now = model.TimeUTC(h.now())
	if !now.Before(delivery.Deadline) {
		return now, h.expire(ctx, delivery, now), true
	}
	if !h.sender.Enabled() {
		return now, h.suppress(ctx, delivery, model.MailDeliveryDisabledCode, now), true
	}
	relevant, relevanceErr := h.isRelevant(ctx, delivery)
	if relevanceErr != nil {
		return now, job.RetryableFailure("mail.delivery.unavailable", relevanceErr), true
	}
	if !relevant {
		return now, h.suppress(ctx, delivery, model.MailDeliveryObsoleteCode, now), true
	}
	return now, job.Outcome{}, false
}

func (h mailDeliveryHandler) send(ctx context.Context, execution job.Execution, sending *model.MailDelivery) job.Outcome {
	h.recordAttempt(ctx, sending)
	message, err := mail.OpenDelivery(h.sealer, sending)
	if err != nil {
		code := model.MailPayloadUnavailableCode
		if errors.Is(err, mail.ErrInvalidMessage) {
			code = model.MailMessageInvalidCode
		}
		settle, cancel := afterSend(ctx)
		defer cancel()
		return h.fail(settle, sending, code, err)
	}

	classification, err := h.sender.Send(ctx, message)
	settle, cancel := afterSend(ctx)
	defer cancel()
	if err != nil {
		return h.transportFailed(settle, execution, sending, classification, err)
	}

	accepted, err := h.recordAcceptance(settle, sending)
	if err != nil {
		return mailDeliveryDependencyOutcome(err)
	}
	if h.health != nil {
		h.health.Set(mail.HealthHealthy)
	}

	h.record(ctx, accepted, accepted.State, "mail.accepted", accepted.UpdatedAt)
	return mailDeliverySucceeded(accepted)
}

// afterSend is the context for writing what became of a delivery that is
// Sending. It is not cancelled with the run when the node is stopping. A delivery
// left Sending is failed as uncertain by the next attempt, since only it
// knows nothing of whether the relay took the message; a failure that
// certainly reached no relay must be recorded as such.
func afterSend(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
}

func (h mailDeliveryHandler) recordAcceptance(ctx context.Context, sending *model.MailDelivery) (*model.MailDelivery, error) {
	completion := &store.MailDeliveryCompletion{DeliveryID: sending.ID, ExpectedRevision: sending.Revision,
		Kind: store.MailDeliveryCompletionAccepted, At: model.TimeUTC(h.now())}
	var lastErr error
	for range 3 {
		accepted, err := h.deliveries.CompleteDelivery(ctx, completion)
		if err == nil {
			return accepted, nil
		}
		lastErr = err
		if store.IsConflict(err) {
			current, readErr := h.deliveries.GetDelivery(ctx, sending.ID)
			if readErr == nil && current.State == model.MailDeliveryAccepted {
				return current, nil
			}
			break
		}
		if ctx.Err() != nil || store.IsNotFound(err) {
			break
		}
	}
	return nil, lastErr
}

func (h mailDeliveryHandler) transportFailed(
	ctx context.Context,
	execution job.Execution,
	sending *model.MailDelivery,
	classification mail.TransportOutcome,
	err error,
) job.Outcome {
	completedAt := model.TimeUTC(h.now())
	if !completedAt.Before(sending.Deadline) {
		return h.expire(ctx, sending, completedAt)
	}

	code := mailTransportFailureCode(classification)
	if h.health != nil && classification != mail.TransportPermanent {
		h.health.Set(mail.HealthSMTPOutage)
	}

	// The delivery and its job count attempts separately. On the job's last
	// attempt a requeued delivery would be left queued with no job, so it
	// fails now and stays available to an operator retry.
	lastJobAttempt := execution.Job.AttemptCount >= execution.Job.MaximumAttempts
	if classification == mail.TransportPermanent || sending.AttemptCount >= model.MailMaximumAttempts || lastJobAttempt {
		return h.failAt(ctx, sending, code, err, completedAt)
	}

	if _, transitionErr := h.deliveries.CompleteDelivery(ctx, &store.MailDeliveryCompletion{
		DeliveryID:        sending.ID,
		ExpectedRevision:  sending.Revision,
		Kind:              store.MailDeliveryCompletionRetry,
		PublicFailureCode: code,
		At:                completedAt,
	}); transitionErr != nil {
		return mailDeliveryDependencyOutcome(transitionErr)
	}

	h.record(ctx, sending, model.MailDeliveryQueued, code, completedAt)
	return job.RetryableFailure(code, err)
}

func (h mailDeliveryHandler) isRelevant(ctx context.Context, delivery *model.MailDelivery) (bool, error) {
	if h.relevance == nil {
		return false, errors.New("mail delivery relevance policy is unavailable")
	}
	return h.relevance(ctx, delivery)
}

func (h mailDeliveryHandler) waitForPermit(ctx context.Context) error {
	class := h.class
	if class == "" {
		class = store.MailSendOrdinary
	}
	for {
		permit, err := h.deliveries.AcquireSendPermit(ctx, class)
		if err != nil {
			return err
		}
		if permit == nil {
			return errors.New("mail send limiter returned no decision")
		}
		if permit.Allowed {
			return nil
		}
		if permit.RetryAfter <= 0 || permit.RetryAfter > time.Second {
			return errors.New("mail send limiter returned an invalid delay")
		}
		timer := time.NewTimer(permit.RetryAfter)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (h mailDeliveryHandler) fail(ctx context.Context, delivery *model.MailDelivery, code string, cause error) job.Outcome {
	at := model.TimeUTC(h.now())
	if !at.Before(delivery.Deadline) {
		return h.expire(ctx, delivery, at)
	}
	return h.failAt(ctx, delivery, code, cause, at)
}

func (h mailDeliveryHandler) failAt(ctx context.Context, delivery *model.MailDelivery, code string, cause error, at time.Time) job.Outcome {
	failed, transitionErr := h.deliveries.CompleteDelivery(ctx, &store.MailDeliveryCompletion{
		DeliveryID:        delivery.ID,
		ExpectedRevision:  delivery.Revision,
		Kind:              store.MailDeliveryCompletionFailed,
		PublicFailureCode: code,
		At:                at,
	})
	if transitionErr != nil {
		return mailDeliveryDependencyOutcome(transitionErr)
	}

	h.record(ctx, failed, failed.State, code, at)
	return job.PermanentFailure(code, cause)
}

func (h mailDeliveryHandler) expire(ctx context.Context, delivery *model.MailDelivery, at time.Time) job.Outcome {
	expired, err := h.deliveries.CompleteDelivery(ctx, &store.MailDeliveryCompletion{
		DeliveryID:       delivery.ID,
		ExpectedRevision: delivery.Revision,
		Kind:             store.MailDeliveryCompletionExpired,
		At:               at,
	})
	if err != nil {
		return mailDeliveryDependencyOutcome(err)
	}

	h.record(ctx, expired, expired.State, model.MailDeliveryExpiredCode, at)
	return mailDeliverySucceeded(expired)
}

func (h mailDeliveryHandler) suppress(ctx context.Context, delivery *model.MailDelivery, code string, at time.Time) job.Outcome {
	suppressed, err := h.deliveries.CompleteDelivery(ctx, &store.MailDeliveryCompletion{
		DeliveryID:        delivery.ID,
		ExpectedRevision:  delivery.Revision,
		Kind:              store.MailDeliveryCompletionSuppress,
		PublicFailureCode: code,
		At:                at,
	})
	if err != nil {
		return mailDeliveryDependencyOutcome(err)
	}

	h.record(ctx, suppressed, suppressed.State, code, at)
	return mailDeliverySucceeded(suppressed)
}

// changed announces a committed state change of delivery.
func (h mailDeliveryHandler) changed(ctx context.Context, delivery *model.MailDelivery) {
	if h.changes != nil && delivery != nil {
		h.changes.MailDeliveryChanged(ctx, delivery.ID)
	}
}

// record follows every committed completion: it announces the change, then
// records the metric.
func (h mailDeliveryHandler) record(
	ctx context.Context,
	delivery *model.MailDelivery,
	state model.MailDeliveryState,
	code string,
	at time.Time,
) {
	h.changed(ctx, delivery)
	if h.recorder == nil || delivery == nil {
		return
	}

	latency := model.TimeUTC(at).Sub(delivery.CreatedAt)
	if latency < 0 {
		latency = 0
	}

	h.recorder.RecordMailDelivery(ctx, mail.DeliveryMetric{
		TemplateKey:       delivery.TemplateKey,
		State:             state,
		OutcomeCode:       code,
		ProcessingLatency: latency,
	})
}

func (h mailDeliveryHandler) recordAttempt(ctx context.Context, delivery *model.MailDelivery) {
	if h.recorder == nil || delivery == nil {
		return
	}
	h.recorder.RecordMailAttempt(ctx, mail.AttemptMetric{TemplateKey: delivery.TemplateKey, State: delivery.State})
}

func mailTransportFailureCode(outcome mail.TransportOutcome) string {
	switch outcome {
	case mail.TransportPermanent:
		return model.MailTransportPermanentCode
	case mail.TransportAcceptanceUncertain:
		return model.MailTransportAcceptanceUncertainCode
	case mail.TransportTemporary:
		return model.MailTransportTemporaryCode
	default:
		return model.MailTransportUnknownCode
	}
}

func mailDeliveryDependencyOutcome(err error) job.Outcome {
	if store.IsNotFound(err) {
		return job.PermanentFailure("mail.delivery.not_found", err)
	}
	if store.IsConflict(err) {
		return job.RetryableFailure("mail.delivery.conflict", err)
	}
	return job.RetryableFailure("mail.delivery.unavailable", err)
}

func nonemptyMailCode(code, fallback string) string {
	if code != "" {
		return code
	}
	return fallback
}

func mailDeliverySucceeded(delivery *model.MailDelivery) job.Outcome {
	if delivery == nil || !delivery.ID.IsValid() {
		return job.Outcome{Kind: job.OutcomeSucceeded, Err: errors.New("mail delivery result is invalid")}
	}
	document, err := json.Marshal(struct {
		DeliveryID model.MailDeliveryID    `json:"delivery_id"`
		State      model.MailDeliveryState `json:"state"`
		MessageID  string                  `json:"message_id"`
	}{delivery.ID, delivery.State, delivery.MessageID})
	return job.Outcome{Kind: job.OutcomeSucceeded, Result: document, Err: err}
}

func mailDeliveryDescriptor(handler mailDeliveryHandler) job.Descriptor {
	handler.class = store.MailSendOrdinary
	return newMailDeliveryDescriptor(model.JobTypeMailDeliver, 8, handler)
}

func mailCredentialDeliveryDescriptor(handler mailDeliveryHandler) job.Descriptor {
	handler.class = store.MailSendCredential
	return newMailDeliveryDescriptor(model.JobTypeMailDeliverCredential, 4, handler)
}

func newMailDeliveryDescriptor(jobType model.JobType, concurrency int, handler job.Handler) job.Descriptor {
	descriptor := job.NewDescriptor(jobType, handler)
	descriptor.PublicErrorCodes = []string{
		"mail.delivery.conflict",
		"mail.delivery.failed",
		"mail.delivery.not_found",
		"mail.delivery.unavailable",
		model.MailMessageInvalidCode,
		model.MailPayloadUnavailableCode,
		model.MailTransportAcceptanceUncertainCode,
		model.MailTransportPermanentCode,
		model.MailTransportTemporaryCode,
		model.MailTransportUnknownCode,
	}
	descriptor.Timeout = time.Minute
	descriptor.Concurrency = concurrency
	descriptor.BaseRetryDelay = 30 * time.Second
	descriptor.MaximumRetryDelay = 30 * time.Minute
	descriptor.SuccessRetention = 90 * 24 * time.Hour
	descriptor.FailureRetention = 180 * 24 * time.Hour
	return descriptor
}

// MailDeliveryDependencies are shared by the ordinary and credential
// delivery pools.
type MailDeliveryDependencies struct {
	// Changes is optional; without it no change is announced.
	Changes    MailDeliveryChanges
	Deliveries store.MailStore
	Sender     mail.Sender
	Sealer     *secretseal.Sealer
	Recorder   mail.DeliveryRecorder
	Health     *mail.Health
	Relevance  MailDeliveryRelevance
	Now        func() time.Time
}

func (d MailDeliveryDependencies) handler() mailDeliveryHandler {
	return mailDeliveryHandler{
		changes:    d.Changes,
		deliveries: d.Deliveries,
		sender:     d.Sender,
		sealer:     d.Sealer,
		recorder:   d.Recorder,
		health:     d.Health,
		relevance:  d.Relevance,
		now:        d.Now,
	}
}

// NewMailDelivery registers delivery of one frozen message through the
// ordinary pool.
func NewMailDelivery(deps MailDeliveryDependencies) job.Registration {
	return job.Registration{Descriptor: mailDeliveryDescriptor(deps.handler())}
}

// NewMailCredentialDelivery registers delivery of one frozen credential
// message through its own pool.
func NewMailCredentialDelivery(deps MailDeliveryDependencies) job.Registration {
	return job.Registration{Descriptor: mailCredentialDeliveryDescriptor(deps.handler())}
}
