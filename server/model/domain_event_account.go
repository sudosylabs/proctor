// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "slices"

// Account facts the account's owner should hear about because someone, or
// some other device, acted on the account.
const (
	// DomainEventTopicDesktopRegistrationCreated is recorded when a Desktop
	// is registered to an account.
	DomainEventTopicDesktopRegistrationCreated DomainEventTopic = "desktop_registration.created"
	// DomainEventTopicSessionsEnded is recorded when an administrator ends a
	// user's sessions, or the user ends them from another session. See
	// SessionsEndedEvents.
	DomainEventTopicSessionsEnded DomainEventTopic = "session.ended"
	// DomainEventTopicRoleBindingChanged is recorded when a binding is
	// created or ended.
	DomainEventTopicRoleBindingChanged DomainEventTopic = "role_binding.changed"
)

// DesktopRegistrationCreated names a new registration and its account.
type DesktopRegistrationCreated struct {
	RegistrationID DesktopRegistrationID `json:"desktop_registration_id"`
	UserID         UserID                `json:"user_id"`
}

func (d DesktopRegistrationCreated) valid() bool {
	return d.RegistrationID.IsValid() && d.UserID.IsValid()
}

// SessionsEndedPerEvent bounds the sessions one event names, so a large
// revocation stays under DomainEventMaximumDataBytes.
const SessionsEndedPerEvent = 100

// SessionsEnded names sessions one revocation ended.
type SessionsEnded struct {
	UserID          UserID      `json:"user_id"`
	SessionIDs      []SessionID `json:"session_ids"`
	ByAdministrator bool        `json:"by_administrator"`
}

func (d SessionsEnded) valid() bool {
	if !d.UserID.IsValid() || len(d.SessionIDs) == 0 || len(d.SessionIDs) > SessionsEndedPerEvent {
		return false
	}
	for _, id := range d.SessionIDs {
		if !id.IsValid() {
			return false
		}
	}
	return true
}

// SessionsEndedEvents returns what a revocation tells the account's owner:
// the sessions it ended other than the one that asked, in events of at most
// SessionsEndedPerEvent. Only an administrator's revocation and the owner's
// own from another session are told. Signing out, ending every session at
// once and the security revocations that send their own mail tell nothing.
func SessionsEndedEvents(userID UserID, reason SessionRevocationReason, actor SessionID, sessions []SessionID) []SessionsEnded {
	byAdministrator := false
	switch reason {
	case SessionRevocationAdministratorSession, SessionRevocationAdministratorAllSessions:
		byAdministrator = true
	case SessionRevocationUserSession, SessionRevocationUserOtherSessions:
	default:
		return nil
	}
	ended := make([]SessionID, 0, len(sessions))
	for _, id := range sessions {
		if id != actor {
			ended = append(ended, id)
		}
	}
	var events []SessionsEnded
	for chunk := range slices.Chunk(ended, SessionsEndedPerEvent) {
		events = append(events, SessionsEnded{UserID: userID, SessionIDs: chunk, ByAdministrator: byAdministrator})
	}
	return events
}

// RoleBindingChanged names a binding that was created or ended, and who did
// it. ActorUserID is empty when no person did.
type RoleBindingChanged struct {
	BindingID   RoleBindingID `json:"role_binding_id"`
	UserID      UserID        `json:"user_id"`
	RoleID      RoleID        `json:"role_id"`
	Ended       bool          `json:"ended"`
	ActorUserID UserID        `json:"actor_user_id,omitempty"`
}

func (d RoleBindingChanged) valid() bool {
	return d.BindingID.IsValid() && d.UserID.IsValid() && d.RoleID.IsValid() &&
		(d.ActorUserID.IsZero() || d.ActorUserID.IsValid())
}
