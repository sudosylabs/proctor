// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/assistant"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/effects"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/workspace"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/filecontent"
	"github.com/sudosylabs/proctor/server/httpapi"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/metrics"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/platform"
	"github.com/sudosylabs/proctor/server/platform/executionhost"
	"github.com/sudosylabs/proctor/server/plugin/zipexport"
	"github.com/sudosylabs/proctor/server/pluginhost"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/tracing"
	"github.com/sudosylabs/proctor/server/transport/attemptws"
	"github.com/sudosylabs/proctor/server/websocket"
	"github.com/sudosylabs/proctor/server/webui"
)

type compositionInput struct {
	serviceEnvironment ServiceEnvironment
	environment        config.Environment
	// schema is schemaRequireCurrent for offline host commands, which replace
	// startup migration with a strict schema version check.
	schema schemaPolicy
	// migrating is told while the startup migration runs; nil tells no one.
	migrating MigratingNotifier
	overrides TestingOverrides
	// observeRelease sees a failed composition's release record before its
	// owners close. Closing the real hub and transport has no observable
	// effect, so TestConsumerConstructionFailuresUnwindExactlyOnce uses it.
	// Production leaves it nil.
	observeRelease func(compositionRelease)
}

var errDurableJobRuntimeUnavailable = errors.New("application Job runtime is unavailable")

// compositionResult is the assembled node. server owns every lifecycle;
// application and handler are borrowed handles that only NewForTesting hands
// out.
type compositionResult struct {
	server      *Server
	application *app.App
	handler     http.Handler
}

// composeNode is the one construction path for production and tests. It
// stays inert and hands every lifecycle to the returned Server.
func composeNode(ctx context.Context, input compositionInput) (*compositionResult, error) {
	if !input.serviceEnvironment.valid() {
		return nil, errors.New("invalid service environment")
	}

	infrastructure, err := openRuntimeInfrastructure(ctx, input.environment, input.overrides, input.schema, input.migrating)
	if err != nil {
		return nil, fmt.Errorf("acquire infrastructure: %w", err)
	}

	// Ownership moves to the platform in one step; capabilities carry no
	// lifecycle of their own.
	applicationPlatform, snapshot, capabilities, err := infrastructure.acceptPlatform(ctx)
	if err != nil {
		return nil, fmt.Errorf("accept platform ownership: %w", err)
	}

	logStartupInfrastructure(snapshot, capabilities.logger, capabilities.migration)
	capabilities.logger.Info("service environment selected",
		logging.String("environment", string(input.serviceEnvironment)),
		logging.Bool("desktop_compatibility_enforced", input.serviceEnvironment != ServiceEnvironmentDev),
	)

	// From here a failure releases only the consumers already built, then the
	// platform.
	release := compositionRelease{
		platform:        applicationPlatform,
		shutdownTimeout: snapshot.Server.ShutdownTimeout.Duration,
		metrics:         capabilities.metrics,
		tracing:         capabilities.tracing,
		plugins:         capabilities.plugins,
	}
	result, err := composeConsumers(ctx, applicationPlatform, snapshot, capabilities, input, &release)
	if err != nil {
		if input.observeRelease != nil {
			input.observeRelease(release)
		}
		return nil, release.fail(err)
	}
	return result, nil
}

// composeConsumers constructs every consumer of the accepted platform and
// assembles the inert Server. It records each closable consumer in release as
// soon as it is built; the caller releases them when composeConsumers fails.
func composeConsumers(
	ctx context.Context,
	applicationPlatform *platform.Service,
	snapshot config.Config,
	capabilities constructionCapabilities,
	input compositionInput,
	release *compositionRelease,
) (*compositionResult, error) {
	localizer, mailRenderer, err := composeLocalization(snapshot)
	if err != nil {
		return nil, err
	}

	bindLocalizationSettings(capabilities.configuration, localizer)

	// A lifecycle-only graph without persistence has no saved settings to
	// follow.
	var reconciler *pluginhost.Reconciler
	if saved := capabilities.persistence.PluginSettings(); saved != nil {
		reconciler = pluginhost.NewReconciler(
			saved, capabilities.plugins, snapshot, capabilities.logger, capabilities.pluginSettingsCount,
		)
	}
	applicationDeps, err := composeApplicationDependencies(ctx, snapshot, capabilities, input, mailRenderer)
	if err != nil {
		return nil, err
	}
	if capabilities.configuration != nil {
		applicationDeps.CurrentExecutionEnabled = func() bool { return capabilities.configuration.Get().Execution.Enabled }
		applicationDeps.RunningSettings = capabilities.configuration.Get
	}
	applicationDeps.ValidatePluginSecrets = capabilities.plugins.ValidateSecrets
	applicationDeps.CompiledPluginIDs = capabilities.plugins.PluginIDs
	applicationDeps.MetricsServingAddress = capabilities.metrics.ServingAddress
	applicationDeps.AssistantCluster = capabilities.cluster
	applicationDeps.Plugins = pluginhost.Catalog(capabilities.plugins, reconciler)
	environments, executionHosts, err := composeEnvironments(snapshot, capabilities, input)
	if err != nil {
		return nil, err
	}
	if environments != nil {
		applicationDeps.EnvironmentWaker = environments.Waker()
		applicationDeps.WorkspaceObservers = []func(context.Context, workspace.Changed){environment.WorkspaceObserver(environments.Waker())}
		applicationDeps.EnvironmentSettles = environments.Settles()
		applicationDeps.EnvironmentDiagnostics = environments.Report
		applicationDeps.EnvironmentHosts, applicationDeps.ExecutionHostInventory = environments.Hosts(), executionHosts
		applicationDeps.KillSealedAssistantSessions = environments.KillSealedAssistantSessions
	}

	application, err := app.New(applicationDeps)
	if err != nil {
		return nil, fmt.Errorf("construct application: %w", err)
	}
	// An absent runtime stays an untyped nil so the Server skips its stage.
	var environmentRuntime runtimeComponent
	if environments != nil {
		sittings := capabilities.persistence.ExamSitting()
		publishEnd := func(ctx context.Context, sittingID model.ExamSittingID, attemptID model.ExamAttemptID,
			candidate model.UserID, result *store.AssistantSessionEndResult,
		) error {
			return effects.PublishAssistantSessionEnded(ctx, sittings, application.ExamChanges, sittingID, attemptID, candidate, result)
		}
		if err = environments.Complete(application.AttemptWorkspace, applicationDeps.FileContent, publishEnd); err != nil {
			return nil, err
		}
		environmentRuntime = environments
	}
	if err = application.Realtime.AttachClusterFanout(capabilities.cluster); err != nil {
		return nil, fmt.Errorf("attach realtime cluster fan-out: %w", err)
	}

	readiness, err := composeReadiness(applicationPlatform)
	if err != nil {
		return nil, err
	}

	buildInfo := resolveBuildInfo(input.overrides.BuildInfo)
	webSocketHub, err := composeRealtimeHub(application, capabilities, snapshot.Server.PublicURL, localizer, release)
	if err != nil {
		return nil, err
	}

	httpSettings, err := httpAPISettings(readiness, buildInfo, snapshot, capabilities, webSocketHub, localizer)
	if err != nil {
		return nil, err
	}
	httpSettings.CurrentRecentAuthenticationTTL = applicationDeps.CurrentRecentTTL

	httpAPI, err := httpapi.New(application, httpSettings)
	if err != nil {
		return nil, fmt.Errorf("construct HTTP API: %w", err)
	}

	release.transport = httpAPI.Close
	rootTransport, err := composeRootTransport(httpAPI, buildInfo, snapshot, input.overrides.WebappFiles)
	if err != nil {
		return nil, err
	}

	release.transport = rootTransport.Close
	// An absent engine stays an untyped nil so the Server skips the Job stage.
	var jobRuntime runtimeComponent
	if engine := application.JobEngine(); engine != nil {
		jobRuntime = engine
	}
	if jobRuntime == nil && !input.overrides.AllowMissingJobs {
		return nil, fmt.Errorf("require durable Job runtime: %w", errDurableJobRuntimeUnavailable)
	}

	var leaseRecorder cluster.LeaseRecorder
	if capabilities.metrics != nil {
		leaseRecorder = capabilities.metrics.ServingLeaseRecorder()
	}
	servingLease, err := cluster.NewServingLease(capabilities.persistence.ServingNodeLease(), capabilities.nodeID, leaseRecorder,
		capabilities.settingsSnapshot != nil && snapshot.VFS.Backend == "local")
	if err != nil {
		return nil, fmt.Errorf("construct serving node lease: %w", err)
	}

	settings := runtimeSettingsFromConfig(snapshot.Server)
	var watcher *runtime.Watcher
	if capabilities.settingsSnapshot != nil {
		persistence := capabilities.persistence.Settings()
		settings.tls.letsEncryptCache = runtime.NewCertificateCache(persistence, capabilities.settingsSealer)
		watcher = runtime.NewWatcher(persistence, capabilities.settingsSealer, capabilities.configuration,
			capabilities.settingsNotifications, capabilities.logger, store.SettingsNode{
				NodeID: capabilities.nodeID, Hostname: capabilities.hostname,
			}, capabilities.advertiseAddress, *capabilities.settingsSnapshot)
	}

	// No listener, goroutine, readiness or transport lifecycle operation runs
	// during composition.
	node := &Server{components: runtimeComponents{
		platform:              applicationPlatform,
		reconciler:            application.Identity,
		administratorRecovery: application.Identity,
		settings:              settings,
		settingsWatcher:       watcher,
		logger:                capabilities.logger,
		jobs:                  jobRuntime,
		environments:          environmentRuntime,
		assistant:             application.Assistant,
		servingLease:          servingLease,
		transport:             rootTransport,
		websocket:             webSocketHub,
		stopRealtimeHints: func(ctx context.Context) error {
			return errors.Join(application.CloseAttemptEvidenceHints(ctx), application.ExamChanges.Close(ctx))
		},
		plugins:          capabilities.plugins,
		pluginReconciler: reconciler,
		metrics:          capabilities.metrics,
		tracing:          capabilities.tracing,
		readiness:        readiness,
		listen:           net.Listen,
		newHTTP:          newHTTPServer,
	}}
	return &compositionResult{server: node, application: application, handler: rootTransport}, nil
}

func composeRealtimeHub(
	application *app.App,
	capabilities constructionCapabilities,
	publicURL string,
	localizer *localization.Localizer,
	release *compositionRelease,
) (*websocket.Hub, error) {
	webSocketHub, err := websocket.NewHub(
		application.RealtimeAdmission,
		attemptws.Commands(application.AttemptParticipation, application.AttemptIntegrity),
		capabilities.logger,
		publicURL,
		capabilities.nodeID,
		localizer,
	)
	if err != nil {
		return nil, fmt.Errorf("construct WebSocket hub: %w", err)
	}

	release.websocket = webSocketHub.Close
	if capabilities.metrics != nil {
		if err = webSocketHub.AttachRecorder(capabilities.metrics); err != nil {
			return nil, fmt.Errorf("attach WebSocket metrics: %w", err)
		}
	}

	if err = application.Realtime.AttachSink(webSocketHub); err != nil {
		return nil, fmt.Errorf("attach realtime sink: %w", err)
	}

	return webSocketHub, nil
}

// composeEnvironments builds this node's execution environments, or nil when
// the installation runs none. Development accepts hosts that share the
// machine's kernel; a test's dialer replaces dialing a host.
func composeEnvironments(
	snapshot config.Config,
	capabilities constructionCapabilities,
	input compositionInput,
) (*environment.Node, *executionhost.Hosts, error) {
	persistence := capabilities.persistence
	if persistence.AttemptEnvironment() == nil || (!snapshot.Execution.Enabled && capabilities.configuration == nil) {
		return nil, nil, nil
	}
	dial := input.overrides.ExecutionHostDial
	version := int64(0)
	if capabilities.settingsSnapshot != nil {
		version = capabilities.settingsSnapshot.Applied["Execution"]
	}
	loader := executionHistory{settings: persistence.Settings(), sealer: capabilities.settingsSealer}
	hosts, err := executionhost.New(executionhost.Config{Hosts: placementHosts(snapshot.Execution), Dial: dial, Revision: version, History: loader.hosts,
		AllowUnisolated: input.serviceEnvironment == ServiceEnvironmentDev || dial != nil})
	if err != nil {
		return nil, nil, fmt.Errorf("construct execution hosts: %w", err)
	}
	node, err := environment.NewNode(environment.NodeDependencies{
		Cluster:           capabilities.cluster,
		Environments:      persistence.AttemptEnvironment(),
		AssistantSessions: persistence.AssistantTranscript(),
		Evidence:          persistence.ExamAttemptWorkspace(),
		Leases:            persistence.AttemptRuntimeLease(),
		Hosts:             hosts,
		NodeID:            capabilities.nodeID,
		Owners:            snapshot.Execution.Owners,
		Logger:            capabilities.logger,
	})
	if err != nil {
		return nil, nil, errors.Join(err, hosts.Close())
	}
	if capabilities.configuration != nil {
		capabilities.configuration.AddCategoryListener("Execution", func(_, next config.Config) error {
			revision := version + 1
			if capabilities.settingsSealer != nil {
				var err error
				revision, err = loader.match(next.Execution)
				if err != nil {
					return err
				}
			}
			if err := hosts.Apply(revision, placementHosts(next.Execution)); err != nil {
				return err
			}
			version = revision
			node.SetOwnerLimit(next.Execution.Owners)
			return nil
		})
	}
	return node, hosts, nil
}

func bindLocalizationSettings(configuration *config.Store, localizer *localization.Localizer) {
	configuration.AddCategoryListener("Localization", func(_, next config.Config) error { return localizer.SetDefaultLocale(next.Localization.DefaultLocale) })
}

func composeLocalization(snapshot config.Config) (*localization.Localizer, *mail.TemplateRenderer, error) {
	catalogFiles, err := runtimeAssetDirectory("i18n")
	if err != nil {
		return nil, nil, fmt.Errorf("open localization catalogs: %w", err)
	}

	localizer, err := localization.New(catalogFiles, snapshot.Localization.DefaultLocale)
	if err != nil {
		return nil, nil, fmt.Errorf("construct localizer: %w", err)
	}
	// model.Locales is the rule for every saved language, so a catalog it does
	// not name would never be chosen and a name without a catalog would fail.
	if catalogs, supported := localizer.SupportedLocales(), model.Locales(); !slices.Equal(catalogs, supported) {
		return nil, nil, fmt.Errorf("i18n catalogs %v differ from the supported languages %v", catalogs, supported)
	}

	templateFiles, err := runtimeAssetDirectory("templates")
	if err != nil {
		return nil, nil, fmt.Errorf("open mail templates: %w", err)
	}

	mailRenderer, err := mail.NewRendererWithPolicy(templateFiles, localizer, mail.RendererPolicy{
		AllowLoopbackHTTPDevelopment: explicitLoopbackHTTPDevelopment(snapshot.Server.PublicURL),
		SupportAddress:               snapshot.Mail.SupportAddress,
		DisplayTimezone:              snapshot.Mail.DisplayTimezone,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("construct mail renderer: %w", err)
	}

	return localizer, mailRenderer, nil
}

func composeApplicationDependencies(
	ctx context.Context,
	snapshot config.Config,
	capabilities constructionCapabilities,
	input compositionInput,
	mailRenderer *mail.TemplateRenderer,
) (app.Dependencies, error) {
	var contentRecorder filecontent.WorkRecorder
	if capabilities.metrics != nil {
		contentRecorder = capabilities.metrics.WorkRecorder("file_content")
	}
	if _, offered := capabilities.plugins.ExportFormat(zipexport.MediaType); !offered {
		capabilities.logger.Warn("Exam exports are unavailable: no active plugin offers the zip export format")
	}
	content, err := filecontent.New(
		capabilities.filesystem,
		filecontent.Policy{
			MaximumConcurrentOperations: snapshot.FileContent.MaximumConcurrentOperations,
			ExamExportFormat:            pluginhost.LiveExportFormat(capabilities.plugins, zipexport.MediaType),
		},
		contentRecorder,
	)
	if err != nil {
		return app.Dependencies{}, fmt.Errorf("construct file content: %w", err)
	}
	if capabilities.configuration != nil {
		capabilities.configuration.AddCategoryListener("FileContent", func(_, next config.Config) error {
			return content.SetWorkLimit(next.FileContent.MaximumConcurrentOperations)
		})
	}
	applicationDeps, err := applicationDependencies(capabilities, snapshot, content, mailRenderer)
	if err != nil {
		return app.Dependencies{}, fmt.Errorf("project application dependencies: %w", err)
	}
	applicationDeps.SkipDesktopCompatibility = input.serviceEnvironment == ServiceEnvironmentDev
	if input.overrides.AssistantGateway != nil && applicationDeps.AssistantEnabled {
		applicationDeps.AssistantGateway = input.overrides.AssistantGateway
		applicationDeps.AssistantLimits = input.overrides.AssistantLimits
	}
	if input.overrides.DesktopBuildCatalog != nil {
		applicationDeps.DesktopBuildCatalog = append([]model.DesktopBuildTuple(nil), input.overrides.DesktopBuildCatalog...)
	}
	attachApplicationTelemetry(&applicationDeps, capabilities, input.overrides.MailMetrics)
	bootstrapOutput := input.overrides.BootstrapSecretWriter
	if bootstrapOutput == nil {
		bootstrapOutput = os.Stderr
	}
	// An invalid authentication category can fall back to a configuration
	// with no setup secret. The node serves with setup closed until recovery
	// supplies a secret, rather than opening setup to an unauthenticated caller.
	if capabilities.settingsSnapshot == nil || snapshot.Authentication.Bootstrap.Secret != "" {
		applicationDeps.BootstrapProtection, err = identity.ResolveBootstrapProtection(ctx,
			snapshot.Authentication.Bootstrap.Secret, snapshot.Authentication.Bootstrap.DevelopmentMode,
			capabilities.persistence.Installation(), bootstrapOutput)
		if err != nil {
			return app.Dependencies{}, fmt.Errorf("protect installation bootstrap: %w", err)
		}
	}
	if capabilities.configuration != nil {
		applicationDeps.CurrentAssistant = bindAssistantSettings(capabilities.configuration, assistant.ProviderSettings{
			Gateway: applicationDeps.AssistantGateway, Providers: applicationDeps.AssistantProviders, Limits: applicationDeps.AssistantLimits,
		})
		live := &identity.LiveAuthentication{}
		applicationDeps.LiveAuthentication = live
		recorder := applicationDeps.PasswordWorkRecorder
		initialBootstrap := applicationDeps.BootstrapProtection
		initialBootstrapConfig := snapshot.Authentication.Bootstrap
		capabilities.configuration.AddCategoryListener("Authentication", func(old, next config.Config) error {
			proposed := authenticationSettings(next.Authentication, next.Server.PublicURL, capabilities.nodeID)
			var keyErr error
			proposed.Keys, keyErr = secretseal.NewMFASealer(next.Authentication.MFA)
			if keyErr != nil {
				return keyErr
			}
			var credentials store.MFAStore
			if capabilities.settingsSealer != nil {
				credentials = capabilities.persistence.MFA()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			bootstrap := next.Authentication.Bootstrap.Secret
			if next.Authentication.Bootstrap == old.Authentication.Bootstrap && bootstrap == "" && old.Authentication.Bootstrap == initialBootstrapConfig {
				bootstrap = initialBootstrap.Secret
			}
			return live.Apply(ctx, proposed, bootstrap, credentials, recorder)
		})
	}
	return applicationDeps, nil
}

func attachApplicationTelemetry(
	applicationDeps *app.Dependencies,
	capabilities constructionCapabilities,
	mailMetrics mail.DeliveryRecorder,
) {
	if capabilities.metrics != nil {
		applicationDeps.JobRecorder = capabilities.metrics.JobRecorder()
		applicationDeps.ObserveDomainEventRecovery = capabilities.metrics.ObserveDomainEventRecovery
		applicationDeps.OperationalRecorder = capabilities.metrics
		applicationDeps.PasswordWorkRecorder = capabilities.metrics.WorkRecorder("password")
	}
	if capabilities.tracing != nil {
		applicationDeps.JobTracer = capabilities.tracing
	}
	// Mail observations go to the test recorder, then Prometheus, then the
	// operational collector. With neither of the first two, the dependencies
	// keep the operational collector applicationDependencies built.
	var mailRecorders []mail.DeliveryRecorder
	if mailMetrics != nil {
		mailRecorders = append(mailRecorders, mailMetrics)
	}
	if capabilities.metrics != nil {
		mailRecorders = append(mailRecorders, capabilities.metrics.MailRecorder())
	}
	if len(mailRecorders) > 0 {
		mailDeliveryRecorder, mailMetricsReader := metrics.NewMailTelemetry(capabilities.logger, mailRecorders...)
		applicationDeps.MailDeliveryRecorder = mailDeliveryRecorder
		applicationDeps.MailMetricsReader = mailMetricsReader
	}
}

func composeReadiness(applicationPlatform *platform.Service) (*app.Health, error) {
	// Readiness requires both the lifecycle flag and a live, bounded probe of
	// the mandatory platform dependencies (PostgreSQL, cache, cluster, VFS).
	readiness, err := app.NewHealth(app.HealthDependencies{
		Probe:    applicationPlatform.CheckDependencies,
		Timeout:  app.DefaultReadinessProbeTimeout,
		Interval: time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("construct readiness: %w", err)
	}

	return readiness, nil
}

func resolveBuildInfo(buildInfo httpapi.BuildInfo) httpapi.BuildInfo {
	if buildInfo == (httpapi.BuildInfo{}) {
		current := app.CurrentBuildInfo()
		buildInfo = httpapi.BuildInfo{
			Version:   current.Version,
			Commit:    current.Commit,
			BuildTime: current.BuildTime,
			GoVersion: current.GoVersion,
		}
	}

	return buildInfo
}

func httpAPISettings(
	readiness *app.Health,
	buildInfo httpapi.BuildInfo,
	snapshot config.Config,
	capabilities constructionCapabilities,
	webSocketHub *websocket.Hub,
	localizer *localization.Localizer,
) (httpapi.Settings, error) {
	var httpMetrics route.Metrics
	if capabilities.metrics != nil {
		httpMetrics = capabilities.metrics
	}

	var httpTracer route.Tracing
	if capabilities.tracing != nil {
		httpTracer = capabilities.tracing
	}

	trustedProxies, err := config.ParseTrustedProxies(snapshot.Server.TrustedProxies)
	if err != nil {
		return httpapi.Settings{}, fmt.Errorf("parse trusted proxies: %w", err)
	}

	return httpapi.Settings{
		Logger:                  capabilities.logger,
		Localizer:               localizer,
		Health:                  readiness,
		Metrics:                 httpMetrics,
		Tracing:                 httpTracer,
		BuildInfo:               buildInfo,
		Plugins:                 pluginDirectory{host: capabilities.plugins},
		PublicURL:               snapshot.Server.PublicURL,
		DocumentationURL:        snapshot.Server.DocumentationURL,
		MaxBodyBytes:            snapshot.Server.MaxBodyBytes,
		ReadTimeout:             snapshot.Server.ReadTimeout.Duration,
		WriteTimeout:            snapshot.Server.WriteTimeout.Duration,
		TrustedProxies:          trustedProxies,
		RecentAuthenticationTTL: snapshot.Authentication.RecentAuthenticationTTL.Duration,
		NodeID:                  capabilities.nodeID,
		WebSocket:               webSocketHub,
		BinarySockets:           webSocketHub,
	}, nil
}

func composeRootTransport(
	httpAPI *route.API,
	buildInfo httpapi.BuildInfo,
	snapshot config.Config,
	overrideWebappFiles fs.FS,
) (runtimeTransport, error) {
	webappFiles := overrideWebappFiles
	if webappFiles == nil {
		webappFiles = os.DirFS(snapshot.Server.WebappDirectory)
	}
	webappHandler, err := webui.New(webappFiles, webui.Options{
		BuildVersion:     buildInfo.Version,
		BuildCommit:      buildInfo.Commit,
		NotFound:         httpAPI.NotFoundHandler(),
		MethodNotAllowed: httpAPI.MethodNotAllowedHandler(http.MethodGet, http.MethodHead),
	})
	if err != nil {
		return nil, fmt.Errorf("construct hosted webapp: %w", err)
	}
	rootTransport, err := newRootHTTPTransport(httpAPI, httpAPI, webappHandler, snapshot.Server.StrictTransportSecurity())
	if err != nil {
		return nil, fmt.Errorf("compose HTTP transports: %w", err)
	}
	return rootTransport, nil
}

// compositionRelease records the owners a failed composition must close. A
// later transport, such as the root transport that owns the API, replaces the
// one it wraps.
type compositionRelease struct {
	platform        runtimeComponent
	shutdownTimeout time.Duration
	metrics         runtimeMetrics
	tracing         *tracing.Module
	transport       func() error
	websocket       func(context.Context) error
	plugins         *pluginhost.Host
}

// fail joins cause with closing every owner built so far, under a fresh
// shutdown budget; a failed composition has spent none of it.
func (r compositionRelease) fail(cause error) error {
	budget, cancel := context.WithTimeout(context.Background(), r.shutdownTimeout)
	defer cancel()
	var transportErr, websocketErr, metricsErr, tracingErr error
	if r.transport != nil {
		transportErr = r.transport()
	}
	if r.websocket != nil {
		websocketErr = r.websocket(budget)
	}
	pluginsErr := r.plugins.Close(budget)
	if r.metrics != nil {
		metricsErr = r.metrics.Close(budget)
	}
	if r.tracing != nil {
		tracingErr = r.tracing.Close(budget)
	}
	return errors.Join(cause, transportErr, websocketErr, pluginsErr, errors.Join(metricsErr, tracingErr, r.platform.Close(budget)))
}
