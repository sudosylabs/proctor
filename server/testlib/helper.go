// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package testlib constructs the real Proctor application graph for tests.
package testlib

import (
	"context"
	"encoding/base64"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/vfs/memory"
	"github.com/sudosylabs/proctor/server"
	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/cluster/local"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/httpapi"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/platform"
	"github.com/sudosylabs/proctor/server/platform/executionhost"
	"github.com/sudosylabs/proctor/server/plugin"
	"github.com/sudosylabs/proctor/server/store"
)

type setupOptions struct {
	nodeID             string
	loopbackCluster    bool
	serviceEnvironment server.ServiceEnvironment
	updateConfig       func(*config.Config)
	persistence        store.Store
	cluster            platform.Cluster
	configuredMailer   bool
	buildInfo          httpapi.BuildInfo
	desktopBuilds      []model.DesktopBuildTuple
	plugins            []plugin.Plugin
	executionHostDial  executionhost.Dialer
	assistantGateway   assistant.ModelGateway
	assistantLimits    assistant.Limits
}

// Option customizes one concern in the test graph; everything else is
// constructed from configuration as in production.
type Option func(*setupOptions)

// WithConfig mutates the in-memory deployment configuration before the graph
// is constructed.
func WithConfig(update func(*config.Config)) Option {
	return func(options *setupOptions) {
		options.updateConfig = update
	}
}

// WithServiceEnvironment selects environment behavior explicitly for this
// test graph. The default is test, regardless of ambient process settings.
func WithServiceEnvironment(environment server.ServiceEnvironment) Option {
	return func(options *setupOptions) {
		options.serviceEnvironment = environment
	}
}

// WithStore replaces the persistence capability, typically with a real
// PostgreSQL store in integration suites.
func WithStore(persistence store.Store) Option {
	return func(options *setupOptions) {
		options.persistence = persistence
	}
}

// WithCluster replaces the cluster transport selected from configuration.
func WithCluster(cluster platform.Cluster) Option {
	return func(options *setupOptions) {
		options.cluster = cluster
	}
}

// WithConfiguredMailer keeps the configured mail adapter, such as real SMTP,
// instead of testlib's captured in-memory sender.
func WithConfiguredMailer() Option {
	return func(options *setupOptions) {
		options.configuredMailer = true
	}
}

// WithBuildInfo replaces the build information served by the HTTP API.
func WithBuildInfo(buildInfo httpapi.BuildInfo) Option {
	return func(options *setupOptions) {
		options.buildInfo = buildInfo
	}
}

// WithDesktopBuildCatalog sets the verified Desktop build tuples; production
// compiles its catalog in.
func WithDesktopBuildCatalog(builds ...model.DesktopBuildTuple) Option {
	return func(options *setupOptions) {
		options.desktopBuilds = append([]model.DesktopBuildTuple(nil), builds...)
	}
}

// WithExecutionHostDial makes the node reach its configured execution hosts
// through dial, such as in-process hosts.
func WithExecutionHostDial(dial executionhost.Dialer) Option {
	return func(options *setupOptions) {
		options.executionHostDial = dial
	}
}

// WithAssistantGateway scripts the model the assistant calls. The
// configuration must still enable the assistant and name a provider.
func WithAssistantGateway(gateway assistant.ModelGateway) Option {
	return func(options *setupOptions) {
		options.assistantGateway = gateway
	}
}

// WithLoopbackCluster lets Memberlist nodes in one process advertise loopback
// addresses to each other.
func WithLoopbackCluster() Option {
	return func(options *setupOptions) { options.loopbackCluster = true }
}

// WithNodeID supplies a stable label for tests that assert node ownership.
func WithNodeID(nodeID string) Option {
	return func(options *setupOptions) { options.nodeID = nodeID }
}

// WithAssistantLimits shortens the assistant's production timings in tests.
func WithAssistantLimits(limits assistant.Limits) Option {
	return func(options *setupOptions) {
		options.assistantLimits = limits
	}
}

// WithPlugins activates plugins as if they were compiled in: one with a
// built-in plugin's ID replaces it, and the others follow the built-in ones.
func WithPlugins(plugins ...plugin.Plugin) Option {
	return func(options *setupOptions) {
		options.plugins = append(options.plugins, plugins...)
	}
}

// Helper is an assembled runtime plus the test adapters testlib supplied.
type Helper struct {
	Server      *server.Server
	App         *app.App
	ConfigStore *config.Store
	Logs        *logging.Buffer
	// Persistence and Cluster are the adapters testlib supplied. A nil Cluster
	// means configuration selected a non-local one, such as memberlist.
	Persistence store.Store
	Cluster     platform.Cluster
	// PersistenceClose is nil when the graph was built WithStore.
	PersistenceClose *LifecycleStore
	Cache            *Cache
	// Mailer is nil with WithConfiguredMailer.
	Mailer  *Mailer
	VFS     *memory.FS
	handler http.Handler
}

// BootstrapSecret is the bootstrap secret Setup configures. Production never
// has a compiled-in one.
const BootstrapSecret = "proctor-test-bootstrap-secret-32-bytes"

// Handler returns the HTTP transport of the assembled graph.
func (h *Helper) Handler() http.Handler {
	return h.handler
}

// Setup builds the production graph through the module root with in-memory
// configuration and infrastructure and captured logs. Environment variables
// are ignored.
func Setup(tb testing.TB, options ...Option) *Helper {
	tb.Helper()

	settings := setupOptions{nodeID: model.NewID()}
	for _, option := range options {
		option(&settings)
	}

	store, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
	)
	require.NoError(tb, err)
	testConfig := store.Get()
	testConfig.Authentication.Bootstrap.DevelopmentMode = false
	testConfig.Authentication.Bootstrap.Secret = BootstrapSecret
	testConfig.Mail.SecretSealing.EncryptionKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	// Tests that run the server listen on a free port, so they never collide
	// with a development server or each other on the default 8065.
	testConfig.Server.ListenAddress = "127.0.0.1:0"
	_, _, err = store.Set(context.Background(), testConfig)
	require.NoError(tb, err)
	if settings.updateConfig != nil {
		cfg := store.Get()
		settings.updateConfig(&cfg)
		_, _, err = store.Set(context.Background(), cfg)
		require.NoError(tb, err)
	}

	logs := &logging.Buffer{}
	logger, err := logging.New()
	require.NoError(tb, err)
	require.NoError(tb, logger.Configure(logging.Config{
		MaxFieldBytes: store.Get().Log.MaxFieldBytes,
		Targets: []logging.Target{{
			Name:   "test",
			Type:   "console",
			Level:  "trace",
			Format: "json",
			Writer: logs,
		}},
	}))
	logger.LockConfiguration()

	cache, err := newCache()
	require.NoError(tb, err)
	var mailer *Mailer
	var mailerOverride platform.Mailer
	if !settings.configuredMailer {
		mailer, err = newMailer()
		require.NoError(tb, err)
		mailerOverride = mailer
	}

	filesystem := memory.New()
	if settings.cluster == nil && store.Get().Cluster.Backend == "local" {
		settings.cluster, err = local.New(settings.nodeID, testClusterLogger{})
		require.NoError(tb, err)
	}

	persistenceOverride := settings.persistence
	var lifecycle *LifecycleStore
	if persistenceOverride == nil {
		lifecycle = NewLifecycleStore()
		persistenceOverride = lifecycle
	}

	runtime, err := server.NewForTesting(context.Background(), server.TestingOverrides{
		Configuration:        store,
		NodeID:               settings.nodeID,
		Logger:               logger,
		Persistence:          persistenceOverride,
		Cache:                cache,
		Cluster:              settings.cluster,
		Mailer:               mailerOverride,
		Filesystem:           filesystem,
		AllowMissingJobs:     lifecycle != nil,
		AllowLoopbackCluster: settings.loopbackCluster,
		BuildInfo:            settings.buildInfo,
		DesktopBuildCatalog:  settings.desktopBuilds,
		ServiceEnvironment:   settings.serviceEnvironment,
		Plugins:              settings.plugins,
		ExecutionHostDial:    settings.executionHostDial,
		AssistantGateway:     settings.assistantGateway,
		AssistantLimits:      settings.assistantLimits,
	})
	require.NoError(tb, err)
	helper := &Helper{
		Server:           runtime.Server,
		App:              runtime.Application,
		handler:          runtime.Handler,
		ConfigStore:      store,
		Logs:             logs,
		Persistence:      persistenceOverride,
		Cluster:          settings.cluster,
		PersistenceClose: lifecycle,
		Cache:            cache,
		Mailer:           mailer,
		VFS:              filesystem,
	}
	tb.Cleanup(func() {
		assert.NoError(tb, runtime.Server.Close())
	})
	return helper
}

type testClusterLogger struct{}

func (testClusterLogger) ErrorContext(context.Context, string, error) {}

// LifecycleStore is the default persistence for tests that never touch
// stored data. Most accessors return non-nil stores that panic on use, so
// constructors still validate; tests that need data use WithStore.
type LifecycleStore struct {
	closed atomic.Bool
}

// NewLifecycleStore returns an open LifecycleStore.
func NewLifecycleStore() *LifecycleStore {
	return &LifecycleStore{}
}

func (s *LifecycleStore) Settings() store.SettingsStore                       { return nil }
func (s *LifecycleStore) SystemActivity() store.SystemActivityStore           { return nil }
func (s *LifecycleStore) Institution() store.InstitutionStore                 { return lifecycleInstitutionStore{} }
func (s *LifecycleStore) AccessPolicy() store.AccessPolicyStore               { return lifecycleAccessPolicyStore{} }
func (s *LifecycleStore) PluginSettings() store.PluginSettingsStore           { return nil }
func (s *LifecycleStore) EnvironmentProfile() store.EnvironmentProfileStore   { return nil }
func (s *LifecycleStore) AttemptEnvironment() store.AttemptEnvironmentStore   { return nil }
func (s *LifecycleStore) AttemptRuntimeLease() store.AttemptRuntimeLeaseStore { return nil }
func (s *LifecycleStore) DesktopCompatibilityPolicy() store.DesktopCompatibilityPolicyStore {
	return lifecycleDesktopCompatibilityPolicyStore{}
}
func (s *LifecycleStore) RetentionPolicy() store.RetentionPolicyStore {
	return lifecycleRetentionPolicyStore{}
}

func (s *LifecycleStore) ExamRecords() store.ExamRecordsStore       { return lifecycleExamRecordsStore{} }
func (s *LifecycleStore) ExamExport() store.ExamExportStore         { return lifecycleExamExportStore{} }
func (s *LifecycleStore) AuditExport() store.AuditExportStore       { return nil }
func (s *LifecycleStore) Retention() store.RetentionStore           { return lifecycleRetentionStore{} }
func (s *LifecycleStore) AcademicUnit() store.AcademicUnitStore     { return lifecycleAcademicUnitStore{} }
func (s *LifecycleStore) Programme() store.ProgrammeStore           { return nil }
func (s *LifecycleStore) ProgrammeLevel() store.ProgrammeLevelStore { return nil }
func (s *LifecycleStore) AcademicPeriod() store.AcademicPeriodStore {
	return lifecycleAcademicPeriodStore{}
}
func (s *LifecycleStore) ExamAuthoring() store.ExamAuthoringStore {
	return lifecycleExamAuthoringStore{}
}
func (s *LifecycleStore) ExamResource() store.ExamResourceStore {
	return lifecycleExamResourceStore{}
}
func (s *LifecycleStore) ExamCorrection() store.ExamCorrectionStore {
	return lifecycleExamCorrectionStore{}
}

func (s *LifecycleStore) ExamAttemptParticipation() store.ExamAttemptParticipationStore {
	return lifecycleExamAttemptStore{}
}

func (s *LifecycleStore) ExamAttemptSupervision() store.ExamAttemptSupervisionStore {
	return lifecycleExamAttemptStore{}
}

func (s *LifecycleStore) ExamAttemptScreenClip() store.ExamAttemptScreenClipStore {
	return lifecycleExamAttemptStore{}
}

func (s *LifecycleStore) ExamAttemptView() store.ExamAttemptViewStore {
	return lifecycleExamAttemptStore{}
}
func (s *LifecycleStore) ExamFocusLoss() store.ExamFocusLossStore {
	return lifecycleExamFocusLossStore{}
}
func (s *LifecycleStore) SecurityPreflight() store.SecurityPreflightStore {
	return lifecycleSecurityPreflightStore{}
}
func (s *LifecycleStore) NativeDelivery() store.NativeDeliveryStore {
	return lifecycleNativeDeliveryStore{}
}
func (s *LifecycleStore) BrowserDelivery() store.BrowserDeliveryStore {
	return lifecycleBrowserDeliveryStore{}
}
func (s *LifecycleStore) DeliveryBudget() store.DeliveryBudgetStore {
	return lifecycleDeliveryBudgetStore{}
}
func (s *LifecycleStore) ExamAttemptWorkspace() store.ExamAttemptWorkspaceStore {
	return lifecycleExamAttemptWorkspaceStore{}
}
func (s *LifecycleStore) ExamSubmission() store.ExamSubmissionStore {
	return lifecycleExamSubmissionStore{}
}
func (s *LifecycleStore) ExamIntegrityReview() store.ExamIntegrityReviewStore {
	return lifecycleExamIntegrityReviewStore{}
}
func (s *LifecycleStore) ExamRevision() store.ExamRevisionStore {
	return lifecycleExamRevisionStore{}
}
func (s *LifecycleStore) ExamSitting() store.ExamSittingStore {
	return lifecycleExamSittingStore{}
}
func (s *LifecycleStore) ExamStarterWorkspace() store.ExamStarterWorkspaceStore {
	return lifecycleExamStarterWorkspaceStore{}
}
func (s *LifecycleStore) Class() store.ClassStore { return lifecycleClassStore{} }
func (s *LifecycleStore) User() store.UserStore   { return lifecycleUserStore{} }
func (s *LifecycleStore) UserSettings() store.UserSettingsStore {
	return lifecycleUserSettingsStore{}
}
func (s *LifecycleStore) File() store.FileStore               { return nil }
func (s *LifecycleStore) Job() store.JobStore                 { return nil }
func (s *LifecycleStore) DomainEvent() store.DomainEventStore { return nil }
func (s *LifecycleStore) Notification() store.NotificationStore {
	return lifecycleNotificationStore{}
}

// lifecycleNotificationStore lets the application graph build; a test that
// reads an inbox panics here and should use a real store.
type lifecycleNotificationStore struct{ store.NotificationStore }

func (s *LifecycleStore) Mail() store.MailStore { return nil }
func (s *LifecycleStore) ExternalIdentity() store.ExternalIdentityStore {
	return lifecycleExternalIdentityStore{}
}
func (s *LifecycleStore) ExternalLoginState() store.ExternalLoginStateStore {
	return lifecycleExternalLoginStateStore{}
}
func (s *LifecycleStore) BrowserAuthentication() store.BrowserAuthenticationStore {
	return lifecycleBrowserAuthenticationStore{}
}
func (s *LifecycleStore) DesktopRegistration() store.DesktopRegistrationStore {
	return lifecycleDesktopRegistrationStore{}
}
func (s *LifecycleStore) UserToken() store.UserTokenStore { return lifecycleUserTokenStore{} }
func (s *LifecycleStore) Invitation() store.InvitationStore {
	return lifecycleInvitationStore{}
}
func (s *LifecycleStore) OnboardingImport() store.OnboardingImportStore {
	return lifecycleOnboardingImportStore{}
}
func (s *LifecycleStore) PersonalAccessToken() store.PersonalAccessTokenStore {
	return lifecyclePersonalAccessTokenStore{}
}
func (s *LifecycleStore) MFA() store.MFAStore                 { return lifecycleMFAStore{} }
func (s *LifecycleStore) Affiliation() store.AffiliationStore { return nil }
func (s *LifecycleStore) AcademicUnitMember() store.AcademicUnitMemberStore {
	return lifecycleAcademicUnitMemberStore{}
}
func (s *LifecycleStore) ClassMember() store.ClassMemberStore {
	return lifecycleClassMemberStore{}
}
func (s *LifecycleStore) PasswordCredential() store.PasswordCredentialStore {
	return lifecyclePasswordCredentialStore{}
}
func (s *LifecycleStore) Session() store.SessionStore { return lifecycleSessionStore{} }
func (s *LifecycleStore) SessionCredential() store.SessionCredentialStore {
	return lifecycleSessionCredentialStore{}
}
func (s *LifecycleStore) Role() store.RoleStore               { return lifecycleRoleStore{} }
func (s *LifecycleStore) RoleBinding() store.RoleBindingStore { return lifecycleRoleBindingStore{} }
func (s *LifecycleStore) Audit() store.AuditStore             { return lifecycleAuditStore{} }
func (s *LifecycleStore) Installation() store.InstallationStore {
	return lifecycleInstallationStore{}
}
func (s *LifecycleStore) ClusterDiscovery() store.ClusterDiscoveryStore {
	// Composition always asks for discovery; local-mode tests need a no-op.
	return noopClusterDiscovery{}
}
func (s *LifecycleStore) ServingNodeLease() store.ServingNodeLeaseStore {
	return noopServingNodeLeaseStore{}
}
func (s *LifecycleStore) CommandOutcome() store.CommandOutcomeStore { return noopCommandOutcomeStore{} }
func (s *LifecycleStore) Search() store.SearchStore                 { return nil }
func (s *LifecycleStore) RecentItem() store.RecentItemStore         { return nil }

type noopCommandOutcomeStore struct{}

func (noopCommandOutcomeStore) Has(context.Context, *store.CommandIdempotency) (bool, error) {
	return false, nil
}
func (noopCommandOutcomeStore) DeleteExpired(context.Context, int) (int64, error) { return 0, nil }

type noopClusterDiscovery struct{}

type noopServingNodeLeaseStore struct{}

func (noopServingNodeLeaseStore) Upsert(_ context.Context, claim *store.ServingNodeLeaseClaim) (*store.ServingNodeLease, error) {
	at := time.Now().UTC()
	return &store.ServingNodeLease{NodeID: claim.NodeID, LeaseID: claim.LeaseID, UpdatedAt: at, ExpiresAt: at.Add(claim.Lifetime)}, nil
}
func (noopServingNodeLeaseStore) Delete(ctx context.Context, input *store.ServingNodeLeaseDeletion) error {
	return nil
}

func (noopClusterDiscovery) Upsert(context.Context, *store.ClusterDiscoveryNode) error {
	return nil
}
func (noopClusterDiscovery) ListLive(context.Context, time.Time) ([]*store.ClusterDiscoveryNode, error) {
	return nil, nil
}
func (noopClusterDiscovery) Delete(context.Context, string) error { return nil }
func (noopClusterDiscovery) DeleteExpired(context.Context, time.Time) (int64, error) {
	return 0, nil
}
func (s *LifecycleStore) Ping(context.Context) error                      { return nil }
func (s *LifecycleStore) GetDBSchemaVersion(context.Context) (int, error) { return 0, nil }
func (s *LifecycleStore) GetLocalSchemaVersion() (int, error)             { return 0, nil }
func (s *LifecycleStore) ValidateSchema(context.Context) error            { return nil }
func (s *LifecycleStore) Close() error {
	s.closed.Store(true)
	return nil
}

// Closed reports whether the assembled runtime closed the persistence
// capability.
func (s *LifecycleStore) Closed() bool { return s.closed.Load() }

var _ store.Store = (*LifecycleStore)(nil)

// These embed a nil interface, so any call panics: a test that reaches
// persistence without WithStore fails loudly.
type lifecycleUserStore struct{ store.UserStore }
type lifecycleOnboardingImportStore struct{ store.OnboardingImportStore }
type lifecycleAccessPolicyStore struct{ store.AccessPolicyStore }
type lifecycleRetentionPolicyStore struct{ store.RetentionPolicyStore }
type lifecycleExamRecordsStore struct{ store.ExamRecordsStore }
type lifecycleExamExportStore struct{ store.ExamExportStore }
type lifecycleRetentionStore struct{ store.RetentionStore }
type lifecycleDesktopCompatibilityPolicyStore struct {
	store.DesktopCompatibilityPolicyStore
}
type lifecycleUserSettingsStore struct{ store.UserSettingsStore }
type lifecycleInstitutionStore struct{ store.InstitutionStore }
type lifecycleAcademicUnitStore struct{ store.AcademicUnitStore }
type lifecycleAcademicPeriodStore struct{ store.AcademicPeriodStore }
type lifecycleAcademicUnitMemberStore struct{ store.AcademicUnitMemberStore }
type lifecycleExamAuthoringStore struct{ store.ExamAuthoringStore }
type lifecycleExamResourceStore struct{ store.ExamResourceStore }
type lifecycleExamCorrectionStore struct{ store.ExamCorrectionStore }
type lifecycleExamAttemptStore struct {
	store.ExamAttemptParticipationStore
	store.ExamAttemptSupervisionStore
	store.ExamAttemptScreenClipStore
	store.ExamAttemptViewStore
}
type lifecycleExamFocusLossStore struct{ store.ExamFocusLossStore }
type lifecycleSecurityPreflightStore struct {
	store.SecurityPreflightStore
}
type lifecycleNativeDeliveryStore struct{ store.NativeDeliveryStore }
type lifecycleBrowserDeliveryStore struct{ store.BrowserDeliveryStore }
type lifecycleDeliveryBudgetStore struct{ store.DeliveryBudgetStore }
type lifecycleExamAttemptWorkspaceStore struct {
	store.ExamAttemptWorkspaceStore
}
type lifecycleExamSubmissionStore struct{ store.ExamSubmissionStore }
type lifecycleExamIntegrityReviewStore struct{ store.ExamIntegrityReviewStore }
type lifecycleExamRevisionStore struct{ store.ExamRevisionStore }
type lifecycleExamSittingStore struct{ store.ExamSittingStore }
type lifecycleExamStarterWorkspaceStore struct {
	store.ExamStarterWorkspaceStore
}
type lifecycleClassStore struct{ store.ClassStore }
type lifecycleClassMemberStore struct{ store.ClassMemberStore }
type lifecycleExternalIdentityStore struct{ store.ExternalIdentityStore }
type lifecycleExternalLoginStateStore struct{ store.ExternalLoginStateStore }
type lifecycleBrowserAuthenticationStore struct {
	store.BrowserAuthenticationStore
}
type lifecycleDesktopRegistrationStore struct {
	store.DesktopRegistrationStore
}
type lifecycleInvitationStore struct{ store.InvitationStore }
type lifecycleUserTokenStore struct{ store.UserTokenStore }
type lifecyclePasswordCredentialStore struct{ store.PasswordCredentialStore }
type lifecycleSessionStore struct{ store.SessionStore }
type lifecycleSessionCredentialStore struct{ store.SessionCredentialStore }
type lifecycleMFAStore struct{ store.MFAStore }
type lifecycleAuditStore struct{ store.AuditStore }
type lifecyclePersonalAccessTokenStore struct{ store.PersonalAccessTokenStore }
type lifecycleRoleStore struct{ store.RoleStore }
type lifecycleRoleBindingStore struct{ store.RoleBindingStore }
type lifecycleInstallationStore struct{ store.InstallationStore }

func (lifecycleInstallationStore) ReconcileSystemAdministratorRole(
	context.Context,
	*store.SystemAdministratorRoleReconciliation,
) (*store.SystemAdministratorRoleReconciliationResult, error) {
	return &store.SystemAdministratorRoleReconciliationResult{}, nil
}

func (lifecycleInstallationStore) ReconcileAdministratorRecovery(
	context.Context,
	*store.AdministratorRecoveryReconciliation,
) (*store.AdministratorRecoveryReconciliationResult, error) {
	return &store.AdministratorRecoveryReconciliationResult{}, nil
}

func (s *LifecycleStore) AssistantProfile() store.AssistantProfileStore { return nil }

func (s *LifecycleStore) AssistantTranscript() store.AssistantTranscriptStore { return nil }
