// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
package model

import (
	"encoding/json"
	"time"
)

// BrowserIntegrityEvidenceMaxBytes fits a full request record plus its frozen
// provenance.
const BrowserIntegrityEvidenceMaxBytes = BrowserActivityAppendMaximumBytes + 512

// BrowserFlagEvidenceLimit bounds the details kept for one browser flag.
const BrowserFlagEvidenceLimit = 100

// ValidBrowserFlagEvidenceCount reports whether a flag may keep count details.
func ValidBrowserFlagEvidenceCount(count int64) bool {
	return count >= 0 && count <= BrowserFlagEvidenceLimit
}

// BrowserIntegrityEvidence is an immutable minimized copy. Retiring ordinary
// browser activity cannot erase it, and it is never required for
// authorization.
type BrowserIntegrityEvidence struct {
	SourceSessionID  BrowserSourceSessionID `json:"source_session_id"`
	PolicyRevisionID ExamRevisionID         `json:"policy_revision_id"`
	PolicyDigest     string                 `json:"policy_digest"`
	RuleID           string                 `json:"rule_id"`
	Event            BrowserActivityEvent   `json:"event"`
}

func (v BrowserIntegrityEvidence) Validate() error {
	if !v.SourceSessionID.IsValid() ||
		!v.PolicyRevisionID.IsValid() ||
		!IsValidSHA256Fingerprint(v.PolicyDigest) ||
		v.Event.PolicyRevisionID != v.PolicyRevisionID ||
		v.Event.ValidateClientRecord() != nil ||
		v.Event.Kind != BrowserActivityBlockedNavigation ||
		v.Event.MatchedRuleID == nil ||
		*v.Event.MatchedRuleID != v.RuleID {
		return ErrDeliveryInvalid
	}

	raw, err := json.Marshal(v)
	if err != nil || len(raw) > BrowserIntegrityEvidenceMaxBytes {
		return ErrDeliveryInvalid
	}

	return nil
}

// BrowserIntegrityRule returns the frozen-policy rule that makes a blocked
// navigation integrity evidence, or nil. Call it only after the policy and
// redirect provenance are validated; a block with no matched rule is never
// attributed and cannot raise a flag.
func BrowserIntegrityRule(event BrowserActivityEvent, policy BrowserPolicy) *BrowserPolicyRule {
	if event.Kind != BrowserActivityBlockedNavigation || event.MatchedRuleID == nil {
		return nil
	}
	for _, rule := range policy.Rules {
		if rule.RuleID == *event.MatchedRuleID && rule.BlockedNavigationOutcome == BrowserPolicyBlockedNavigationIntegrityEvidence {
			return &rule
		}
	}
	return nil
}

type BrowserIntegrityGroup struct {
	ParticipationID         AttemptParticipationID
	PolicyRevisionID        ExamRevisionID
	RuleID                  string
	OverflowFirstReceivedAt *time.Time
	OverflowLastReceivedAt  *time.Time
}
type BrowserIntegrityOverflow struct {
	ValidatedEventCount int64
	FirstReceivedAt     time.Time
	LastReceivedAt      time.Time
	Reason              string
}

func (v BrowserIntegrityGroup) Validate() error {
	if !v.ParticipationID.IsValid() ||
		!v.PolicyRevisionID.IsValid() ||
		!validBrowserPolicyRuleID(v.RuleID) ||
		(v.OverflowFirstReceivedAt == nil) != (v.OverflowLastReceivedAt == nil) {
		return ErrDeliveryInvalid
	}

	if v.OverflowFirstReceivedAt != nil &&
		(v.OverflowFirstReceivedAt.IsZero() || v.OverflowLastReceivedAt.Before(*v.OverflowFirstReceivedAt)) {
		return ErrDeliveryInvalid
	}

	return nil
}
func (v BrowserIntegrityOverflow) Validate() error {
	if v.ValidatedEventCount < 1 ||
		!securitySafeInt(v.ValidatedEventCount) ||
		v.FirstReceivedAt.IsZero() ||
		v.LastReceivedAt.Before(v.FirstReceivedAt) ||
		v.Reason != "group_capacity" {
		return ErrDeliveryInvalid
	}

	return nil
}
func (v BrowserIntegrityEvidence) Clone() BrowserIntegrityEvidence {
	if v.Event.Location != nil {
		x := *v.Event.Location
		v.Event.Location = &x
	}
	if v.Event.MatchedRuleID != nil {
		x := *v.Event.MatchedRuleID
		v.Event.MatchedRuleID = &x
	}
	if v.Event.BlockReason != nil {
		x := *v.Event.BlockReason
		v.Event.BlockReason = &x
	}
	if v.Event.RedirectFromSequence != nil {
		x := *v.Event.RedirectFromSequence
		v.Event.RedirectFromSequence = &x
	}
	return v
}
func (v BrowserIntegrityGroup) Clone() BrowserIntegrityGroup {
	if v.OverflowFirstReceivedAt != nil {
		x := *v.OverflowFirstReceivedAt
		v.OverflowFirstReceivedAt = &x
	}
	if v.OverflowLastReceivedAt != nil {
		x := *v.OverflowLastReceivedAt
		v.OverflowLastReceivedAt = &x
	}
	return v
}
