// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const (
	// audiencePage is how many recipients one Publish adds. A large audience
	// takes several, each idempotent, so a retried handler repeats no news.
	audiencePage = 500
	purgeBatch   = store.NotificationPurgeMaximum
	// purgeBatches bounds one purge pass; the next hour finishes the rest.
	purgeBatches = 20
)

// Module registers the handlers that turn domain events into notifications,
// the purge, token expiry and mail recovery tasks and, when the installation
// has execution hosts, the watcher that reports one gone quiet.
func (s *Service) Module(hosts configuration.ExecutionHostInventory) job.Module {
	module := job.Module{
		Subscriptions: append(append(s.subscriptions(), s.administrationSubscriptions()...), s.accountSubscriptions()...),
		Tasks: []job.PeriodicTask{
			{Name: "notification.purge", Interval: time.Hour, Runner: purge{s.inbox}},
			s.tokenExpiryTask(),
			s.mailRecoveryTask(),
		},
	}
	if hosts != nil {
		module.Tasks = append(module.Tasks, s.hostWatcherTask(hosts))
	}
	return module
}

// news is one occurrence of a notification before its audience is known.
// The kind fixes its severity and subject type.
type news struct {
	kind     model.NotificationKind
	group    string
	subject  string
	params   map[string]string
	renotify bool
}

func (n news) notification() model.Notification {
	return model.Notification{ID: model.NewNotificationID(), Kind: n.kind, GroupKey: n.group, SubjectID: n.subject, Params: n.params}
}

// publish writes the news for recipients already known to be allowed it.
func (s *Service) publish(ctx context.Context, n news, recipients []model.UserID) error {
	notification := n.notification()
	for start := 0; start < len(recipients); start += audiencePage {
		page := recipients[start:min(len(recipients), start+audiencePage)]
		change, err := s.inbox.Publish(ctx, &store.NotificationPublication{Notification: notification, Recipients: page, Renotify: n.renotify})
		if err != nil {
			return fmt.Errorf("publish %s: %w", n.kind, err)
		}
		s.announceChange(ctx, change)
	}
	return nil
}

// publishToSittingManagers sends the news to everyone who may manage the
// sitting now: the exam's managers, and holders of the override whose scope
// covers it. CanManageSitting decides for both, so the audience is exactly
// who the sitting's manage actions would admit.
func (s *Service) publishToSittingManagers(ctx context.Context, sittingID model.ExamSittingID, n news) error {
	return s.forEachSittingManagerPage(ctx, sittingID, n.kind, func(recipients []model.UserID) error {
		return s.publish(ctx, n, recipients)
	})
}

func (s *Service) forEachSittingManagerPage(ctx context.Context, sittingID model.ExamSittingID,
	kind model.NotificationKind, deliver func([]model.UserID) error,
) error {
	allowed := func(userID model.UserID) (bool, error) {
		return s.sittings.CanManageSitting(ctx, userID, sittingID)
	}
	if err := s.forEachAllowedAudience(ctx, kind, func(after model.UserID) ([]model.UserID, error) {
		return s.inbox.ListExamManagers(ctx, sittingID, after, audiencePage)
	}, allowed, deliver); err != nil {
		return err
	}
	// A manager who also holds the override is already on the item, and
	// publishing to them again changes nothing.
	return s.forEachAllowedAudience(ctx, kind, func(after model.UserID) ([]model.UserID, error) {
		return s.inbox.ListActionCandidates(ctx, model.ActionExamSittingManageOverride, after, audiencePage)
	}, allowed, deliver)
}

// publishToActionHolders sends the news to every user who holds the action
// at the institution now, except the one who caused it.
func (s *Service) publishToActionHolders(ctx context.Context, action model.Action, except model.UserID, n news) error {
	return s.publishToCandidates(ctx, n,
		func(after model.UserID) ([]model.UserID, error) {
			return s.inbox.ListActionCandidates(ctx, action, after, audiencePage)
		},
		func(userID model.UserID) (bool, error) {
			if userID == except {
				return false, nil
			}
			_, granted, err := s.authorizer.CurrentInstitutionGrant(ctx, userID, action)
			return granted, err
		})
}

// publishToCandidates pages a superset of the audience from SQL and keeps
// those the real authorization rule allows, so the rule lives in one place.
// A failed check fails the delivery, which the outbox retries.
func (s *Service) publishToCandidates(
	ctx context.Context,
	n news,
	list func(after model.UserID) ([]model.UserID, error),
	allowed func(model.UserID) (bool, error),
) error {
	return s.forEachAllowedAudience(ctx, n.kind, list, allowed, func(recipients []model.UserID) error {
		return s.publish(ctx, n, recipients)
	})
}

func (s *Service) forEachAllowedAudience(ctx context.Context, kind model.NotificationKind,
	list func(model.UserID) ([]model.UserID, error), allowed func(model.UserID) (bool, error),
	deliver func([]model.UserID) error,
) error {
	var after model.UserID
	for {
		candidates, err := list(after)
		if err != nil {
			return fmt.Errorf("list audience of %s: %w", kind, err)
		}
		recipients := make([]model.UserID, 0, len(candidates))
		for _, userID := range candidates {
			ok, checkErr := allowed(userID)
			if checkErr != nil {
				return fmt.Errorf("check audience of %s: %w", kind, checkErr)
			}
			if ok {
				recipients = append(recipients, userID)
			}
		}
		if len(recipients) > 0 {
			if err = deliver(recipients); err != nil {
				return err
			}
		}
		if len(candidates) < audiencePage {
			return nil
		}
		after = candidates[len(candidates)-1]
	}
}

// resolve settles the group's open item, if there is one.
func (s *Service) resolve(ctx context.Context, group string) error {
	change, err := s.inbox.Resolve(ctx, group)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", group, err)
	}
	s.announceChange(ctx, change)
	return nil
}

func (s *Service) announceChange(ctx context.Context, change *store.NotificationChange) {
	for _, changed := range change.Changed {
		s.announce(ctx, changed.UserID, changed.SyncCursor)
	}
}

type purge struct{ inbox store.NotificationStore }

func (p purge) Run(ctx context.Context) error {
	for range purgeBatches {
		deleted, err := p.inbox.Purge(ctx, purgeBatch)
		if err != nil || deleted < purgeBatch {
			return err
		}
	}
	return nil
}
