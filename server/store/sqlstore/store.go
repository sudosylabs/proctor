// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/store.go. Proctor
// retains Mattermost's root SQL store, per-model store registry, centralized
// query builder, connection lifecycle, and interface-returning accessors.
// Proctor is PostgreSQL-only and omits replica, search, license, and transparent
// store-layer machinery until those capabilities have an actual consumer.

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/store"
)

const minimumPostgresVersion = 140000

// Settings configure the PostgreSQL connection pool and its timeouts; New
// rejects a pool smaller than the two connections a locked migration needs.
type Settings struct {
	DataSource            string
	MaxOpenConnections    int
	MaxIdleConnections    int
	ConnectionMaxLifetime time.Duration
	ConnectionMaxIdleTime time.Duration
	// ControlConnections sizes the pool kept for the serving node lease. It
	// stays open and full, so a lease renewal never waits for the main pool
	// or for a new connection.
	ControlConnections int
	QueryTimeout       time.Duration
	// ReadOnly opens every session with default_transaction_read_only, so
	// PostgreSQL itself rejects any write, DDL, or sequence advance the
	// holder attempts. Operator inspection commands open the store this way.
	ReadOnly bool
	// Diagnostics receives store failures that do not abort the parent write.
	Diagnostics *logging.Logger
	// ClockOffset lets a test advance PostgreSQL time for all its Stores.
	ClockOffset *TestClockOffset
	// TransactionRetry is zero, running every transaction once, unless set;
	// SettingsFromConfig sets DefaultTransactionRetry.
	TransactionRetry TransactionRetry
}

// SettingsFromConfig copies the database configuration into Settings. ReadOnly
// is never set from configuration; operator commands set it themselves.
func SettingsFromConfig(dataSource string, cfg config.Database) Settings {
	return Settings{
		DataSource:            dataSource,
		MaxOpenConnections:    cfg.MaxOpenConnections,
		MaxIdleConnections:    cfg.MaxIdleConnections,
		ConnectionMaxLifetime: cfg.ConnectionMaxLifetime.Duration,
		ConnectionMaxIdleTime: cfg.ConnectionMaxIdleTime.Duration,
		ControlConnections:    cfg.ControlConnections,
		QueryTimeout:          cfg.QueryTimeout.Duration,
		TransactionRetry:      DefaultTransactionRetry(),
	}
}

// BootstrapSettings opens only the connections needed to migrate and read
// configuration before a node knows the installation's pool settings.
func BootstrapSettings(dataSource string) Settings {
	settings := SettingsFromConfig(dataSource, config.Default().Database)
	settings.MaxOpenConnections = 2
	settings.MaxIdleConnections = 2
	settings.ControlConnections = 0
	return settings
}

func (s Settings) validate() error {
	if s.DataSource == "" {
		return errors.New("database data source is required")
	}
	if s.MaxOpenConnections < 2 {
		return errors.New("database max open connections must be at least 2 for locked migrations")
	}
	if s.MaxIdleConnections < 0 || s.MaxIdleConnections > s.MaxOpenConnections {
		return errors.New("database max idle connections must be between zero and max open connections")
	}
	if s.ControlConnections < 0 || s.ControlConnections > 4 {
		return errors.New("database control connections must be between 0 and 4")
	}
	if err := s.TransactionRetry.validate(); err != nil {
		return err
	}
	if s.ConnectionMaxLifetime <= 0 ||
		s.ConnectionMaxIdleTime <= 0 ||
		s.QueryTimeout <= 0 {
		return errors.New("database timeouts and connection lifetimes must be greater than zero")
	}
	return nil
}

// SQLStoreStores holds the concrete adapters behind the model-store contracts.
// Keeping this registry separate from SQLStore mirrors Mattermost's composition
// flow and makes future store decorators possible without changing callers.
type SQLStoreStores struct {
	institution                store.InstitutionStore
	academicUnit               store.AcademicUnitStore
	programme                  store.ProgrammeStore
	programmeLevel             store.ProgrammeLevelStore
	academicPeriod             store.AcademicPeriodStore
	examAuthoring              store.ExamAuthoringStore
	examRevision               store.ExamRevisionStore
	examSitting                store.ExamSittingStore
	examAttemptParticipation   store.ExamAttemptParticipationStore
	examAttemptSupervision     store.ExamAttemptSupervisionStore
	examAttemptScreenClip      store.ExamAttemptScreenClipStore
	examAttemptView            store.ExamAttemptViewStore
	examFocusLoss              store.ExamFocusLossStore
	securityPreflight          store.SecurityPreflightStore
	nativeDelivery             store.NativeDeliveryStore
	browserDelivery            store.BrowserDeliveryStore
	deliveryBudget             store.DeliveryBudgetStore
	examAttemptWorkspace       store.ExamAttemptWorkspaceStore
	examSubmission             store.ExamSubmissionStore
	examIntegrityReview        store.ExamIntegrityReviewStore
	examRecords                store.ExamRecordsStore
	examExport                 store.ExamExportStore
	auditExport                store.AuditExportStore
	examResource               store.ExamResourceStore
	examCorrection             store.ExamCorrectionStore
	examStarterWorkspace       store.ExamStarterWorkspaceStore
	class                      store.ClassStore
	user                       store.UserStore
	userSettings               store.UserSettingsStore
	file                       store.FileStore
	job                        store.JobStore
	domainEvent                store.DomainEventStore
	notification               store.NotificationStore
	mail                       store.MailStore
	externalIdentity           store.ExternalIdentityStore
	externalLoginState         store.ExternalLoginStateStore
	browserAuthentication      store.BrowserAuthenticationStore
	desktopRegistration        store.DesktopRegistrationStore
	userToken                  store.UserTokenStore
	invitation                 store.InvitationStore
	onboardingImport           store.OnboardingImportStore
	personalAccessToken        store.PersonalAccessTokenStore
	mfa                        store.MFAStore
	affiliation                store.AffiliationStore
	academicUnitMember         store.AcademicUnitMemberStore
	classMember                store.ClassMemberStore
	passwordCredential         store.PasswordCredentialStore
	session                    store.SessionStore
	sessionCredential          store.SessionCredentialStore
	role                       store.RoleStore
	roleBinding                store.RoleBindingStore
	audit                      store.AuditStore
	installation               store.InstallationStore
	accessPolicy               store.AccessPolicyStore
	desktopCompatibilityPolicy store.DesktopCompatibilityPolicyStore
	pluginSettings             store.PluginSettingsStore
	environmentProfile         store.EnvironmentProfileStore
	assistantProfile           store.AssistantProfileStore
	assistantTranscript        store.AssistantTranscriptStore
	attemptEnvironment         store.AttemptEnvironmentStore
	attemptRuntimeLease        store.AttemptRuntimeLeaseStore
	retentionPolicy            store.RetentionPolicyStore
	retention                  store.RetentionStore
	clusterDiscovery           store.ClusterDiscoveryStore
	servingNodeLease           store.ServingNodeLeaseStore
	commandOutcome             store.CommandOutcomeStore
	search                     store.SearchStore
	recentItem                 store.RecentItemStore
}

// SQLStore owns PostgreSQL connections and all concrete model stores.
type SQLStore struct {
	masterX *sqlxDBWrapper
	// controlX serves only the serving node lease; it is masterX when
	// Settings.ControlConnections is zero, as for operator commands.
	controlX                     *sqlxDBWrapper
	opened                       map[string]*countingConnector
	stores                       SQLStoreStores
	settings                     Settings
	executionLeaseSlots          chan struct{}
	deliveryAppendSlots          chan struct{}
	assistantAttributionFailures atomic.Uint64
	retrier                      *transactionRetrier
}

// sessionConnector connects with the session TimeZone fixed to UTC, replacing
// any the data source or server default names. Interval arithmetic on
// timestamptz (for example, a retention cutoff of 30 days) follows the
// session zone, so a server running in a
// daylight-saving zone would otherwise shift lifetimes by an hour across a
// transition. JIT compilation is turned off the same way: Proctor's queries
// are short, and the planner overestimates ranked searches enough to spend
// most of a second compiling one that runs in a fraction of that. A
// read-only connector likewise replaces any default_transaction_read_only the
// data source names.
func sessionConnector(dataSource string, readOnly bool, applicationName string) (*pq.Connector, error) {
	cfg, err := pq.NewConfig(dataSource)
	if err != nil {
		return nil, err
	}
	for name := range cfg.Runtime {
		if strings.EqualFold(name, "TimeZone") || strings.EqualFold(name, "jit") {
			delete(cfg.Runtime, name)
		}
	}
	if cfg.Runtime == nil {
		cfg.Runtime = map[string]string{}
	}
	cfg.Runtime["TimeZone"] = "UTC"
	cfg.Runtime["jit"] = "off"
	if applicationName != "" {
		for name := range cfg.Runtime {
			if strings.EqualFold(name, "application_name") {
				delete(cfg.Runtime, name)
			}
		}
		cfg.Runtime["application_name"] = applicationName
	}
	if readOnly {
		for name := range cfg.Runtime {
			if strings.EqualFold(name, "default_transaction_read_only") {
				delete(cfg.Runtime, name)
			}
		}
		cfg.Runtime["default_transaction_read_only"] = "on"
	}
	return pq.NewConnectorConfig(cfg)
}

// New opens the pool and verifies the server is at least PostgreSQL 14. It
// validates settings first and applies no migration.
func New(ctx context.Context, settings Settings) (*SQLStore, error) {
	if err := settings.validate(); err != nil {
		return nil, err
	}

	main, err := openMainPool(settings)
	if err != nil {
		return nil, err
	}
	db, mainConnector := main.db, main.connector

	retrier := &transactionRetrier{policy: settings.TransactionRetry}
	sqlStore := &SQLStore{
		retrier:  retrier,
		masterX:  newSqlxDBWrapper(db, settings.QueryTimeout, storeClock{offset: settings.ClockOffset}, retrier),
		opened:   map[string]*countingConnector{PoolMain: mainConnector},
		settings: settings,
		// A host-effect lease retains one connection while its owner performs
		// ordinary Store operations. Those operations must still make progress.
		executionLeaseSlots: make(chan struct{}, db.Stats().MaxOpenConnections-1),
		// Detail intake cannot fill the pool with transactions waiting on
		// attempt locks. Leave at least half the connections for control reads
		// and mutations, independently of the durable per-candidate rate limit.
		deliveryAppendSlots: make(chan struct{}, min(8, settings.MaxOpenConnections/2)),
	}
	if err := sqlStore.attachControlPool(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := sqlStore.Ping(ctx); err != nil {
		_ = sqlStore.Close()
		return nil, fmt.Errorf("connect PostgreSQL: %w", err)
	}
	if err := sqlStore.verifyPostgresVersion(ctx); err != nil {
		_ = sqlStore.Close()
		return nil, err
	}

	initializeStores(sqlStore)
	return sqlStore, nil
}

func initializeStores(sqlStore *SQLStore) {
	sqlStore.stores.institution = newSQLInstitutionStore(sqlStore)
	sqlStore.stores.academicUnit = newSQLAcademicUnitStore(sqlStore)
	sqlStore.stores.programme = newSQLProgrammeStore(sqlStore)
	sqlStore.stores.programmeLevel = newSQLProgrammeLevelStore(sqlStore)
	sqlStore.stores.academicPeriod = newSQLAcademicPeriodStore(sqlStore)
	sqlStore.stores.examAuthoring = newSQLExamAuthoringStore(sqlStore)
	sqlStore.stores.examRevision = newSQLExamRevisionStore(sqlStore)
	sqlStore.stores.examSitting = newSQLExamSittingStore(sqlStore)
	sqlStore.stores.examAttemptParticipation = &SQLExamAttemptParticipationStore{SQLStore: sqlStore}
	sqlStore.stores.examAttemptSupervision = &SQLExamAttemptSupervisionStore{SQLStore: sqlStore}
	sqlStore.stores.examAttemptScreenClip = &SQLExamAttemptScreenClipStore{SQLStore: sqlStore}
	sqlStore.stores.examAttemptView = &SQLExamAttemptViewStore{SQLStore: sqlStore}
	sqlStore.stores.examFocusLoss = newSQLExamFocusLossStore(sqlStore)
	sqlStore.stores.securityPreflight = newSQLSecurityPreflightStore(sqlStore)
	sqlStore.stores.nativeDelivery = newSQLNativeDeliveryStore(sqlStore)
	sqlStore.stores.browserDelivery = newSQLBrowserDeliveryStore(sqlStore)
	sqlStore.stores.deliveryBudget = newSQLDeliveryBudgetStore(sqlStore)
	sqlStore.stores.examAttemptWorkspace = NewSQLExamAttemptWorkspaceStore(sqlStore)
	sqlStore.stores.examSubmission = NewSQLExamSubmissionStore(sqlStore)
	sqlStore.stores.examIntegrityReview = NewSQLExamIntegrityReviewStore(sqlStore)
	sqlStore.stores.examResource = newSQLExamResourceStore(sqlStore)
	sqlStore.stores.examCorrection = newSQLExamCorrectionStore(sqlStore)
	sqlStore.stores.examStarterWorkspace = NewSQLExamStarterWorkspaceStore(sqlStore)
	sqlStore.stores.class = newSQLClassStore(sqlStore)
	sqlStore.stores.user = newSQLUserStore(sqlStore)
	sqlStore.stores.userSettings = newSQLUserSettingsStore(sqlStore)
	sqlStore.stores.file = newSQLFileStore(sqlStore)
	sqlStore.stores.job = newSQLJobStore(sqlStore)
	sqlStore.stores.mail = newSQLMailStore(sqlStore)
	sqlStore.stores.externalIdentity = newSQLExternalIdentityStore(sqlStore)
	sqlStore.stores.externalLoginState = newSQLExternalLoginStateStore(sqlStore)
	sqlStore.stores.browserAuthentication = newSQLBrowserAuthenticationStore(sqlStore)
	sqlStore.stores.desktopRegistration = newSQLDesktopRegistrationStore(sqlStore)
	sqlStore.stores.userToken = newSQLUserTokenStore(sqlStore)
	sqlStore.stores.invitation = newSQLInvitationStore(sqlStore)
	sqlStore.stores.onboardingImport = newSQLOnboardingImportStore(sqlStore)
	sqlStore.stores.personalAccessToken = newSQLPersonalAccessTokenStore(sqlStore)
	sqlStore.stores.mfa = newSQLMFAStore(sqlStore)
	sqlStore.stores.affiliation = newSQLAffiliationStore(sqlStore)
	sqlStore.stores.academicUnitMember = newSQLAcademicUnitMemberStore(sqlStore)
	sqlStore.stores.classMember = newSQLClassMemberStore(sqlStore)
	sqlStore.stores.passwordCredential = newSQLPasswordCredentialStore(sqlStore)
	sqlStore.stores.session = newSQLSessionStore(sqlStore)
	sqlStore.stores.sessionCredential = newSQLSessionCredentialStore(sqlStore)
	sqlStore.stores.role = newSQLRoleStore(sqlStore)
	sqlStore.stores.roleBinding = newSQLRoleBindingStore(sqlStore)
	sqlStore.stores.audit = newSQLAuditStore(sqlStore)
	sqlStore.stores.installation = newSQLInstallationStore(sqlStore)
	sqlStore.stores.accessPolicy = newSQLAccessPolicyStore(sqlStore)
	sqlStore.stores.desktopCompatibilityPolicy = newSQLDesktopCompatibilityPolicyStore(sqlStore)
	sqlStore.stores.pluginSettings = newSQLPluginSettingsStore(sqlStore)
	sqlStore.stores.environmentProfile = newSQLEnvironmentProfileStore(sqlStore)
	sqlStore.stores.assistantProfile = newSQLAssistantProfileStore(sqlStore)
	sqlStore.stores.assistantTranscript = newSQLAssistantTranscriptStore(sqlStore)
	sqlStore.stores.attemptEnvironment = newSQLAttemptEnvironmentStore(sqlStore)
	sqlStore.stores.attemptRuntimeLease = newSQLAttemptRuntimeLeaseStore(sqlStore)
	sqlStore.stores.retentionPolicy = newSQLRetentionPolicyStore(sqlStore)
	sqlStore.stores.retention = newSQLRetentionStore(sqlStore)
	sqlStore.stores.examRecords = newSQLExamRecordsStore(sqlStore)
	sqlStore.stores.examExport = NewSQLExamExportStore(sqlStore)
	sqlStore.stores.auditExport = newSQLAuditExportStore(sqlStore)
	sqlStore.stores.clusterDiscovery = newSQLClusterDiscoveryStore(sqlStore)
	sqlStore.stores.servingNodeLease = newSQLServingNodeLeaseStore(sqlStore)
	sqlStore.stores.commandOutcome = newSQLCommandOutcomeStore(sqlStore)
	sqlStore.stores.search = newSQLSearchStore(sqlStore)
	sqlStore.stores.recentItem = newSQLRecentItemStore(sqlStore)
	sqlStore.stores.domainEvent = newSQLDomainEventStore(sqlStore)
	sqlStore.stores.notification = newSQLNotificationStore(sqlStore)
}

func (ss *SQLStore) Close() error {
	if ss == nil || ss.masterX == nil {
		return nil
	}
	err := ss.masterX.Close()
	if ss.controlX != nil && ss.controlX != ss.masterX {
		err = errors.Join(err, ss.controlX.Close())
	}
	return err
}

func (ss *SQLStore) Ping(ctx context.Context) error {
	if err := ss.GetMaster().Ping(ctx); err != nil {
		return err
	}
	if ss.controlX != ss.masterX {
		return ss.controlX.Ping(ctx)
	}
	return nil
}

func (ss *SQLStore) Stats() sql.DBStats {
	return ss.GetMaster().Stats()
}

// PoolStats reports every pool this store opened, main first.
func (ss *SQLStore) PoolStats() []PoolStats {
	stats := []PoolStats{{Pool: PoolMain, Stats: ss.masterX.Stats(), Opened: ss.opened[PoolMain].opened.Load()}}
	if ss.controlX != ss.masterX {
		stats = append(stats, PoolStats{Pool: PoolControl, Stats: ss.controlX.Stats(), Opened: ss.opened[PoolControl].opened.Load()})
	}
	return stats
}

// SystemActivity reads installation-wide exam activity.
func (ss *SQLStore) SystemActivity() store.SystemActivityStore {
	return SQLSystemActivityStore{ss}
}

// Settings returns the installation configuration store.
func (ss *SQLStore) Settings() store.SettingsStore { return SQLSettingsStore{ss} }

func (ss *SQLStore) Institution() store.InstitutionStore {
	return ss.stores.institution
}

func (ss *SQLStore) AcademicUnit() store.AcademicUnitStore {
	return ss.stores.academicUnit
}

func (ss *SQLStore) Programme() store.ProgrammeStore {
	return ss.stores.programme
}

func (ss *SQLStore) ProgrammeLevel() store.ProgrammeLevelStore {
	return ss.stores.programmeLevel
}

func (ss *SQLStore) AcademicPeriod() store.AcademicPeriodStore {
	return ss.stores.academicPeriod
}

func (ss *SQLStore) ExamAuthoring() store.ExamAuthoringStore {
	return ss.stores.examAuthoring
}

func (ss *SQLStore) ExamRevision() store.ExamRevisionStore {
	return ss.stores.examRevision
}

func (ss *SQLStore) ExamSitting() store.ExamSittingStore {
	return ss.stores.examSitting
}

func (ss *SQLStore) ExamAttemptParticipation() store.ExamAttemptParticipationStore {
	return ss.stores.examAttemptParticipation
}

func (ss *SQLStore) ExamAttemptSupervision() store.ExamAttemptSupervisionStore {
	return ss.stores.examAttemptSupervision
}

func (ss *SQLStore) ExamAttemptScreenClip() store.ExamAttemptScreenClipStore {
	return ss.stores.examAttemptScreenClip
}

func (ss *SQLStore) ExamAttemptView() store.ExamAttemptViewStore {
	return ss.stores.examAttemptView
}

func (ss *SQLStore) ExamFocusLoss() store.ExamFocusLossStore {
	return ss.stores.examFocusLoss
}

func (ss *SQLStore) SecurityPreflight() store.SecurityPreflightStore {
	return ss.stores.securityPreflight
}

func (ss *SQLStore) NativeDelivery() store.NativeDeliveryStore {
	return ss.stores.nativeDelivery
}

func (ss *SQLStore) BrowserDelivery() store.BrowserDeliveryStore {
	return ss.stores.browserDelivery
}

func (ss *SQLStore) DeliveryBudget() store.DeliveryBudgetStore {
	return ss.stores.deliveryBudget
}

func (ss *SQLStore) ExamAttemptWorkspace() store.ExamAttemptWorkspaceStore {
	return ss.stores.examAttemptWorkspace
}

func (ss *SQLStore) ExamSubmission() store.ExamSubmissionStore {
	return ss.stores.examSubmission
}

func (ss *SQLStore) ExamIntegrityReview() store.ExamIntegrityReviewStore {
	return ss.stores.examIntegrityReview
}

func (ss *SQLStore) ExamResource() store.ExamResourceStore {
	return ss.stores.examResource
}

func (ss *SQLStore) ExamCorrection() store.ExamCorrectionStore {
	return ss.stores.examCorrection
}

func (ss *SQLStore) ExamStarterWorkspace() store.ExamStarterWorkspaceStore {
	return ss.stores.examStarterWorkspace
}

func (ss *SQLStore) Class() store.ClassStore {
	return ss.stores.class
}

func (ss *SQLStore) User() store.UserStore {
	return ss.stores.user
}

func (ss *SQLStore) UserSettings() store.UserSettingsStore {
	return ss.stores.userSettings
}

func (ss *SQLStore) File() store.FileStore { return ss.stores.file }

func (ss *SQLStore) Job() store.JobStore { return ss.stores.job }

func (ss *SQLStore) Mail() store.MailStore { return ss.stores.mail }

func (ss *SQLStore) ExternalIdentity() store.ExternalIdentityStore {
	return ss.stores.externalIdentity
}

func (ss *SQLStore) ExternalLoginState() store.ExternalLoginStateStore {
	return ss.stores.externalLoginState
}

func (ss *SQLStore) BrowserAuthentication() store.BrowserAuthenticationStore {
	return ss.stores.browserAuthentication
}

func (ss *SQLStore) DesktopRegistration() store.DesktopRegistrationStore {
	return ss.stores.desktopRegistration
}

func (ss *SQLStore) UserToken() store.UserTokenStore {
	return ss.stores.userToken
}

func (ss *SQLStore) Invitation() store.InvitationStore {
	return ss.stores.invitation
}

func (ss *SQLStore) OnboardingImport() store.OnboardingImportStore {
	return ss.stores.onboardingImport
}

func (ss *SQLStore) PersonalAccessToken() store.PersonalAccessTokenStore {
	return ss.stores.personalAccessToken
}

func (ss *SQLStore) MFA() store.MFAStore {
	return ss.stores.mfa
}

func (ss *SQLStore) Affiliation() store.AffiliationStore {
	return ss.stores.affiliation
}

func (ss *SQLStore) AcademicUnitMember() store.AcademicUnitMemberStore {
	return ss.stores.academicUnitMember
}

func (ss *SQLStore) ClassMember() store.ClassMemberStore {
	return ss.stores.classMember
}

func (ss *SQLStore) PasswordCredential() store.PasswordCredentialStore {
	return ss.stores.passwordCredential
}

func (ss *SQLStore) Session() store.SessionStore {
	return ss.stores.session
}

func (ss *SQLStore) SessionCredential() store.SessionCredentialStore {
	return ss.stores.sessionCredential
}

func (ss *SQLStore) Role() store.RoleStore {
	return ss.stores.role
}

func (ss *SQLStore) RoleBinding() store.RoleBindingStore {
	return ss.stores.roleBinding
}

func (ss *SQLStore) Audit() store.AuditStore {
	return ss.stores.audit
}

func (ss *SQLStore) Installation() store.InstallationStore {
	return ss.stores.installation
}

func (ss *SQLStore) AccessPolicy() store.AccessPolicyStore {
	return ss.stores.accessPolicy
}

func (ss *SQLStore) RetentionPolicy() store.RetentionPolicyStore {
	return ss.stores.retentionPolicy
}

func (ss *SQLStore) Retention() store.RetentionStore { return ss.stores.retention }

func (ss *SQLStore) DesktopCompatibilityPolicy() store.DesktopCompatibilityPolicyStore {
	return ss.stores.desktopCompatibilityPolicy
}

func (ss *SQLStore) PluginSettings() store.PluginSettingsStore { return ss.stores.pluginSettings }

func (ss *SQLStore) EnvironmentProfile() store.EnvironmentProfileStore {
	return ss.stores.environmentProfile
}

func (ss *SQLStore) AttemptEnvironment() store.AttemptEnvironmentStore {
	return ss.stores.attemptEnvironment
}

func (ss *SQLStore) AttemptRuntimeLease() store.AttemptRuntimeLeaseStore {
	return ss.stores.attemptRuntimeLease
}

func (ss *SQLStore) ClusterDiscovery() store.ClusterDiscoveryStore {
	return ss.stores.clusterDiscovery
}

func (ss *SQLStore) ServingNodeLease() store.ServingNodeLeaseStore {
	return ss.stores.servingNodeLease
}

func (ss *SQLStore) CommandOutcome() store.CommandOutcomeStore { return ss.stores.commandOutcome }

func (ss *SQLStore) Search() store.SearchStore { return ss.stores.search }

func (ss *SQLStore) RecentItem() store.RecentItemStore { return ss.stores.recentItem }

// DomainEvent returns the domain-event outbox adapter.
func (ss *SQLStore) DomainEvent() store.DomainEventStore { return ss.stores.domainEvent }

func (ss *SQLStore) Notification() store.NotificationStore { return ss.stores.notification }

func (ss *SQLStore) GetMaster() *sqlxDBWrapper {
	return ss.masterX
}

// GetControl returns the pool kept for the serving node lease. Only work that
// keeps this node serving may use it: anything else could starve the lease
// the control pool exists to protect.
func (ss *SQLStore) GetControl() *sqlxDBWrapper {
	return ss.controlX
}

// controlStatementTimeout bounds each statement on the control pool. A lease
// renewal has five seconds; a statement stuck behind a slow server gives way
// early enough for a retry to fit.
const controlStatementTimeout = 2 * time.Second

// attachControlPool opens the lease's pool, or shares the main pool when the
// settings ask for none, as operator commands do.
func (ss *SQLStore) attachControlPool() error {
	ss.controlX = ss.masterX
	if ss.settings.ControlConnections == 0 {
		return nil
	}
	control, err := openControlPool(ss.settings)
	if err != nil {
		return err
	}
	ss.controlX = newSqlxDBWrapper(control.db, min(ss.settings.QueryTimeout, controlStatementTimeout), ss.masterX.clock(), ss.retrier)
	ss.opened[PoolControl] = control.connector
	return nil
}

// openMainPool opens the pool every store operation except the lease uses.
func openMainPool(settings Settings) (openedPool, error) {
	connector, err := sessionConnector(settings.DataSource, settings.ReadOnly, PoolMain)
	if err != nil {
		return openedPool{}, fmt.Errorf("open PostgreSQL: %w", err)
	}
	counting := &countingConnector{Connector: connector}
	db := sqlx.NewDb(sql.OpenDB(counting), "postgres")
	db.SetMaxOpenConns(settings.MaxOpenConnections)
	db.SetMaxIdleConns(settings.MaxIdleConnections)
	db.SetConnMaxLifetime(settings.ConnectionMaxLifetime)
	db.SetConnMaxIdleTime(settings.ConnectionMaxIdleTime)
	return openedPool{db: db, connector: counting}, nil
}

type openedPool struct {
	db        *sqlx.DB
	connector *countingConnector
}

// openControlPool opens the lease's pool full and keeps it full: no idle
// timeout, so a renewal never pays for a new connection.
func openControlPool(settings Settings) (openedPool, error) {
	connector, err := sessionConnector(settings.DataSource, settings.ReadOnly, PoolControl)
	if err != nil {
		return openedPool{}, fmt.Errorf("open PostgreSQL control pool: %w", err)
	}
	counting := &countingConnector{Connector: connector}
	db := sqlx.NewDb(sql.OpenDB(counting), "postgres")
	db.SetMaxOpenConns(settings.ControlConnections)
	db.SetMaxIdleConns(settings.ControlConnections)
	db.SetConnMaxLifetime(settings.ConnectionMaxLifetime)
	db.SetConnMaxIdleTime(0)
	return openedPool{db: db, connector: counting}, nil
}

func (ss *SQLStore) getQueryBuilder() sq.StatementBuilderType {
	return sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
}

func (ss *SQLStore) verifyPostgresVersion(ctx context.Context) error {
	var raw string
	if err := ss.GetMaster().Get(ctx, &raw, "SHOW server_version_num"); err != nil {
		return fmt.Errorf("read PostgreSQL version: %w", err)
	}
	version, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("parse PostgreSQL version %q: %w", raw, err)
	}
	if version < minimumPostgresVersion {
		return fmt.Errorf(
			"PostgreSQL %s is unsupported; version 14.0 or newer is required",
			postgresVersionString(version),
		)
	}
	return nil
}

func postgresVersionString(version int) string {
	return strconv.Itoa(version/10000) + "." + strconv.Itoa(version%10000)
}

var _ store.Store = (*SQLStore)(nil)

func (ss *SQLStore) ExamRecords() store.ExamRecordsStore { return ss.stores.examRecords }

func (ss *SQLStore) ExamExport() store.ExamExportStore   { return ss.stores.examExport }
func (ss *SQLStore) AuditExport() store.AuditExportStore { return ss.stores.auditExport }

func (ss *SQLStore) AssistantProfile() store.AssistantProfileStore { return ss.stores.assistantProfile }

func (ss *SQLStore) AssistantTranscript() store.AssistantTranscriptStore {
	return ss.stores.assistantTranscript
}
