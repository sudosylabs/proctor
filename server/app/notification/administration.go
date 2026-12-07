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
	"sync"
	"time"

	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
)

// hostLossNotice is how long a host stays unreachable before anyone is told,
// so a restart or a short network blip goes unreported.
const hostLossNotice = 2 * time.Minute

func (s *Service) administrationSubscriptions() []events.Subscription {
	return []events.Subscription{
		{Key: "notification:job_failed", Topic: model.DomainEventTopicJobFailed, Handle: s.onJobFailed},
		{Key: "notification:onboarding_import_finished", Topic: model.DomainEventTopicOnboardingImportFinished, Handle: s.onImportFinished},
		{Key: "notification:desktop_builds_revoked", Topic: model.DomainEventTopicDesktopBuildsRevoked, Handle: s.onBuildsRevoked},
		{Key: "notification:mail_delivery_failed", Topic: model.DomainEventTopicMailDeliveryFailed, Handle: s.onMailFailed},
		{Key: "notification:mail_delivery_recovered", Topic: model.DomainEventTopicMailDeliveryRecovered, Handle: s.onMailRecovered},
	}
}

func (s *Service) onJobFailed(ctx context.Context, event model.DomainEvent) error {
	failed, err := model.DecodeDomainEventData[model.JobFailed](&event, model.DomainEventTopicJobFailed)
	if err != nil {
		return err
	}
	// An import's own kinds say more than "a job failed".
	if failed.JobType == model.JobTypeOnboardingImportParse || failed.JobType == model.JobTypeOnboardingImportExecute {
		return nil
	}
	return s.publish(ctx, news{
		kind: model.NotificationJobFailed, group: "job:" + failed.JobID.String(), subject: failed.JobID.String(),
	}, []model.UserID{failed.UserID})
}

func (s *Service) onImportFinished(ctx context.Context, event model.DomainEvent) error {
	finished, err := model.DecodeDomainEventData[model.OnboardingImportFinished](&event, model.DomainEventTopicOnboardingImportFinished)
	if err != nil {
		return err
	}
	n := news{kind: model.NotificationImportFailed, group: "onboarding_import:" + finished.ImportID.String(), subject: finished.ImportID.String()}
	if finished.State == model.OnboardingImportCompletedWithErrors {
		n.kind, n.params = model.NotificationImportCompletedWithErrors, map[string]string{paramCount: strconv.Itoa(finished.FailedRows)}
	}
	return s.publish(ctx, n, []model.UserID{finished.UserID})
}

func (s *Service) onBuildsRevoked(ctx context.Context, event model.DomainEvent) error {
	revoked, err := model.DecodeDomainEventData[model.DesktopBuildsRevoked](&event, model.DomainEventTopicDesktopBuildsRevoked)
	if err != nil {
		return err
	}
	revision := strconv.FormatInt(revoked.Revision, 10)
	return s.publishToActionHolders(ctx, model.ActionAccessPolicyView, revoked.ActorUserID, news{
		kind: model.NotificationDesktopReleaseRevoked, group: "desktop_compatibility:" + revision, subject: revision,
		params: map[string]string{paramCount: strconv.Itoa(revoked.Revoked)},
	})
}

// onMailFailed keeps one item open while mail fails; more failures add the
// newest readers without making it unread again.
func (s *Service) onMailFailed(ctx context.Context, event model.DomainEvent) error {
	if _, err := model.DecodeDomainEventData[model.MailDeliveryOutcome](&event, model.DomainEventTopicMailDeliveryFailed); err != nil {
		return err
	}
	return s.publishToActionHolders(ctx, model.ActionMailView, "", news{
		kind: model.NotificationMailDeliveryFailing, group: model.MailDeliveryFailingGroup, subject: "deliveries",
	})
}

func (s *Service) onMailRecovered(ctx context.Context, event model.DomainEvent) error {
	if _, err := model.DecodeDomainEventData[model.MailDeliveryOutcome](&event, model.DomainEventTopicMailDeliveryRecovered); err != nil {
		return err
	}
	return s.resolve(ctx, model.MailDeliveryFailingGroup)
}

// hostWatcher reports execution hosts this node has seen unreachable for a
// while. Hosts are reachable or not per node, so every node watches; the
// open group keeps one item however many report it.
type hostWatcher struct {
	service *Service
	hosts   configuration.ExecutionHostInventory
	now     func() time.Time

	mu sync.Mutex
	// down is when this node first saw each host unreachable; reported
	// marks those already published.
	down     map[string]time.Time
	reported map[string]bool
	// seen holds hosts whose state this node has read at least once, so a
	// host found reachable after a restart still resolves a stale item.
	seen map[string]bool
}

func (s *Service) hostWatcherTask(hosts configuration.ExecutionHostInventory) job.PeriodicTask {
	return job.PeriodicTask{Name: "notification.execution_hosts", Interval: 30 * time.Second, Runner: &hostWatcher{
		service: s, hosts: hosts, now: time.Now,
		down: map[string]time.Time{}, reported: map[string]bool{}, seen: map[string]bool{},
	}}
}

func hostGroup(name string) string { return "execution_host:" + name + ":unreachable" }

func (w *hostWatcher) Run(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	for _, host := range w.hosts.Inventory(ctx) {
		name := host.Name
		first := !w.seen[name]
		w.seen[name] = true
		if host.Reachable {
			wasDown := w.reported[name]
			delete(w.down, name)
			delete(w.reported, name)
			if first || wasDown {
				if err := w.service.resolve(ctx, hostGroup(name)); err != nil {
					return err
				}
			}
			continue
		}
		since, known := w.down[name]
		if !known {
			w.down[name] = now
			continue
		}
		if w.reported[name] || now.Sub(since) < hostLossNotice {
			continue
		}
		if err := w.service.publishToActionHolders(ctx, model.ActionSettingsView, "", news{
			kind: model.NotificationExecutionHostUnreachable, group: hostGroup(name), subject: name,
			params: map[string]string{paramHost: name},
		}); err != nil {
			return err
		}
		w.reported[name] = true
	}
	return nil
}
