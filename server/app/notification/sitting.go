// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (s *Service) subscriptions() []events.Subscription {
	recount := func(ctx context.Context, event model.DomainEvent) error {
		target, err := event.ExamLifecycleTarget()
		if err != nil {
			return err
		}
		return s.recountSitting(ctx, target.SittingID)
	}
	return []events.Subscription{
		{Key: "notification:attempt_attention", Topic: model.DomainEventTopicExamAttemptAttentionChanged, Handle: s.onAttentionChanged},
		// A re-allow, an ended participation or a submission can settle a
		// suspension or a waiting request without an attention event.
		{Key: "notification:participation_started", Topic: model.DomainEventTopicExamAttemptParticipationStarted, Handle: recount},
		{Key: "notification:participation_ended", Topic: model.DomainEventTopicExamAttemptParticipationEnded, Handle: recount},
		{Key: "notification:attempt_submitted", Topic: model.DomainEventTopicExamAttemptSubmitted, Handle: recount},
		{Key: "notification:sitting_closed", Topic: model.DomainEventTopicExamSittingClosed, Handle: s.onSittingClosed},
	}
}

func sittingGroup(sittingID model.ExamSittingID, suffix string) string {
	return "exam_sitting:" + sittingID.String() + ":" + suffix
}

func (s *Service) onAttentionChanged(ctx context.Context, event model.DomainEvent) error {
	change, err := event.AttemptAttentionChanged()
	if err != nil {
		return err
	}
	return s.recountSitting(ctx, change.SittingID)
}

// recountSitting brings the sitting's help and attention items to what the
// sitting holds now, so a repeated or late event changes nothing. Only a
// change that adds to the count makes the item unread again.
func (s *Service) recountSitting(ctx context.Context, sittingID model.ExamSittingID) error {
	for _, kind := range []model.NotificationKind{model.NotificationExamSittingHelpWaiting, model.NotificationExamSittingNeedsAttention} {
		projected := false
		project := func(recipients []model.UserID) error {
			change, err := s.inbox.ReconcileSittingAttention(ctx, &store.NotificationSittingProjection{
				SittingID: sittingID, ID: model.NewNotificationID(), Kind: kind, Recipients: recipients,
			})
			if err != nil {
				return err
			}
			projected = true
			s.announceChange(ctx, change)
			return nil
		}
		if err := s.forEachSittingManagerPage(ctx, sittingID, kind, project); err != nil {
			return err
		}
		if !projected {
			if err := project(nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) onSittingClosed(ctx context.Context, event model.DomainEvent) error {
	target, err := event.ExamLifecycleTarget()
	if err != nil {
		return err
	}
	if err = s.recountSitting(ctx, target.SittingID); err != nil {
		return err
	}
	return s.publishToSittingManagers(ctx, target.SittingID, news{
		kind: model.NotificationExamSittingClosed, group: sittingGroup(target.SittingID, "closed"), subject: target.SittingID.String(),
	})
}
