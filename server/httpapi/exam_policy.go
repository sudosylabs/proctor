// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

// decodeWholeObject decodes a JSON object that must carry every one of the
// members. Go decodes a missing or null member as its zero value, which for a
// policy reads as turned off, so a policy someone forgot to send would disable
// the one they have.
func decodeWholeObject(data []byte, target any, members ...string) error {
	if err := route.DecodeJSONObject(data, target); err != nil {
		return err
	}
	var present map[string]json.RawMessage
	if err := json.Unmarshal(data, &present); err != nil {
		return err
	}
	for _, name := range members {
		if value, ok := present[name]; !ok || bytes.Equal(value, []byte("null")) {
			return fmt.Errorf("%s is required and must not be null", name)
		}
	}
	return nil
}

type browserPolicyDocument struct {
	Enabled     bool                        `json:"enabled"`
	StartRuleID string                      `json:"start_rule_id,omitempty"`
	Rules       []browserPolicyRuleDocument `json:"rules,omitempty"`
}

type browserPolicyRuleDocument struct {
	RuleID                   string `json:"rule_id"`
	Label                    string `json:"label,omitempty"`
	Origin                   string `json:"origin"`
	PathPrefix               string `json:"path_prefix"`
	HostMatch                string `json:"host_match"`
	AllowRedirects           bool   `json:"allow_redirects"`
	BlockedNavigationOutcome string `json:"blocked_navigation_outcome"`
	InstitutionHTTPException bool   `json:"institution_http_exception"`
}

func (d *browserPolicyDocument) UnmarshalJSON(encoded []byte) error {
	if len(encoded) > model.BrowserPolicyMaximumBytes {
		return errors.New("browser policy exceeds its encoded limit")
	}
	type wire browserPolicyDocument
	var decoded wire
	if err := decodeWholeObject(encoded, &decoded, "enabled"); err != nil {
		return err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		return err
	}
	if decoded.Enabled {
		if len(members) != 3 || members["start_rule_id"] == nil || members["rules"] == nil || decoded.Rules == nil {
			return errors.New("enabled browser policy requires exactly start_rule_id and rules")
		}
	} else if len(members) != 1 {
		return errors.New("disabled browser policy contains enabled fields")
	}
	*d = browserPolicyDocument(decoded)
	return nil
}

func (d *browserPolicyRuleDocument) UnmarshalJSON(encoded []byte) error {
	type wire browserPolicyRuleDocument
	var decoded wire
	if err := route.DecodeJSONObject(encoded, &decoded); err != nil {
		return err
	}

	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		return err
	}

	for _, name := range []string{
		"rule_id",
		"origin",
		"path_prefix",
		"host_match",
		"allow_redirects",
		"blocked_navigation_outcome",
		"institution_http_exception",
	} {
		if members[name] == nil || bytes.Equal(bytes.TrimSpace(members[name]), []byte("null")) {
			return errors.New("browser policy rule fields are required")
		}
	}

	expected := 7
	if label, present := members["label"]; present {
		if bytes.Equal(bytes.TrimSpace(label), []byte("null")) {
			return errors.New("browser policy rule label must be a string when present")
		}
		expected++
	}
	if len(members) != expected {
		return errors.New("browser policy rule contains an unknown field")
	}

	*d = browserPolicyRuleDocument(decoded)
	return nil
}

func (d browserPolicyDocument) model() (model.BrowserPolicy, error) {
	rules := make([]model.BrowserPolicyRule, len(d.Rules))
	for index, rule := range d.Rules {
		rules[index] = model.BrowserPolicyRule{
			RuleID:                   rule.RuleID,
			Label:                    rule.Label,
			Origin:                   rule.Origin,
			PathPrefix:               rule.PathPrefix,
			HostMatch:                model.BrowserPolicyHostMatch(rule.HostMatch),
			AllowRedirects:           rule.AllowRedirects,
			BlockedNavigationOutcome: model.BrowserPolicyBlockedNavigationOutcome(rule.BlockedNavigationOutcome),
			InstitutionHTTPException: rule.InstitutionHTTPException,
		}
	}

	if !d.Enabled {
		return model.DisabledBrowserPolicy(), nil
	}

	return model.NewBrowserPolicy(true, d.StartRuleID, rules)
}

func browserPolicyDocumentFromModel(policy model.BrowserPolicy) browserPolicyDocument {
	document := browserPolicyDocument{Enabled: policy.Enabled}
	if !policy.Enabled {
		return document
	}

	document.StartRuleID = policy.StartRuleID
	document.Rules = make([]browserPolicyRuleDocument, len(policy.Rules))
	for index, rule := range policy.Rules {
		document.Rules[index] = browserPolicyRuleDocument{
			RuleID:                   rule.RuleID,
			Label:                    rule.Label,
			Origin:                   rule.Origin,
			PathPrefix:               rule.PathPrefix,
			HostMatch:                string(rule.HostMatch),
			AllowRedirects:           rule.AllowRedirects,
			BlockedNavigationOutcome: string(rule.BlockedNavigationOutcome),
			InstitutionHTTPException: rule.InstitutionHTTPException,
		}
	}

	return document
}

// examExecutionPolicyDocument is the execution policy, as requested and as
// returned. A policy that names no profile leaves profile_id out.
type examExecutionPolicyDocument struct {
	Enabled     bool                      `json:"enabled"`
	ProfileID   string                    `json:"profile_id,omitempty"`
	RecordInput bool                      `json:"record_input"`
	Terminals   int                       `json:"terminals"`
	Preview     examPreviewPolicyDocument `json:"preview"`
}

func (d *examExecutionPolicyDocument) UnmarshalJSON(data []byte) error {
	type wire examExecutionPolicyDocument
	return decodeWholeObject(data, (*wire)(d), "enabled", "record_input", "terminals", "preview")
}

type examPreviewPolicyDocument struct {
	Enabled bool              `json:"enabled"`
	Ports   []model.PortRange `json:"ports"`
}

func (d *examPreviewPolicyDocument) UnmarshalJSON(data []byte) error {
	type wire examPreviewPolicyDocument
	return decodeWholeObject(data, (*wire)(d), "enabled", "ports")
}

// examHelpPolicyDocument is the help policy, as requested and as returned.
type examHelpPolicyDocument struct {
	Enabled  bool `json:"enabled"`
	Requests int  `json:"requests"`
}

func (d *examHelpPolicyDocument) UnmarshalJSON(data []byte) error {
	type wire examHelpPolicyDocument
	return decodeWholeObject(data, (*wire)(d), "enabled", "requests")
}
