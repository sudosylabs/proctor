// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sitting

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ClassMembershipSubscription refreshes this area's views after enrollment commits.
func (s *Service) ClassMembershipSubscription() events.Subscription {
	return events.Subscription{
		Key: "sitting:class_membership_changed", Topic: model.DomainEventTopicClassMembershipChanged,
		Handle: s.handleClassMembershipChanged,
	}
}

func (s *Service) handleClassMembershipChanged(ctx context.Context, event model.DomainEvent) error {
	change, err := event.ClassMembershipChanged()
	if err != nil {
		return err
	}
	return s.refreshMembershipBoards(ctx, change.ClassIDs)
}

// membershipBoardPage bounds one read of the affected class's sittings.
const membershipBoardPage = 200

func (s *Service) refreshMembershipBoards(ctx context.Context, classIDs []model.ClassID) error {
	var failures error
	for _, classID := range classIDs {
		var after model.ExamSittingID
		for {
			targets, err := s.sittings.ListInvalidationTargets(ctx, store.ClassBoardInvalidationScope{
				ClassID: classID, AfterSittingID: after, Limit: membershipBoardPage,
			})
			if err != nil {
				failures = errors.Join(failures, err)
				break
			}
			for _, target := range targets {
				failures = errors.Join(failures, examnotify.PublishSittingBoardChanged(ctx, s.publisher, target.ExamID, target.SittingID))
			}
			if len(targets) < membershipBoardPage {
				break
			}
			after = targets[len(targets)-1].SittingID
		}
	}
	return failures
}
