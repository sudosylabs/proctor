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

	"github.com/sudosylabs/proctor/server/app/academic"
	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/access/security"
	"github.com/sudosylabs/proctor/server/app/administration"
	"github.com/sudosylabs/proctor/server/app/allowedaction"
	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/exam/review"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/notification"
	"github.com/sudosylabs/proctor/server/app/onboarding"
	"github.com/sudosylabs/proctor/server/app/people"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/search"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings/drafttest"
	"github.com/sudosylabs/proctor/server/store"
)

// New builds the application graph. Only the module-root composition package
// calls it.
func New(deps Dependencies) (*App, error) {
	if err := validateApplicationDependencies(deps); err != nil {
		return nil, err
	}

	shared, err := newSharedMechanics(deps)
	if err != nil {
		return nil, err
	}

	authorizer, err := newAuthorizer(deps, shared)
	if err != nil {
		return nil, err
	}

	capabilities := identity.DeploymentCapabilities{
		Providers:  deps.Registry,
		Mail:       deps.MailDeliverySender,
		Health:     shared.mailHealth,
		MFAEnabled: deps.MFA.Enabled, LiveAuthentication: deps.LiveAuthentication,
	}
	administrations, err := newAdministration(deps, shared, authorizer, &capabilities)
	if err != nil {
		return nil, err
	}

	academics, err := newAcademic(deps, shared, authorizer)
	if err != nil {
		return nil, err
	}

	wake := job.NewWaker(deps.JobRecorder)
	queue := deps.Store.Job()
	users, err := newUsers(deps, shared, authorizer)
	if err != nil {
		return nil, err
	}

	admission := onboarding.NewExternalAdmission(onboarding.ExternalAdmissionDependencies{
		Invitations: deps.Store.Invitation(), Classes: deps.Store.Class(), AcademicUnits: deps.Store.AcademicUnit(),
		Mail: shared.mail, Publisher: shared.realtime, Authorization: shared.security, NodeID: deps.NodeID, Now: time.Now,
	})
	identities, err := newIdentity(deps, shared, authorizer, capabilities, admission, wake)
	if err != nil {
		return nil, err
	}

	exams, err := newExamServices(deps, shared, authorizer, identities)
	if err != nil {
		return nil, err
	}

	onboardings, onboardingPorts, err := newOnboarding(deps, shared, authorizer, identities, academics, administrations, users, wake)
	if err != nil {
		return nil, err
	}

	terminals, previews, err := newEnvironmentServices(deps, exams.attempts.participation)
	if err != nil {
		return nil, err
	}
	assistants, err := newAssistant(deps, shared, exams.attempts.views, exams.attempts.participation, exams.attemptWorkspace, terminals)
	if err != nil {
		return nil, err
	}
	var settingsService *configuration.Service
	if deps.SettingsSealer != nil {
		settingsService = configuration.New(deps.Store.Settings(), deps.SettingsSealer, authorizer, time.Now)
		settingsService.EnableDraftTests(configuration.DraftTests{
			PrepareReceipts: deps.MailTemplateRenderer.CheckReceipts,
			User:            deps.Store.User().Get, MailTo: drafttest.MailTo,
			Node: configuration.TestNode{ID: deps.NodeID, Hostname: deps.Hostname},
			Registry: drafttest.Registry{
				"Assistant":      drafttest.Assistant,
				"Authentication": drafttest.Authentication(deps.Store.MFA().InspectKeyState),
				"Mail":           drafttest.Mail,
				"Log":            drafttest.Log,
				"Metrics":        drafttest.Metrics(deps.MetricsServingAddress),
				"Execution":      drafttest.Execution,
				"Tracing":        drafttest.Tracing,
				"Localization":   drafttest.Validation,
				"FileContent":    drafttest.Validation,
				"Server":         drafttest.Server(deps.RunningSettings),
				"Cluster":        drafttest.Cluster(deps.RunningSettings),
				"Database":       drafttest.Database(deps.Store.Settings().DatabaseCapacity),
				"Cache":          drafttest.Redis,
				"VFS":            drafttest.FileStorage,
				"Plugins":        drafttest.Plugins(deps.CompiledPluginIDs, deps.ValidatePluginSecrets),
			},
			Account: shared.attempts.AccountSettingsTest,
		})
		settingsService.EnableAPI(configuration.Reads{
			Activity: deps.Store.SystemActivity(), Installation: deps.Store.Installation(), AccessPolicy: deps.Store.AccessPolicy(),
			ExecutionHosts: deps.ExecutionHostInventory,
		}, func(ctx context.Context, saved store.SettingsCategory) {
			ctx = context.WithoutCancel(ctx)
			installation, publishErr := deps.Store.Installation().Get(ctx)
			if publishErr == nil {
				var event realtime.Event
				event, publishErr = realtime.NewSettingsChangedEvent(installation.InstitutionID, config.Category(saved.Category), saved.Revision)
				if publishErr == nil {
					publishErr = shared.realtime.Publish(ctx, event)
				}
			}
			if publishErr != nil {
				shared.realtime.Report(ctx, "settings.changed", publishErr)
			}
		})
		notices := configuration.AdministratorNotices{
			Roles: deps.Store.Role(), Bindings: deps.Store.RoleBinding(), Users: deps.Store.User(),
			Mail: shared.mail, Delivery: deps.Store.Mail(), Wake: wake.Wake, Report: shared.realtime.Report,
		}
		settingsService.EnableAuditAndNotices(shared.audit, notices.Send)
		settingsService.SetRecentAuthenticationTTL(func() time.Duration {
			return deps.LiveAuthentication.Recent(deps.RecentAuthenticationTTL)
		})
		settingsService.EnableDeferred(configuration.DeferredWork{Jobs: deps.Store.Job(), Users: deps.Store.User(), Mail: shared.mail, Wake: wake.Wake})
	}
	notifications, err := notification.New(deps.Store.Notification(), authorizer, exams.sittings, shared.realtime)
	if err != nil {
		return nil, err
	}

	var runtime jobRuntime
	if queue != nil {
		now := time.Now
		assistantFacts := assistant.NewFacts(assistants, deps.Store.AssistantTranscript(), deps.KillSealedAssistantSessions, shared.realtime)
		changes := newJobChangePublisher(deps, shared)
		modules := []job.Module{
			assistantFacts.Module(),
			academics.Module(),
			jobs.UserModule(users),
			notifications.Module(deps.ExecutionHostInventory),
			jobs.SittingModule(jobs.SittingModuleDependencies{
				Sittings: exams.sittings, Submission: exams.attempts.submission, Persistence: deps.Store.ExamSitting(),
				Mail: exams.sittingMail, ScheduleMail: exams.sittingMailPreparation, Queue: queue, Now: now,
			}),
			environment.Module(deps.Store.AttemptEnvironment(), deps.EnvironmentWaker),
			jobs.AttemptModule(exams.attempts.participation, exams.attempts.delivery),
			jobs.ExamExportModule(exams.exports, deps.Store.ExamExport(), deps.FileContent, queue, now),
			newFileModule(deps, now),
			newMailModule(deps, shared, changes, now),
			identity.Module(deps.Store, secretseal.Live(func() *secretseal.Sealer {
				if p := deps.LiveAuthentication.Active(); p != nil {
					return p.Keys
				}
				return deps.MFASecretSealer
			}), func() time.Duration {
				if p := deps.LiveAuthentication.Active(); p != nil {
					return p.Sessions.RetiredRetention
				}
				return deps.Sessions.RetiredRetention
			}, now),
			onboardingPorts.Module(deps.Store, deps.FileContent, now),
			administrations.Module(deps.Store, deps.FileContent, shared.audit, shared.mail, now),
			shared.realtime.Module(deps.Store.RoleBinding()),
			jobs.OperationsModule(deps.Store.CommandOutcome(), deps.Store.RecentItem(), queue, deps.JobRecorder, changes, now),
		}
		if settingsService != nil {
			modules = append(modules, settingsService.DeferredModule())
		}
		runtime, err = newJobRuntime(deps, shared, authorizer, wake, modules)
		if err != nil {
			return nil, err
		}
	}

	searches := search.New(search.Dependencies{
		Authorizer: authorizer,
		Store:      deps.Store.Search(),
		Users:      deps.Store.User(),
		Recents:    deps.Store.RecentItem(),
		Exams:      exams.authoring,
		Now:        time.Now,
	})
	counts := administration.NewCounts(administrationCountsDependencies(onboardingPorts, runtime, identities))

	reviewAuthorization := review.SittingManagerAuthorizer{
		Reviews:  deps.Store.ExamIntegrityReview(),
		Sittings: exams.sittings,
		Audit:    shared.audit,
	}
	rules := []access.SubscriptionRule{
		exams.authoring.Subscription(),
		reviewAuthorization.Subscription(),
		authorizer.UserSubscription(deps.OperationalRecorder),
	}
	realtimeAdmission, err := NewRealtimeAdmission(RealtimeAdmissionDependencies{
		Principals:  identities,
		Authorizer:  authorizer,
		Operational: deps.OperationalRecorder,
		Rules:       append(rules, exams.sittings.Subscriptions()...),
	})
	if err != nil {
		return nil, err
	}

	return &App{
		Settings:             settingsService,
		Notifications:        notifications,
		ExamPeople:           people.New(deps.Store, authorizer).Reporting("exam.unavailable"),
		ReviewPeople:         people.New(deps.Store, authorizer).Reporting("exam.integrity_review.unavailable"),
		SittingPeople:        people.New(deps.Store, authorizer).Reporting("exam.sitting.unavailable"),
		AttemptPeople:        people.New(deps.Store, authorizer).Reporting("exam.attempt.unavailable"),
		InvitationPeople:     people.New(deps.Store, authorizer).Reporting("invitation.unavailable"),
		AdministrationPeople: people.New(deps.Store, authorizer).Reporting("administration.unavailable"),
		DesktopPolicyPeople:  people.New(deps.Store, authorizer).Reporting("desktop_compatibility_policy.unavailable"),
		OnboardingPeople:     people.New(deps.Store, authorizer).Reporting("onboarding_import.unavailable"),
		ProgressionPeople:    people.New(deps.Store, authorizer).Reporting("student_progression.unavailable"),
		Terminals:            terminals,
		Previews:             previews,
		Assistant:            assistants,
		Identity:             identities,
		Onboarding:           onboardings,
		Administration:       administrations,
		Academic:             academics,
		ExamAuthoring:        exams.authoring,
		ExamCopies:           exams.copies,
		ExamPublication:      exams.publication,
		Sittings:             exams.sittings,
		Attempts:             exams.attempts.views,
		AttemptParticipation: exams.attempts.participation,
		AttemptIntegrity:     exams.attempts.integrity,
		AttemptDelivery:      exams.attempts.delivery,
		AttemptSubmission:    exams.attempts.submission,
		attemptEvidenceHints: exams.attempts.evidenceHints,
		AttemptWorkspace:     exams.attemptWorkspace,
		Reviews:              exams.reviews,
		ExamRecords:          exams.records,
		ExamExports:          exams.exports,
		Resources:            exams.resources,
		Corrections:          exams.corrections,
		StarterWorkspaces:    exams.starterWorkspaces,
		Users:                users,
		Search:               searches,
		AllowedActions: allowedaction.New(allowedaction.Dependencies{
			Authorizer: authorizer, Users: deps.Store.User(), Invitations: deps.Store.Invitation(),
			MFAEnabled: func() bool { return deps.LiveAuthentication.MFAEnabled(deps.MFA.Enabled) },
		}),
		Counts:            counts,
		Realtime:          shared.realtime,
		ExamChanges:       shared.examChanges,
		RealtimeAdmission: realtimeAdmission,
		Jobs:              runtime.operations,
		Mail:              runtime.mail,
		jobEngine:         runtime.engine,
	}, nil
}

func validateApplicationDependencies(deps Dependencies) error {
	if deps.Store == nil {
		return errors.New("store is required")
	}
	if deps.Cache == nil {
		return errors.New("cache is required")
	}
	if deps.MailDeliverySender == nil {
		return errors.New("mail delivery sender is required")
	}
	if deps.MailTemplateRenderer == nil {
		return errors.New("mail template renderer is required")
	}
	if deps.Registry == nil {
		return errors.New("external provider registry is required")
	}
	if deps.FileContent == nil {
		return errors.New("file content is required")
	}
	if deps.NodeID == "" {
		return errors.New("node ID is required")
	}
	if deps.AuthenticationDiagnostics == nil {
		return errors.New("authentication diagnostics is required")
	}
	if deps.RealtimeDiagnostics == nil {
		return errors.New("realtime diagnostics is required")
	}
	if deps.RecoveryDiagnostics == nil {
		return errors.New("recovery diagnostics is required")
	}

	return nil
}

// sharedMechanics is what every area is built over. It exists only during
// New.
type sharedMechanics struct {
	hasher      *identity.PasswordHasher
	attempts    *identity.AttemptAccounting
	invalidator *identity.CacheInvalidator
	realtime    *realtime.Service
	examChanges *examnotify.Changes
	security    *identity.SecurityChanges
	audit       *access.Auditor
	mail        *mail.Composer
	mailHealth  *mail.Health
}

func newSharedMechanics(deps Dependencies) (sharedMechanics, error) {
	hasher, err := identity.NewPasswordHasher(identity.PasswordHasherDependencies{
		Settings: deps.Password,
		Recorder: deps.PasswordWorkRecorder,
	})
	if err != nil {
		return sharedMechanics{}, err
	}

	attempts, err := identity.NewAttemptAccounting(identity.AttemptAccountingDependencies{Cache: deps.Cache})
	if err != nil {
		return sharedMechanics{}, err
	}

	invalidator, err := identity.NewCacheInvalidator(identity.CacheInvalidatorDependencies{
		Cache:       deps.Cache,
		Diagnostics: deps.AuthenticationDiagnostics,
	})
	if err != nil {
		return sharedMechanics{}, err
	}

	delivery, err := realtime.NewDelivery(realtime.DeliveryDependencies{AuthenticationInvalidator: invalidator, Diagnostics: deps.RealtimeDiagnostics})
	if err != nil {
		return sharedMechanics{}, err
	}

	examSittings := deps.Store.ExamSitting()
	if examSittings == nil {
		return sharedMechanics{}, errors.New("realtime publication requires the Exam Sitting store")
	}

	publication, err := realtime.New(realtime.Dependencies{
		Delivery:    delivery,
		Diagnostics: deps.RealtimeDiagnostics,
	})
	if err != nil {
		return sharedMechanics{}, err
	}

	examChanges, err := examnotify.NewChanges(publication)
	if err != nil {
		return sharedMechanics{}, err
	}
	securityChanges := identity.NewSecurityChanges(
		security.NewEffects(delivery), publication, attempt.NewAccessChangeObserver(examSittings, examChanges),
	)

	audit, err := access.NewAuditor(access.AuditorDependencies{
		Audits:       deps.Store.Audit(),
		Institutions: deps.Store.Institution(),
		NodeID:       deps.NodeID,
	})
	if err != nil {
		return sharedMechanics{}, err
	}

	composer, err := mail.NewComposer(mail.ComposerDependencies{
		Current:     deps.CurrentMailPreparation,
		Renderer:    deps.MailTemplateRenderer,
		Sender:      deps.MailDeliverySender,
		Sealer:      deps.MailSecretSealer,
		Institution: newInstitutionName(deps),
	})
	if err != nil {
		return sharedMechanics{}, err
	}

	return sharedMechanics{
		hasher:      hasher,
		attempts:    attempts,
		invalidator: invalidator,
		realtime:    publication, examChanges: examChanges, security: securityChanges,
		audit:      audit,
		mail:       composer,
		mailHealth: mail.NewHealth(deps.MailDeliverySender.Enabled()),
	}, nil
}

// newInstitutionName reads the institution display name for mail copy
// through its own short-lived cache.
func newInstitutionName(deps Dependencies) func() string {
	return mail.NewInstitutionNameCache(mail.InstitutionNameCacheDependencies{
		Institutions: deps.Store.Institution(),
		Now:          time.Now,
	}).Name
}

func newAuthorizer(deps Dependencies, shared sharedMechanics) (*access.Authorizer, error) {
	scopeResolver, err := access.NewScopeResolver(access.ScopeResolverDependencies{
		Institutions:    deps.Store.Institution(),
		AcademicUnits:   deps.Store.AcademicUnit(),
		Classes:         deps.Store.Class(),
		Users:           deps.Store.User(),
		ClassMembers:    deps.Store.ClassMember(),
		Exams:           deps.Store.ExamAuthoring(),
		Sittings:        deps.Store.ExamSitting(),
		Submissions:     deps.Store.ExamSubmission(),
		AcademicPeriods: deps.Store.AcademicPeriod(),
		Programmes:      deps.Store.Programme(),
		ProgrammeLevels: deps.Store.ProgrammeLevel(),
	})
	if err != nil {
		return nil, err
	}

	return access.NewAuthorizer(access.AuthorizerDependencies{
		Roles:    deps.Store.Role(),
		Bindings: deps.Store.RoleBinding(),
		Resolver: scopeResolver,
		Audit:    shared.audit,
	})
}

func newAdministration(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
	capabilities *identity.DeploymentCapabilities,
) (*administration.Service, error) {
	return administration.New(administration.Dependencies{
		LiveAuthentication: deps.LiveAuthentication,
		AcademicUnits:      deps.Store.AcademicUnit(),
		Store:              deps.Store,
		Authorizer:         authorizer,
		Auditor:            shared.audit,
		Capabilities:       capabilities,
		Mail:               shared.mail,
		Publisher:          shared.realtime,
		Security:           shared.security,
		CanonicalOrigin:    deps.PublicURL,
		SupportAddress:     deps.SupportAddress, CurrentSupportAddress: deps.CurrentSupportAddress,
		PasswordMinimumLength:   deps.Password.MinimumLength,
		RecentAuthenticationTTL: deps.RecentAuthenticationTTL,
		Sessions:                deps.Sessions,
		Plugins:                 deps.Plugins,
		CurrentAssistant:        deps.assistantSettings,
		AuditExportContent:      deps.FileContent,
		Now:                     time.Now,
	})
}

func newAcademic(deps Dependencies, shared sharedMechanics, authorizer *access.Authorizer) (*academic.Service, error) {
	return academic.New(academic.Dependencies{
		Store:         deps.Store,
		Authorizer:    authorizer,
		Auditor:       shared.audit,
		Mail:          shared.mail,
		Publisher:     shared.realtime,
		Authorization: shared.security,
		Now:           time.Now,
		NewID:         model.NewID,
	})
}

func newUsers(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
) (*user.Service, error) {
	return user.New(user.Dependencies{
		Store:      deps.Store,
		Authorizer: authorizer,
		Auditor:    shared.audit,
		Publisher:  shared.realtime,
		Pictures:   deps.FileContent,
		Now:        time.Now,
	})
}

func newIdentity(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
	capabilities identity.DeploymentCapabilities,
	invitations identity.InvitationAcceptor,
	wake *job.Waker,
) (*identity.Service, error) {
	return identity.New(identity.Dependencies{
		LiveAuthentication:        deps.LiveAuthentication,
		Store:                     deps.Store,
		SystemActivity:            deps.Store.SystemActivity(),
		DesktopSetupObserver:      sitting.NewDesktopSetupObserver(deps.Store.ExamSitting(), shared.examChanges),
		Cache:                     deps.Cache,
		Registry:                  deps.Registry,
		Authorizer:                authorizer,
		Auditor:                   shared.audit,
		Capabilities:              &capabilities,
		Publisher:                 shared.realtime,
		Security:                  shared.security,
		Mail:                      shared.mail,
		Hasher:                    shared.hasher,
		Attempts:                  shared.attempts,
		Invalidator:               shared.invalidator,
		Invitations:               invitations,
		Operational:               deps.OperationalRecorder,
		MFASecretSealer:           deps.MFASecretSealer,
		MFARekeyWake:              wake.Wake,
		DesktopBuildCatalog:       deps.DesktopBuildCatalog,
		SkipDesktopCompatibility:  deps.SkipDesktopCompatibility,
		NodeID:                    deps.NodeID,
		PublicURL:                 deps.PublicURL,
		LoopbackHTTPDevelopment:   deps.LoopbackHTTPDevelopment,
		MFA:                       deps.MFA,
		Sessions:                  deps.Sessions,
		LoginRateLimit:            deps.LoginRateLimit,
		BootstrapProtection:       deps.BootstrapProtection,
		PersonalAccessToken:       deps.PersonalAccessToken,
		AccountRecovery:           deps.AccountRecovery,
		ExternalAuth:              deps.ExternalAuth,
		RecentAuthenticationTTL:   deps.RecentAuthenticationTTL,
		AuthenticationDiagnostics: deps.AuthenticationDiagnostics,
		RecoveryDiagnostics:       deps.RecoveryDiagnostics,
	})
}

func newOnboarding(
	deps Dependencies,
	shared sharedMechanics,
	authorizer *access.Authorizer,
	identities onboarding.AccountOperations,
	academics onboarding.AcademicOperations,
	administrations onboarding.RoleBindingOperations,
	users onboarding.UserDirectory,
	wake *job.Waker,
) (*onboarding.Service, onboarding.Ports, error) {
	return onboarding.New(onboarding.Dependencies{
		LiveAuthentication:      deps.LiveAuthentication,
		Store:                   deps.Store,
		Content:                 deps.FileContent,
		Authorizer:              authorizer,
		Auditor:                 shared.audit,
		Mail:                    shared.mail,
		Hasher:                  shared.hasher,
		Attempts:                shared.attempts,
		Identity:                identities,
		Academic:                academics,
		Administration:          administrations,
		Users:                   users,
		Publisher:               shared.realtime,
		Authorization:           shared.security,
		Wake:                    wake.Wake,
		NodeID:                  deps.NodeID,
		PublicURL:               deps.PublicURL,
		AccountRecovery:         deps.AccountRecovery,
		RecentAuthenticationTTL: deps.RecentAuthenticationTTL,
	})
}
