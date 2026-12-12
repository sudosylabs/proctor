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
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/delivery"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/effects"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	attemptworkspace "github.com/sudosylabs/proctor/server/app/exam/attempt/workspace"
	"github.com/sudosylabs/proctor/server/app/exam/correction"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/app/exam/resource"
	"github.com/sudosylabs/proctor/server/app/exam/review"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/exam/workspace"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

type examServices struct {
	authoring              *exam.Authoring
	copies                 *exam.Copier
	publication            *exam.Publication
	sittings               *sitting.Service
	attempts               attemptServices
	attemptWorkspace       *attemptworkspace.Service
	reviews                *review.Service
	records                *exam.Records
	exports                *exam.Exports
	resources              *resource.Service
	corrections            *correction.Service
	starterWorkspaces      *workspace.Service
	sittingMail            *mail.SittingComposer
	sittingMailPreparation sitting.ScheduleMail
}

func newExamServices(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
	desktopBuilds *identity.Service,
) (examServices, error) {
	var built examServices
	var err error
	if built.authoring, err = newExamAuthoring(deps, shared, authorizer); err != nil {
		return examServices{}, err
	}
	if built.copies, err = exam.NewCopier(exam.CopierDependencies{
		Persistence:       deps.Store.ExamAuthoring(),
		Resources:         deps.Store.ExamResource(),
		StarterWorkspaces: deps.Store.ExamStarterWorkspace(),
		Memberships:       deps.Store.AcademicUnitMember(),
		Content:           deps.FileContent,
		Authorizer:        authorizer,
		Auditor:           shared.audit,
		Publisher:         shared.realtime,
		Now:               time.Now,
		NewID:             model.NewExamID,
	}); err != nil {
		return examServices{}, err
	}
	if built.sittingMail, err = newSittingMail(deps); err != nil {
		return examServices{}, err
	}
	if built.publication, err = newExamPublication(deps, shared, authorizer); err != nil {
		return examServices{}, err
	}

	built.sittingMailPreparation = sitting.ScheduleMail{
		Composer:  built.sittingMail,
		Revisions: deps.Store.ExamRevision(),
		Classes:   deps.Store.Class(),
	}
	if built.sittings, err = newSittings(deps, shared, authorizer, built.sittingMailPreparation); err != nil {
		return examServices{}, err
	}
	if built.attempts, err = newAttempts(deps, shared, built.sittings, desktopBuilds); err != nil {
		return examServices{}, err
	}
	if built.attemptWorkspace, err = attemptworkspace.New(attemptworkspace.Dependencies{
		Persistence: deps.Store.ExamAttemptWorkspace(), Starter: deps.Store.ExamAttemptView(),
		Auditor: shared.audit, Publisher: shared.realtime, Content: deps.FileContent, Now: time.Now,
		NewEntry: model.NewAttemptWorkspaceEntryID, NewObject: model.NewAttemptWorkspaceObjectID,
		NewVersion: model.NewWorkspaceContentVersion, Observers: deps.WorkspaceObservers,
	}); err != nil {
		return examServices{}, err
	}
	if built.reviews, err = newReviews(deps, shared, built.sittings); err != nil {
		return examServices{}, err
	}
	if built.resources, err = newExamResources(deps, shared, authorizer); err != nil {
		return examServices{}, err
	}
	if built.corrections, err = newCorrections(deps, shared, authorizer); err != nil {
		return examServices{}, err
	}
	if built.starterWorkspaces, err = newStarterWorkspaces(deps, shared, authorizer); err != nil {
		return examServices{}, err
	}
	if built.records, err = newExamRecords(deps, shared, authorizer); err != nil {
		return examServices{}, err
	}
	if built.exports, err = newExamExports(deps, shared, authorizer); err != nil {
		return examServices{}, err
	}

	return built, nil
}

func newExamAuthoring(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
) (*exam.Authoring, error) {
	return exam.NewAuthoring(exam.AuthoringDependencies{
		Persistence:       deps.Store.ExamAuthoring(),
		Memberships:       deps.Store.AcademicUnitMember(),
		Users:             deps.Store.User(),
		Sittings:          deps.Store.ExamSitting(),
		Mail:              shared.mail,
		Authorizer:        authorizer,
		Auditor:           shared.audit,
		Publisher:         shared.examChanges,
		Authorization:     shared.security,
		Now:               time.Now,
		NewID:             model.NewExamID,
		InstitutionOrigin: deps.PublicURL,
		Operational:       deps.OperationalRecorder,
	})
}

func newSittingMail(deps Dependencies) (*mail.SittingComposer, error) {
	return newSittingMailPreparer(
		deps.CurrentMailPreparation,
		deps.MailTemplateRenderer,
		deps.MailDeliverySender,
		deps.MailSecretSealer,
		time.Now,
		newInstitutionName(deps),
	)
}

// newSittingMailPreparer takes an explicit clock so its tests can freeze
// time.
func newSittingMailPreparer(
	current mail.CurrentPreparation,
	renderer *mail.TemplateRenderer,
	sender mail.Sender,
	sealer *secretseal.Sealer,
	now func() time.Time,
	institution func() string,
) (*mail.SittingComposer, error) {
	return mail.NewSittingComposer(mail.SittingComposerDependencies{
		Current:     current,
		Renderer:    renderer,
		Sender:      sender,
		Sealer:      sealer,
		Now:         now,
		Institution: institution,
	})
}

func newExamPublication(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
) (*exam.Publication, error) {
	return exam.NewPublication(exam.PublicationDependencies{
		Persistence:       deps.Store.ExamRevision(),
		Access:            deps.Store.ExamAuthoring(),
		Memberships:       deps.Store.AcademicUnitMember(),
		Content:           deps.FileContent,
		Authorizer:        authorizer,
		Auditor:           shared.audit,
		Publisher:         shared.realtime,
		Now:               time.Now,
		NewID:             model.NewExamRevisionID,
		InstitutionOrigin: deps.PublicURL,
		ExecutionEnabled:  deps.ExecutionEnabled, CurrentExecutionEnabled: deps.CurrentExecutionEnabled,
		AssistantEnabled:   deps.AssistantEnabled,
		CurrentAssistant:   deps.assistantAvailability,
		AssistantProviders: assistant.ProviderNames(deps.AssistantProviders),
		Operational:        deps.OperationalRecorder,
	})
}

func newSittings(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
	scheduleMail sitting.ScheduleMail,
) (*sitting.Service, error) {
	return sitting.New(sitting.Dependencies{
		Persistence: deps.Store.ExamSitting(),
		Access:      deps.Store.ExamAuthoring(),
		Memberships: deps.Store.AcademicUnitMember(),
		Authorizer:  authorizer,
		Auditor:     shared.audit,
		Publisher:   shared.examChanges,
		Jobs:        sittingLifecycleJobs(deps),
		Mail:        scheduleMail,
		Now:         time.Now,
		NewID:       model.NewExamSittingID,
		Operational: deps.OperationalRecorder,
	})
}

type attemptServices struct {
	views         *attempt.Service
	participation *participation.Service
	integrity     *integrity.Service
	delivery      *delivery.Service
	submission    *submission.Service
	evidenceHints *realtime.ThrottledPublisher
}

func newAttempts(
	deps Dependencies,
	shared sharedMechanics,
	sittings *sitting.Service,
	desktopBuilds *identity.Service,
) (attemptServices, error) {
	attemptView := deps.Store.ExamAttemptView()
	participationStore := deps.Store.ExamAttemptParticipation()
	supervision := deps.Store.ExamAttemptSupervision()
	screenClips := deps.Store.ExamAttemptScreenClip()
	sittingStore := deps.Store.ExamSitting()
	focusLoss := deps.Store.ExamFocusLoss()
	preflights := deps.Store.SecurityPreflight()
	native := deps.Store.NativeDelivery()
	browser := deps.Store.BrowserDelivery()
	budget := deps.Store.DeliveryBudget()
	submissions := deps.Store.ExamSubmission()
	if focusLoss == nil || preflights == nil || native == nil || browser == nil || budget == nil || screenClips == nil {
		return attemptServices{}, errors.New("Exam Attempt dependencies are required")
	}

	views, err := attempt.New(attempt.Dependencies{
		Persistence: attemptView, Sittings: sittingStore, Managers: sittings,
		Auditor: shared.audit, Content: deps.FileContent, DesktopBuilds: desktopBuilds, Now: time.Now,
	})
	if err != nil {
		return attemptServices{}, err
	}
	hints, err := realtime.NewThrottledPublisher(shared.examChanges, effects.EvidenceHintWindow, nil, nil)
	if err != nil {
		return attemptServices{}, err
	}
	participants, err := participation.New(participation.Dependencies{
		Attempts: participationStore, Supervision: supervision, AttemptViews: attemptView,
		Sittings: sittingStore, SittingAccess: sittings,
		Auditor: shared.audit, Publisher: shared.examChanges, Security: shared.security,
		Bindings: shared.realtime, EnvironmentWaker: deps.EnvironmentWaker,
		Environments: deps.Store.AttemptEnvironment(), CandidatePresentation: views.GetCandidateCorrectionPresentation,
		EvidenceHints: hints, DesktopBuilds: desktopBuilds, Now: time.Now,
		Operational: deps.OperationalRecorder, EnterLiveControl: views.EnterLiveControl,
		NewAttempt: model.NewExamAttemptID, NewWorkspace: model.NewExamAttemptWorkspaceID,
		NewParticipation: model.NewAttemptParticipationID, NewConnection: model.NewAttemptConnectionID,
		NewEvidence: model.NewIntegrityEvidenceID, NewFlag: model.NewIntegrityFlagID, NewSuspension: model.NewAttemptSuspensionID,
	})
	if err != nil {
		return attemptServices{}, err
	}
	seals, err := submission.New(submission.Dependencies{
		Persistence: submissions, Attempts: attemptView, Sittings: sittingStore, Managers: sittings,
		Auditor: shared.audit, Publisher: shared.examChanges, Bindings: shared.realtime,
		Content: deps.FileContent, Settler: environmentSettler(deps), Operational: deps.OperationalRecorder,
		Mail: submission.ReceiptMail{
			Composer: shared.mail, Users: deps.Store.User(), Sittings: sittingStore, Revisions: deps.Store.ExamRevision(),
		},
		NewSubmission: model.NewSubmissionID, NewReceiptCode: model.NewSubmissionReceiptCode,
		NewDomainEvent: model.NewDomainEventID, NewJob: model.NewJobID,
	})
	if err != nil {
		return attemptServices{}, err
	}
	integrityEffects := effects.Integrity{Publisher: shared.examChanges, Bindings: shared.realtime, Hints: hints}
	deliveries := delivery.New(delivery.Dependencies{
		Native: native, Browser: browser, Budget: budget,
		Auditor: shared.audit, Publisher: shared.examChanges, Effects: integrityEffects,
		DesktopBuilds: desktopBuilds, Operational: deps.OperationalRecorder, Now: time.Now,
		EnterControl: views.EnterDeliveryControl,
	})
	integrityService := integrity.New(integrity.Dependencies{
		Effects: integrityEffects, AttemptViews: attemptView, Participation: participationStore, ScreenClips: screenClips,
		Sittings: sittingStore, FocusLoss: focusLoss,
		SecurityPreflight: preflights, BrowserDelivery: browser, DeliveryBudget: budget,
		Managers:     integrity.SittingManagerAuthorizer{Sittings: sittings, Submissions: submissions},
		ManagerAudit: shared.audit, Auditor: shared.audit.MutationAudit(), Content: deps.FileContent,
		Publisher: shared.examChanges, Operational: deps.OperationalRecorder, Now: time.Now,
		NewEvidence: model.NewIntegrityEvidenceID, NewFlag: model.NewIntegrityFlagID, NewSuspension: model.NewAttemptSuspensionID,
		NewFocusLossSignal: model.NewFocusLossSignalID, NewDiscrepancy: model.NewIntegrityDiscrepancyID,
		EnterLiveControl: views.EnterLiveControl, EnterDeliveryControl: views.EnterDeliveryControl,
		ResolveDesktopBuild: func(ctx context.Context, principal model.Principal) (model.DesktopBuildTuple, int64, error) {
			build, err := desktopBuilds.ResolveAttemptDesktopBuild(ctx, principal)
			return build.Build, build.CompatibilityPolicyRevision, err
		},
		CandidateCapabilities: func(ctx context.Context, inv invocation.Invocation, proof participation.CandidateAccess) (store.CandidateRuntimeCapabilities, error) {
			presentation, err := views.GetCandidateExamPresentation(ctx, inv, proof)
			return presentation.RuntimeCapabilities, err
		},
		BrowserDeliveryFailure: deliveries.BrowserDeliveryFailure,
	})
	return attemptServices{
		views: views, participation: participants, integrity: integrityService,
		delivery: deliveries, submission: seals, evidenceHints: hints,
	}, nil
}

func newReviews(deps Dependencies, shared sharedMechanics, sittings *sitting.Service) (*review.Service, error) {
	resultReleaseMail := review.ResultReleaseMail{
		Composer:  shared.mail,
		Users:     deps.Store.User(),
		Sittings:  deps.Store.ExamSitting(),
		Revisions: deps.Store.ExamRevision(),
	}
	return review.New(review.Dependencies{
		Persistence: deps.Store.ExamIntegrityReview(),
		Authorizer: review.SittingManagerAuthorizer{
			Reviews:  deps.Store.ExamIntegrityReview(),
			Sittings: sittings,
			Audit:    shared.audit,
		},
		Auditor:       shared.audit,
		Publisher:     shared.examChanges,
		Mail:          resultReleaseMail,
		Now:           time.Now,
		NewReviewID:   model.NewSubmissionReviewID,
		NewDecisionID: model.NewIntegrityReviewDecisionID,
		Transcripts:   deps.Store.AssistantTranscript(),
		Environments:  deps.Store.AttemptEnvironment(),
	})
}

func newExamResources(deps Dependencies, shared sharedMechanics, authorizer *access.Authorizer) (*resource.Service, error) {
	return resource.New(resource.Dependencies{
		Persistence:   deps.Store.ExamResource(),
		Access:        deps.Store.ExamAuthoring(),
		Memberships:   deps.Store.AcademicUnitMember(),
		Authorizer:    authorizer,
		Auditor:       shared.audit,
		Publisher:     shared.realtime,
		Content:       deps.FileContent,
		Now:           time.Now,
		NewResourceID: model.NewExamResourceID,
		NewEntryID:    model.NewFileEntryID,
		NewRevisionID: model.NewFileRevisionID,
		NewLeaseID:    model.NewUploadLeaseID,
	})
}

func newCorrections(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
) (*correction.Service, error) {
	return correction.New(correction.Dependencies{
		Persistence:       deps.Store.ExamCorrection(),
		Revisions:         deps.Store.ExamRevision(),
		Sittings:          deps.Store.ExamSitting(),
		Access:            deps.Store.ExamAuthoring(),
		Memberships:       deps.Store.AcademicUnitMember(),
		Authorizer:        authorizer,
		Auditor:           shared.audit,
		Publisher:         shared.examChanges,
		Content:           deps.FileContent,
		Now:               time.Now,
		NewStageID:        model.NewExamCorrectionResourceStageID,
		NewResourceID:     model.NewExamResourceID,
		NewEntryID:        model.NewFileEntryID,
		NewFileRevisionID: model.NewFileRevisionID,
		NewLeaseID:        model.NewUploadLeaseID,
		NewRenditionID:    model.NewFileRenditionID,
		NewExamRevisionID: model.NewExamRevisionID,
		InstitutionOrigin: deps.PublicURL,
	})
}

func newStarterWorkspaces(deps Dependencies, shared sharedMechanics, authorizer *access.Authorizer) (*workspace.Service, error) {
	return workspace.New(workspace.Dependencies{
		Persistence: deps.Store.ExamStarterWorkspace(),
		Access:      deps.Store.ExamAuthoring(),
		Memberships: deps.Store.AcademicUnitMember(),
		Authorizer:  authorizer,
		Auditor:     shared.audit,
		Content:     deps.FileContent,
		Publisher:   shared.realtime,
		Now:         time.Now,
		NewEntryID:  model.NewStarterWorkspaceEntryID,
		NewObjectID: model.NewStarterWorkspaceObjectID,
		NewVersion:  model.NewWorkspaceContentVersion,
	})
}

func newExamRecords(deps Dependencies, shared sharedMechanics, authorizer *access.Authorizer) (*exam.Records, error) {
	return exam.NewRecords(exam.RecordsDependencies{
		Persistence: deps.Store.ExamRecords(),
		Access:      deps.Store.ExamAuthoring(),
		Memberships: deps.Store.AcademicUnitMember(),
		Authorizer:  authorizer,
		Auditor:     shared.audit,
		RecentTTL:   deps.RecentAuthenticationTTL, CurrentRecentTTL: deps.CurrentRecentTTL,
		Now:       time.Now,
		NewHoldID: model.NewRetentionHoldID,
		Publisher: shared.realtime,
	})
}

func newExamExports(deps Dependencies, shared sharedMechanics, authorizer *access.Authorizer) (*exam.Exports, error) {
	return exam.NewExports(exam.ExportsDependencies{
		Persistence: deps.Store.ExamExport(),
		Access:      deps.Store.ExamAuthoring(),
		Memberships: deps.Store.AcademicUnitMember(),
		Authorizer:  authorizer,
		Auditor:     shared.audit,
		Content:     deps.FileContent,
		Now:         time.Now,
		NewID:       model.NewExamExportID,
		NewJobID:    model.NewJobID,
	})
}

// attemptEnvironmentSettleBudget bounds how long a seal waits for an
// execution environment to settle.
const attemptEnvironmentSettleBudget = 5 * time.Second

// sittingLifecycleJobs delays a closing sitting's sealing job by the settle
// budget when the installation runs execution environments.
func sittingLifecycleJobs(deps Dependencies) jobs.ExamSittingLifecycleJobFactory {
	factory := jobs.NewExamSittingLifecycleJobFactory(time.Now, model.NewJobID)
	if deps.ExecutionEnabled || deps.EnvironmentHosts != nil {
		factory = factory.WithSettleBudget(attemptEnvironmentSettleBudget)
	}
	return factory
}

func environmentSettler(deps Dependencies) submission.EnvironmentSettler {
	if deps.Store.AttemptEnvironment() == nil || deps.EnvironmentSettles == nil {
		return nil
	}
	settler, err := environment.NewSettler(environment.SettlerDependencies{
		Environments:  deps.Store.AttemptEnvironment(),
		Waker:         deps.EnvironmentWaker,
		Signals:       deps.EnvironmentSettles,
		Budget:        attemptEnvironmentSettleBudget,
		NewEvidenceID: model.NewIntegrityEvidenceID,
		Report:        deps.EnvironmentDiagnostics,
	})
	if err != nil {
		return nil
	}
	return settler
}

// newEnvironmentServices leaves both services disabled when the installation
// has no execution host or environment store.
func newEnvironmentServices(deps Dependencies, attempts *participation.Service) (*environment.Terminals, *environment.Previews, error) {
	environments := deps.Store.AttemptEnvironment()
	if deps.EnvironmentHosts == nil || environments == nil || attempts == nil {
		return nil, nil, nil
	}
	access, err := environment.NewAccess(environments, deps.EnvironmentHosts, environment.AttemptCandidates(attempts))
	if err != nil {
		return nil, nil, err
	}
	terminals, err := environment.NewTerminals(environment.TerminalsDependencies{
		Access: access, Evidence: deps.Store.ExamAttemptWorkspace(), Report: deps.EnvironmentDiagnostics,
	})
	if err != nil {
		return nil, nil, err
	}
	previews, err := environment.NewPreviews(environment.PreviewsDependencies{
		Access: access, Usage: environments, Report: deps.EnvironmentDiagnostics,
	})
	if err != nil {
		return nil, nil, err
	}
	return terminals, previews, nil
}

// newAssistant returns nil when the installation has the assistant off, so
// every assistant route answers exam.attempt.assistant_unavailable.
func newAssistant(deps Dependencies, shared sharedMechanics, attempts *attempt.Service, participants *participation.Service,
	workspaces *attemptworkspace.Service, terminals *environment.Terminals) (*assistant.Service, error) {
	if (deps.CurrentAssistant == nil && (!deps.AssistantEnabled || deps.AssistantGateway == nil)) || deps.Store.AssistantTranscript() == nil {
		return nil, nil
	}
	return assistant.New(assistant.Dependencies{
		Cluster:           deps.AssistantCluster,
		Transcripts:       deps.Store.AssistantTranscript(),
		Attempts:          attempts,
		Participation:     participants,
		Workspace:         workspaces,
		Terminals:         terminals,
		Providers:         deps.AssistantProviders,
		Gateway:           deps.AssistantGateway,
		CurrentProviders:  deps.CurrentAssistant,
		Limits:            deps.AssistantLimits,
		Auditor:           shared.audit,
		Publisher:         shared.realtime,
		Now:               time.Now,
		NewConversationID: model.NewAssistantConversationID,
		NewTurnID:         model.NewAssistantTurnID,
		NewCallID:         model.NewAssistantCallID,
		NewOwnerToken:     model.NewCredentialToken,
	})
}
