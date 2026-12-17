//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/store_test.go. This
// file owns SQL adapter setup and invokes reusable tests through store.Store.

package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/internal/testdb"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func saveIntegrationUser(t *testing.T, ctx context.Context, persistence store.Store, user *model.User) *model.User {
	t.Helper()
	user.PrepareCreate(model.NewUserID(), model.NowUTC())
	settings, err := model.NewUserSettingsDocument(user.ID, model.NewUserSettingsRevision(), user.CreatedAt)
	require.NoError(t, err)
	result, err := persistence.User().Create(ctx, &store.UserCreation{User: user, Settings: settings})
	require.NoError(t, err)
	return result.User
}

func sessionCreationForSQLTest(t *testing.T, ctx context.Context, persistence store.Store, session *model.Session,
	credentials []*model.SessionCredential, maximum int,
) *store.SessionCreation {
	t.Helper()
	input := &store.SessionCreation{Session: session, Credentials: credentials, MaximumActive: maximum}
	if session.AuthenticationMethod == "password" {
		input.PasswordProof = passwordProofForSQLTest(t, ctx, persistence, session.UserID)
	}
	return input
}

func passwordProofForSQLTest(t *testing.T, ctx context.Context, persistence store.Store, userID model.UserID) store.PasswordCredentialProof {
	t.Helper()
	credential, err := persistence.PasswordCredential().GetByUser(ctx, userID)
	if store.IsNotFound(err) {
		credential, err = persistence.(storetest.Seeder).SeedPasswordCredential(ctx, &model.PasswordCredential{
			UserID: userID, PasswordHash: "encoded-session-fixture-password",
		})
	}
	require.NoError(t, err)
	return store.PasswordCredentialProof{ID: credential.ID, Revision: credential.Revision}
}

func StoreTest(t *testing.T, test func(*testing.T, store.Store)) {
	t.Helper()
	sqlStore := openTestStore(t)
	resetTestStore(t, sqlStore)
	test(t, sqlStore)
}

func PristineStoreTest(t *testing.T, test func(*testing.T, store.Store)) {
	t.Helper()
	sqlStore := openTestStore(t)
	resetPristineTestStore(t, sqlStore)
	test(t, sqlStore)
}

func StoreTestWithAuthenticationPolicy(
	t *testing.T,
	providerAdmissions map[string]model.ProviderAdmissionMode,
	test func(*testing.T, store.Store),
) {
	t.Helper()
	sqlStore := openTestStore(t)
	resetPristineTestStore(t, sqlStore)
	seedTestAuthenticationPolicy(t, sqlStore, providerAdmissions)
	test(t, sqlStore)
}

func seedTestAuthenticationPolicy(t *testing.T, sqlStore *SQLStore, providerAdmissions map[string]model.ProviderAdmissionMode) {
	t.Helper()
	if providerAdmissions == nil {
		providerAdmissions = map[string]model.ProviderAdmissionMode{}
	}
	policy := model.NewInitialAccessPolicy(model.NewAccessPolicyID(), model.NowUTC())
	encoded, err := json.Marshal(providerAdmissions)
	require.NoError(t, err)
	_, err = sqlStore.GetMaster().Exec(context.Background(), `INSERT INTO access_policies (
		singleton, id, revision, created_at, updated_at, local_login_enabled,
		public_registration_enabled, invitation_admission_enabled,
		invitation_local_credential_enabled, desktop_authorization_enabled,
		provider_admissions
	) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?::jsonb)`, policy.ID.String(), policy.Revision,
		policy.CreatedAt, policy.UpdatedAt, policy.LocalLoginEnabled,
		policy.PublicRegistrationEnabled, policy.InvitationAdmissionEnabled,
		policy.InvitationLocalCredentialEnabled, policy.DesktopAuthorizationEnabled,
		encoded)
	require.NoError(t, err)
}

// rehearseRetriesVariable, when set, runs every transaction body of a test
// Store twice: the first attempt fails as a deadlock after its body (see
// rehearsedDeadlock). A body that keeps state across attempts, or acts
// outside its transaction, then fails the suite it belongs to:
//
//	PROCTOR_TEST_REHEARSE_RETRIES=1 go test -tags integration ./store/sqlstore/
const rehearseRetriesVariable = "PROCTOR_TEST_REHEARSE_RETRIES"

// runOnce stops rehearsing retries on a test Store, for a test that pins one
// interleaving of concurrent transactions or counts attempts: a rehearsed
// retry rolls the first attempt back, which lets the other transaction go
// first, an order the test does not expect but the Store allows.
func (ss *SQLStore) runOnce() *SQLStore {
	ss.retrier.rehearse = false
	return ss
}

func openTestStore(t *testing.T) *SQLStore {
	t.Helper()
	require.NotEmpty(t, os.Getenv(testdb.Variable), "%s is not set", testdb.Variable)
	database := testDatabaseFor(t)
	return openStore(t, database.dataSource, database.offset)
}

// openStore opens a store on dataSource, closed when t ends.
func openStore(t *testing.T, dataSource string, offset *TestClockOffset) *SQLStore {
	t.Helper()
	settings := databaseSettings(dataSource)
	settings.ClockOffset = offset
	rehearse := os.Getenv(rehearseRetriesVariable) != ""
	if rehearse {
		settings.TransactionRetry = TransactionRetry{Attempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	}
	sqlStore, err := New(context.Background(), settings)
	require.NoError(t, err)
	sqlStore.retrier.rehearse = rehearse
	if _, err := sqlStore.ApplyPendingMigrations(context.Background()); err != nil {
		_ = sqlStore.Close()
		require.NoError(t, err)
	}
	if err := sqlStore.ValidateSchema(context.Background()); err != nil {
		_ = sqlStore.Close()
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		assert.NoError(t, sqlStore.Close())
	})
	return sqlStore
}

func resetTestStore(t *testing.T, sqlStore *SQLStore) {
	t.Helper()
	resetPristineTestStore(t, sqlStore)
	seedTestAuthenticationPolicy(t, sqlStore, nil)
}

func resetPristineTestStore(t *testing.T, sqlStore *SQLStore) {
	t.Helper()
	_, err := sqlStore.GetMaster().Exec(context.Background(), `
		TRUNCATE TABLE
			mail_send_rate_limit, mail_key_state, mfa_key_state, mail_fanout_bundles, mail_payload_keys, mail_deliveries, mail_occurrences, invitations, job_attempts, job_permanent_occurrences, jobs, domain_events, browser_authentication_transactions, external_second_factor_states, external_login_states, installation_states, access_policy_transitions, access_policies, plugin_settings, environment_profiles, assistant_profiles, command_outcomes, audit_events, user_tokens, personal_access_tokens, session_credentials, sessions, file_legal_holds, upload_leases, file_renditions,
			role_bindings, roles, class_members, academic_unit_members,
			affiliations, password_credentials, external_identities, users, file_revisions, file_entries,
			classes, academic_periods, programme_levels, programmes,
			academic_units, institutions, serving_node_leases, cluster_discovery_nodes CASCADE`)
	require.NoError(t, err)
	_, err = sqlStore.GetMaster().Exec(context.Background(), `INSERT INTO mail_key_state(singleton, required_primary_key_id, active_rekey_job_id, updated_at) VALUES (TRUE, NULL, NULL, clock_timestamp())`)
	require.NoError(t, err)
	_, err = sqlStore.GetMaster().Exec(context.Background(), `INSERT INTO mfa_key_state(singleton, required_primary_key_id, active_rekey_job_id, updated_at) VALUES (TRUE, NULL, NULL, clock_timestamp())`)
	require.NoError(t, err)
}

func testSettings(t *testing.T) Settings {
	t.Helper()
	require.NotEmpty(t, os.Getenv(testdb.Variable), "%s is not set", testdb.Variable)
	database := testDatabaseFor(t)
	settings := databaseSettings(database.dataSource)
	settings.ClockOffset = database.offset
	return settings
}

func databaseSettings(dataSource string) Settings {
	return Settings{
		DataSource:            dataSource,
		MaxOpenConnections:    10,
		MaxIdleConnections:    2,
		ControlConnections:    2,
		ConnectionMaxLifetime: time.Minute,
		ConnectionMaxIdleTime: time.Minute,
		QueryTimeout:          10 * time.Second,
	}
}

type testDatabase struct {
	dataSource string
	offset     *TestClockOffset
}

// Subtests and peers on the same test database share its clock.
var databases = struct {
	sync.Mutex
	byTest map[string]testDatabase
}{byTest: map[string]testDatabase{}}

// testDatabaseFor copies the migrated template on the first open in a test.
func testDatabaseFor(t *testing.T) testDatabase {
	t.Helper()
	root, _, _ := strings.Cut(t.Name(), "/")
	databases.Lock()
	defer databases.Unlock()
	if database, ok := databases.byTest[root]; ok {
		return database
	}
	database := testDatabase{dataSource: testdb.Isolated(t, migrateTemplate), offset: &TestClockOffset{}}
	databases.byTest[root] = database
	t.Cleanup(func() {
		databases.Lock()
		defer databases.Unlock()
		delete(databases.byTest, root)
	})
	return database
}

func migrateTemplate(dataSource string) error {
	ctx := context.Background()
	template, err := New(ctx, databaseSettings(dataSource))
	if err != nil {
		return err
	}
	if _, err = template.ApplyPendingMigrations(ctx); err == nil {
		err = template.ValidateSchema(ctx)
	}
	return errors.Join(err, template.Close())
}
