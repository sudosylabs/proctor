// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package app

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sudosylabs/proctor/server/app/administration"
	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	attemptworkspace "github.com/sudosylabs/proctor/server/app/exam/attempt/workspace"
	"github.com/sudosylabs/proctor/server/app/exam/correction"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/app/exam/resource"
	"github.com/sudosylabs/proctor/server/app/exam/workspace"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/onboarding"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

// FileContent is the full file content adapter. Only New needs all of it;
// each workflow receives a narrower interface of its own.
type FileContent interface {
	user.PictureFiles
	jobs.FileRevisionContentPurger
	jobs.StarterWorkspaceObjectPurger
	jobs.AttemptWorkspaceObjectPurger
	jobs.RetentionContentPurger
	exam.ExportContent
	exam.CopyContent
	administration.AuditExportContent
	attempt.ResourceContent
	integrity.Content
	submission.Content
	attemptworkspace.Content
	resource.FileContent
	correction.Content
	workspace.Content
	onboarding.OnboardingImportFiles
}

// Dependencies are the capabilities the server package supplies to New. App
// never holds platform.Service.
type Dependencies struct {
	RunningSettings            func() config.Config
	ValidatePluginSecrets      func(context.Context, string, json.RawMessage) error
	CompiledPluginIDs          func() []string
	MetricsServingAddress      func(string) bool
	LiveAuthentication         *identity.LiveAuthentication
	SettingsSealer             *settings.SettingsSealer
	Store                      store.Catalog
	Cache                      identity.AuthenticationCache
	CurrentMailPreparation     mail.CurrentPreparation
	MailDeliverySender         mail.Sender
	MailTemplateRenderer       *mail.TemplateRenderer
	MailDeliveryRecorder       mail.DeliveryRecorder
	MailMetricsReader          mail.MetricsReader
	JobRecorder                job.Recorder
	ObserveDomainEventRecovery func(store.DomainEventRecovery)
	// JobNotifications wakes this node's job workers when any node commits
	// work for them; nil leaves work from other nodes to its due time or the
	// engine's backstop.
	JobNotifications job.Notifications
	// JobTracer, when set, encloses each claimed job execution in a span.
	JobTracer           job.Tracer
	OperationalRecorder operational.Recorder
	// MFASecretSealer seals TOTP secrets; nil until the MFA ring is
	// configured.
	MFASecretSealer *secretseal.Sealer
	// MailSecretSealer seals recoverable mail payloads; nil until its ring is
	// configured.
	MailSecretSealer *secretseal.Sealer
	Registry         identity.ExternalProviderSource
	FileContent      FileContent
	// Plugins nil makes plugin administration unavailable.
	Plugins administration.PluginCatalog
	// DesktopBuildCatalog is the verified build catalog embedded in the
	// release. An empty catalog admits no released builds.
	DesktopBuildCatalog []model.DesktopBuildTuple
	// SkipDesktopCompatibility relaxes the login build check for development.
	// Protected attempt admission always requires a verified build.
	SkipDesktopCompatibility bool

	Hostname  string
	NodeID    string
	PublicURL string
	// ExecutionEnabled is whether exams may publish with an execution
	// environment.
	CurrentExecutionEnabled func() bool
	ExecutionEnabled        bool
	AssistantCluster        cluster.Transport
	AssistantEnabled        bool
	CurrentAssistant        func() assistant.ProviderSettings
	AssistantProviders      []assistant.Provider
	// AssistantGateway reaches the configured model providers. Nil, as when
	// the assistant is off, builds no assistant.
	AssistantGateway assistant.ModelGateway
	AssistantLimits  assistant.Limits
	// EnvironmentWaker wakes an attempt environment's owner after its facts
	// change. Nil wakes nobody and the runtime's backstop finds the change.
	EnvironmentWaker   environment.Waker
	WorkspaceObservers []func(context.Context, attemptworkspace.Changed)
	// EnvironmentSettles delivers completed settles, which a seal waits on.
	// Nil settles nothing before a seal.
	EnvironmentSettles *environment.ClusterSettles
	// EnvironmentDiagnostics receives environment failures nobody else sees,
	// such as a settle that could not be asked. Nil drops them.
	EnvironmentDiagnostics func(model.ExamAttemptID, error)
	// EnvironmentHosts lets any node serve a candidate's terminals. Nil
	// serves none.
	EnvironmentHosts environment.Hosts
	// ExecutionHostInventory gives settings the current host inventory. Nil lists no hosts.
	ExecutionHostInventory configuration.ExecutionHostInventory
	// KillSealedAssistantSessions stops the committed seal's remaining PTYs.
	KillSealedAssistantSessions func(context.Context, model.ExamAttemptID, []string) error
	// SupportAddress is the help mailbox public discovery publishes; empty
	// publishes none.
	SupportAddress        string
	CurrentSupportAddress func() string
	// LoopbackHTTPDevelopment marks explicit local development. It never
	// relaxes non-loopback issuer rules.
	LoopbackHTTPDevelopment bool

	Password                identity.PasswordPolicy
	PasswordWorkRecorder    identity.PasswordWorkRecorder
	Sessions                identity.SessionPolicy
	LoginRateLimit          identity.LoginRateLimitPolicy
	BootstrapProtection     identity.BootstrapProtectionPolicy
	PersonalAccessToken     identity.PersonalAccessTokenPolicy
	AccountRecovery         identity.AccountRecoveryPolicy
	MFA                     identity.MFAPolicy
	ExternalAuth            identity.ExternalAuthenticationPolicy
	RecentAuthenticationTTL time.Duration

	AuthenticationDiagnostics *logging.Logger
	RealtimeDiagnostics       *logging.Logger
	RecoveryDiagnostics       *logging.Logger
}

// CurrentRecentTTL returns the recent-authentication window for a new operation.
func (d Dependencies) CurrentRecentTTL() time.Duration {
	return d.LiveAuthentication.Recent(d.RecentAuthenticationTTL)
}

func (d Dependencies) assistantAvailability() (bool, []string) {
	if d.CurrentAssistant != nil {
		settings := d.CurrentAssistant()
		return settings.Gateway != nil, assistant.ProviderNames(settings.Providers)
	}
	return d.AssistantEnabled, assistant.ProviderNames(d.AssistantProviders)
}

// assistantSettings is the current provider view, or the startup one when
// settings never change.
func (d Dependencies) assistantSettings() assistant.ProviderSettings {
	if d.CurrentAssistant != nil {
		return d.CurrentAssistant()
	}
	return assistant.ProviderSettings{Gateway: d.AssistantGateway, Providers: d.AssistantProviders, Limits: d.AssistantLimits}
}
