// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package jobs

import (
	"time"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/delivery"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

// ProfilePictureModule registers picture generation and the user view's
// membership subscriber.
func ProfilePictureModule(
	users *user.Service,
	persistence store.UserStore,
	proposals *DefaultProfilePictureJobs,
	queue store.JobStore,
	now func() time.Time,
) job.Module {
	module := job.Module{Jobs: []job.Registration{
		NewDefaultProfilePicture(users),
		NewDefaultProfilePictureReconciliation(persistence, proposals, queue, now),
	}}
	if users != nil {
		module.Subscriptions = []events.Subscription{users.ClassMembershipSubscription()}
	}
	return module
}

// FilesModule registers the cleanup of expired file and workspace content.
func FilesModule(deps FilePurgeDependencies) job.Module {
	return job.Module{Jobs: []job.Registration{NewFilePurge(deps)}}
}

// SittingModuleDependencies are the use cases and stores used by sitting jobs.
type SittingModuleDependencies struct {
	Sittings     *sitting.Service
	Submission   *submission.Service
	Persistence  store.ExamSittingStore
	Mail         *mail.SittingComposer
	ScheduleMail sitting.ScheduleMail
	Queue        store.JobStore
	Now          func() time.Time
}

// SittingModule registers delivery scheduling, closure, recovery and views.
func SittingModule(deps SittingModuleDependencies) job.Module {
	module := job.Module{
		Jobs: []job.Registration{
			NewExamSittingLifecycle(deps.Sittings),
			NewExamSittingSealing(deps.Sittings, deps.Submission, deps.Queue, deps.Now, model.NewJobID),
			NewExamSittingLifecycleRecovery(deps.Sittings, deps.Queue, deps.Now),
			NewSittingMailExpansion(deps.Persistence, deps.Mail),
		},
		Tasks: []job.PeriodicTask{NewSittingMailReconciliationTask(deps.Persistence, deps.ScheduleMail)},
	}
	if deps.Sittings != nil {
		module.Subscriptions = []events.Subscription{deps.Sittings.ClassMembershipSubscription()}
	}
	return module
}

// AttemptModule registers lease and delivery expiry.
func AttemptModule(participations *participation.Service, deliveries *delivery.Service) job.Module {
	return job.Module{Tasks: []job.PeriodicTask{NewExamAttemptExpiryTask(participations, deliveries)}}
}

// ExamExportModule registers export production and expired artifact cleanup.
func ExamExportModule(
	exports *exam.Exports,
	persistence store.ExamExportStore,
	content ExamExportPurger,
	queue store.JobStore,
	now func() time.Time,
) job.Module {
	return job.Module{Jobs: []job.Registration{
		NewExamExportBuild(exports),
		NewExamExportCleanup(persistence, content, queue, now),
	}}
}

// MailModule registers delivery, cleanup, rekeying and maintenance monitoring.
func MailModule(deps MailDeliveryDependencies, sittings store.ExamSittingStore, keys *secretseal.Sealer, queue store.JobStore) job.Module {
	module := job.Module{Jobs: []job.Registration{
		NewMailDelivery(deps),
		NewMailCredentialDelivery(deps),
		NewMailCleanup(deps.Deliveries, sittings, deps.Recorder, queue, deps.Now),
		NewMailRekey(deps.Deliveries, keys),
	}}
	if deps.Deliveries != nil && deps.Sender != nil {
		module.Tasks = []job.PeriodicTask{{
			Name:     "mail-maintenance-monitor",
			Interval: time.Minute,
			Runner: mail.MaintenanceMonitor{
				Mail: deps.Deliveries, Sender: deps.Sender, Health: deps.Health, Recorder: deps.Recorder, Now: deps.Now,
			},
		}}
	}
	return module
}

// OperationsModule registers shared maintenance and committed operator hints.
func OperationsModule(
	outcomes store.CommandOutcomeStore,
	queue store.JobStore,
	recorder job.Recorder,
	changes *JobChangePublisher,
	now func() time.Time,
) job.Module {
	module := job.Module{
		Jobs:  []job.Registration{NewCommandOutcomeCleanup(outcomes, queue, now)},
		Tasks: []job.PeriodicTask{NewLostAttemptSweepTask(queue, recorder)},
	}
	if changes != nil {
		module.Observers = []job.ChangeListener{changes}
	}
	return module
}
