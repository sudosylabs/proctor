// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package platform

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/mail"
	"github.com/sudosylabs/proctor/packages/vfs/memory"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/platform/externalauth"
	"github.com/sudosylabs/proctor/server/plugin"
	"github.com/sudosylabs/proctor/server/plugin/cas"
	"github.com/sudosylabs/proctor/server/plugin/oidc"
	"github.com/sudosylabs/proctor/server/pluginhost"
	"github.com/sudosylabs/proctor/server/store"
)

type testStore struct{}
type testCache struct{}
type testMailer struct{}

type unavailableMailer struct{ testMailer }

func (unavailableMailer) Enabled() bool { return true }
func (unavailableMailer) Test(context.Context) error {
	return errors.New("smtp dialogue contains operator-secret-marker")
}

func (testStore) File() store.FileStore                                   { return nil }
func (testStore) Job() store.JobStore                                     { return nil }
func (testStore) DomainEvent() store.DomainEventStore                     { return nil }
func (testStore) Mail() store.MailStore                                   { return nil }
func (testStore) BrowserAuthentication() store.BrowserAuthenticationStore { return nil }
func (testStore) DesktopRegistration() store.DesktopRegistrationStore     { return nil }
func (testStore) Invitation() store.InvitationStore                       { return nil }
func (testStore) OnboardingImport() store.OnboardingImportStore           { return nil }
func (testStore) UserSettings() store.UserSettingsStore {
	return nil
}

type trackedStore struct {
	testStore
	closed      atomic.Bool
	validateErr error
}

type unhealthyCache struct {
	testCache
	closed atomic.Bool
}

var errCacheCleanup = errors.New("cache cleanup failed")

type cleanupErrorCache struct {
	unhealthyCache
}

type trackedMailer struct {
	testMailer
	closed atomic.Bool
}

type trackedCluster struct {
	started atomic.Bool
	stopped atomic.Bool
}

type blockingStopCluster struct {
	trackedCluster
	entered chan struct{}
	release chan struct{}
}

func completeOwnedResources(t *testing.T, configuration *config.Store) OwnedResources {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	plugins, err := pluginhost.Activate(context.Background(), pluginhost.Dependencies{
		Plugins: []plugin.Plugin{cas.NewPlugin(), oidc.NewPlugin()},
		Logger:  logger.Slog(),
	})
	if err != nil {
		_ = logger.Shutdown()
		require.NoError(t, err)
	}
	providers, err := externalauth.NewRegistry(plugins.IdentityProviderTypes()...)
	if err != nil {
		_ = logger.Shutdown()
		require.NoError(t, err)
	}
	return OwnedResources{
		Configuration:          configuration,
		Logger:                 logger,
		Persistence:            testStore{},
		Cache:                  testCache{},
		Cluster:                &trackedCluster{},
		Mailer:                 testMailer{},
		VFS:                    memory.New(),
		ExternalAuthentication: providers,
	}
}

func acceptForTest(resources OwnedResources) (*Service, error) {
	service, _, err := Accept(context.Background(), resources)
	return service, err
}

func TestServiceRequiresConstructedCapabilities(t *testing.T) {
	t.Parallel()

	newConfiguration := func(t *testing.T) *config.Store {
		t.Helper()
		configuration, err := config.NewStore(
			context.Background(),
			config.NewMemoryStore(nil),
			config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
		)
		require.NoError(t, err)
		return configuration
	}
	newLogger := func(t *testing.T) *logging.Logger {
		t.Helper()
		logger, err := logging.New()
		require.NoError(t, err)
		return logger
	}
	newProviders := func(t *testing.T) *externalauth.Registry {
		t.Helper()
		providers, err := externalauth.NewRegistry()
		require.NoError(t, err)
		return providers
	}

	tests := []struct {
		name   string
		remove func(*OwnedResources)
	}{
		{name: "configuration store", remove: func(settings *OwnedResources) { settings.Configuration = nil }},
		{name: "logger", remove: func(settings *OwnedResources) { settings.Logger = nil }},
		{name: "persistence store", remove: func(settings *OwnedResources) { settings.Persistence = nil }},
		{name: "cache", remove: func(settings *OwnedResources) { settings.Cache = nil }},
		{name: "cluster", remove: func(settings *OwnedResources) { settings.Cluster = nil }},
		{name: "mailer", remove: func(settings *OwnedResources) { settings.Mailer = nil }},
		{name: "VFS", remove: func(settings *OwnedResources) { settings.VFS = nil }},
		{name: "external authentication", remove: func(settings *OwnedResources) {
			settings.ExternalAuthentication = nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			configuration := newConfiguration(t)
			logger := newLogger(t)
			settings := OwnedResources{
				Configuration:          configuration,
				Logger:                 logger,
				Persistence:            testStore{},
				Cache:                  testCache{},
				Cluster:                &trackedCluster{},
				Mailer:                 testMailer{},
				VFS:                    memory.New(),
				ExternalAuthentication: newProviders(t),
			}
			tt.remove(&settings)
			if settings.Configuration == nil {
				t.Cleanup(func() { _ = configuration.Close() })
			}
			if settings.Logger == nil {
				t.Cleanup(func() { _ = logger.Shutdown() })
			}
			_, err := acceptForTest(settings)
			require.Error(t, err, "New() error")
			require.Contains(t, err.Error(), "required", "New() error")
		})
	}
}

func TestSMTPOutageDoesNotFailPlatformReadiness(t *testing.T) {
	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	require.NoError(t, resources.Logger.Shutdown())
	var output logging.Buffer
	capture, err := logging.New()
	require.NoError(t, err)
	require.NoError(t, capture.Configure(logging.Config{
		MaxFieldBytes: 1024,
		Targets: []logging.Target{{
			Name: "test", Type: "console", Level: "info", Format: "json", Writer: &output,
		}},
	}))
	capture.LockConfiguration()
	resources.Logger = capture
	resources.Mailer = unavailableMailer{}
	service, err := acceptForTest(resources)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	err = service.CheckDependencies(context.Background())
	require.NoError(t, err)
	err = service.Start(context.Background())
	require.NoError(t, err)
	for _, message := range []string{
		"database ready",
		"application cache ready",
		"filesystem ready",
		"external authentication ready",
		"platform initialized",
		"cluster transport started",
		"mail connection test failed; mail delivery may be unavailable",
	} {
		require.Contains(t, output.String(), message, "startup log is missing")
	}
	require.Contains(t, output.String(), `"scope":"process_local"`)
	require.Contains(t, output.String(), `"backend":"memory"`)
	require.NotContains(t, output.String(), "operator-secret-marker")
	require.Contains(t, output.String(), `"reason":"connection_test_failed"`)
}

func TestAcceptOwnsResourcesBeforeRequiredValidation(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	logger, err := logging.New()
	require.NoError(t, err)
	persistence := &trackedStore{}
	cache := &unhealthyCache{}
	mailer := &trackedMailer{}
	clusterTransport := &trackedCluster{}

	service, _, err := Accept(context.Background(), OwnedResources{
		Configuration: configuration,
		Logger:        logger,
		Persistence:   persistence,
		Cache:         cache,
		Cluster:       clusterTransport,
		Mailer:        mailer,
		VFS:           memory.New(),
		// Missing ExternalAuthentication deliberately fails required validation.
	})
	require.Nil(t, service, "Accept()")
	require.Error(t, err, "Accept()")
	require.Contains(t, err.Error(), "external authentication registry is required", "Accept()")
	require.True(t, persistence.closed.Load(), "Accept() did not close every supplied lifecycle resource")
	require.True(t, cache.closed.Load(), "Accept() did not close every supplied lifecycle resource")
	require.True(t, mailer.closed.Load(), "Accept() did not close every supplied lifecycle resource")
	require.True(t, clusterTransport.stopped.Load(), "Accept() did not close every supplied lifecycle resource")
	require.Empty(t, configuration.AddListener(func(config.Config, config.Config) error { return nil }))
	err = logger.Configure(logging.Config{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "closed")
}

func TestAcceptReturnsTheValidatedConstructionSnapshot(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	initial := configuration.Get()
	initial.Server.PublicURL = "https://initial.example.test"
	initial.Authentication.Bootstrap.DevelopmentMode = false
	_, _, err = configuration.Set(context.Background(), initial)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	service, snapshot, err := Accept(context.Background(), resources)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	updated := configuration.Get()
	updated.Server.PublicURL = "https://updated.example.test"
	_, _, err = configuration.Set(context.Background(), updated)
	require.NoError(t, err)
	require.Equal(t, "https://initial.example.test", snapshot.Server.PublicURL, "snapshot public URL")
}

func TestAcceptClosesOwnedResourcesOnSchemaFailure(t *testing.T) {
	t.Parallel()

	schemaErr := errors.New("schema is incompatible")
	configuration, err := config.NewStore(
		context.Background(), config.NewMemoryStore(nil), config.StoreOptions{},
	)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	persistence := &trackedStore{validateErr: schemaErr}
	clusterTransport := &trackedCluster{}
	resources.Persistence = persistence
	resources.Cluster = clusterTransport
	service, _, err := Accept(context.Background(), resources)
	require.Nil(t, service, "Accept(schema failure)")
	require.ErrorIs(t, err, schemaErr, "Accept(schema failure)")
	require.True(t, persistence.closed.Load(), "schema failure did not close accepted resources")
	require.True(t, clusterTransport.stopped.Load(), "schema failure did not close accepted resources")
}

func TestAcceptClosesOwnedResourcesOnProviderConfigurationFailure(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(), config.NewMemoryStore(nil), config.StoreOptions{},
	)
	require.NoError(t, err)
	settings := configuration.Get()
	settings.Authentication.External.Providers = []config.ExternalAuthenticationProvider{{
		ID: "missing-factory", Type: "cas",
		DisplayName: "Missing", Enabled: true,
		Settings: json.RawMessage(`{"BaseURL":"https://cas.example.test"}`),
	}}
	_, _, err = configuration.Set(context.Background(), settings)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	providers, err := externalauth.NewRegistry(failingProviderType{})
	require.NoError(t, err)
	persistence := &trackedStore{}
	resources.Persistence = persistence
	resources.ExternalAuthentication = providers
	service, _, err := Accept(context.Background(), resources)
	require.Nil(t, service, "Accept(provider failure)")
	require.Error(t, err, "Accept(provider failure)")
	require.Contains(t, err.Error(), "configure external authentication provider \"missing-factory\": settings rejected", "Accept(provider failure)")
	require.True(t, persistence.closed.Load(), "provider configuration failure did not close accepted Store")
}

func TestAcceptStartsWithoutAProviderWhosePluginIsOff(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(), config.NewMemoryStore(nil), config.StoreOptions{},
	)
	require.NoError(t, err)
	settings := configuration.Get()
	settings.Authentication.External.Providers = []config.ExternalAuthenticationProvider{{
		ID: "campus-cas", Type: "cas",
		DisplayName: "Campus", Enabled: true,
		Settings: json.RawMessage(`{"BaseURL":"https://cas.example.test"}`),
	}}
	_, _, err = configuration.Set(context.Background(), settings)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	providers, err := externalauth.NewRegistry()
	require.NoError(t, err)
	resources.ExternalAuthentication = providers

	service, _, err := Accept(context.Background(), resources)
	require.NoError(t, err, "a sign-in provider whose plugin is off does not stop the platform")
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	_, exists := providers.Provider("campus-cas")
	require.False(t, exists)
	require.Equal(t, []string{"campus-cas"}, providers.Unavailable())
}

func TestAcceptRejectsClosedConfigurationListenerRegistration(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(), config.NewMemoryStore(nil), config.StoreOptions{},
	)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	persistence := &trackedStore{}
	resources.Persistence = persistence
	require.NoError(t, configuration.Close())
	service, _, err := Accept(context.Background(), resources)
	require.Nil(t, service, "Accept(closed configuration)")
	require.Error(t, err, "Accept(closed configuration)")
	require.Contains(t, err.Error(), "register dynamic configuration listener", "Accept(closed configuration)")
	require.True(t, persistence.closed.Load(), "listener registration failure did not close accepted Store")
}

func (testStore) Institution() store.InstitutionStore                 { return nil }
func (testStore) AccessPolicy() store.AccessPolicyStore               { return nil }
func (testStore) PluginSettings() store.PluginSettingsStore           { return nil }
func (testStore) EnvironmentProfile() store.EnvironmentProfileStore   { return nil }
func (testStore) AttemptEnvironment() store.AttemptEnvironmentStore   { return nil }
func (testStore) AttemptRuntimeLease() store.AttemptRuntimeLeaseStore { return nil }
func (testStore) DesktopCompatibilityPolicy() store.DesktopCompatibilityPolicyStore {
	return nil
}
func (testStore) RetentionPolicy() store.RetentionPolicyStore                   { return nil }
func (testStore) Retention() store.RetentionStore                               { return nil }
func (testStore) AcademicUnit() store.AcademicUnitStore                         { return nil }
func (testStore) Programme() store.ProgrammeStore                               { return nil }
func (testStore) ProgrammeLevel() store.ProgrammeLevelStore                     { return nil }
func (testStore) AcademicPeriod() store.AcademicPeriodStore                     { return nil }
func (testStore) ExamAuthoring() store.ExamAuthoringStore                       { return nil }
func (testStore) ExamCorrection() store.ExamCorrectionStore                     { return nil }
func (testStore) ExamRecords() store.ExamRecordsStore                           { return nil }
func (testStore) ExamExport() store.ExamExportStore                             { return nil }
func (testStore) AuditExport() store.AuditExportStore                           { return nil }
func (testStore) ExamAttemptParticipation() store.ExamAttemptParticipationStore { return nil }

func (testStore) ExamAttemptSupervision() store.ExamAttemptSupervisionStore { return nil }

func (testStore) ExamAttemptScreenClip() store.ExamAttemptScreenClipStore { return nil }

func (testStore) ExamAttemptView() store.ExamAttemptViewStore           { return nil }
func (testStore) ExamFocusLoss() store.ExamFocusLossStore               { return nil }
func (testStore) SecurityPreflight() store.SecurityPreflightStore       { return nil }
func (testStore) NativeDelivery() store.NativeDeliveryStore             { return nil }
func (testStore) BrowserDelivery() store.BrowserDeliveryStore           { return nil }
func (testStore) DeliveryBudget() store.DeliveryBudgetStore             { return nil }
func (testStore) ExamAttemptWorkspace() store.ExamAttemptWorkspaceStore { return nil }
func (testStore) ExamSubmission() store.ExamSubmissionStore             { return nil }
func (testStore) ExamIntegrityReview() store.ExamIntegrityReviewStore   { return nil }
func (testStore) ExamResource() store.ExamResourceStore                 { return nil }
func (testStore) ExamRevision() store.ExamRevisionStore                 { return nil }
func (testStore) ExamSitting() store.ExamSittingStore                   { return nil }
func (testStore) ExamStarterWorkspace() store.ExamStarterWorkspaceStore { return nil }
func (testStore) Class() store.ClassStore                               { return nil }
func (testStore) User() store.UserStore                                 { return nil }
func (testStore) ExternalIdentity() store.ExternalIdentityStore {
	return nil
}
func (testStore) ExternalLoginState() store.ExternalLoginStateStore {
	return nil
}
func (testStore) UserToken() store.UserTokenStore { return nil }
func (testStore) PersonalAccessToken() store.PersonalAccessTokenStore {
	return nil
}
func (testStore) MFA() store.MFAStore                               { return nil }
func (testStore) Affiliation() store.AffiliationStore               { return nil }
func (testStore) AcademicUnitMember() store.AcademicUnitMemberStore { return nil }
func (testStore) ClassMember() store.ClassMemberStore               { return nil }
func (testStore) PasswordCredential() store.PasswordCredentialStore { return nil }
func (testStore) Session() store.SessionStore                       { return nil }
func (testStore) SessionCredential() store.SessionCredentialStore   { return nil }
func (testStore) Role() store.RoleStore                             { return nil }
func (testStore) RoleBinding() store.RoleBindingStore               { return nil }
func (testStore) Audit() store.AuditStore                           { return nil }
func (testStore) Installation() store.InstallationStore             { return nil }
func (testStore) ClusterDiscovery() store.ClusterDiscoveryStore     { return nil }
func (testStore) ServingNodeLease() store.ServingNodeLeaseStore     { return nil }
func (testStore) CommandOutcome() store.CommandOutcomeStore         { return nil }
func (testStore) Ping(context.Context) error                        { return nil }
func (testStore) GetDBSchemaVersion(context.Context) (int, error)   { return 0, nil }
func (testStore) GetLocalSchemaVersion() (int, error)               { return 0, nil }
func (testStore) ValidateSchema(context.Context) error              { return nil }
func (testStore) Close() error                                      { return nil }

func (testCache) Get(context.Context, string) ([]byte, error) {
	return nil, ErrCacheMiss
}
func (testCache) Set(context.Context, string, []byte, time.Duration, CacheCondition) error {
	return nil
}
func (testCache) Delete(context.Context, string) error { return nil }
func (testCache) Add(context.Context, string, int64, time.Duration) (int64, error) {
	return 0, nil
}
func (testCache) Ping(context.Context) error { return nil }
func (testCache) Close() error               { return nil }

func (testMailer) Enabled() bool      { return false }
func (testMailer) From() mail.Address { return mail.Address{} }
func (testMailer) Send(context.Context, mail.Message) (mail.Receipt, error) {
	return mail.Receipt{}, ErrMailDisabled
}
func (testMailer) Test(context.Context) error { return nil }
func (testMailer) Close() error               { return nil }

func (s *trackedStore) Close() error {
	s.closed.Store(true)
	return nil
}

func (s *trackedStore) ValidateSchema(context.Context) error { return s.validateErr }

func (c *unhealthyCache) Ping(context.Context) error {
	return context.DeadlineExceeded
}

func (c *unhealthyCache) Close() error {
	c.closed.Store(true)
	return nil
}

func (c *cleanupErrorCache) Close() error {
	c.closed.Store(true)
	return errCacheCleanup
}

func (m *trackedMailer) Close() error {
	m.closed.Store(true)
	return nil
}

func (c *trackedCluster) NodeID() string {
	return "test-node"
}

func (c *trackedCluster) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.started.Store(true)
	return nil
}

func (c *trackedCluster) Stop(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.stopped.Store(true)
	return nil
}

func (c *blockingStopCluster) Stop(ctx context.Context) error {
	close(c.entered)
	<-c.release
	c.stopped.Store(true)
	return ctx.Err()
}

func (c *trackedCluster) Ping(ctx context.Context) error {
	return ctx.Err()
}

func (c *trackedCluster) RegisterHandler(cluster.Event, cluster.Handler) error {
	return nil
}

func (c *trackedCluster) Broadcast(context.Context, *cluster.Message) error {
	return nil
}

func (c *trackedCluster) SendToNode(context.Context, string, *cluster.Message) error {
	return nil
}

func TestServiceReconfiguresLoggerFromSharedConfiguration(t *testing.T) {
	t.Parallel()

	firstPath := filepath.Join(t.TempDir(), "first.log")
	secondPath := filepath.Join(t.TempDir(), "second.log")
	store, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	initial := store.Get()
	initial.Log.Targets = []config.LogTarget{{
		Name: "file", Type: "file", Level: "info", Format: "json", File: firstPath,
		QueueSize: 256, MaxSizeMB: 100,
	}}
	_, _, err = store.Set(context.Background(), initial)
	require.NoError(t, err)

	resources := completeOwnedResources(t, store)
	logger := resources.Logger
	service, err := acceptForTest(resources)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	logger.Info("first target")
	require.NoError(t, logger.Flush())

	updated := store.Get()
	updated.Log.Targets[0].File = secondPath
	_, _, err = store.Set(context.Background(), updated)
	require.NoError(t, err)
	logger.Info("second target")
	require.NoError(t, logger.Flush())

	firstData, err := os.ReadFile(firstPath)
	require.NoError(t, err)
	secondData, err := os.ReadFile(secondPath)
	require.NoError(t, err)
	require.Contains(t, string(firstData), "first target")
	require.NotContains(t, string(firstData), "second target")
	require.Contains(t, string(secondData), "second target", "second target")
}

func TestServiceAtomicallyReconfiguresExternalProviders(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{
			LookupEnv: func(string) (string, bool) { return "", false },
		},
	)
	require.NoError(t, err)
	initial := configuration.Get()
	initial.Authentication.External.Providers =
		[]config.ExternalAuthenticationProvider{{
			ID: "campus-cas", Type: "cas",
			DisplayName: "Campus CAS", Enabled: true,
			Settings: json.RawMessage(`{"BaseURL":"https://cas.example.edu/cas","ValidationPath":"/p3/serviceValidate","Timeout":"5s","MaxResponseBytes":65536,"Claims":{"Subject":"user"}}`),
		}}
	_, _, err = configuration.Set(
		context.Background(),
		initial,
	)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	providers := resources.ExternalAuthentication
	service, err := acceptForTest(resources)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	descriptors := providers.Descriptors()
	require.Len(t, descriptors, 1)
	require.Equal(t, "campus-cas", descriptors[0].ID)

	updated := configuration.Get()
	updated.Authentication.External.Providers[0].Enabled = false
	_, _, err = configuration.Set(
		context.Background(),
		updated,
	)
	require.NoError(t, err)
	require.Empty(t, providers.Descriptors())
}

func TestServiceConstructionFailureClosesOwnedInfrastructure(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = configuration.Close() })

	persistence := &trackedStore{}
	cache := &unhealthyCache{}
	mailer := &trackedMailer{}
	cluster := &trackedCluster{}
	logger, err := logging.New()
	require.NoError(t, err)
	providers, err := externalauth.NewRegistry()
	require.NoError(t, err)
	_, err = acceptForTest(OwnedResources{
		Configuration:          configuration,
		Logger:                 logger,
		Persistence:            persistence,
		Cache:                  cache,
		Cluster:                cluster,
		Mailer:                 mailer,
		VFS:                    memory.New(),
		ExternalAuthentication: providers,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "cache")
	assert.True(t, persistence.closed.Load(), "store was not closed after dependency failure")
	assert.True(t, cache.closed.Load(), "cache was not closed after dependency failure")
	assert.True(t, mailer.closed.Load(), "mailer was not closed after dependency failure")
	assert.True(t, cluster.stopped.Load(), "cluster transport was not stopped after dependency failure")
}

func TestServiceConstructionFailurePreservesCleanupError(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	logger, err := logging.New()
	require.NoError(t, err)
	providers, err := externalauth.NewRegistry()
	require.NoError(t, err)
	cache := &cleanupErrorCache{}
	_, err = acceptForTest(OwnedResources{
		Configuration:          configuration,
		Logger:                 logger,
		Persistence:            testStore{},
		Cache:                  cache,
		Cluster:                &trackedCluster{},
		Mailer:                 testMailer{},
		VFS:                    memory.New(),
		ExternalAuthentication: providers,
	})
	require.ErrorIs(t, err, context.DeadlineExceeded, "New() error")
	require.ErrorIs(t, err, errCacheCleanup, "New() error")
}

func TestServiceOwnsClusterLifecycle(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	cluster := &trackedCluster{}
	settings := completeOwnedResources(t, configuration)
	settings.Cluster = cluster
	service, err := acceptForTest(settings)
	require.NoError(t, err)
	require.False(t, cluster.started.Load(), "cluster transport started during construction before handlers can be registered")
	require.NoError(t, service.Start(context.Background()))
	require.True(t, cluster.started.Load(), "platform did not start cluster transport")
	require.NoError(t, service.Close(context.Background()))
	require.True(t, cluster.stopped.Load(), "platform did not stop cluster transport")
}

func TestServiceDoesNotClosePersistenceBeforeClusterStopReturns(t *testing.T) {
	t.Parallel()

	configuration, err := config.NewStore(
		context.Background(),
		config.NewMemoryStore(nil),
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	cluster := &blockingStopCluster{entered: make(chan struct{}), release: make(chan struct{})}
	persistence := &trackedStore{}
	settings := completeOwnedResources(t, configuration)
	settings.Cluster = cluster
	settings.Persistence = persistence
	service, err := acceptForTest(settings)
	require.NoError(t, err)

	closed := make(chan error, 1)
	go func() { closed <- service.Close(context.Background()) }()
	<-cluster.entered
	require.False(t, persistence.closed.Load(), "persistence closed while the owned cluster stop was still running")
	close(cluster.release)
	require.NoError(t, (<-closed))
	require.True(t, persistence.closed.Load(), "persistence remained open after cluster stop completed")
}

var _ Cluster = (*trackedCluster)(nil)
var _ Cluster = (*blockingStopCluster)(nil)

func TestServiceReloadRollsBackEveryConsumerWhenOneCannotApply(t *testing.T) {
	t.Parallel()

	backing := config.NewMemoryStore(nil)
	configuration, err := config.NewStore(
		context.Background(),
		backing,
		config.StoreOptions{LookupEnv: func(string) (string, bool) { return "", false }},
	)
	require.NoError(t, err)
	initial := configuration.Get()
	initial.Authentication.External.Providers = []config.ExternalAuthenticationProvider{{
		ID: "campus-cas", Type: "cas",
		DisplayName: "Campus CAS", Enabled: true,
		Settings: json.RawMessage(`{"BaseURL":"https://cas.example.edu/cas","ValidationPath":"/p3/serviceValidate","Timeout":"5s","MaxResponseBytes":65536,"Claims":{"Subject":"user"}}`),
	}}
	_, _, err = configuration.Set(context.Background(), initial)
	require.NoError(t, err)
	resources := completeOwnedResources(t, configuration)
	providers := resources.ExternalAuthentication
	service, err := acceptForTest(resources)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close(context.Background()) })

	// The provider change applies first; the logger then refuses its change
	// because it has already shut down.
	require.NoError(t, resources.Logger.Shutdown(context.Background()))
	reloaded := configuration.Get()
	reloaded.Authentication.External.Providers[0].Enabled = false
	reloaded.Log.Targets[0].Level = "debug"
	data, err := json.Marshal(reloaded)
	require.NoError(t, err)
	require.NoError(t, backing.Save(context.Background(), data))

	for range 2 {
		_, err = service.ReloadConfiguration(context.Background())
		require.Error(t, err, "a reload that the logger could not apply reported success")
		require.Equal(t, initial.Log, configuration.Get().Log)
		require.True(t, configuration.Get().Authentication.External.Providers[0].Enabled)
		require.Len(t, providers.Descriptors(), 1, "external providers were not restored")
	}
}

// failingProviderType offers the CAS protocol but rejects every provider's
// settings, as a protocol does when it cannot build a configured provider.
type failingProviderType struct{}

func (failingProviderType) Type() string { return "cas" }

func (failingProviderType) New(plugin.IdentityProviderDefinition) (plugin.IdentityProvider, error) {
	return nil, errors.New("settings rejected")
}

func (testStore) AssistantProfile() store.AssistantProfileStore { return nil }

func (testStore) AssistantTranscript() store.AssistantTranscriptStore { return nil }
