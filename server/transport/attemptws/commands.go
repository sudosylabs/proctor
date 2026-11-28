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

// Package attemptws adapts candidate participation commands to the realtime socket.
package attemptws

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/websocket"
)

type commandSet struct {
	attempts *attempt.Service
}

// Commands declares the candidate operations available on the realtime socket.
func Commands(attempts *attempt.Service) []websocket.Command {
	cmd := commandSet{attempts: attempts}
	return []websocket.Command{
		{Name: examAttemptConnectAction, MaxBytes: websocket.MaxMessageBytes, Handle: cmd.connect},
		{Name: examAttemptSecurityUpdateAction, MaxBytes: websocket.MaxMessageBytes, Handle: cmd.updateSecurity},
		{Name: examAttemptRenewAction, MaxBytes: websocket.MaxMessageBytes, Handle: cmd.renew},
		{Name: examAttemptFocusLossAction, MaxBytes: websocket.MaxMessageBytes, Handle: cmd.focusLoss},
		{Name: examAttemptBrowserStartAction, MaxBytes: websocket.MaxMessageBytes, Handle: cmd.startBrowserActivity},
		{
			Name: examAttemptBrowserAppendAction, MaxBytes: websocket.MaxMessageBytes,
			Execution: websocket.Serial(func(c *websocket.Conn) websocket.Reply {
				// No intake occurred, so this refusal has no recovery snapshot.
				return deliveryError(c, "exam.delivery.append_rate_limited", nil)
			}),
			Handle: cmd.appendBrowserActivity,
		},
	}
}

type legacyErrorFields struct {
	Delivery                     *model.DeliveryRecovery               `json:"delivery,omitempty"`
	BrowserSourceStatus          *model.BrowserSourceStatus            `json:"browser_source_status,omitempty"`
	CandidateRuntimeCapabilities *candidateRuntimeCapabilitiesResponse `json:"candidate_runtime_capabilities,omitempty"`
	*model.DeliveryMetadataCapacity
}

func (cmd commandSet) connect(ctx context.Context, c *websocket.Conn, request websocket.Request) websocket.Reply {
	decoded, err := decodeExamAttemptConnectRequest(request.Data)
	if err != nil {
		return errorReply(c, "websocket.request.invalid", websocketErrorAttemptConnectRequestInvalid)
	}

	sittingID, _ := model.ParseExamSittingID(decoded.ExamSittingID)
	canonicalRequest, marshalErr := json.Marshal(decoded)
	if marshalErr != nil {
		return errorReply(c, "websocket.request.invalid", websocketErrorAttemptConnectRequestInvalid)
	}

	requestHash := sha256.Sum256(canonicalRequest)
	if binding := attemptBinding(c); binding != nil && (binding.sittingID != sittingID || binding.requestHash != requestHash) {
		return errorReply(c, "exam.attempt.already_connected", websocketErrorAttemptAlreadyConnected)
	}

	attempts := cmd.attempts
	if attempts == nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptConnectionFailed)
	}

	result, err := attempts.ConnectExamAttempt(ctx, c.Invocation(strconv.FormatInt(request.Sequence, 10)), attempt.ConnectCommand{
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
			return websocket.Reply{Error: &websocket.Error{
				Fields:  legacyErrorFields{DeliveryMetadataCapacity: &value},
				Code:    string(code),
				Message: localized(c, presentation),
			}}
		}
		return errorReply(c, code, presentation)
	}

	if result.Connection.State != model.AttemptConnectionOpen ||
		result.Attempt.SittingID != sittingID ||
		result.Connection.AttemptID != result.Attempt.ID ||
		result.Connection.ParticipationID != result.Participation.ID {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptConnectionFailed)
	}

	binding := cmd.newBinding(c, examAttemptBindingData{
		access:          result.Access,
		attemptID:       result.Attempt.ID,
		sittingID:       sittingID,
		classID:         result.ClassID,
		connectionID:    result.Connection.ID,
		participationID: result.Participation.ID,
		generation:      result.Participation.Generation,
		requestHash:     requestHash,
	})
	if !c.Bind(binding.connectionID.String(), binding) {
		current := attemptBinding(c)
		if current == nil || current.examAttemptBindingData != binding.examAttemptBindingData {
			return errorReply(c, "exam.attempt.already_connected", websocketErrorAttemptAlreadyConnected)
		}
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
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptConnectionFailed)
	}

	return websocket.Reply{Data: encoded}
}

func (cmd commandSet) startBrowserActivity(ctx context.Context, c *websocket.Conn, request websocket.Request) websocket.Reply {
	decoded, err := decodeExamAttemptBrowserStartRequest(request.Data)
	if err != nil {
		return errorReply(c, "websocket.request.invalid", websocketErrorBrowserActivityInvalid)
	}

	binding := attemptBinding(c)
	if binding == nil || decoded.Generation != binding.generation || decoded.ParticipationID != binding.participationID.String() {
		return errorReply(c, "exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}
	attempts := cmd.attempts
	if attempts == nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	result, err := attempts.StartExamAttemptBrowserActivity(ctx, c.Invocation(strconv.FormatInt(request.Sequence, 10)), attempt.StartBrowserActivityCommand{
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
			return websocket.Reply{Error: &websocket.Error{
				Code:    string(code),
				Message: localized(c, websocketErrorBrowserActivityFailed),
				Fields: legacyErrorFields{
					BrowserSourceStatus: &refusal.Status, CandidateRuntimeCapabilities: &caps, DeliveryMetadataCapacity: refusal.Capacity,
				},
			}}
		}

		return errorReply(c, code, websocketErrorBrowserActivityFailed)
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	return websocket.Reply{Data: encoded}
}

func (cmd commandSet) appendBrowserActivity(ctx context.Context, c *websocket.Conn, request websocket.Request) websocket.Reply {
	decoded, events, err := decodeExamAttemptBrowserAppendRequest(request.Data)
	if err != nil {
		return errorReply(c, "websocket.request.invalid", websocketErrorBrowserActivityInvalid)
	}

	binding := attemptBinding(c)
	if binding == nil || decoded.Generation != binding.generation || decoded.ParticipationID != binding.participationID.String() {
		return errorReply(c, "exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}
	attempts := cmd.attempts
	if attempts == nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	result, err := attempts.AppendExamAttemptBrowserActivity(ctx, c.Invocation(strconv.FormatInt(request.Sequence, 10)), attempt.AppendBrowserActivityCommand{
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
		return deliveryError(c, code, err)
	}

	encoded, err := json.Marshal(browserActivityAcknowledgementWire(result))
	if err != nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorBrowserActivityFailed)
	}

	return websocket.Reply{Data: encoded}
}

func (cmd commandSet) renew(ctx context.Context, c *websocket.Conn, request websocket.Request) websocket.Reply {
	decoded, err := decodeExamAttemptRenewRequest(request.Data)
	if err != nil {
		return errorReply(c, "websocket.request.invalid", websocketErrorAttemptRenewalRequestInvalid)
	}

	binding := attemptBinding(c)
	if binding == nil || decoded.Generation != binding.generation {
		return errorReply(c, "exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}
	attempts := cmd.attempts
	if attempts == nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	result, err := attempts.RenewExamAttemptParticipation(ctx, c.Invocation(strconv.FormatInt(request.Sequence, 10)), attempt.RenewParticipationCommand{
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
		return errorReply(c, code, presentation)
	}

	if result.AttemptID != binding.attemptID ||
		result.ParticipationID != binding.participationID ||
		result.Generation != binding.generation ||
		result.AcceptedSequence != decoded.Sequence ||
		result.DatabaseTime.IsZero() ||
		result.LeaseExpiresAt.IsZero() {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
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
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	return websocket.Reply{Data: encoded}
}

func (cmd commandSet) focusLoss(ctx context.Context, c *websocket.Conn, request websocket.Request) websocket.Reply {
	decoded, err := decodeExamAttemptFocusLossRequest(request.Data)
	if err != nil {
		return errorReply(c, "websocket.request.invalid", websocketErrorFocusLossSignalInvalid)
	}

	binding := attemptBinding(c)
	if binding == nil || decoded.Generation != binding.generation {
		return errorReply(c, "exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}
	attempts := cmd.attempts
	if attempts == nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorFocusLossFailed)
	}

	result, err := attempts.EvaluateExamAttemptFocusLoss(
		ctx,
		c.Invocation(strconv.FormatInt(request.Sequence, 10)),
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
		return errorReply(c, code, presentation)
	}

	if result.AttemptID != binding.attemptID ||
		result.ParticipationID != binding.participationID ||
		result.Generation != binding.generation ||
		result.AcceptedSequence != decoded.Sequence ||
		result.ReceivedAt.IsZero() ||
		(result.SuspensionCreated && !result.ConnectionClosed) {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorFocusLossFailed)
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
		return errorReply(c, "exam.attempt.unavailable", websocketErrorFocusLossFailed)
	}

	if result.ConnectionClosed || result.SuspensionCreated {
		c.Unbind(binding.Key(), binding.connectionID.String())
	}

	return websocket.Reply{Data: encoded}
}

func (cmd commandSet) updateSecurity(ctx context.Context, c *websocket.Conn, request websocket.Request) websocket.Reply {
	decoded, err := decodeExamAttemptSecurityUpdateRequest(request.Data)
	if err != nil {
		return errorReply(c, "websocket.request.invalid", websocketErrorAttemptRenewalRequestInvalid)
	}

	binding := attemptBinding(c)
	if binding == nil || decoded.Generation != binding.generation {
		return errorReply(c, "exam.attempt.connection_closed", websocketErrorAttemptConnectionInactive)
	}
	attempts := cmd.attempts
	if attempts == nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	result, err := attempts.UpdateExamSecurity(ctx, c.Invocation(strconv.FormatInt(request.Sequence, 10)), attempt.UpdateExamSecurityCommand{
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
		return errorReply(c, code, presentation)
	}

	if result.Validate() != nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	encoded, err := json.Marshal(securityControlFrom(result))
	if err != nil {
		return errorReply(c, "exam.attempt.unavailable", websocketErrorAttemptRenewalFailed)
	}

	return websocket.Reply{Data: encoded}
}

// Live and historical delivery share the same bounded recovery projection.
func deliveryError(c *websocket.Conn, code apperror.Code, err error) websocket.Reply {
	value := &websocket.Error{
		Code:    string(code),
		Message: localized(c, websocketErrorBrowserActivityFailed),
	}
	var recovery interface {
		DeliveryRecovery() *model.DeliveryRecovery
	}
	if attempt.SupportsDeliveryRecovery(string(code)) && errors.As(err, &recovery) {
		if state := recovery.DeliveryRecovery(); state != nil && state.Validate() == nil {
			value.Fields = legacyErrorFields{Delivery: state}
		}
	}

	if code == "exam.delivery.pending_capacity" ||
		code == "exam.delivery.append_rate_limited" ||
		code == "exam.delivery.summary_rate_limited" {
		value.RetryAfterSeconds = 1
	}

	return websocket.Reply{Error: value}
}
