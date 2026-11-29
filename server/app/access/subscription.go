// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package access

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/model"
)

// SubscriptionRule authorizes one action on a specific resource type when a
// feature needs stricter admission than the generic authorizer supplies.
type SubscriptionRule struct {
	Action       model.Action
	ResourceType model.ResourceType
	Authorize    func(context.Context, invocation.Invocation, model.Resource) error
}

// NewSubscriptionRule adapts the feature's typed authorization method.
func NewSubscriptionRule[ID ~string](
	action model.Action,
	resourceType model.ResourceType,
	parse func(string) (ID, error),
	authorize func(context.Context, invocation.Invocation, ID) error,
) SubscriptionRule {
	decide := func(ctx context.Context, inv invocation.Invocation, resource model.Resource) error {
		id, err := parse(resource.ID)
		if err != nil {
			return apperror.New("websocket.request.invalid").WithField("field", "subscription")
		}
		return authorize(ctx, inv, id)
	}
	return SubscriptionRule{Action: action, ResourceType: resourceType, Authorize: decide}
}

// UserSubscription checks present user visibility, which can reach a User
// through relationships in a granted Academic Unit's subtree.
func (s *Authorizer) UserSubscription(recorder operational.Recorder) SubscriptionRule {
	return NewSubscriptionRule(model.ActionUserView, model.ResourceUser, model.ParseUserID, func(
		ctx context.Context, inv invocation.Invocation, userID model.UserID,
	) error {
		err := s.AuthorizeUserRead(ctx, inv, userID)
		operational.Record(recorder, "authorization", "decision", err)
		return err
	})
}
