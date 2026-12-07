// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

// Account facts the account's owner should hear about because someone, or
// some other device, acted on the account.
const (
	// DomainEventTopicDesktopRegistrationCreated is recorded when a Desktop
	// is registered to an account.
	DomainEventTopicDesktopRegistrationCreated DomainEventTopic = "desktop_registration.created"
	// DomainEventTopicSessionsEnded is recorded when an administrator ends a
	// user's sessions, or the user ends them from another session. Signing
	// out records nothing.
	DomainEventTopicSessionsEnded DomainEventTopic = "session.ended"
	// DomainEventTopicRoleBindingChanged is recorded when someone other than
	// the bound user creates or ends a binding.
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

// SessionsEnded names the sessions one revocation ended.
type SessionsEnded struct {
	UserID          UserID      `json:"user_id"`
	SessionIDs      []SessionID `json:"session_ids"`
	ByAdministrator bool        `json:"by_administrator"`
}

func (d SessionsEnded) valid() bool {
	if !d.UserID.IsValid() || len(d.SessionIDs) == 0 {
		return false
	}
	for _, id := range d.SessionIDs {
		if !id.IsValid() {
			return false
		}
	}
	return true
}

// RoleBindingChanged names a binding someone else created or ended.
type RoleBindingChanged struct {
	BindingID RoleBindingID `json:"role_binding_id"`
	UserID    UserID        `json:"user_id"`
	RoleID    RoleID        `json:"role_id"`
	Ended     bool          `json:"ended"`
}

func (d RoleBindingChanged) valid() bool {
	return d.BindingID.IsValid() && d.UserID.IsValid() && d.RoleID.IsValid()
}
