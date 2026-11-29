// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package academic

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

// ClassMembershipSubscription refreshes this area's views after enrollment commits.
func (s *Service) ClassMembershipSubscription() events.Subscription {
	return events.Subscription{
		Key: "academic:class_membership_changed", Topic: model.DomainEventTopicClassMembershipChanged,
		Handle: s.handleClassMembershipChanged,
	}
}

func (s *Service) handleClassMembershipChanged(ctx context.Context, event model.DomainEvent) error {
	change, err := event.ClassMembershipChanged()
	if err != nil {
		return err
	}
	return realtime.PublishClassesChanged(ctx, s.publisher, s.classes, change.ClassIDs...)
}

// Module refreshes academic membership views from committed facts.
func (s *Service) Module() job.Module {
	return job.Module{Subscriptions: []events.Subscription{s.ClassMembershipSubscription()}}
}
