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

// mailFailingGroup is the one open group for failing mail.
const mailFailingGroup = "mail:delivery_failing"

// onMailFailed reports failing mail. The item stays open while the newest
// finished delivery failed, and each new failure makes it unread again.
func (s *Service) onMailFailed(ctx context.Context, event model.DomainEvent) error {
	failed, err := model.DecodeDomainEventData[model.MailDeliveryOutcome](&event, model.DomainEventTopicMailDeliveryFailed)
	if err != nil {
		return err
	}
	// Failures are recorded in the order they commit, not handled in it: a
	// failure handled after a later delivery was accepted is old news.
	failing, err := s.inbox.MailFailing(ctx)
	if err != nil || !failing {
		return err
	}
	// Naming the delivery makes each failure new news, and the same failure
	// delivered twice the same news.
	return s.publishToActionHolders(ctx, model.ActionMailView, "", news{
		kind: model.NotificationMailDeliveryFailing, group: mailFailingGroup, subject: "deliveries",
		params: map[string]string{paramDelivery: failed.DeliveryID.String()}, renotify: true,
	})
}

// mailRecovery settles the failing mail item once the newest finished
// delivery was accepted. Accepted mail records no event, so this is a task.
type mailRecovery struct{ service *Service }

func (s *Service) mailRecoveryTask() job.PeriodicTask {
	return job.PeriodicTask{Name: "notification.mail_recovery", Interval: time.Minute, Runner: mailRecovery{s}}
}

func (m mailRecovery) Run(ctx context.Context) error {
	failing, err := m.service.inbox.MailFailing(ctx)
	if err != nil || failing {
		return err
	}
	return m.service.resolve(ctx, mailFailingGroup)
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
			if first || wasDown {
				if err := w.service.resolve(ctx, hostGroup(name)); err != nil {
					// Even a first sighting can be resolving a prior
					// node's alert. Keep it due until the write succeeds.
					w.reported[name] = true
					return err
				}
			}
			delete(w.reported, name)
			continue
		}
		since, known := w.down[name]
		if !known {
			w.down[name] = now
			continue
		}
		if now.Sub(since) < hostLossNotice {
			continue
		}
		// Publish on every pass while the host stays down. The open item makes
		// it a no-op, and another node that restarted and found the host
		// reachable may have settled the item, which reopens it here.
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
