// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost revision
// 10b780cb097b2ec94ab0f9df7ebcbd5b7850f13f, particularly
// server/channels/app/platform/cluster_handlers.go. See doc.go and the server
// NOTICE for provenance and licensing details.

package realtime

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
)

const (
	clusterEventSessionRevoked           = "authentication.session_revoked"
	clusterEventAuthorizationInvalidated = "authorization.invalidated"
	securityOperationSessionRevocation   = "session revocation"
	securityOperationAuthorization       = "authorization invalidation"
)

// maximumRevokedSessionIDs bounds the session IDs one cluster revocation
// message names. A revocation naming more is sent without session IDs, which
// closes every connection of the user: a superset of the revoked sessions.
const maximumRevokedSessionIDs = 1024

// sessionRevocationMessage closes the named sessions' connections, or every
// connection of the user when it names none.
type sessionRevocationMessage struct {
	UserID     string   `json:"user_id"`
	SessionIDs []string `json:"session_ids"`
}

type authorizationInvalidationMessage struct {
	UserID string `json:"user_id,omitempty"`
}

// SessionsRevoked closes the revoked sessions' local connections and clears
// their debounced activity before best-effort peer propagation. No session IDs
// closes every connection of the user. Invalid input is rejected without
// effects.
func (s *Delivery) SessionsRevoked(
	ctx context.Context,
	userID model.UserID,
	sessionIDs []model.SessionID,
	_ ...model.SessionFencedAttempt,
) {
	message := sessionRevocationMessage{UserID: userID.String(), SessionIDs: sessionIDStrings(sessionIDs)}
	if err := validateSessionRevocationIdentifiers(message); err != nil {
		s.reportSecurityFailure(ctx, "refusing invalid session revocation propagation", "invalid security propagation")
		return
	}
	if len(message.SessionIDs) > maximumRevokedSessionIDs {
		message.SessionIDs = nil
	}
	s.closeRevokedConnections(message)
	s.invalidateSessionActivity(ctx, sessionIDs)
	s.broadcastSecurityInvalidation(
		ctx,
		securityOperationSessionRevocation,
		clusterEventSessionRevoked,
		message,
	)
}

// InvalidateAuthorization closes the affected local connections before
// best-effort peer propagation. An empty user ID targets every connection.
func (s *Delivery) InvalidateAuthorization(ctx context.Context, userID model.UserID) {
	if userID != "" && !userID.IsValid() {
		s.reportSecurityFailure(ctx, "refusing invalid authorization invalidation", "invalid security propagation")
		return
	}
	s.applyAuthorizationInvalidation(userID.String())
	s.broadcastSecurityInvalidation(
		ctx,
		securityOperationAuthorization,
		clusterEventAuthorizationInvalidated,
		authorizationInvalidationMessage{UserID: userID.String()},
	)
}

func (s *Delivery) closeRevokedConnections(revocation sessionRevocationMessage) {
	s.mu.RLock()
	sink := s.sink
	s.mu.RUnlock()
	if sink == nil {
		return
	}
	if len(revocation.SessionIDs) == 0 {
		sink.CloseUser(revocation.UserID, ConnectionCloseSessionRevoked)
	}
	for _, sessionID := range revocation.SessionIDs {
		sink.CloseSession(sessionID, ConnectionCloseSessionRevoked)
	}
}

func (s *Delivery) invalidateSessionActivity(ctx context.Context, sessionIDs []model.SessionID) {
	s.mu.RLock()
	invalidator := s.deps.AuthenticationInvalidator
	s.mu.RUnlock()
	if invalidator != nil {
		invalidator.InvalidateSessionActivity(ctx, sessionIDs)
	}
}

func (s *Delivery) applyAuthorizationInvalidation(userID string) {
	s.mu.RLock()
	sink := s.sink
	s.mu.RUnlock()
	if sink == nil {
		return
	}
	if userID == "" {
		sink.CloseAll(ConnectionCloseAuthorizationChanged)
		return
	}
	sink.CloseUser(userID, ConnectionCloseAuthorizationChanged)
}

func (s *Delivery) broadcastSecurityInvalidation(
	ctx context.Context,
	operation string,
	event string,
	value any,
) {
	message := operation + " broadcast failed"
	payload, err := json.Marshal(value)
	if err != nil {
		s.reportSecurityFailure(ctx, message, "security propagation encoding failed")
		return
	}
	s.mu.RLock()
	fanout := s.fanout
	s.mu.RUnlock()
	if fanout == nil {
		s.reportSecurityFailure(ctx, message, "realtime cluster fan-out is not attached")
		return
	}
	outgoing := &cluster.Message{Event: cluster.Event(event), Data: payload, Priority: event == clusterEventSessionRevoked}
	if err := fanout.Broadcast(ctx, outgoing); err != nil {
		s.reportSecurityFailure(ctx, message, "realtime cluster fan-out failed")
	}
}

func (s *Delivery) reportSecurityFailure(ctx context.Context, message, category string) {
	s.mu.RLock()
	diagnostics := s.deps.Diagnostics
	s.mu.RUnlock()
	if diagnostics != nil {
		diagnostics.ErrorContext(ctx, message, logging.Err(errors.New(category)))
	}
}

func (s *Delivery) handlePeerSessionRevocation(ctx context.Context, data []byte) error {
	var revocation sessionRevocationMessage
	if err := decodePayload(data, &revocation); err != nil {
		return err
	}
	if err := validateSessionRevocation(revocation); err != nil {
		return err
	}
	s.closeRevokedConnections(revocation)
	s.invalidateSessionActivity(ctx, sessionIDsFrom(revocation.SessionIDs))
	return nil
}

func (s *Delivery) handlePeerAuthorizationInvalidation(_ context.Context, data []byte) error {
	var invalidation authorizationInvalidationMessage
	if err := decodePayload(data, &invalidation); err != nil {
		return err
	}
	if invalidation.UserID != "" && !model.UserID(invalidation.UserID).IsValid() {
		return errors.New("cluster authorization invalidation user ID is invalid")
	}
	s.applyAuthorizationInvalidation(invalidation.UserID)
	return nil
}

// validateSessionRevocation checks a peer message, which never names more
// than maximumRevokedSessionIDs sessions.
func validateSessionRevocation(message sessionRevocationMessage) error {
	if len(message.SessionIDs) > maximumRevokedSessionIDs {
		return errors.New("session revocation exceeds bounded entries")
	}
	return validateSessionRevocationIdentifiers(message)
}

func validateSessionRevocationIdentifiers(message sessionRevocationMessage) error {
	if !model.UserID(message.UserID).IsValid() {
		return errors.New("session revocation user ID is invalid")
	}
	for _, sessionID := range message.SessionIDs {
		if !model.SessionID(sessionID).IsValid() {
			return errors.New("session revocation session ID is invalid")
		}
	}
	return nil
}

func sessionIDsFrom(spelled []string) []model.SessionID {
	if len(spelled) == 0 {
		return nil
	}
	ids := make([]model.SessionID, len(spelled))
	for index, id := range spelled {
		ids[index] = model.SessionID(id)
	}
	return ids
}

func sessionIDStrings(ids []model.SessionID) []string {
	if len(ids) == 0 {
		return nil
	}
	spelled := make([]string, len(ids))
	for index, id := range ids {
		spelled[index] = id.String()
	}
	return spelled
}
