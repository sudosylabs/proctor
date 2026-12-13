// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/administration"
	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/onboarding"
	"github.com/sudosylabs/proctor/server/store"
)

// jobRuntime's fields are all nil in a graph without a job store, and mail
// is nil without a mail store.
type jobRuntime struct {
	engine     *job.Engine
	operations *job.Operations
	mail       *mail.Operations
}

func newJobRuntime(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
	wake *job.Waker,
	modules []job.Module,
) (jobRuntime, error) {
	if deps.Store.Job() == nil {
		return jobRuntime{}, nil
	}

	// Enabled workers must be able to open every active payload before the
	// runtime starts. Disabled workers suppress payloads before decryption,
	// so an absent or retired ring must not block that convergence.
	if deps.Store.Mail() != nil && deps.MailDeliverySender != nil && deps.MailDeliverySender.Enabled() {
		if err := ValidateActiveMailPayloadKeys(context.Background(), deps.Store.Mail(), deps.MailSecretSealer); err != nil {
			return jobRuntime{}, err
		}
	}

	definitions, err := buildApplicationJobDefinitions(deps.Store, time.Now, modules, deps.ObserveDomainEventRecovery)
	if err != nil {
		return jobRuntime{}, err
	}
	engine, err := job.New(job.Dependencies{
		Store:         deps.Store.Job(),
		Descriptors:   definitions.descriptors,
		NodeID:        deps.NodeID,
		Diagnostics:   deps.RecoveryDiagnostics,
		Recorder:      deps.JobRecorder,
		Tracer:        deps.JobTracer,
		Policy:        job.Policy{BackstopInterval: 30 * time.Second},
		Notifications: deps.JobNotifications,
		Recurrences:   definitions.recurrences,
		PeriodicTasks: definitions.periodicTasks,
		Waker:         wake,
		Observers:     definitions.observers,
	})
	if err != nil {
		return jobRuntime{}, err
	}

	var mailOperations *mail.Operations
	if deps.Store.Mail() != nil {
		mailOperations, err = mail.NewOperations(mail.OperationsDependencies{
			CurrentPreparation:      deps.CurrentMailPreparation,
			Mail:                    deps.Store.Mail(),
			Users:                   deps.Store.User(),
			Authorization:           mail.InstitutionAuthorization{Authorizer: authorizer, Institutions: deps.Store.Institution()},
			Audit:                   shared.audit,
			Attempts:                shared.attempts,
			Renderer:                deps.MailTemplateRenderer,
			Sender:                  deps.MailDeliverySender,
			Metrics:                 deps.MailMetricsReader,
			Sealer:                  deps.MailSecretSealer,
			RecentAuthenticationTTL: deps.RecentAuthenticationTTL, CurrentRecentTTL: deps.CurrentRecentTTL,
			Now:             time.Now,
			InstitutionName: newInstitutionName(deps),
			RekeyJobs:       deps.Store.Job(),
			Wake:            engine.Wake,
		})
		if err != nil {
			return jobRuntime{}, err
		}
	}

	operations, err := job.NewOperations(job.OperationsDependencies{
		Jobs:                    engine,
		Authorization:           job.InstitutionAuthorization{Authorizer: authorizer, Institutions: deps.Store.Institution()},
		Audit:                   shared.audit,
		Users:                   deps.Store.User(),
		ExamExports:             deps.Store.ExamExport(),
		RecentAuthenticationTTL: deps.RecentAuthenticationTTL, CurrentRecentTTL: deps.CurrentRecentTTL,
		Now: time.Now,
	})
	if err != nil {
		return jobRuntime{}, err
	}

	return jobRuntime{engine: engine, operations: operations, mail: mailOperations}, nil
}

// ValidateActiveMailPayloadKeys verifies that a node can still deliver queued mail with a proposed ring.
func ValidateActiveMailPayloadKeys(ctx context.Context, persistence store.MailStore, sealer interface {
	HasKey(string) bool
	PrimaryKeyID() string
}) error {
	if persistence == nil {
		return errors.New("mail payload-key persistence is unavailable")
	}

	state, err := persistence.InspectKeyState(ctx)
	if err != nil {
		return fmt.Errorf("inspect active mail payload keys: %w", err)
	}
	if state == nil {
		return errors.New("mail payload-key state is unavailable")
	}

	if state.RequiredPrimaryKeyID != "" {
		if sealer == nil {
			return fmt.Errorf("required mail primary key %s is unavailable", state.RequiredPrimaryKeyID)
		}
		if primary := sealer.PrimaryKeyID(); primary != state.RequiredPrimaryKeyID && !state.PrimaryPromotionAllowed {
			return fmt.Errorf("configured mail primary key %s does not match required primary key %s", primary, state.RequiredPrimaryKeyID)
		}
		if !sealer.HasKey(state.RequiredPrimaryKeyID) {
			return fmt.Errorf("required mail primary key %s is unavailable", state.RequiredPrimaryKeyID)
		}
	}

	if len(state.Active) == 0 {
		return nil
	}
	if sealer == nil {
		return errors.New("active mail payload key ring is unavailable")
	}

	for _, usage := range state.Active {
		if !sealer.HasKey(usage.KeyID) {
			return fmt.Errorf("active mail payload key %s is unavailable for %d references", usage.KeyID, usage.ActiveReferences)
		}
	}

	return nil
}

type applicationJobDefinitions struct {
	descriptors   []job.Descriptor
	recurrences   []job.Recurrence
	periodicTasks []job.PeriodicTask
	observers     []job.ChangeListener
}

func buildApplicationJobDefinitions(
	catalog store.Catalog,
	now func() time.Time,
	modules []job.Module,
	observeRecovery func(store.DomainEventRecovery),
) (applicationJobDefinitions, error) {
	var registrations []job.Registration
	var subscriptions []events.Subscription
	var definitions applicationJobDefinitions
	for _, module := range modules {
		registrations = append(registrations, module.Jobs...)
		subscriptions = append(subscriptions, module.Subscriptions...)
		definitions.periodicTasks = append(definitions.periodicTasks, module.Tasks...)
		definitions.observers = append(definitions.observers, module.Observers...)
	}
	dispatcher, err := events.NewDispatcher(subscriptions)
	if err != nil {
		return applicationJobDefinitions{}, err
	}
	outbox := catalog.DomainEvent()
	registrations = append(registrations, jobs.NewDomainEventDispatch(outbox, dispatcher))
	definitions.periodicTasks = append(definitions.periodicTasks, jobs.NewDomainEventRecoveryTask(outbox, observeRecovery))
	definitions.descriptors, definitions.recurrences = job.SplitRegistrations(registrations)

	// History cleanup must see retention policies from all registered jobs.
	queue := catalog.Job()
	cleanup := jobs.NewJobHistoryCleanup(queue, queue, now, definitions.descriptors)
	definitions.descriptors = append(definitions.descriptors, cleanup.Descriptor)
	definitions.recurrences = append(definitions.recurrences, *cleanup.Recurrence)
	return definitions, nil
}

func newFileModule(deps Dependencies, now func() time.Time) job.Module {
	return jobs.FilesModule(jobs.FilePurgeDependencies{
		Files: deps.Store.File(), Content: deps.FileContent,
		StarterWorkspaces: deps.Store.ExamStarterWorkspace(), StarterWorkspaceContent: deps.FileContent,
		AttemptWorkspaces: deps.Store.ExamAttemptWorkspace(), AttemptWorkspaceContent: deps.FileContent,
		Jobs: deps.Store.Job(), Now: now,
	})
}

func newMailModule(deps Dependencies, shared sharedMechanics, changes *jobs.JobChangePublisher, now func() time.Time) job.Module {
	var notices jobs.MailDeliveryChanges
	if changes != nil {
		notices = changes
	}
	return jobs.MailModule(jobs.MailDeliveryDependencies{
		Changes: notices, Deliveries: deps.Store.Mail(), Sender: deps.MailDeliverySender,
		Sealer: deps.MailSecretSealer, Recorder: deps.MailDeliveryRecorder,
		Health: shared.mailHealth, Relevance: mail.DeliveryIsRelevant, Now: now,
	}, deps.Store.ExamSitting(), deps.MailSecretSealer, deps.Store.Job())
}

// administrationCountsDependencies leaves out the counts of services a
// reduced test graph lacks.
func administrationCountsDependencies(onboardingPorts onboarding.Ports, runtime jobRuntime, identities *identity.Service) administration.CountsDependencies {
	deps := administration.CountsDependencies{
		PendingInvitations:    onboardingPorts.CountPendingInvitations,
		OpenOnboardingImports: onboardingPorts.CountOpenImports,
	}
	if identities != nil {
		deps.OpenSittings = identities.CountOpenSittings
	}
	if runtime.operations != nil {
		deps.RecentJobFailures = runtime.operations.CountRecentJobFailures
	}
	if runtime.mail != nil {
		deps.FailedMailDeliveries = runtime.mail.CountFailedMailDeliveries
	}
	return deps
}

func newJobChangePublisher(deps Dependencies, shared sharedMechanics) *jobs.JobChangePublisher {
	institution := deps.Store.Institution()
	if institution == nil {
		return nil
	}
	return jobs.NewJobChangePublisher(shared.realtime, institution)
}
