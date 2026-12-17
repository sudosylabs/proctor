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
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	BrowserPolicyMaximumRules = 128
	BrowserPolicyMaximumBytes = 32 * 1024
	// BrowserPolicyRuleLabelMaxRunes bounds a rule's label, the short name
	// staff and candidates read in place of the origin.
	BrowserPolicyRuleLabelMaxRunes = 100
	// browserPolicyMaximumDocumentBytes bounds the jsonb form, which PostgreSQL
	// renders with extra spacing; BrowserPolicyMaximumBytes bounds the canonical
	// encoding that is digested and delivered.
	browserPolicyMaximumDocumentBytes = 64 * 1024
)

type BrowserPolicyHostMatch string

const (
	BrowserPolicyHostExact              BrowserPolicyHostMatch = "exact"
	BrowserPolicyHostExactAndSubdomains BrowserPolicyHostMatch = "exact_and_subdomains"
)

func (v BrowserPolicyHostMatch) IsValid() bool {
	return v == BrowserPolicyHostExact || v == BrowserPolicyHostExactAndSubdomains
}

type BrowserPolicyBlockedNavigationOutcome string

const (
	BrowserPolicyBlockedNavigationRecord            BrowserPolicyBlockedNavigationOutcome = "record"
	BrowserPolicyBlockedNavigationIntegrityEvidence BrowserPolicyBlockedNavigationOutcome = "integrity_evidence"
)

type BrowserPolicyRule struct {
	RuleID string
	// Label is optional plain text naming the site for people. It plays no
	// part in matching.
	Label                    string
	Origin                   string
	PathPrefix               string
	HostMatch                BrowserPolicyHostMatch
	AllowRedirects           bool
	BlockedNavigationOutcome BrowserPolicyBlockedNavigationOutcome
	InstitutionHTTPException bool
}

type BrowserPolicy struct {
	Enabled     bool
	StartRuleID string
	Rules       []BrowserPolicyRule
}

type BrowserLocation struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   string `json:"port,omitempty"`
	Path   string `json:"path"`
}

func DisabledBrowserPolicy() BrowserPolicy {
	return BrowserPolicy{}
}

func NewBrowserPolicy(enabled bool, startRuleID string, rules []BrowserPolicyRule) (BrowserPolicy, error) {
	if len(rules) > BrowserPolicyMaximumRules || !enabled && (startRuleID != "" || len(rules) != 0) {
		return BrowserPolicy{}, invalidModelError("NewBrowserPolicy", "browser_policy", "", "invalid Browser Policy fields or rule count", "")
	}

	policy := BrowserPolicy{
		Enabled:     enabled,
		StartRuleID: startRuleID,
		Rules:       append([]BrowserPolicyRule(nil), rules...),
	}
	if !enabled {
		policy.StartRuleID = ""
		policy.Rules = nil
	}

	for index := range policy.Rules {
		origin, err := canonicalizeBrowserPolicyRuleOrigin(policy.Rules[index].Origin, policy.Rules[index].InstitutionHTTPException)
		if err != nil {
			return BrowserPolicy{}, invalidModelError(
				"NewBrowserPolicy",
				"browser_policy",
				"",
				fmt.Sprintf("browser policy rule %d origin", index),
				"",
			).wrap(err)
		}

		prefix, err := CanonicalizeBrowserPolicyPath(policy.Rules[index].PathPrefix)
		if err != nil {
			return BrowserPolicy{}, invalidModelError(
				"NewBrowserPolicy",
				"browser_policy",
				"",
				fmt.Sprintf("browser policy rule %d path", index),
				"",
			).wrap(err)
		}

		label, err := normalizeBrowserPolicyRuleLabel(policy.Rules[index].Label)
		if err != nil {
			return BrowserPolicy{}, invalidModelError(
				"NewBrowserPolicy",
				"browser_policy",
				"",
				fmt.Sprintf("browser policy rule %d label", index),
				"",
			).wrap(err)
		}

		policy.Rules[index].Origin = origin
		policy.Rules[index].PathPrefix = prefix
		policy.Rules[index].Label = label
	}

	slices.SortFunc(policy.Rules, func(left, right BrowserPolicyRule) int { return strings.Compare(left.RuleID, right.RuleID) })
	if err := policy.Validate(); err != nil {
		return BrowserPolicy{}, err
	}

	return policy, nil
}

func (p BrowserPolicy) Validate() error {
	if !p.Enabled {
		if p.StartRuleID != "" || len(p.Rules) != 0 {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "disabled Browser Policy contains enabled fields", "")
		}
		return nil
	}

	if !validBrowserPolicyRuleID(p.StartRuleID) || len(p.Rules) < 1 || len(p.Rules) > BrowserPolicyMaximumRules {
		return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "invalid enabled Browser Policy", "")
	}

	ids := make(map[string]struct{}, len(p.Rules))
	matchKeys := make(map[string]struct{}, len(p.Rules))
	previous := ""
	for _, rule := range p.Rules {
		if !validBrowserPolicyRuleID(rule.RuleID) ||
			rule.RuleID <= previous ||
			!rule.HostMatch.IsValid() ||
			!slices.Contains(
				[]BrowserPolicyBlockedNavigationOutcome{BrowserPolicyBlockedNavigationRecord, BrowserPolicyBlockedNavigationIntegrityEvidence},
				rule.BlockedNavigationOutcome,
			) {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "invalid canonical Browser Policy rule", "")
		}

		origin, err := canonicalizeBrowserPolicyRuleOrigin(rule.Origin, rule.InstitutionHTTPException)
		if err != nil || origin != rule.Origin {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "invalid canonical Browser Policy origin", "")
		}

		parsed, _ := url.Parse(origin)
		if net.ParseIP(parsed.Hostname()) != nil && rule.HostMatch != BrowserPolicyHostExact {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "IP Browser Policy rule requires exact host match", "")
		}

		prefix, err := CanonicalizeBrowserPolicyPath(rule.PathPrefix)
		if err != nil || prefix != rule.PathPrefix {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "invalid canonical Browser Policy path", "")
		}
		if label, err := normalizeBrowserPolicyRuleLabel(rule.Label); err != nil || label != rule.Label {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "invalid canonical Browser Policy label", "")
		}
		if _, exists := ids[rule.RuleID]; exists {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "duplicate Browser Policy rule identity", "")
		}

		key := rule.Origin + "\x00" + rule.PathPrefix + "\x00" + string(rule.HostMatch)
		if _, exists := matchKeys[key]; exists {
			return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "duplicate Browser Policy match rule", "")
		}

		ids[rule.RuleID], matchKeys[key], previous = struct{}{}, struct{}{}, rule.RuleID
	}

	if _, exists := ids[p.StartRuleID]; !exists {
		return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "Browser Policy start rule does not exist", "")
	}

	encoded, err := EncodeBrowserPolicy(p)
	if err != nil || len(encoded) > BrowserPolicyMaximumBytes {
		return invalidModelError("BrowserPolicy.Validate", "browser_policy", "", "Browser Policy exceeds its canonical size limit", "")
	}

	return nil
}

func (p BrowserPolicy) Clone() BrowserPolicy {
	p.Rules = append([]BrowserPolicyRule(nil), p.Rules...)
	return p
}

// Equal compares two canonical policies.
func (p BrowserPolicy) Equal(other BrowserPolicy) bool {
	return p.Enabled == other.Enabled && p.StartRuleID == other.StartRuleID && slices.Equal(p.Rules, other.Rules)
}

// normalizeBrowserPolicyRuleLabel trims the label and strips invisible and
// bidirectional code points. A label blank afterwards is absent; one with a
// control character or over the rune bound is invalid.
func normalizeBrowserPolicyRuleLabel(value string) (string, error) {
	const where = "normalizeBrowserPolicyRuleLabel"
	if !utf8.ValidString(value) {
		return "", invalidModelError(where, "browser_policy_rule", "label", "must be valid UTF-8", "")
	}
	label := strings.TrimSpace(SanitizeUnicode(value))
	if utf8.RuneCountInString(label) > BrowserPolicyRuleLabelMaxRunes {
		return "", invalidModelError(where, "browser_policy_rule", "label", "is too long", "")
	}
	if strings.ContainsFunc(label, unicode.IsControl) {
		return "", invalidModelError(where, "browser_policy_rule", "label", "must not contain control characters", "")
	}
	return label, nil
}

func validBrowserPolicyRuleID(value string) bool {
	if len(value) < 1 || len(value) > 64 {
		return false
	}
	for _, character := range []byte(value) {
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '_' || character == '-' {
			continue
		}
		return false
	}
	return true
}

func (p BrowserPolicy) Match(rawURL string) (*BrowserPolicyRule, BrowserLocation, error) {
	if err := p.Validate(); err != nil {
		return nil, BrowserLocation{}, err
	}
	location, err := CanonicalizeBrowserLocation(rawURL)
	if err != nil {
		return nil, BrowserLocation{}, err
	}
	return p.matchLocation(location), location, nil
}

// MatchLocation validates an already-minimized location and selects its rule.
// It works on the serialized path, which can be longer than the original
// UTF-16 input after browser escaping; rebuilding a URL would apply the wrong
// bound and could reinterpret bytes the browser already serialized.
func (p BrowserPolicy) MatchLocation(location BrowserLocation) (*BrowserPolicyRule, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if err := location.Validate(); err != nil {
		return nil, err
	}
	return p.matchLocation(location), nil
}

func (p BrowserPolicy) matchLocation(location BrowserLocation) *BrowserPolicyRule {
	if !p.Enabled {
		return nil
	}

	var selected *BrowserPolicyRule
	for index := range p.Rules {
		rule := &p.Rules[index]
		parsed, _ := url.Parse(rule.Origin)
		defaultPort := "443"
		if parsed.Scheme == "http" {
			defaultPort = "80"
		}

		ruleHost, rulePort, _ := canonicalBrowserHostPortWithDefault(parsed, defaultPort)
		if parsed.Scheme != location.Scheme ||
			rulePort != location.Port ||
			!browserHostMatches(location.Host, ruleHost, rule.HostMatch) ||
			!browserPathMatches(location.Path, rule.PathPrefix) {
			continue
		}

		if selected == nil || browserRulePrecedes(*rule, *selected) {
			selected = rule
		}
	}

	if selected == nil {
		return nil
	}

	copy := *selected
	return &copy
}

func browserHostMatches(actual, rule string, match BrowserPolicyHostMatch) bool {
	return actual == rule || match == BrowserPolicyHostExactAndSubdomains && strings.HasSuffix(actual, "."+rule)
}

func browserPathMatches(actual, prefix string) bool {
	return actual == prefix || prefix == "/" || strings.HasPrefix(actual, prefix+"/")
}

func browserRulePrecedes(candidate, current BrowserPolicyRule) bool {
	if len(candidate.PathPrefix) != len(current.PathPrefix) {
		return len(candidate.PathPrefix) > len(current.PathPrefix)
	}
	if candidate.HostMatch != current.HostMatch {
		return candidate.HostMatch == BrowserPolicyHostExact
	}
	candidateURL, _ := url.Parse(candidate.Origin)
	currentURL, _ := url.Parse(current.Origin)
	if len(candidateURL.Hostname()) != len(currentURL.Hostname()) {
		return len(candidateURL.Hostname()) > len(currentURL.Hostname())
	}
	return candidate.RuleID < current.RuleID
}

type browserPolicyRuleWire struct {
	RuleID                   string                                `json:"rule_id"`
	Label                    string                                `json:"label,omitempty"`
	Origin                   string                                `json:"origin"`
	PathPrefix               string                                `json:"path_prefix"`
	HostMatch                BrowserPolicyHostMatch                `json:"host_match"`
	AllowRedirects           bool                                  `json:"allow_redirects"`
	BlockedNavigationOutcome BrowserPolicyBlockedNavigationOutcome `json:"blocked_navigation_outcome"`
	InstitutionHTTPException bool                                  `json:"institution_http_exception"`
}

func EncodeBrowserPolicy(policy BrowserPolicy) ([]byte, error) {
	var encoded []byte
	var err error
	if !policy.Enabled {
		if policy.StartRuleID != "" || len(policy.Rules) != 0 {
			return nil, invalidModelError("EncodeBrowserPolicy", "browser_policy", "", "disabled Browser Policy contains enabled fields", "")
		}
		encoded, err = encodeCanonicalExamDocument(struct {
			Enabled bool `json:"enabled"`
		}{false})
	} else {
		rules := make([]browserPolicyRuleWire, len(policy.Rules))
		for index, rule := range policy.Rules {
			rules[index] = browserPolicyRuleWire(rule)
		}
		encoded, err = encodeCanonicalExamDocument(struct {
			Enabled     bool                    `json:"enabled"`
			StartRuleID string                  `json:"start_rule_id"`
			Rules       []browserPolicyRuleWire `json:"rules"`
		}{true, policy.StartRuleID, rules})
	}
	if err != nil || len(encoded) > BrowserPolicyMaximumBytes {
		return nil, invalidModelError("EncodeBrowserPolicy", "browser_policy", "", "Browser Policy encoding failed or exceeded its limit", "")
	}
	return encoded, nil
}

func DecodeBrowserPolicy(data []byte) (BrowserPolicy, error) {
	return decodeBrowserPolicy(data, true)
}

// ParseBrowserPolicyDocument validates a JSON object without requiring
// canonical whitespace or member order, because PostgreSQL jsonb normalizes
// both when it stores a document.
func ParseBrowserPolicyDocument(data []byte) (BrowserPolicy, error) {
	return decodeBrowserPolicy(data, false)
}

func decodeBrowserPolicy(data []byte, requireCanonical bool) (BrowserPolicy, error) {
	maximumBytes := BrowserPolicyMaximumBytes
	if !requireCanonical {
		maximumBytes = browserPolicyMaximumDocumentBytes
	}
	if len(data) == 0 || len(data) > maximumBytes {
		return BrowserPolicy{}, invalidModelError("decodeBrowserPolicy", "browser_policy", "", "invalid Browser Policy size", "")
	}
	if err := validateExamDocumentJSON(data); err != nil {
		return BrowserPolicy{}, err
	}

	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) != nil || members["enabled"] == nil || bytes.Equal(bytes.TrimSpace(members["enabled"]), []byte("null")) {
		return BrowserPolicy{}, invalidModelError("decodeBrowserPolicy", "browser_policy", "", "Browser Policy enabled is required", "")
	}
	var wire struct {
		Enabled     bool                    `json:"enabled"`
		StartRuleID string                  `json:"start_rule_id"`
		Rules       []browserPolicyRuleWire `json:"rules"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return BrowserPolicy{}, err
	}
	if wire.Enabled {
		if len(members) != 3 || members["start_rule_id"] == nil || wire.Rules == nil {
			return BrowserPolicy{}, invalidModelError("decodeBrowserPolicy", "browser_policy", "", "enabled Browser Policy requires its rules", "")
		}
	} else if len(members) != 1 {
		return BrowserPolicy{}, invalidModelError("decodeBrowserPolicy", "browser_policy", "", "disabled Browser Policy has enabled fields", "")
	}
	rules := make([]BrowserPolicyRule, len(wire.Rules))
	for i, rule := range wire.Rules {
		rules[i] = BrowserPolicyRule(rule)
	}
	policy := BrowserPolicy{Enabled: wire.Enabled, StartRuleID: wire.StartRuleID, Rules: rules}
	if err := policy.Validate(); err != nil {
		return BrowserPolicy{}, err
	}
	canonical, err := EncodeBrowserPolicy(policy)
	if err != nil {
		return BrowserPolicy{}, err
	}
	if requireCanonical && !bytes.Equal(data, canonical) {
		return BrowserPolicy{}, invalidModelError("decodeBrowserPolicy", "browser_policy", "", "Browser Policy is not canonical", "")
	}
	return policy, nil
}

func (r *browserPolicyRuleWire) UnmarshalJSON(raw []byte) error {
	if r == nil {
		return invalidModelError("browserPolicyRuleWire.UnmarshalJSON", "browser_policy_rule_wire", "", "nil browser rule", "")
	}
	type wire browserPolicyRuleWire
	var decoded wire
	if err := decodeClosedDeliveryDeclaration(raw, &decoded, BrowserPolicyMaximumBytes); err != nil {
		return err
	}
	*r = browserPolicyRuleWire(decoded)
	return nil
}

// ValidateInstitutionOrigin checks the installation's HTTPS origin pin apart
// from the portable policy. HTTP navigation never carries credentials, and a
// caller-supplied institution identity cannot enable it.
func (p BrowserPolicy) ValidateInstitutionOrigin(institutionOrigin string) error {
	if err := p.Validate(); err != nil {
		return err
	}

	for _, rule := range p.Rules {
		if !rule.InstitutionHTTPException {
			continue
		}

		pin, err := CanonicalizeBrowserPolicyOrigin(institutionOrigin)
		if err != nil {
			return invalidModelError(
				"BrowserPolicy.ValidateInstitutionOrigin",
				"browser_policy",
				"",
				"institution HTTP exception needs a supported HTTPS origin",
				"",
			)
		}

		origin, _ := url.Parse(pin)
		candidate, _ := url.Parse(rule.Origin)
		host, port, err := canonicalBrowserHostPortWithDefault(origin, "443")
		if err != nil {
			return err
		}

		candidateHost, candidatePort, err := canonicalBrowserHostPortWithDefault(candidate, "80")
		if err != nil {
			return err
		}

		if host != candidateHost || port != candidatePort {
			return invalidModelError(
				"BrowserPolicy.ValidateInstitutionOrigin",
				"browser_policy",
				"",
				"HTTP exception differs from the pinned institution origin",
				"",
			)
		}
	}

	return nil
}

func BrowserPolicyDigest(policy BrowserPolicy) (string, error) {
	encoded, err := EncodeBrowserPolicy(policy)
	if err != nil {
		return "", err
	}
	return SHA256Fingerprint(encoded), nil
}

// MayCreateIntegrityEvidence is derived from the delivered rules, never from a
// candidate's claim. Disabled collection produces no browser evidence.
func (p BrowserPolicy) MayCreateIntegrityEvidence() bool {
	if !p.Enabled {
		return false
	}
	for _, rule := range p.Rules {
		if rule.BlockedNavigationOutcome == BrowserPolicyBlockedNavigationIntegrityEvidence {
			return true
		}
	}
	return false
}
