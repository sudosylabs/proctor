// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package app

import (
	"context"
	"fmt"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/model"
)

// RealtimeAdmission revalidates principals and authorizes subscriptions
// against current state.
type RealtimeAdmission struct {
	principals    *identity.Service
	authorization *access.Authorizer
	operational   operational.Recorder
	rules         map[model.Action]map[model.ResourceType]access.SubscriptionRule
}

// RealtimeAdmissionDependencies binds the generic authorizer and each
// feature's specialized rules.
type RealtimeAdmissionDependencies struct {
	Principals  *identity.Service
	Authorizer  *access.Authorizer
	Operational operational.Recorder
	Rules       []access.SubscriptionRule
}

// NewRealtimeAdmission indexes the supplied rules once and rejects conflicts.
func NewRealtimeAdmission(deps RealtimeAdmissionDependencies) (*RealtimeAdmission, error) {
	admission := &RealtimeAdmission{
		principals:    deps.Principals,
		authorization: deps.Authorizer,
		operational:   deps.Operational,
		rules:         make(map[model.Action]map[model.ResourceType]access.SubscriptionRule),
	}
	for _, rule := range deps.Rules {
		definition, known := model.DefinitionForAction(rule.Action)
		if !known || !definition.AcceptsResource(rule.ResourceType) || rule.Authorize == nil {
			return nil, fmt.Errorf("invalid subscription rule for %q on %q", rule.Action, rule.ResourceType)
		}
		byResource := admission.rules[rule.Action]
		if byResource == nil {
			byResource = make(map[model.ResourceType]access.SubscriptionRule)
			admission.rules[rule.Action] = byResource
		}
		if _, duplicate := byResource[rule.ResourceType]; duplicate {
			return nil, fmt.Errorf("duplicate subscription rule for %q on %q", rule.Action, rule.ResourceType)
		}
		byResource[rule.ResourceType] = rule
	}
	return admission, nil
}

// AuthorizeWebSocketSubscription uses a feature's rule when registered and
// the audited access decision otherwise.
func (s *RealtimeAdmission) AuthorizeWebSocketSubscription(
	ctx context.Context,
	inv invocation.Invocation,
	action model.Action,
	resource model.Resource,
) (resultErr error) {
	defer func() { operational.Record(s.operational, "realtime", "subscription_authorize", resultErr) }()
	definition, ok := model.DefinitionForAction(action)
	if !ok || resource.Validate() != nil || !definition.AcceptsResource(resource.Type) {
		return apperror.New("websocket.request.invalid").WithField("field", "subscription")
	}
	if rule, ok := s.rules[action][resource.Type]; ok {
		return rule.Authorize(ctx, inv, resource)
	}
	err := s.authorization.Authorize(ctx, inv, action, resource)
	operational.Record(s.operational, "authorization", "decision", err)
	return err
}

// ValidateWebSocketPrincipal rechecks the session and user behind a
// long-lived connection's principal.
func (s *RealtimeAdmission) ValidateWebSocketPrincipal(ctx context.Context, principal model.Principal) error {
	err := s.principals.ValidatePrincipal(ctx, principal)
	operational.Record(s.operational, "realtime", "principal_validate", err)
	return err
}
