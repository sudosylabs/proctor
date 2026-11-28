// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// This file contains substantially modified code adapted from Mattermost's
// public WebSocket connection and router flow. See server/NOTICE for exact
// provenance.

package websocket

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (c *Conn) readPump(ctx context.Context) {
	workerCtx, cancelWorker := context.WithCancel(ctx)
	queue := make(chan Request, 1)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		for {
			select {
			case <-workerCtx.Done():
				return
			case request := <-queue:
				if workerCtx.Err() != nil {
					return
				}
				c.runCommand(workerCtx, c.commands[request.Action], request)
			}
		}
	}()
	defer func() {
		cancelWorker()
		<-workerDone
	}()
	c.socket.SetReadLimit(MaxMessageBytes)
	_ = c.socket.SetReadDeadline(time.Now().Add(pongWait))
	c.socket.SetPongHandler(func(string) error {
		return c.socket.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		if ctx.Err() != nil {
			return
		}

		var request Request
		if err := c.socket.ReadJSON(&request); err != nil {
			if c.recorder != nil {
				c.recorder.ObserveWebSocketMessage("inbound", "request", streamResult(err), 0)
			}
			return
		}

		if ctx.Err() != nil {
			return
		}

		// Every frame spends from the connection budget before validation or
		// dispatch, so no action can drive unbounded application work.
		if !c.inbound.allow(time.Now()) {
			if c.recorder != nil {
				c.recorder.ObserveWebSocketMessage("inbound", c.commands.metricAction(request.Action), "rate_limited", len(request.Data))
			}

			if c.inbound.exhausted() {
				c.close(CloseRateLimited, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["rate_limited"]), false)
				return
			}

			c.enqueueError(request.Sequence, "websocket.rate_limited", websocketErrorRateLimited)
			continue
		}

		if err := request.Validate(); err != nil {
			if c.recorder != nil {
				c.recorder.ObserveWebSocketMessage("inbound", c.commands.metricAction(request.Action), "invalid", len(request.Data))
			}

			c.enqueueError(request.Sequence, "websocket.request.invalid", websocketErrorRequestInvalid)
			continue
		}

		if c.recorder != nil {
			c.recorder.ObserveWebSocketMessage("inbound", c.commands.metricAction(request.Action), "accepted", len(request.Data))
		}

		if command, exists := c.commands[request.Action]; exists && command.Execution.serial {
			select {
			case queue <- request:
			default:
				c.enqueueReply(request.Sequence, command.Execution.busy(c))
			}
			continue
		}

		c.handleRequest(ctx, &request)
	}
}

func (c *Conn) sessionPump(ctx context.Context) {
	ticker := time.NewTicker(sessionCheck)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			c.closeTransport()
			return
		case <-ticker.C:
			checkCtx, cancel := context.WithTimeout(ctx, sessionCheck)
			if appErr := c.admission.ValidateWebSocketPrincipal(checkCtx, c.principal); appErr != nil {
				cancel()
				c.close(CloseSessionRevoked, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["session_revoked"]), false)
				return
			}
			authorized := c.subscriptionsStillAuthorized(checkCtx)
			cancel()
			if !authorized {
				c.close(CloseAuthorizationChanged, localizedCloseReason(c.localizer, c.locale, websocketCloseMessages["authorization_changed"]), false)
				return
			}
		}
	}
}

func (c *Conn) subscriptionsStillAuthorized(ctx context.Context) bool {
	c.mu.Lock()
	subs := cloneSubscriptions(c.subscriptions)
	binding := c.attempt
	if binding != nil {
		delete(subs, c.examAttemptSubscriptionLocked().Key())
	}
	c.mu.Unlock()

	if binding != nil {
		current, err := c.attempts.RecheckCandidateConnection(ctx, binding.access)
		if err != nil || current.ParticipationID != binding.participationID ||
			current.Generation != binding.generation || current.SittingID != binding.sittingID {
			return false
		}
	}
	return subscriptionsAuthorized(ctx, c.admission, invocation.New(c.principal, c.metadata), subs)
}

func subscriptionsAuthorized(ctx context.Context, admission *app.RealtimeAdmission, inv invocation.Invocation, subs map[string]Subscription) bool {
	ctx, cancel := context.WithTimeout(ctx, sessionCheck)
	defer cancel()
	for _, sub := range subs {
		// Participation belongs to a live Attempt Connection. A new socket
		// must bind through exam_attempt.connect before receiving its events.
		if sub.Action == model.ActionExamSittingParticipate {
			return false
		}
		if err := admission.AuthorizeWebSocketSubscription(ctx, inv, sub.Action, sub.Resource.model()); err != nil {
			return false
		}
	}
	return true
}

func (c *Conn) handleRequest(ctx context.Context, request *Request) {
	if handler, exists := builtinCommands[request.Action]; exists {
		handler(c, ctx, request)
		return
	}
	if command, exists := c.commands[request.Action]; exists {
		c.runCommand(ctx, command, *request)
		return
	}
	c.enqueueError(request.Sequence, "websocket.action.unknown", websocketErrorActionUnknown)
}

func (c *Conn) handlePing(_ context.Context, request *Request) {
	c.enqueueResponse(request.Sequence, json.RawMessage(`{"pong":true}`))
}

func (c *Conn) handleSubscribe(ctx context.Context, request *Request) {
	var subscription Subscription
	if err := json.Unmarshal(request.Data, &subscription); err != nil ||
		!subscription.IsValid() {
		c.enqueueError(request.Sequence, "websocket.subscription.invalid", websocketErrorSubscriptionInvalid)
		return
	}

	metadata := c.metadata
	metadata.RequestID = fmt.Sprintf("%s:%d", c.id, request.Sequence)
	if err := c.admission.AuthorizeWebSocketSubscription(
		ctx,
		invocation.New(c.principal, metadata),
		subscription.Action,
		subscription.Resource.model(),
	); err != nil {
		code, presentation := subscriptionFailure(err)
		c.enqueueError(request.Sequence, code, presentation)
		return
	}

	c.mu.Lock()
	_, existed := c.subscriptions[subscription.Key()]
	if !existed &&
		len(c.subscriptions) >= maximumSubscriptions {
		c.mu.Unlock()
		c.enqueueError(
			request.Sequence,
			"websocket.subscription.limit",
			websocketErrorSubscriptionLimit,
		)
		return
	}

	c.subscriptions[subscription.Key()] = subscription
	c.mu.Unlock()
	if !existed && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(1)
	}

	c.enqueueResponse(request.Sequence, nil)
}

func (c *Conn) handleUnsubscribe(_ context.Context, request *Request) {
	var subscription Subscription
	if err := json.Unmarshal(request.Data, &subscription); err != nil ||
		!subscription.IsValid() {
		c.enqueueError(request.Sequence, "websocket.subscription.invalid", websocketErrorSubscriptionInvalid)
		return
	}

	c.mu.Lock()
	_, existed := c.subscriptions[subscription.Key()]
	if c.attempt == nil || subscription != c.examAttemptSubscriptionLocked() {
		delete(c.subscriptions, subscription.Key())
	} else {
		existed = false
	}

	c.mu.Unlock()
	if existed && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(-1)
	}

	c.enqueueResponse(request.Sequence, nil)
}

func (c *Conn) handleExamAttemptConnect(ctx context.Context, request Request) Reply {
	decoded, err := decodeExamAttemptConnectRequest(request.Data)
	if err != nil {
		return c.errorReply("websocket.request.invalid", websocketErrorAttemptConnectRequestInvalid)
	}

	sittingID, _ := model.ParseExamSittingID(decoded.ExamSittingID)
	canonicalRequest, marshalErr := json.Marshal(decoded)
	if marshalErr != nil {
		return c.errorReply("websocket.request.invalid", websocketErrorAttemptConnectRequestInvalid)
	}

	requestHash := sha256.Sum256(canonicalRequest)
	c.mu.Lock()
	if c.attempt != nil && (c.attempt.sittingID != sittingID || c.attempt.requestHash != requestHash) {
		c.mu.Unlock()
		return c.errorReply("exam.attempt.already_connected", websocketErrorAttemptAlreadyConnected)
	}

	c.mu.Unlock()
	attempts := c.attempts
	if attempts == nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptConnectionFailed)
	}

	metadata := c.metadata
	metadata.RequestID = fmt.Sprintf("%s:%d", c.id, request.Sequence)
	result, err := attempts.ConnectExamAttempt(ctx, invocation.New(c.principal, metadata), attempt.ConnectCommand{
		Security:                         decoded.Security,
		SittingID:                        sittingID,
		ContinuityCredential:             decoded.ContinuityCredential,
		ConfigurationManifestFingerprint: decoded.ConfigurationManifestFingerprint,
		InitialConfiguration:             decoded.InitialConfiguration,
		IdempotencyKey:                   decoded.IdempotencyKey,
	})
	if err != nil {
		code, presentation := examAttemptConnectError(err)
		var capacity *model.DeliveryMetadataCapacity
		if code == "exam.delivery.metadata_capacity" && errors.As(err, &capacity) && capacity.Validate() == nil {
			value := *capacity
			return Reply{Error: &Error{
				DeliveryMetadataCapacity: &value,
				Code:                     string(code),
				Message:                  localizedText(c.localizer, c.locale, websocketErrorMessage(presentation)),
			}}
		}
		return c.errorReply(code, presentation)
	}

	if result.Connection.State != model.AttemptConnectionOpen ||
		result.Attempt.SittingID != sittingID ||
		result.Connection.AttemptID != result.Attempt.ID ||
		result.Connection.ParticipationID != result.Participation.ID {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptConnectionFailed)
	}

	binding := &examAttemptBinding{
		access:          result.Access,
		attemptID:       result.Attempt.ID,
		sittingID:       sittingID,
		classID:         result.ClassID,
		connectionID:    result.Connection.ID,
		participationID: result.Participation.ID,
		generation:      result.Participation.Generation,
		requestHash:     requestHash,
	}
	subscription := Subscription{Action: model.ActionExamSittingParticipate,
		Resource: Resource{Type: model.ResourceExamSitting, ID: sittingID.String()}}
	c.mu.Lock()
	if c.attempt != nil && *c.attempt != *binding {
		c.mu.Unlock()
		return c.errorReply("exam.attempt.already_connected", websocketErrorAttemptAlreadyConnected)
	}

	_, subscriptionExisted := c.subscriptions[subscription.Key()]
	c.attempt = binding
	c.subscriptions[subscription.Key()] = subscription
	c.mu.Unlock()
	if !subscriptionExisted && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(1)
	}

	encoded, err := json.Marshal(examAttemptConnectResponse{
		Security:                     result.Security,
		AttemptID:                    result.Attempt.ID.String(),
		WorkspaceID:                  result.Workspace.ID.String(),
		ParticipationID:              result.Participation.ID.String(),
		AttemptConnectionID:          result.Connection.ID.String(),
		Generation:                   result.Participation.Generation,
		RenewalIntervalSeconds:       int64(model.AttemptParticipationRenewalInterval / time.Second),
		StartedAt:                    model.FormatRFC3339(result.Participation.StartedAt),
		LeaseExpiresAt:               model.FormatRFC3339(result.Participation.LeaseExpiresAt),
		FirstAdmission:               result.FirstAdmission,
		Replayed:                     result.Replayed,
		CandidateRuntimeCapabilities: candidateRuntimeCapabilitiesWire(result.RuntimeCapabilities),
		BrowserPolicy:                candidateBrowserPolicyWire(result.BrowserPolicy),
		LiveCorrections:              candidateLiveCorrectionsWire(result.LiveCorrections),
	})
	if err != nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptConnectionFailed)
	}

	return Reply{Data: encoded}
}

func (c *Conn) handleExamAttemptBrowserStart(ctx context.Context, request Request) Reply {
	decoded, err := decodeExamAttemptBrowserStartRequest(request.Data)
	if err != nil {
		return c.errorReply("websocket.request.invalid", websocketErrorBrowserActivityInvalid)
	}

	c.mu.Lock()
	if c.attempt == nil || decoded.Generation != c.attempt.generation || decoded.ParticipationID != c.attempt.participationID.String() {
		c.mu.Unlock()
		return c.errorReply("exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}

	binding := *c.attempt
	c.mu.Unlock()
	attempts := c.attempts
	if attempts == nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	metadata := c.metadata
	metadata.RequestID = fmt.Sprintf("%s:%d", c.id, request.Sequence)
	result, err := attempts.StartExamAttemptBrowserActivity(ctx, invocation.New(c.principal, metadata), attempt.StartBrowserActivityCommand{
		CandidateAccess: attempt.CandidateAccess{
			AttemptID:            binding.attemptID,
			ConnectionID:         binding.connectionID,
			ContinuityCredential: decoded.ContinuityCredential,
		},
		ParticipationID:  binding.participationID,
		Generation:       binding.generation,
		SourceSessionID:  model.BrowserSourceSessionID(decoded.SourceSessionID),
		PolicyRevisionID: model.ExamRevisionID(decoded.PolicyRevisionID),
		PolicyDigest:     decoded.PolicyDigest,
		Transition:       decoded.Transition,
	})
	if err != nil {
		code := apperror.Classify(err, "exam.attempt.unavailable")
		var refusal *store.BrowserSourceRefusal
		if errors.As(err, &refusal) && refusal.Status.Validate() == nil && refusal.Capabilities != nil && refusal.Capabilities.Validate() == nil {
			caps := candidateRuntimeCapabilitiesWire(*refusal.Capabilities)
			return Reply{Error: &Error{
				Code:                         string(code),
				Message:                      localizedText(c.localizer, c.locale, websocketErrorMessage(websocketErrorBrowserActivityFailed)),
				BrowserSourceStatus:          &refusal.Status,
				CandidateRuntimeCapabilities: &caps,
				DeliveryMetadataCapacity:     refusal.Capacity,
			}}
		}

		return c.errorReply(code, websocketErrorBrowserActivityFailed)
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	return Reply{Data: encoded}
}

func (c *Conn) handleExamAttemptBrowserAppend(ctx context.Context, request Request) Reply {
	decoded, events, err := decodeExamAttemptBrowserAppendRequest(request.Data)
	if err != nil {
		return c.errorReply("websocket.request.invalid", websocketErrorBrowserActivityInvalid)
	}

	c.mu.Lock()
	if c.attempt == nil || decoded.Generation != c.attempt.generation || decoded.ParticipationID != c.attempt.participationID.String() {
		c.mu.Unlock()
		return c.errorReply("exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}

	binding := *c.attempt
	c.mu.Unlock()
	attempts := c.attempts
	if attempts == nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	metadata := c.metadata
	metadata.RequestID = fmt.Sprintf("%s:%d", c.id, request.Sequence)
	result, err := attempts.AppendExamAttemptBrowserActivity(ctx, invocation.New(c.principal, metadata), attempt.AppendBrowserActivityCommand{
		CandidateAccess: attempt.CandidateAccess{
			AttemptID:            binding.attemptID,
			ConnectionID:         binding.connectionID,
			ContinuityCredential: decoded.ContinuityCredential,
		},
		ParticipationID:  binding.participationID,
		Generation:       binding.generation,
		SourceSessionID:  model.BrowserSourceSessionID(decoded.SourceSessionID),
		PolicyRevisionID: model.ExamRevisionID(decoded.PolicyRevisionID),
		PolicyDigest:     decoded.PolicyDigest,
		Events:           events,
	})
	if err != nil {
		code := apperror.Classify(err, "exam.attempt.unavailable")
		return c.deliveryError(code, err)
	}

	encoded, err := json.Marshal(browserActivityAcknowledgementWire(result))
	if err != nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	return Reply{Data: encoded}
}

// subscriptionFailure maps a refused subscription to its protocol code and
// prose. An error without an application code is reported as a denial, so an
// unclassified failure never reads as a transient one.
func subscriptionFailure(err error) (apperror.Code, websocketErrorPresentation) {
	code := apperror.Classify(err, "authorization.denied")
	if code != "authorization.denied" {
		return code, websocketErrorSubscriptionFailed
	}
	return code, websocketErrorSubscriptionDenied
}

func streamResult(err error) string {
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, io.EOF):
		return "closed"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "error"
	}
}

func (c *Conn) handleExamAttemptRenew(ctx context.Context, request Request) Reply {
	decoded, err := decodeExamAttemptRenewRequest(request.Data)
	if err != nil {
		return c.errorReply("websocket.request.invalid", websocketErrorAttemptRenewalRequestInvalid)
	}

	c.mu.Lock()
	if c.attempt == nil || decoded.Generation != c.attempt.generation {
		c.mu.Unlock()
		return c.errorReply("exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}

	binding := *c.attempt
	c.mu.Unlock()
	attempts := c.attempts
	if attempts == nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	metadata := c.metadata
	metadata.RequestID = fmt.Sprintf("%s:%d", c.id, request.Sequence)
	result, err := attempts.RenewExamAttemptParticipation(ctx, invocation.New(
		c.principal,
		metadata,
	), attempt.RenewParticipationCommand{
		Security:             decoded.SecurityControl,
		AttemptID:            binding.attemptID,
		ParticipationID:      binding.participationID,
		ConnectionID:         binding.connectionID,
		Generation:           decoded.Generation,
		Sequence:             decoded.Sequence,
		ContinuityCredential: decoded.ContinuityCredential,
	})
	if err != nil {
		code, presentation := examAttemptRenewError(err)
		return c.errorReply(code, presentation)
	}

	if result.AttemptID != binding.attemptID ||
		result.ParticipationID != binding.participationID ||
		result.Generation != binding.generation ||
		result.AcceptedSequence != decoded.Sequence ||
		result.DatabaseTime.IsZero() ||
		result.LeaseExpiresAt.IsZero() {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	encoded, err := json.Marshal(examAttemptRenewResponse{
		SecurityControl:  securityControlFrom(result.Security),
		Generation:       result.Generation,
		AcceptedSequence: result.AcceptedSequence,
		DatabaseTime:     model.FormatRFC3339(result.DatabaseTime),
		LeaseExpiresAt:   model.FormatRFC3339(result.LeaseExpiresAt),
		Duplicate:        result.Duplicate,
	})
	if err != nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	return Reply{Data: encoded}
}

func (c *Conn) handleExamAttemptFocusLoss(ctx context.Context, request Request) Reply {
	decoded, err := decodeExamAttemptFocusLossRequest(request.Data)
	if err != nil {
		return c.errorReply("websocket.request.invalid", websocketErrorFocusLossSignalInvalid)
	}

	c.mu.Lock()
	if c.attempt == nil || decoded.Generation != c.attempt.generation {
		c.mu.Unlock()
		return c.errorReply("exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}

	binding := *c.attempt
	c.mu.Unlock()
	attempts := c.attempts
	if attempts == nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorFocusLossFailed)
	}

	metadata := c.metadata
	metadata.RequestID = fmt.Sprintf("%s:%d", c.id, request.Sequence)
	result, err := attempts.EvaluateExamAttemptFocusLoss(
		ctx,
		invocation.New(c.principal, metadata),
		attempt.FocusLossCommand{
			SchemaVersion:        decoded.SchemaVersion,
			AttemptID:            binding.attemptID,
			ParticipationID:      binding.participationID,
			ConnectionID:         binding.connectionID,
			Generation:           decoded.Generation,
			Sequence:             decoded.Sequence,
			DurationMilliseconds: decoded.DurationMilliseconds,
			Source:               model.FocusLossSource(decoded.Source),
			ContinuityCredential: decoded.ContinuityCredential,
		},
	)
	if err != nil {
		code, presentation := examAttemptFocusLossError(err)
		return c.errorReply(code, presentation)
	}

	if result.AttemptID != binding.attemptID ||
		result.ParticipationID != binding.participationID ||
		result.Generation != binding.generation ||
		result.AcceptedSequence != decoded.Sequence ||
		result.ReceivedAt.IsZero() ||
		(result.SuspensionCreated && !result.ConnectionClosed) {
		return c.errorReply("exam.attempt.unavailable", websocketErrorFocusLossFailed)
	}

	encoded, err := json.Marshal(examAttemptFocusLossResponse{
		Generation:          result.Generation,
		AcceptedSequence:    result.AcceptedSequence,
		ReceivedAt:          model.FormatRFC3339(result.ReceivedAt),
		Duplicate:           result.Duplicate,
		GapDetected:         result.GapDetected,
		PolicyDisabled:      result.PolicyDisabled,
		WarningCreated:      result.CandidateWarningCreated,
		SuspensionCreated:   result.SuspensionCreated,
		DiscrepancyRecorded: result.DiscrepancyRecorded,
	})
	if err != nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorFocusLossFailed)
	}

	if result.ConnectionClosed || result.SuspensionCreated {
		c.mu.Lock()
		removedSubscription := false
		if c.attempt != nil && *c.attempt == binding {
			key := c.examAttemptSubscriptionLocked().Key()
			_, removedSubscription = c.subscriptions[key]
			delete(c.subscriptions, key)
			c.attempt = nil
		}

		c.mu.Unlock()
		if removedSubscription && c.recorder != nil {
			c.recorder.AddWebSocketSubscriptions(-1)
		}
	}

	return Reply{Data: encoded}
}

func (c *Conn) examAttemptSubscriptionLocked() Subscription {
	if c.attempt == nil {
		return Subscription{}
	}
	return Subscription{Action: model.ActionExamSittingParticipate,
		Resource: Resource{Type: model.ResourceExamSitting, ID: c.attempt.sittingID.String()}}
}

func (c *Conn) unbindExamAttemptConnection(connectionID model.AttemptConnectionID) bool {
	c.mu.Lock()
	if c.attempt == nil || c.attempt.connectionID != connectionID {
		c.mu.Unlock()
		return false
	}
	key := c.examAttemptSubscriptionLocked().Key()
	_, removedSubscription := c.subscriptions[key]
	delete(c.subscriptions, key)
	c.attempt = nil
	c.mu.Unlock()
	if removedSubscription && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(-1)
	}
	return true
}

func (c *Conn) finalizeExamAttempt(ctx context.Context) {
	c.attemptClose.Do(func() {
		c.mu.Lock()
		binding := c.attempt
		removedSubscription := false
		if binding != nil {
			key := c.examAttemptSubscriptionLocked().Key()
			_, removedSubscription = c.subscriptions[key]
			delete(c.subscriptions, key)
			c.attempt = nil
		}

		c.mu.Unlock()
		if removedSubscription && c.recorder != nil {
			c.recorder.AddWebSocketSubscriptions(-1)
		}
		if binding == nil {
			return
		}

		attempts := c.attempts
		if attempts == nil {
			return
		}

		closeCtx, cancel := c.finalizationContext(ctx)
		defer cancel()
		metadata := c.metadata
		metadata.RequestID = c.id + ":attempt-close"
		_, err := attempts.CloseExamAttemptConnection(closeCtx, invocation.New(c.principal, metadata), attempt.CloseConnectionCommand{
			AttemptID:    binding.attemptID,
			SittingID:    binding.sittingID,
			ClassID:      binding.classID,
			ConnectionID: binding.connectionID,
			Reason:       model.AttemptConnectionCloseTransport,
		})
		if err != nil && c.logger != nil {
			c.logger.WarnContext(closeCtx, "Exam Attempt connection close failed", logging.Err(err))
		}
	})
}

func (c *Conn) hasSubscription(
	subscription Subscription,
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, exists := c.subscriptions[subscription.Key()]
	return exists
}

func (c *Conn) handleExamAttemptSecurityUpdate(ctx context.Context, request Request) Reply {
	decoded, err := decodeExamAttemptSecurityUpdateRequest(request.Data)
	if err != nil {
		return c.errorReply("websocket.request.invalid", websocketErrorAttemptRenewalRequestInvalid)
	}

	c.mu.Lock()
	if c.attempt == nil || decoded.Generation != c.attempt.generation {
		c.mu.Unlock()
		return c.errorReply("exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}

	binding := *c.attempt
	c.mu.Unlock()
	attempts := c.attempts
	if attempts == nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	metadata := c.metadata
	metadata.RequestID = fmt.Sprintf("%s:%d", c.id, request.Sequence)
	result, err := attempts.UpdateExamSecurity(ctx, invocation.New(
		c.principal,
		metadata,
	), attempt.UpdateExamSecurityCommand{
		Access: attempt.CandidateAccess{
			AttemptID:            binding.attemptID,
			ConnectionID:         binding.connectionID,
			ContinuityCredential: decoded.ContinuityCredential,
		},
		ParticipationID: binding.participationID,
		Generation:      binding.generation,
		Control:         decoded.SecurityControl,
	})
	if err != nil {
		code, presentation := examAttemptRenewError(err)
		return c.errorReply(code, presentation)
	}

	if result.Validate() != nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	encoded, err := json.Marshal(securityControlFrom(result))
	if err != nil {
		return c.errorReply("exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	return Reply{Data: encoded}
}

// Live and historical delivery share the same bounded recovery projection.
func (c *Conn) deliveryError(code apperror.Code, err error) Reply {
	value := &Error{
		Code:    string(code),
		Message: localizedText(c.localizer, c.locale, websocketErrorMessage(websocketErrorBrowserActivityFailed)),
	}
	var recovery interface {
		DeliveryRecovery() *model.DeliveryRecovery
	}
	if attempt.SupportsDeliveryRecovery(string(code)) && errors.As(err, &recovery) {
		if state := recovery.DeliveryRecovery(); state != nil && state.Validate() == nil {
			value.Delivery = state
		}
	}

	if code == "exam.delivery.pending_capacity" ||
		code == "exam.delivery.append_rate_limited" ||
		code == "exam.delivery.summary_rate_limited" {
		value.RetryAfterSeconds = 1
	}

	return Reply{Error: value}
}
