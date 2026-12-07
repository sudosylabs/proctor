// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"strconv"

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
		return s.recountSitting(ctx, target.SittingID, "")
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
	return s.recountSitting(ctx, change.SittingID, change.Change)
}

// recountSitting brings the sitting's help and attention items to what the
// sitting holds now, so a repeated or late event changes nothing. Only a
// change that adds to the count makes the item unread again.
func (s *Service) recountSitting(ctx context.Context, sittingID model.ExamSittingID, change model.AttemptAttentionChange) error {
	attention, err := s.inbox.SittingAttention(ctx, sittingID)
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	counts := []struct {
		kind    model.NotificationKind
		group   string
		count   int64
		raising bool
	}{
		{model.NotificationExamSittingHelpWaiting, sittingGroup(sittingID, "help"), attention.HelpWaiting,
			change == model.AttemptAttentionHelpRequested},
		{model.NotificationExamSittingNeedsAttention, sittingGroup(sittingID, "attention"), attention.NeedsAttention,
			change == model.AttemptAttentionSuspended || change == model.AttemptAttentionFlagged},
	}
	for _, c := range counts {
		if !attention.Live || c.count == 0 {
			err = s.resolve(ctx, c.group)
		} else {
			err = s.publishToSittingManagers(ctx, sittingID, news{
				kind: c.kind, group: c.group, subject: sittingID.String(),
				params: map[string]string{paramCount: strconv.FormatInt(c.count, 10)}, renotify: c.raising,
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) onSittingClosed(ctx context.Context, event model.DomainEvent) error {
	target, err := event.ExamLifecycleTarget()
	if err != nil {
		return err
	}
	for _, suffix := range []string{"help", "attention"} {
		if err = s.resolve(ctx, sittingGroup(target.SittingID, suffix)); err != nil {
			return err
		}
	}
	return s.publishToSittingManagers(ctx, target.SittingID, news{
		kind: model.NotificationExamSittingClosed, group: sittingGroup(target.SittingID, "closed"), subject: target.SittingID.String(),
	})
}
