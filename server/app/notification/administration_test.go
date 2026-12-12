// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/model"
)

func TestImportJobsAreReportedByTheirImport(t *testing.T) {
	owner := model.NewUserID()
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})
	for _, jobType := range []model.JobType{model.JobTypeOnboardingImportParse, model.JobTypeMailRekey} {
		event, err := model.NewDomainEvent(model.DomainEventTopicJobFailed, model.NowUTC(),
			model.JobFailed{JobID: model.NewJobID(), JobType: jobType, UserID: owner})
		require.NoError(t, err)
		require.NoError(t, service.onJobFailed(t.Context(), *event))
	}

	require.Len(t, inbox.published, 1, "the import parse job has its own kind")
	require.Equal(t, model.NotificationJobFailed, inbox.published[0].Notification.Kind)
	require.Equal(t, []model.UserID{owner}, inbox.published[0].Recipients)
}

func TestImportWithFailedRowsCountsThem(t *testing.T) {
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})
	event, err := model.NewDomainEvent(model.DomainEventTopicOnboardingImportFinished, model.NowUTC(), model.OnboardingImportFinished{
		ImportID: model.NewOnboardingImportID(), UserID: model.NewUserID(), State: model.OnboardingImportCompletedWithErrors, FailedRows: 3,
	})
	require.NoError(t, err)

	require.NoError(t, service.onImportFinished(t.Context(), *event))

	require.Equal(t, model.NotificationImportCompletedWithErrors, inbox.published[0].Notification.Kind)
	require.Equal(t, map[string]string{paramCount: "3"}, inbox.published[0].Notification.Params)
}

func TestHostIsReportedAfterTwoQuietMinutesAndSettledWhenItAnswers(t *testing.T) {
	admin := model.NewUserID()
	inbox := &fakeInbox{candidates: []model.UserID{admin}}
	service, _ := newTestService(t, inbox, accesstest.Options{Grants: []accesstest.Grant{
		{UserID: admin, Actions: []model.Action{model.ActionSettingsView}},
	}})
	hosts := &fakeHosts{}
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	watcher := service.hostWatcherTask(hosts).Runner.(*hostWatcher)
	watcher.now = func() time.Time { return now }
	tick := func(reachable bool, after time.Duration) {
		t.Helper()
		now = now.Add(after)
		hosts.statuses = []environment.HostStatus{{HostReport: environment.HostReport{Name: "runner-1"}, Reachable: reachable}}
		require.NoError(t, watcher.Run(t.Context()))
	}

	tick(true, 0)
	require.Equal(t, []string{hostGroup("runner-1")}, inbox.resolved, "a stale item from before a restart is settled")
	tick(false, 30*time.Second)
	tick(false, time.Minute)
	require.Empty(t, inbox.published, "a short outage is not news")
	tick(false, time.Minute)
	require.Len(t, inbox.published, 1)
	require.Equal(t, []model.UserID{admin}, inbox.published[0].Recipients)
	require.Equal(t, map[string]string{paramHost: "runner-1"}, inbox.published[0].Notification.Params)
	tick(false, 30*time.Second)
	require.Len(t, inbox.published, 2, "the outage stays reported, even if another node settled it")
	require.Equal(t, inbox.published[0].Notification.GroupKey, inbox.published[1].Notification.GroupKey,
		"the open group keeps one item")
	tick(true, 30*time.Second)
	require.Equal(t, []string{hostGroup("runner-1"), hostGroup("runner-1")}, inbox.resolved)
	tick(true, 30*time.Second)
	require.Len(t, inbox.resolved, 2, "a host that stays up settles nothing more")
}

type fakeHosts struct{ statuses []environment.HostStatus }

func (h *fakeHosts) Inventory(context.Context) []environment.HostStatus { return h.statuses }

func TestFailingMailIsReportedOnlyWhileTheNewestDeliveryFailed(t *testing.T) {
	admin := model.NewUserID()
	inbox := &fakeInbox{candidates: []model.UserID{admin}}
	service, _ := newTestService(t, inbox, accesstest.Options{Grants: []accesstest.Grant{
		{UserID: admin, Actions: []model.Action{model.ActionMailView}},
	}})
	delivery := model.NewMailDeliveryID()
	event, err := model.NewDomainEvent(model.DomainEventTopicMailDeliveryFailed, model.NowUTC(),
		model.MailDeliveryOutcome{DeliveryID: delivery})
	require.NoError(t, err)
	recovery := service.mailRecoveryTask().Runner

	require.NoError(t, service.onMailFailed(t.Context(), *event))
	require.Empty(t, inbox.published, "a failure handled after a later delivery was accepted is old news")

	inbox.mailFailing = true
	require.NoError(t, service.onMailFailed(t.Context(), *event))
	require.NoError(t, recovery.Run(t.Context()))
	require.Len(t, inbox.published, 1)
	require.True(t, inbox.published[0].Renotify, "another failure is unread again")
	require.Equal(t, map[string]string{paramDelivery: delivery.String()}, inbox.published[0].Notification.Params,
		"each failure is new news, and the same one delivered twice is not")
	require.Empty(t, inbox.resolved, "mail still failing stays reported")

	inbox.mailFailing = false
	require.NoError(t, recovery.Run(t.Context()))
	require.Equal(t, []string{mailFailingGroup}, inbox.resolved)
}

func TestHostResolutionRetriesAfterAnUncertainWrite(t *testing.T) {
	t.Parallel()
	for _, reported := range []bool{false, true} {
		inbox := &fakeInbox{resolveErr: context.DeadlineExceeded}
		service, _ := newTestService(t, inbox, accesstest.Options{})
		hosts := &fakeHosts{statuses: []environment.HostStatus{{HostReport: environment.HostReport{Name: "runner"}, Reachable: true}}}
		watcher := service.hostWatcherTask(hosts).Runner.(*hostWatcher)
		watcher.seen["runner"], watcher.reported["runner"] = reported, reported
		require.ErrorIs(t, watcher.Run(t.Context()), context.DeadlineExceeded)
		inbox.resolveErr = nil
		require.NoError(t, watcher.Run(t.Context()))
		require.NoError(t, watcher.Run(t.Context()))
		require.Equal(t, []string{hostGroup("runner"), hostGroup("runner")}, inbox.resolved)
	}
}
