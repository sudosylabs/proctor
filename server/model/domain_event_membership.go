// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "time"

// ClassMembershipChanged carries one user's affected classes. A transfer
// records the destination and source in one fact.
type ClassMembershipChanged struct {
	UserID   UserID    `json:"user_id"`
	ClassIDs []ClassID `json:"class_ids"`
}

// NewClassMembershipChangedEvent builds a fact for a committed enrollment change.
func NewClassMembershipChangedEvent(id DomainEventID, at time.Time, change ClassMembershipChanged) (*DomainEvent, error) {
	return newDomainEvent(id, DomainEventTopicClassMembershipChanged, at, change)
}

func (c ClassMembershipChanged) valid() bool {
	if !c.UserID.IsValid() || len(c.ClassIDs) < 1 || len(c.ClassIDs) > 2 {
		return false
	}
	return c.ClassIDs[0].IsValid() &&
		(len(c.ClassIDs) == 1 || c.ClassIDs[1].IsValid() && c.ClassIDs[0] != c.ClassIDs[1])
}

// ClassMembershipChanged reads a validated membership fact.
func (e *DomainEvent) ClassMembershipChanged() (ClassMembershipChanged, error) {
	if err := e.Validate(); err != nil {
		return ClassMembershipChanged{}, err
	}
	if e.Topic != DomainEventTopicClassMembershipChanged {
		return ClassMembershipChanged{}, invalidModelError(
			"DomainEvent.ClassMembershipChanged", "domain_event", "topic", "topic does not carry a membership fact", "",
		)
	}
	var change ClassMembershipChanged
	decodeStrictDomainEventData(e.Data, &change)
	return change, nil
}
