//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/cache"
	memorycache "github.com/sudosylabs/proctor/packages/cache/memory"
	"github.com/sudosylabs/proctor/packages/vfs"
	memoryvfs "github.com/sudosylabs/proctor/packages/vfs/memory"
	"github.com/sudosylabs/proctor/server/filecontent"
	"github.com/sudosylabs/proctor/server/internal/testdb"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/localcachelayer"
	"github.com/sudosylabs/proctor/server/store/retrylayer"
	"github.com/sudosylabs/proctor/server/store/storetest"
	"github.com/sudosylabs/proctor/server/store/timerlayer"
)

// TestLocalCacheLayerConformance runs every Store suite through the local
// cache, the one decorator that changes read semantics. The retry and timer
// decorators only forward calls; generated-forwarding checks and their own
// unit tests cover them, so they are not rerun against the full suite.
func TestLocalCacheLayerConformance(t *testing.T) {
	t.Parallel()
	runLayerConformance(t, newLocalCacheConformanceStore)
}

func newLocalCacheConformanceStore(t *testing.T, sqlStore *SQLStore) store.Store {
	t.Helper()
	storeCache, err := memorycache.New(cache.BytesCodec(), memorycache.Config{
		MaxEntries: 128,
		MaxBytes:   64 << 20,
	})
	require.NoError(t, err)
	cache, err := localcachelayer.NewCacheAdapter(storeCache)
	require.NoError(t, err)
	cachedStore, err := localcachelayer.New(
		sqlStore,
		cache,
		localcachelayer.DefaultPolicy(),
		localcachelayer.NopRecorder{},
		localcachelayer.NopInvalidationFanout{},
	)
	require.NoError(t, err)
	// Fixtures seed beneath the layer, as they would without it.
	return storetest.Seeded{Store: cachedStore, Seeder: sqlStore}
}

func newRetryConformanceStore(t *testing.T, sqlStore *SQLStore) store.Store {
	t.Helper()
	retriedStore, err := retrylayer.NewWithRecorder(sqlStore, retrylayer.DefaultPolicy(IsTransientError), nil)
	require.NoError(t, err)
	return storetest.Seeded{Store: retriedStore, Seeder: sqlStore}
}

func newTimerConformanceStore(t *testing.T, sqlStore *SQLStore) store.Store {
	t.Helper()
	timedStore, err := timerlayer.New(sqlStore, timerlayer.NopRecorder{}, timerlayer.Options{})
	require.NoError(t, err)
	return storetest.Seeded{Store: timedStore, Seeder: sqlStore}
}

// runLayerConformance runs each store's tests through a decorated store, in
// parallel, each on a database of its own.
func runLayerConformance(
	t *testing.T,
	decorate func(*testing.T, *SQLStore) store.Store,
) {
	t.Helper()
	tests := []struct {
		name string
		run  func(t *testing.T, decorated store.Store, sqlStore *SQLStore)
	}{
		{"Institution", plain(storetest.TestInstitutionStore)},
		{"AssistantProfile", plain(storetest.TestAssistantProfileStore)},
		{"AcademicUnit", plain(storetest.TestAcademicUnitStore)},
		{"AcademicUnitSummary", plain(storetest.TestAcademicUnitSummaryStore)},
		{"StructureCount", plain(storetest.TestStructureCountStore)},
		{"ClassMemberListing", plain(storetest.TestClassMemberListingStore)},
		{"AuditRepeat", plain(storetest.TestAuditRepeatStore)},
		{"Programme", plain(storetest.TestProgrammeStore)},
		{"ProgrammeLevel", plain(storetest.TestProgrammeLevelStore)},
		{"AcademicPeriod", plain(storetest.TestAcademicPeriodStore)},
		{"ExamAuthoring", plain(storetest.TestExamAuthoringStore)},
		{"ExamRevision", plain(storetest.TestExamRevisionStore)},
		{"ExamSitting", plain(storetest.TestExamSittingStore)},
		{"ExamAttempt", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestExamAttemptStore(t, decorated)
		}},
		{"BrowserActivity", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestBrowserActivityStore(t, decorated, refillDeliveryRate(sqlStore))
		}},
		{"ExamAttemptWorkspace", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestExamAttemptWorkspaceStore(t, decorated, decorated.ExamAttemptWorkspace(),
				examAttemptWorkspaceSQLProbe(t, sqlStore))
		}},
		{"ExamSubmission", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			probe := examSubmissionSQLProbe(t, sqlStore)
			probe.ConcurrentPeer = NewSQLExamSubmissionStore(sqlStore)
			storetest.TestExamSubmissionStore(t, decorated, decorated.ExamSubmission(), probe)
		}},
		{"ExamIntegrityReview", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestExamIntegrityReviewStore(t, decorated, decorated.ExamIntegrityReview(),
				storetest.ExamIntegrityReviewSQLProbe{ConcurrentPeer: NewSQLExamIntegrityReviewStore(sqlStore)})
		}},
		{"RetentionCleanupAuditExpiry", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestRetentionCleanupAuditExpiryStore(t, decorated, retentionExpirySQLProbe(sqlStore))
		}},
		{"RetentionAuditUnfinishedExamScope", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestRetentionAuditUnfinishedExamScope(t, decorated, retentionExpirySQLProbe(sqlStore))
		}},
		{"RetentionExpiry", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestRetentionExpiryStore(t, decorated, retentionExpirySQLProbe(sqlStore))
		}},
		{"RetentionReceiptExpiry", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestRetentionReceiptExpiryStore(t, decorated, retentionSQLProbe(sqlStore), retentionExpirySQLProbe(sqlStore))
		}},
		{"Retention", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestRetentionStore(t, decorated, retentionSQLProbe(sqlStore))
		}},
		{"ExamRecords", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestExamRecordsStore(t, decorated, examRecordsSQLProbe(sqlStore, sqlStore))
		}},
		{"ExamResource", plain(storetest.TestExamResourceStore)},
		{"ExamCorrection", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestExamCorrectionStore(t, decorated, examCorrectionSQLProbe(t, sqlStore))
		}},
		{"ExamStarterWorkspace", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestExamStarterWorkspaceStore(t, decorated, starterWorkspaceSQLProbe(sqlStore))
		}},
		{"Class", plain(storetest.TestClassStore)},
		{"User", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestUserStore(t, decorated, userRegistrationSQLProbe(sqlStore))
		}},
		{"UserSettings", plain(storetest.TestUserSettingsStore)},
		{"File", plain(storetest.TestFileStore)},
		{"Job", plain(storetest.TestJobStore)},
		{"DomainEvent", plain(storetest.TestDomainEventStore)},
		{"Mail", plain(storetest.TestMailStore)},
		{"ExternalIdentity", plain(storetest.TestExternalIdentityStore)},
		{"ExternalLoginState", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestExternalLoginStateStore(t, decorated, externalLoginStateSQLProbe(sqlStore))
		}},
		{"DesktopAuthorization", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestBrowserAuthenticationStore(t, decorated, browserAuthenticationSQLProbe(sqlStore))
		}},
		{"PasswordCredential", plain(storetest.TestPasswordCredentialStore)},
		{"UserToken", plain(storetest.TestUserTokenStore)},
		{"Invitation", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestInvitationStore(t, decorated)
		}},
		{"PersonalAccessToken", plain(storetest.TestPersonalAccessTokenStore)},
		{"MFA", plain(storetest.TestMFAStore)},
		{"Session", plain(storetest.TestSessionStores)},
		{"DesktopRegistration", plain(storetest.TestDesktopRegistrationStore)},
		{"ClusterDiscovery", plain(storetest.TestClusterDiscoveryStore)},
		{"Affiliation", plain(storetest.TestAffiliationStore)},
		{"AcademicUnitMember", plain(storetest.TestAcademicUnitMemberStore)},
		{"ClassMember", plain(storetest.TestClassMemberStore)},
		{"Role", plain(storetest.TestRoleStore)},
		{"RoleBinding", plain(storetest.TestRoleBindingStore)},
		{"Audit", plain(storetest.TestAuditStore)},
		{"Installation", plain(storetest.TestInstallationStore)},
		{"AdministratorMFAReset", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestAdministratorMFAResetStore(t, decorated, administratorMFAResetSQLProbe(sqlStore))
		}},
		{"AdministratorMFAResetExternal", plain(storetest.TestAdministratorMFAResetExternalStore)},
		{"AccessPolicy", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestAccessPolicyStore(t, decorated)
		}},
		{"AttemptEnvironment", plain(storetest.TestAttemptEnvironmentStore)},
		{"AccessPolicyRoleHolderMFA", plain(storetest.TestAccessPolicyRoleHolderMFAStore)},
		{"AccessPolicySessionLength", func(t *testing.T, decorated store.Store, sqlStore *SQLStore) {
			storetest.TestAccessPolicySessionLengthStore(t, decorated)
		}},
		{"DesktopCompatibilityPolicy", plain(storetest.TestDesktopCompatibilityPolicyStore)},
		{"PluginSettings", plain(storetest.TestPluginSettingsStore)},
		{"EnvironmentProfile", plain(storetest.TestEnvironmentProfileStore)},
		{"RetentionPolicy", plain(storetest.TestRetentionPolicyStore)},
		{"CommandOutcome", plain(storetest.TestCommandOutcomeStore)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sqlStore := openStore(t, testdb.Isolated(t, migrateTemplate))
			switch test.name {
			case "AssistantProfile", "Installation", "AdministratorMFAReset", "AdministratorMFAResetExternal", "AccessPolicy", "AccessPolicyRoleHolderMFA", "AccessPolicySessionLength", "DesktopCompatibilityPolicy", "PluginSettings", "EnvironmentProfile", "RetentionPolicy", "RetentionExpiry", "RetentionCleanupAuditExpiry":
				resetPristineTestStore(t, sqlStore)
			case "PasswordCredential":
				resetPristineTestStore(t, sqlStore)
				seedTestAuthenticationPolicy(t, sqlStore, map[string]model.ProviderAdmissionMode{
					"campus-cas": model.ProviderAdmissionLinkedOnly,
				})
			case "ExternalIdentity":
				resetPristineTestStore(t, sqlStore)
				seedTestAuthenticationPolicy(t, sqlStore, map[string]model.ProviderAdmissionMode{
					"campus-cas": model.ProviderAdmissionAutoProvision,
				})
			default:
				resetTestStore(t, sqlStore)
			}
			test.run(t, decorate(t, sqlStore), sqlStore)
		})
	}
}

// plain adapts a storetest entry point that needs no SQL probe.
func plain(run func(*testing.T, store.Store)) func(*testing.T, store.Store, *SQLStore) {
	return func(t *testing.T, decorated store.Store, _ *SQLStore) { run(t, decorated) }
}

func TestBrowserAuthenticationStore(t *testing.T) {
	t.Parallel()
	sqlStore := openTestStore(t)
	resetTestStore(t, sqlStore)
	peer := openTestStore(t)
	storetest.TestBrowserAuthenticationStore(t, sqlStore, browserAuthenticationSQLProbe(sqlStore), peer.BrowserAuthentication())
}

func browserAuthenticationSQLProbe(sqlStore *SQLStore) storetest.BrowserAuthenticationSQLProbe {
	return storetest.BrowserAuthenticationSQLProbe{Backdate: func(t *testing.T, id model.BrowserAuthenticationTransactionID, createdAt, expiresAt time.Time) {
		t.Helper()
		_, err := sqlStore.GetMaster().Exec(context.Background(), `UPDATE browser_authentication_transactions
			SET created_at=?,updated_at=?,expires_at=? WHERE id=?`, createdAt, createdAt, expiresAt, id.String())
		require.NoError(t, err)
	}}
}

func TestInstitutionStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestInstitutionStore)
}

func TestAcademicUnitStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAcademicUnitStore)
}

func TestAcademicUnitSummaryStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAcademicUnitSummaryStore)
}

func TestStructureCountStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestStructureCountStore)
}

func TestClassMemberListingStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestClassMemberListingStore)
}

func TestAuditRepeatStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAuditRepeatStore)
}

func TestProgrammeStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestProgrammeStore)
}

func TestProgrammeLevelStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestProgrammeLevelStore)
}

func TestAcademicPeriodStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAcademicPeriodStore)
}

func TestMailStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestMailStore)
}

func TestMailMaintenanceRetentionAndSharedRateLimit(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestMailStore(t, persistence)
	ctx := context.Background()

	var suppressedID, failedID string
	require.NoError(t, persistence.GetMaster().Get(ctx, &suppressedID, `SELECT id FROM mail_deliveries WHERE state='suppressed' ORDER BY id LIMIT 1`))
	require.NoError(t, persistence.GetMaster().Get(ctx, &failedID, `SELECT id FROM mail_deliveries WHERE state='accepted' ORDER BY id LIMIT 1`))
	_, err := persistence.GetMaster().Exec(ctx, `UPDATE mail_deliveries SET
		created_at=statement_timestamp()-INTERVAL '101 days',message_date=statement_timestamp()-INTERVAL '101 days',
		deadline=statement_timestamp()-INTERVAL '100 days',updated_at=statement_timestamp()-INTERVAL '100 days'
		WHERE id=?`, suppressedID)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `UPDATE mail_deliveries SET state='failed',accepted_at=NULL,
		created_at=statement_timestamp()-INTERVAL '182 days',message_date=statement_timestamp()-INTERVAL '182 days',
		deadline=statement_timestamp()-INTERVAL '181 days',updated_at=statement_timestamp()-INTERVAL '181 days',
		failed_at=statement_timestamp()-INTERVAL '181 days',public_failure_code='mail.transport.permanent',
		payload_key_id='11111111111111111111111111111111',
		encrypted_payload='{"version":1,"key_id":"11111111111111111111111111111111","ciphertext":"retained"}'::jsonb WHERE id=?`, failedID)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO mail_payload_keys(key_id,active_references)
		VALUES('11111111111111111111111111111111',1)
		ON CONFLICT(key_id) DO UPDATE SET active_references=mail_payload_keys.active_references+1`)
	require.NoError(t, err)
	var auditsBefore int64
	require.NoError(t, persistence.GetMaster().Get(ctx, &auditsBefore, `SELECT COUNT(*) FROM audit_events`))
	first, err := persistence.Mail().CleanupTerminal(ctx, 1)
	require.NoError(t, err, "first cleanup = %#v", first)
	require.Equal(t, 1, first.Affected, "first cleanup = %#v", first)
	require.True(t, first.More, "first cleanup = %#v", first)
	second, err := persistence.Mail().CleanupTerminal(ctx, 1)
	require.NoError(t, err, "second cleanup = %#v", second)
	require.Equal(t, 1, second.Affected, "second cleanup = %#v", second)
	for _, id := range []string{suppressedID, failedID} {
		_, err = persistence.Mail().GetDelivery(ctx, model.MailDeliveryID(id))
		require.True(t, store.IsNotFound(err), "retained delivery %s error", id)
	}
	var auditsAfter int64
	err = persistence.GetMaster().Get(ctx, &auditsAfter, `SELECT COUNT(*) FROM audit_events`)
	require.NoError(t, err, "audit retention before")
	require.Equal(t, auditsBefore, auditsAfter, "audit retention before")

	_, err = persistence.GetMaster().Exec(ctx, `DELETE FROM mail_send_rate_limit`)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO mail_send_rate_limit(singleton,tokens,updated_at) VALUES(TRUE,5,statement_timestamp()+INTERVAL '1 hour')`)
	require.NoError(t, err)
	ordinary, err := persistence.Mail().AcquireSendPermit(ctx, store.MailSendOrdinary)
	require.NoError(t, err, "ordinary reserved permit = %#v", ordinary)
	require.True(t, ordinary.Allowed, "ordinary reserved permit = %#v", ordinary)
	// The limiter refills ten tokens per second from its last update. Pin that
	// update ahead of PostgreSQL time so a slow host cannot refill past the
	// credential reserve between the two acquisitions under test.
	_, err = persistence.GetMaster().Exec(ctx, `UPDATE mail_send_rate_limit SET updated_at=statement_timestamp()+INTERVAL '1 hour'`)
	require.NoError(t, err)
	ordinary, err = persistence.Mail().AcquireSendPermit(ctx, store.MailSendOrdinary)
	require.NoError(t, err, "ordinary reserve fence = %#v", ordinary)
	require.False(t, ordinary.Allowed, "ordinary reserve fence = %#v", ordinary)
	require.Positive(t, int64(ordinary.RetryAfter), "ordinary reserve fence = %#v", ordinary)
	credential, err := persistence.Mail().AcquireSendPermit(ctx, store.MailSendCredential)
	require.NoError(t, err, "credential reserved permit = %#v", credential)
	require.True(t, credential.Allowed, "credential reserved permit = %#v", credential)
}

func TestExamAuthoringStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestExamAuthoringStore)
	t.Run("bounded catalog plan", func(t *testing.T) {
		persistence := openTestStore(t)
		resetTestStore(t, persistence)
		testExamCatalogBoundedPlan(t, persistence)
	})
}

func TestExamRevisionStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestExamRevisionStore)
}

func TestExamAttemptStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	peerPersistence := openTestStore(t)
	resetTestStore(t, persistence)
	probe := examAttemptSQLProbe(t, persistence)
	probe.ConcurrentExamFocusLoss = peerPersistence.ExamFocusLoss()
	probe.LeadDatabaseClock = func(t *testing.T, ctx context.Context, id model.SessionID) {
		t.Helper()
		leadSessionDatabaseClock(t, ctx, persistence, id)
	}
	storetest.TestExamAttemptStore(t, persistence, probe)
}

func TestBrowserActivityStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, func(t *testing.T, ss store.Store) {
		storetest.TestBrowserActivityStore(t, ss, refillDeliveryRate(ss.(*SQLStore)))
	})
}

func TestExamAttemptWorkspaceStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	peerPersistence := openTestStore(t)
	resetTestStore(t, persistence)
	probe := examAttemptWorkspaceSQLProbe(t, persistence)
	probe.ConcurrentPeer = NewSQLExamAttemptWorkspaceStore(peerPersistence)
	storetest.TestExamAttemptWorkspaceStore(t, persistence, NewSQLExamAttemptWorkspaceStore(persistence),
		probe)
}

func TestExamSubmissionStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	peerPersistence := openTestStore(t)
	resetTestStore(t, persistence)
	probe := examSubmissionSQLProbe(t, persistence)
	probe.ConcurrentPeer = NewSQLExamSubmissionStore(peerPersistence)
	storetest.TestExamSubmissionStore(t, persistence, NewSQLExamSubmissionStore(persistence), probe)
}

func TestExamIntegrityReviewStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	peerPersistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestExamIntegrityReviewStore(t, persistence, NewSQLExamIntegrityReviewStore(persistence),
		storetest.ExamIntegrityReviewSQLProbe{ConcurrentPeer: NewSQLExamIntegrityReviewStore(peerPersistence)})
}

func TestExamCopyStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestExamCopyStore(t, persistence, func(t *testing.T, ctx context.Context, examID model.ExamID) {
		t.Helper()
		_, err := persistence.GetMaster().Exec(ctx, `UPDATE exams
			SET created_at = statement_timestamp() - interval '2 days', updated_at = statement_timestamp() - interval '2 days',
				copying_until = statement_timestamp() - interval '1 day'
			WHERE id = ?`, examID.String())
		require.NoError(t, err)
		_, err = persistence.GetMaster().Exec(ctx, `UPDATE exam_starter_workspace_objects
			SET created_at = statement_timestamp() - interval '2 days', updated_at = statement_timestamp() - interval '2 days',
				expires_at = statement_timestamp() - interval '1 day'
			WHERE exam_id = ?`, examID.String())
		require.NoError(t, err)
	})
}

func TestExamIntegrityReviewReopen(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestExamIntegrityReviewReopen(t, persistence)
}

func examRecordsSQLProbe(persistence, peer *SQLStore) storetest.ExamRecordsSQLProbe {
	return storetest.ExamRecordsSQLProbe{
		ConcurrentPeer: newSQLExamRecordsStore(peer),
		AgeHoldReview: func(t testing.TB, ctx context.Context, id model.RetentionHoldID) {
			t.Helper()
			_, err := persistence.GetMaster().Exec(ctx, `
				UPDATE retention_holds
				SET created_at = statement_timestamp() - interval '1 hour',
					until = statement_timestamp() - interval '1 minute'
				WHERE id = ?`, id)
			require.NoError(t, err)
		},
	}
}

func TestExamRecordsStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	peerPersistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestExamRecordsStore(t, persistence, examRecordsSQLProbe(persistence, peerPersistence))
}

func examSubmissionSQLProbe(t *testing.T, persistence *SQLStore) storetest.ExamSubmissionSQLProbe {
	t.Helper()
	return storetest.ExamSubmissionSQLProbe{
		IntegrityPersistence: func(t *testing.T, ctx context.Context, attemptID model.ExamAttemptID, generation int64) storetest.SubmissionIntegrityPersistence {
			t.Helper()
			var row struct {
				PendingQualifiers int64 `db:"pending_qualifiers"`
				UnresolvedMissing int64 `db:"unresolved_missing"`
			}
			require.NoError(t, persistence.GetMaster().Get(ctx, &row, `SELECT
				(SELECT count(*) FROM exam_attempt_focus_loss_pending WHERE exam_attempt_id=? AND generation=?) AS pending_qualifiers,
				COALESCE((SELECT unresolved_missing_count FROM exam_attempt_focus_loss_evaluations
				 WHERE exam_attempt_id=? AND generation=?),0) AS unresolved_missing`,
				attemptID.String(), generation, attemptID.String(), generation))
			return storetest.SubmissionIntegrityPersistence{PendingQualifiers: row.PendingQualifiers, UnresolvedMissing: row.UnresolvedMissing}
		},
		AssertSchema: func(t *testing.T, ctx context.Context) {
			t.Helper()
			var constraints []string
			require.NoError(t, persistence.GetMaster().Select(ctx, &constraints, `SELECT conname FROM pg_constraint WHERE conname IN (
				'exam_attempt_workspaces_submission_owner_key',
				'exam_attempt_workspace_entries_submission_owner_key','exam_submissions_workspace_fkey',
				'exam_submissions_participation_fkey','exam_submissions_connection_fkey',
				'exam_submission_manifest_entries_submission_fkey',
				'exam_submission_manifest_entries_workspace_entry_fkey',
				'exam_submission_manifest_entries_workspace_object_fkey',
				'exam_submission_manifest_entries_starter_object_fkey',
				'exam_submission_manifest_entries_attempt_object_fkey',
				'exam_submissions_id_canonical_check','exam_submissions_exam_attempt_id_canonical_check',
				'exam_submissions_workspace_id_canonical_check','exam_submissions_participation_id_canonical_check',
				'exam_submissions_connection_id_canonical_check',
				'exam_submission_manifest_entries_submission_id_canonical_check',
				'exam_submission_manifest_entries_workspace_id_canonical_check',
				'exam_submission_manifest_entries_entry_id_canonical_check',
				'exam_submission_manifest_entries_conte_c510aed6_canonical_check',
				'exam_submission_manifest_entries_start_95c2de0d_canonical_check',
				'exam_submission_manifest_entries_attem_41913a30_canonical_check',
				'exam_submission_manifest_entries_works_8eaa6bf0_canonical_check'
			) ORDER BY conname`))
			require.Len(t, constraints, 22)
			for name, fragment := range map[string]string{
				"exam_submissions_participation_fkey":                   "(participation_id, exam_attempt_id, generation)",
				"exam_submissions_connection_fkey":                      "(connection_id, exam_attempt_id, participation_id)",
				"exam_submissions_workspace_fkey":                       "(exam_attempt_id, workspace_id)",
				"exam_submission_manifest_entries_workspace_entry_fkey": "(workspace_id, entry_id, workspace_object_id)",
			} {
				var definition string
				require.NoError(t, persistence.GetMaster().Get(ctx, &definition,
					`SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname=?`, name))
				require.Contains(t, definition, fragment, "%s definition", name)
			}
			var triggers []string
			require.NoError(t, persistence.GetMaster().Select(ctx, &triggers, `SELECT tgname FROM pg_trigger
				WHERE NOT tgisinternal AND tgname IN ('exam_submissions_immutable',
				'exam_submission_manifest_entries_immutable','exam_submission_manifest_entries_insert_guard',
				'exam_submission_manifest_entries_object_provenance','exam_submissions_sealed_check') ORDER BY tgname`))
			require.Len(t, triggers, 5)
			var auditResourceConstraint string
			require.NoError(t, persistence.GetMaster().Get(ctx, &auditResourceConstraint,
				`SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname='audit_events_resource_type_check'`))
			for _, resourceType := range []string{"'programme'", "'programme_level'", "'submission'"} {
				require.Contains(t, auditResourceConstraint, resourceType, "audit resource constraint missing")
			}
			var indexes []string
			require.NoError(t, persistence.GetMaster().Select(ctx, &indexes, `SELECT indexname FROM pg_indexes
				WHERE schemaname=current_schema() AND indexname IN (
				'class_members_class_user_history_idx','exam_attempts_sitting_unfinished_id_idx') ORDER BY indexname`))
			require.Len(t, indexes, 2)
		},
		AssertRetentionFence: func(t *testing.T, ctx context.Context, submissionID model.SubmissionID) {
			t.Helper()
			var selectors struct {
				StarterID        string `db:"starter_object_id"`
				AttemptID        string `db:"attempt_object_id"`
				Workspace        string `db:"workspace_id"`
				EntryID          string `db:"entry_id"`
				DirectoryEntryID string `db:"directory_entry_id"`
			}
			require.NoError(t, persistence.GetMaster().Get(ctx, &selectors, `SELECT
				(SELECT starter_object_id FROM exam_submission_manifest_entries
				 WHERE submission_id=? AND starter_object_id IS NOT NULL ORDER BY entry_id LIMIT 1) AS starter_object_id,
				(SELECT attempt_object_id FROM exam_submission_manifest_entries
				 WHERE submission_id=? AND attempt_object_id IS NOT NULL ORDER BY entry_id LIMIT 1) AS attempt_object_id,
				(SELECT workspace_id FROM exam_submission_manifest_entries
				 WHERE submission_id=? AND attempt_object_id IS NOT NULL ORDER BY entry_id LIMIT 1) AS workspace_id,
				(SELECT entry_id FROM exam_submission_manifest_entries
				 WHERE submission_id=? AND attempt_object_id IS NOT NULL ORDER BY entry_id LIMIT 1) AS entry_id,
				(SELECT entry_id FROM exam_submission_manifest_entries
				 WHERE submission_id=? AND kind='directory' ORDER BY entry_id LIMIT 1) AS directory_entry_id`,
				submissionID.String(), submissionID.String(), submissionID.String(), submissionID.String(), submissionID.String()))
			_, err := persistence.GetMaster().Exec(ctx, `DELETE FROM exam_starter_workspace_objects WHERE id=?`, selectors.StarterID)
			require.Error(t, err, "starter object retention fence allowed deletion")
			_, err = persistence.GetMaster().Exec(ctx, `DELETE FROM exam_attempt_workspace_objects WHERE id=?`, selectors.AttemptID)
			require.Error(t, err, "attempt object retention fence allowed deletion")
			_, err = persistence.GetMaster().Exec(ctx, `DELETE FROM exam_attempt_workspace_entries WHERE workspace_id=? AND id=?`, selectors.Workspace, selectors.EntryID)
			require.Error(t, err, "Submission-owned Workspace Entry retention fence allowed deletion")
			_, err = persistence.GetMaster().Exec(ctx, `UPDATE exam_submission_manifest_entries SET path='changed' WHERE submission_id=?`, submissionID.String())
			require.Error(t, err, "immutable Submission manifest accepted mutation")
			assertExamSubmissionManifestInsertFence(t, ctx, persistence,
				`INSERT INTO exam_submission_manifest_entries (submission_id,workspace_id,entry_id,kind,path)
				 VALUES (?,?,?,'directory','missing')`, submissionID.String(), selectors.Workspace,
				model.NewAttemptWorkspaceEntryID().String())
			assertExamSubmissionManifestInsertFence(t, ctx, persistence,
				`INSERT INTO exam_submission_manifest_entries
				 (submission_id,workspace_id,entry_id,kind,path,content_version,media_type,size_bytes,sha256,storage_origin,
				  starter_object_id,attempt_object_id,workspace_object_id)
				 SELECT submission_id,workspace_id,entry_id,kind,'wrong/'||path,content_version,media_type,size_bytes,sha256,
				  storage_origin,starter_object_id,attempt_object_id,workspace_object_id
				 FROM exam_submission_manifest_entries WHERE submission_id=? AND entry_id=?`,
				submissionID.String(), selectors.DirectoryEntryID)
			assertExamSubmissionManifestInsertFence(t, ctx, persistence,
				`INSERT INTO exam_submission_manifest_entries
				 (submission_id,workspace_id,entry_id,kind,path,content_version,media_type,size_bytes,sha256,storage_origin,
				  starter_object_id,attempt_object_id,workspace_object_id)
				 SELECT submission_id,workspace_id,entry_id,kind,path,content_version,media_type,size_bytes,?,storage_origin,
				  starter_object_id,attempt_object_id,workspace_object_id
				 FROM exam_submission_manifest_entries WHERE submission_id=? AND entry_id=?`,
				strings.Repeat("c", 64), submissionID.String(), selectors.EntryID)

			// Simulate a later record-retention workflow removing the live
			// Workspace Entry and making its object cleanup-eligible. The direct
			// Submission reference must independently fence every cleanup phase
			// before a VFS purge can occur.
			_, err = runSQLTransaction(ctx, persistence.GetMaster().Begin, "isolate Submission object retention fixture", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_entries DISABLE TRIGGER ALL`); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `DELETE FROM exam_attempt_workspace_entries WHERE workspace_id=? AND id=?`, selectors.Workspace, selectors.EntryID); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_entries ENABLE TRIGGER ALL`); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects DISABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `UPDATE exam_attempt_workspace_objects SET state='staged',
					updated_at=GREATEST(updated_at,statement_timestamp()),expires_at=statement_timestamp()+INTERVAL '1 hour',
					reclaim_after=NULL,claim_token=NULL,claimed_at=NULL WHERE id=?`, selectors.AttemptID); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects ENABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				return struct{}{}, nil
			})
			require.NoError(t, err)
			workspaceStore := NewSQLExamAttemptWorkspaceStore(persistence)
			attemptObjectID, err := model.ParseAttemptWorkspaceObjectID(selectors.AttemptID)
			require.NoError(t, err)
			// The bulk release silently skips an object a Submission still
			// references, so the pinned object stays staged.
			require.NoError(t, workspaceStore.MarkObjectsReclaimable(ctx, []model.AttemptWorkspaceObjectID{attemptObjectID}))
			var pinnedState string
			require.NoError(t, persistence.GetMaster().Get(ctx, &pinnedState,
				`SELECT state FROM exam_attempt_workspace_objects WHERE id=?`, selectors.AttemptID))
			require.Equal(t, "staged", pinnedState, "MarkObjectsReclaimable(Submission pinned) released the object")
			_, err = runSQLTransaction(ctx, persistence.GetMaster().Begin, "make Submission object cleanup due", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects DISABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `UPDATE exam_attempt_workspace_objects SET state='reclaimable',
					updated_at=GREATEST(updated_at,statement_timestamp()),expires_at=NULL,
					reclaim_after=statement_timestamp()-INTERVAL '1 microsecond',claim_token=NULL,claimed_at=NULL WHERE id=?`, selectors.AttemptID); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects ENABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				return struct{}{}, nil
			})
			require.NoError(t, err)
			claimed, err := workspaceStore.ClaimObjectsForCleanup(ctx, &store.AttemptWorkspaceCleanupClaim{Limit: 200, ClaimToken: "submission-retention"})
			require.NoError(t, err)
			for _, object := range claimed {
				require.NotEqual(t, attemptObjectID, object.ID)
			}
			_, err = runSQLTransaction(ctx, persistence.GetMaster().Begin, "force Submission object cleanup claim", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects DISABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `UPDATE exam_attempt_workspace_objects SET state='claimed',
					updated_at=GREATEST(updated_at,statement_timestamp()),claim_token='submission-retention',
					claimed_at=GREATEST(updated_at,statement_timestamp()) WHERE id=?`, selectors.AttemptID); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects ENABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				return struct{}{}, nil
			})
			require.NoError(t, err)
			err = workspaceStore.CompleteObjectCleanup(ctx, &store.AttemptWorkspaceCleanupCompletion{ObjectID: attemptObjectID, ClaimToken: "submission-retention"})
			require.True(t, store.IsConflict(err), "CompleteObjectCleanup(Submission pinned) error")
		},
		CorruptManifest: func(t *testing.T, ctx context.Context, submissionID model.SubmissionID) {
			t.Helper()
			_, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_submissions SET manifest_digest=? WHERE id=?`,
				strings.Repeat("c", 64), submissionID.String())
			require.Error(t, err, "immutable Submission header accepted an update")
			connection, err := persistence.GetMaster().DB().Connx(ctx)
			require.NoError(t, err)
			defer connection.Close()
			transaction, err := connection.BeginTxx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = transaction.Rollback() }()
			_, err = transaction.ExecContext(ctx, `SET LOCAL session_replication_role = replica`)
			require.NoError(t, err)
			_, err = transaction.ExecContext(ctx, persistence.GetMaster().DB().Rebind(`UPDATE exam_submissions SET manifest_digest=? WHERE id=?`),
				strings.Repeat("c", 64), submissionID.String())
			require.NoError(t, err)
			err = transaction.Commit()
			require.NoError(t, err)
		},
	}
}

func assertExamSubmissionManifestInsertFence(t *testing.T, ctx context.Context, persistence *SQLStore,
	query string, args ...any,
) {
	t.Helper()
	_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "probe Submission manifest state fence", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_submission_manifest_entries
			DISABLE TRIGGER exam_submission_manifest_entries_insert_guard`); execErr != nil {
			return struct{}{}, execErr
		}
		if _, execErr := tx.Exec(ctx, query, args...); execErr != nil {
			return struct{}{}, execErr
		}
		if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_submission_manifest_entries
			ENABLE TRIGGER exam_submission_manifest_entries_insert_guard`); execErr != nil {
			return struct{}{}, execErr
		}
		return struct{}{}, nil
	})
	var pqErr *pq.Error
	require.ErrorAs(t, err, &pqErr)
	require.Equal(t, "exam_submission_manifest_entries_object_provenance", pqErr.Constraint)
}

func examAttemptWorkspaceSQLProbe(t *testing.T, persistence *SQLStore) storetest.ExamAttemptWorkspaceSQLProbe {
	t.Helper()
	return storetest.ExamAttemptWorkspaceSQLProbe{
		SetParticipationLeaseExpired: examAttemptSQLProbe(t, persistence).SetParticipationLeaseExpired,
		PassSittingScheduledEnd: func(t *testing.T, ctx context.Context, id model.ExamSittingID) {
			t.Helper()
			result, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_sittings
				SET scheduled_end_at=GREATEST(scheduled_start_at+INTERVAL '1 microsecond',statement_timestamp()-INTERVAL '1 second')
				WHERE id=?`, id.String())
			require.NoError(t, err)
			affected, err := result.RowsAffected()
			require.NoError(t, err)
			require.Equal(t, int64(1), affected, "pass Sitting scheduled end affected")
		},
		MakeObjectCleanupDue: func(t *testing.T, ctx context.Context, id model.AttemptWorkspaceObjectID) {
			t.Helper()
			_, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_attempt_workspace_objects
			SET updated_at=GREATEST(updated_at,statement_timestamp()),reclaim_after=statement_timestamp()-INTERVAL '1 microsecond'
			WHERE id=? AND state='reclaimable'`, id.String())
			require.NoError(t, err)
		}, MakeCleanupClaimStale: func(t *testing.T, ctx context.Context, id model.AttemptWorkspaceObjectID) {
			t.Helper()
			_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "age Attempt Workspace cleanup claim fixture", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects DISABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `UPDATE exam_attempt_workspace_objects SET
				created_at=statement_timestamp()-INTERVAL '7 minutes',updated_at=statement_timestamp()-INTERVAL '6 minutes',
				reclaim_after=statement_timestamp()-INTERVAL '7 minutes',claimed_at=statement_timestamp()-INTERVAL '6 minutes'
				WHERE id=? AND state='claimed'`, id.String()); execErr != nil {
					return struct{}{}, execErr
				}
				if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_workspace_objects ENABLE TRIGGER exam_attempt_workspace_objects_immutable`); execErr != nil {
					return struct{}{}, execErr
				}
				return struct{}{}, nil
			})
			require.NoError(t, err)
		}, FillWorkspaceEntryQuota: func(t *testing.T, ctx context.Context, workspaceID model.ExamAttemptWorkspaceID) {
			t.Helper()
			_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "fill Attempt Workspace entry quota fixture", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
				var workspace struct {
					RevisionID  string    `db:"admission_revision_id"`
					Count       int       `db:"entry_count"`
					Maximum     int       `db:"maximum_entries"`
					DatabaseNow time.Time `db:"database_now"`
				}
				if getErr := tx.Get(ctx, &workspace, `SELECT w.admission_revision_id,r.exam_workspace_max_entries AS maximum_entries,
				(SELECT count(*) FROM exam_attempt_workspace_entries e WHERE e.workspace_id=w.id) AS entry_count,
				statement_timestamp() AS database_now FROM exam_attempt_workspaces w
				JOIN exam_revisions r ON r.id=w.admission_revision_id WHERE w.id=? FOR UPDATE OF w`, workspaceID.String()); getErr != nil {
					return struct{}{}, getErr
				}
				for index := workspace.Count; index < workspace.Maximum; index++ {
					if _, execErr := tx.Exec(ctx, `INSERT INTO exam_attempt_workspace_entries
					(id,workspace_id,admission_revision_id,kind,path,created_at,updated_at)
					VALUES (?,?,?,'directory',?,?,?)`, model.NewAttemptWorkspaceEntryID().String(), workspaceID.String(),
						workspace.RevisionID, fmt.Sprintf("zz-quota-%03d", index), workspace.DatabaseNow, workspace.DatabaseNow); execErr != nil {
						return struct{}{}, execErr
					}
				}
				return struct{}{}, nil
			})
			require.NoError(t, err)
		}, MakeJournalGap: func(t *testing.T, ctx context.Context, workspaceID model.ExamAttemptWorkspaceID) {
			t.Helper()
			_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "create Attempt Workspace journal gap fixture", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
				var entry struct {
					ID   string `db:"id"`
					Kind string `db:"kind"`
				}
				if getErr := tx.Get(ctx, &entry, `SELECT id,kind FROM exam_attempt_workspace_entries WHERE workspace_id=? AND kind='directory' ORDER BY id LIMIT 1`, workspaceID.String()); getErr != nil {
					return struct{}{}, getErr
				}
				if _, execErr := tx.Exec(ctx, `DELETE FROM exam_attempt_workspace_journal WHERE workspace_id=?`, workspaceID.String()); execErr != nil {
					return struct{}{}, execErr
				}
				var cursor int64
				if getErr := tx.Get(ctx, &cursor, `UPDATE exam_attempt_workspaces SET cursor=cursor+?,updated_at=statement_timestamp()
				WHERE id=? RETURNING cursor`, model.AttemptWorkspaceJournalRetention+1, workspaceID.String()); getErr != nil {
					return struct{}{}, getErr
				}
				if _, execErr := tx.Exec(ctx, `INSERT INTO exam_attempt_workspace_journal
				(workspace_id,cursor,entry_id,entry_kind,operation,old_path,new_path,mutation_key_digest,changed_at,author_kind,author_ref)
				VALUES (?,?,?,?,'move_entry','gap-old','gap-new',?,statement_timestamp(),'candidate',?)`, workspaceID.String(), cursor,
					entry.ID, entry.Kind, bytes.Repeat([]byte{1}, 32), model.NewAttemptConnectionID().String()); execErr != nil {
					return struct{}{}, execErr
				}
				return struct{}{}, nil
			})
			require.NoError(t, err)
		}}
}

// refreshParticipationLease gives one active Participation a fresh initial
// lease in PostgreSQL time, as a live client's renewal would, so a long
// scenario on a loaded database is not decided by fixture duration.
func refreshParticipationLease(t *testing.T, ctx context.Context, persistence *SQLStore, id model.AttemptParticipationID) {
	t.Helper()
	_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "refresh Attempt Participation fixture lease", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_participations DISABLE TRIGGER exam_attempt_participations_guard`); execErr != nil {
			return struct{}{}, execErr
		}
		if _, execErr := tx.Exec(ctx, `UPDATE exam_attempt_participations
			SET renewal_sequence=GREATEST(renewal_sequence,1),updated_at=GREATEST(updated_at,statement_timestamp()),
				lease_expires_at=GREATEST(lease_expires_at,statement_timestamp()+?::interval)
			WHERE id=? AND state='active'`, fmt.Sprintf("%d milliseconds", model.AttemptParticipationInitialLease.Milliseconds()), id.String()); execErr != nil {
			return struct{}{}, execErr
		}
		if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_participations ENABLE TRIGGER exam_attempt_participations_guard`); execErr != nil {
			return struct{}{}, execErr
		}
		return struct{}{}, nil
	})
	require.NoError(t, err)
}

func examAttemptSQLProbe(t *testing.T, persistence *SQLStore) storetest.ExamAttemptSQLProbe {
	t.Helper()
	return storetest.ExamAttemptSQLProbe{SetParticipationLeaseExpired: func(t *testing.T, ctx context.Context, id model.AttemptParticipationID) {
		t.Helper()
		_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "expire Attempt Participation fixture", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_participations DISABLE TRIGGER exam_attempt_participations_guard`); execErr != nil {
				return struct{}{}, execErr
			}
			if _, execErr := tx.Exec(ctx, `UPDATE exam_attempt_participations
				SET renewal_sequence=GREATEST(renewal_sequence,1),updated_at=GREATEST(updated_at,statement_timestamp()),
					lease_expires_at=started_at+INTERVAL '1 microsecond'
				WHERE id=?`, id.String()); execErr != nil {
				return struct{}{}, execErr
			}
			if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_participations ENABLE TRIGGER exam_attempt_participations_guard`); execErr != nil {
				return struct{}{}, execErr
			}
			return struct{}{}, nil
		})
		require.NoError(t, err)
	}, FenceRenewalPastDeadline: func(t *testing.T, ctx context.Context, id model.AttemptParticipationID, contender func() error) error {
		t.Helper()
		var completed chan error
		_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "fence renewal past lease deadline", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_participations DISABLE TRIGGER exam_attempt_participations_guard`); execErr != nil {
				return struct{}{}, execErr
			}
			if _, execErr := tx.Exec(ctx, `UPDATE exam_attempt_participations
				SET renewal_sequence=GREATEST(renewal_sequence,1),updated_at=GREATEST(updated_at,statement_timestamp()),
					lease_expires_at=statement_timestamp()+INTERVAL '100 milliseconds' WHERE id=?`, id.String()); execErr != nil {
				return struct{}{}, execErr
			}
			if _, execErr := tx.Exec(ctx, `ALTER TABLE exam_attempt_participations ENABLE TRIGGER exam_attempt_participations_guard`); execErr != nil {
				return struct{}{}, execErr
			}
			var locked string
			if lockErr := tx.Get(ctx, &locked, `SELECT id FROM exam_attempt_participations WHERE id=? FOR UPDATE`, id.String()); lockErr != nil {
				return struct{}{}, lockErr
			}
			// The new lease is uncommitted, so read it here: the polling
			// connection below can't see it.
			var holder struct {
				PID          int       `db:"pid"`
				LeaseExpires time.Time `db:"lease_expires_at"`
			}
			if pidErr := tx.Get(ctx, &holder, `SELECT pg_backend_pid() AS pid, lease_expires_at FROM exam_attempt_participations WHERE id=?`, id.String()); pidErr != nil {
				return struct{}{}, pidErr
			}
			completed = make(chan error, 1)
			go func() { completed <- contender() }()
			// Hold the row until the contender queues behind it and the lease
			// has passed on PostgreSQL's clock; both are what the probe is for,
			// and neither is guaranteed by a fixed sleep.
			for ready := false; !ready; {
				select {
				case finished := <-completed:
					completed <- finished
					return struct{}{}, nil
				case <-ctx.Done():
					return struct{}{}, ctx.Err()
				case <-time.After(5 * time.Millisecond):
				}
				if waitErr := persistence.GetMaster().DB().QueryRowContext(ctx, `SELECT
					EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND $1 = ANY(pg_blocking_pids(pid)))
					AND clock_timestamp() > $2`,
					holder.PID, holder.LeaseExpires).Scan(&ready); waitErr != nil {
					return struct{}{}, waitErr
				}
			}
			return struct{}{}, nil
		})
		require.NoError(t, err)
		return <-completed
	}, UnresolvedFocusLossMissing: func(t *testing.T, ctx context.Context, attemptID model.ExamAttemptID, generation int64) int64 {
		t.Helper()
		var count int64
		require.NoError(t, persistence.GetMaster().Get(ctx, &count, `SELECT unresolved_missing_count
			FROM exam_attempt_focus_loss_evaluations WHERE exam_attempt_id=? AND generation=?`, attemptID.String(), generation))
		return count
	}, AgeFocusLossPending: func(t *testing.T, ctx context.Context, attemptID model.ExamAttemptID, generation, sequence int64, age time.Duration) {
		t.Helper()
		result, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_attempt_focus_loss_pending
			SET received_at=statement_timestamp()-(? * INTERVAL '1 microsecond')
			WHERE exam_attempt_id=? AND generation=? AND sequence=?`, age.Microseconds(), attemptID.String(), generation, sequence)
		require.NoError(t, err)
		affected, _ := result.RowsAffected()
		require.Equal(t, int64(1), affected, "age Focus Loss pending affected")
	}, FocusLossPersistence: func(t *testing.T, ctx context.Context, attemptID model.ExamAttemptID, generation int64) storetest.FocusLossPersistenceProbe {
		t.Helper()
		var row struct {
			Flags           int   `db:"flags"`
			Evidence        int   `db:"evidence"`
			Pending         int   `db:"pending"`
			OverflowCount   int64 `db:"overflow_count"`
			DiagnosticCount int64 `db:"diagnostic_count"`
		}
		require.NoError(t, persistence.GetMaster().Get(ctx, &row, `SELECT
			(SELECT count(*) FROM integrity_flags WHERE exam_attempt_id=? AND generation=? AND policy_kind='focus_loss') AS flags,
			(SELECT count(*) FROM integrity_evidence WHERE exam_attempt_id=? AND generation=? AND policy_kind='focus_loss') AS evidence,
			(SELECT count(*) FROM exam_attempt_focus_loss_pending WHERE exam_attempt_id=? AND generation=?) AS pending,
			COALESCE((SELECT overflow_count FROM exam_attempt_focus_loss_evaluations WHERE exam_attempt_id=? AND generation=?),0) AS overflow_count,
			COALESCE((SELECT diagnostic_count FROM exam_attempt_focus_loss_evaluations WHERE exam_attempt_id=? AND generation=?),0) AS diagnostic_count`,
			attemptID.String(), generation, attemptID.String(), generation, attemptID.String(), generation,
			attemptID.String(), generation, attemptID.String(), generation))
		return storetest.FocusLossPersistenceProbe{Flags: row.Flags, Evidence: row.Evidence, Pending: row.Pending,
			OverflowCount: row.OverflowCount, DiagnosticCount: row.DiagnosticCount}
	}, AssertFocusLossSchema: func(t *testing.T, ctx context.Context) {
		t.Helper()
		var columns []string
		require.NoError(t, persistence.GetMaster().Select(ctx, &columns, `SELECT column_name FROM information_schema.columns
			WHERE table_schema=current_schema() AND table_name='exam_attempt_suspensions'
			AND column_name IN ('suspension_attempt_revision','expiry_attempt_revision') ORDER BY column_name`))
		require.Len(t, columns, 1)
		require.Equal(t, "suspension_attempt_revision", columns[0])
		var sourceColumns int
		require.NoError(t, persistence.GetMaster().Get(ctx, &sourceColumns, `SELECT count(*) FROM information_schema.columns
			WHERE table_schema=current_schema() AND table_name='integrity_evidence' AND column_name='source'`))
		require.Equal(t, 1, sourceColumns, "Integrity Evidence source column count")
		var constraints []string
		require.NoError(t, persistence.GetMaster().Select(ctx, &constraints, `SELECT conname FROM pg_constraint
			WHERE conname IN (
			'exam_attempt_focus_loss_evaluations_connection_fkey',
			'exam_attempt_focus_loss_evaluations_participation_fkey',
			'exam_attempt_focus_loss_evaluations_flag_fkey',
			'exam_attempt_focus_loss_evaluations_suspension_fkey',
			'exam_attempt_focus_loss_pending_evaluation_fkey',
			'exam_attempt_focus_loss_pending_participation_fkey',
			'exam_attempt_focus_loss_evaluations_ex_2e592912_canonical_check',
			'exam_attempt_focus_loss_evaluations_pa_e573a304_canonical_check',
			'exam_attempt_focus_loss_evaluations_la_69b16039_canonical_check',
			'exam_attempt_focus_loss_evaluations_la_e4053705_canonical_check',
			'exam_attempt_focus_loss_evaluations_in_fcd00bce_canonical_check',
			'exam_attempt_focus_loss_evaluations_la_5b07f6f4_canonical_check',
			'exam_attempt_focus_loss_pending_exam_attempt_id_canonical_check',
			'exam_attempt_focus_loss_pending_partic_1d0eb929_canonical_check',
			'exam_attempt_focus_loss_pending_signal_id_canonical_check',
			'exam_attempt_focus_loss_pending_evidence_id_canonical_check',
			'integrity_evidence_focus_loss_signal_id_canonical_check') ORDER BY conname`))
		require.Len(t, constraints, 17)
		var connectionDefinition, suspensionDefinition string
		require.NoError(t, persistence.GetMaster().Get(ctx, &connectionDefinition, `SELECT pg_get_constraintdef(oid) FROM pg_constraint
			WHERE conname='exam_attempt_focus_loss_evaluations_connection_fkey'`))
		require.NoError(t, persistence.GetMaster().Get(ctx, &suspensionDefinition, `SELECT pg_get_constraintdef(oid) FROM pg_constraint
			WHERE conname='exam_attempt_focus_loss_evaluations_suspension_fkey'`))
		require.Contains(t, connectionDefinition, "(last_connection_id, exam_attempt_id, participation_id)", "Focus Loss exact-owner FKs")
		require.Contains(t, suspensionDefinition, "(last_suspension_id, exam_attempt_id, participation_id, generation)", "Focus Loss exact-owner FKs")
		for _, name := range []string{
			"integrity_evidence_participation_fkey",
			"exam_attempt_focus_loss_evaluations_participation_fkey",
			"exam_attempt_focus_loss_pending_participation_fkey",
			"exam_attempt_suspensions_participation_fkey",
		} {
			var definition string
			require.NoError(t, persistence.GetMaster().Get(ctx, &definition, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname=?`, name))
			require.Contains(t, definition, "(participation_id, exam_attempt_id, generation)", "%s does not enforce exact Participation generation ownership", name)
			require.Contains(t, definition, "(id, exam_attempt_id, generation)", "%s does not enforce exact Participation generation ownership", name)
		}
		var generationOwnerKeys int
		require.NoError(t, persistence.GetMaster().Get(ctx, &generationOwnerKeys, `SELECT count(*) FROM pg_constraint
			WHERE conrelid='exam_attempt_participations'::regclass AND contype='u'
			AND pg_get_constraintdef(oid)='UNIQUE (id, exam_attempt_id, generation)'`))
		require.Equal(t, 1, generationOwnerKeys, "Participation exact-generation owner keys")
	}}
}

func TestExamCorrectionStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestExamCorrectionStore(t, persistence, examCorrectionSQLProbe(t, persistence))
	var corrections, events, jobs int
	require.NoError(t, persistence.GetMaster().Get(t.Context(), &corrections, `SELECT count(*) FROM exam_sitting_live_corrections`))
	require.Positive(t, corrections)
	require.NoError(t, persistence.GetMaster().Get(t.Context(), &events, `SELECT count(*) FROM domain_events WHERE topic=?`,
		string(model.DomainEventTopicExamSittingContentCorrected)))
	require.NoError(t, persistence.GetMaster().Get(t.Context(), &jobs, `SELECT count(*) FROM jobs j
        JOIN domain_events e ON e.id = j.command->>'event_id'
        WHERE j.type=? AND e.topic=?`, string(model.JobTypeDomainEventDispatch), string(model.DomainEventTopicExamSittingContentCorrected)))
	require.Equal(t, corrections, events, "exact replays and refused corrections add no facts")
	require.Equal(t, events, jobs)
}

func examCorrectionSQLProbe(t *testing.T, persistence *SQLStore) storetest.ExamCorrectionSQLProbe {
	t.Helper()
	filesystem := memoryvfs.New()
	content, err := filecontent.New(filesystem, filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
	require.NoError(t, err)
	return storetest.ExamCorrectionSQLProbe{OpenSitting: func(t *testing.T, ctx context.Context, sittingID model.ExamSittingID) {
		t.Helper()
		result, execErr := persistence.GetMaster().Exec(ctx, `UPDATE exam_sittings SET state='open',
			scheduled_start_at=statement_timestamp()-INTERVAL '1 minute',scheduled_end_at=statement_timestamp()+INTERVAL '1 hour',
			opened_at=GREATEST(created_at,statement_timestamp()),updated_at=GREATEST(created_at,statement_timestamp()),revision=revision+1
			WHERE id=? AND state='scheduled'`, sittingID.String())
		require.NoError(t, execErr)
		affected, _ := result.RowsAffected()
		require.Equal(t, int64(1), affected, "open correction Sitting affected")
	}, StageBytes: func(t *testing.T, ctx context.Context, revisionID model.FileRevisionID, renditionID model.FileRenditionID, body string) {
		t.Helper()
		_, stageErr := content.StoreExamResourceRendition(ctx, revisionID, renditionID, model.ExamResourceMediaText,
			strings.NewReader(body), int64(len(body)), model.NowUTC())
		require.NoError(t, stageErr)
	}, VerifyBytes: func(t *testing.T, ctx context.Context, revisionID model.FileRevisionID, renditionID model.FileRenditionID, want string) {
		t.Helper()
		opened, openErr := content.OpenExamResource(ctx, revisionID, renditionID)
		require.NoError(t, openErr)
		defer opened.Close()
		got, readErr := io.ReadAll(opened)
		require.NoError(t, readErr, "retained correction bytes")
		require.Equal(t, want, string(got), "retained correction bytes")
	}, FileAvailability: func(t *testing.T, ctx context.Context, revisionID model.FileRevisionID) model.FileAvailability {
		t.Helper()
		var availability string
		require.NoError(t, persistence.GetMaster().Get(ctx, &availability, `SELECT availability FROM file_revisions WHERE id=?`, revisionID.String()))
		return model.FileAvailability(availability)
	}, Corrections: func(t *testing.T, ctx context.Context, sittingID model.ExamSittingID) []storetest.ExamCorrectionProvenanceProbe {
		t.Helper()
		var rows []struct {
			PreviousRevisionID   string `db:"previous_revision_id"`
			CorrectionRevisionID string `db:"correction_revision_id"`
			PrivateReason        string `db:"private_reason"`
			SittingRevision      int64  `db:"sitting_revision"`
		}
		require.NoError(t, persistence.GetMaster().Select(ctx, &rows, `SELECT previous_revision_id,correction_revision_id,private_reason,sitting_revision FROM exam_sitting_live_corrections WHERE exam_sitting_id=? ORDER BY sitting_revision`, sittingID.String()))
		items := make([]storetest.ExamCorrectionProvenanceProbe, len(rows))
		for index, row := range rows {
			previousID, parseErr := model.ParseExamRevisionID(row.PreviousRevisionID)
			require.NoError(t, parseErr)
			correctionID, parseErr := model.ParseExamRevisionID(row.CorrectionRevisionID)
			require.NoError(t, parseErr)
			items[index] = storetest.ExamCorrectionProvenanceProbe{PreviousRevisionID: previousID, CorrectionRevisionID: correctionID,
				PrivateReason: row.PrivateReason, SittingRevision: row.SittingRevision}
		}
		return items
	}, AssertAppendOnly: func(t *testing.T, ctx context.Context, sittingID model.ExamSittingID) {
		t.Helper()
		_, updateErr := persistence.GetMaster().Exec(ctx, `UPDATE exam_sitting_live_corrections SET private_reason='tampered' WHERE exam_sitting_id=?`, sittingID.String())
		require.Error(t, updateErr, "live correction provenance UPDATE unexpectedly succeeded")
		_, deleteErr := persistence.GetMaster().Exec(ctx, `DELETE FROM exam_sitting_live_corrections WHERE exam_sitting_id=?`, sittingID.String())
		require.Error(t, deleteErr, "live correction provenance DELETE unexpectedly succeeded")
	}, ExpireStage: func(t *testing.T, ctx context.Context, stageID model.ExamCorrectionResourceStageID) {
		t.Helper()
		_, transactionErr := runSQLTransaction(ctx, persistence.GetMaster().Begin, "age correction stage", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			if _, execErr := tx.Exec(ctx, `UPDATE exam_correction_resource_stages SET created_at=statement_timestamp()-INTERVAL '26 hours',ready_at=statement_timestamp()-INTERVAL '25 hours' WHERE id=? AND state='ready'`, stageID.String()); execErr != nil {
				return struct{}{}, execErr
			}
			result, execErr := tx.Exec(ctx, `UPDATE upload_leases SET created_at=statement_timestamp()-INTERVAL '26 hours',updated_at=statement_timestamp()-INTERVAL '25 hours',expires_at=statement_timestamp()-INTERVAL '25 hours' WHERE id=(SELECT upload_lease_id FROM exam_correction_resource_stages WHERE id=?)`, stageID.String())
			if execErr != nil {
				return struct{}{}, execErr
			}
			if affected, _ := result.RowsAffected(); affected != 1 {
				return struct{}{}, fmt.Errorf("expire correction stage affected=%d", affected)
			}
			return struct{}{}, nil
		})
		require.NoError(t, transactionErr)
	}, ExpireStageOutcome: func(t *testing.T, ctx context.Context, stageID model.ExamCorrectionResourceStageID) {
		t.Helper()
		result, execErr := persistence.GetMaster().Exec(ctx, `UPDATE command_outcomes SET created_at=statement_timestamp()-INTERVAL '26 hours',expires_at=statement_timestamp()-INTERVAL '1 hour' WHERE operation=? AND outcome->>'stage_id'=?`, store.ExamCorrectionResourceStageOperation, stageID.String())
		require.NoError(t, execErr)
		affected, _ := result.RowsAffected()
		require.Equal(t, int64(1), affected, "expire correction stage outcome affected")
	}, ReleaseStageCleanupProtection: func(t *testing.T, ctx context.Context, stageID model.ExamCorrectionResourceStageID) {
		t.Helper()
		result, execErr := persistence.GetMaster().Exec(ctx, `UPDATE exam_correction_resource_stages SET cleanup_protected_until=statement_timestamp()-INTERVAL '1 second' WHERE id=?`, stageID.String())
		require.NoError(t, execErr)
		affected, _ := result.RowsAffected()
		require.Equal(t, int64(1), affected, "release correction stage cleanup protection affected")
	}, RemoveBytes: func(t *testing.T, ctx context.Context, revisionID model.FileRevisionID, renditionID model.FileRenditionID) {
		t.Helper()
		require.NoError(t, content.RemoveExamResource(ctx, revisionID, renditionID))
	}, AssertPurged: func(t *testing.T, ctx context.Context, stage *store.ExamCorrectionResourceStage) {
		t.Helper()
		for _, query := range []struct {
			name string
			sql  string
			arg  string
		}{
			{"stage", `SELECT COUNT(*) FROM exam_correction_resource_stages WHERE id=?`, stage.ID.String()},
			{"revision", `SELECT COUNT(*) FROM file_revisions WHERE id=?`, stage.FileRevisionID.String()},
			{"lease", `SELECT COUNT(*) FROM upload_leases WHERE id=?`, stage.UploadLeaseID.String()},
			{"rendition", `SELECT COUNT(*) FROM file_renditions WHERE id=?`, stage.RenditionID.String()},
			{"identity", `SELECT COUNT(*) FROM exam_resource_identities WHERE id=?`, stage.ResourceID.String()},
			{"entry", `SELECT COUNT(*) FROM file_entries WHERE id=?`, stage.FileEntryID.String()},
		} {
			t.Run(query.name, func(t *testing.T) {
				var count int
				require.NoError(t, persistence.GetMaster().Get(ctx, &count, query.sql, query.arg))
				require.Equal(t, 0, count, "purged correction %s count", query.name)
			})
		}
		var outcomeCount int
		require.NoError(t, persistence.GetMaster().Get(ctx, &outcomeCount, `SELECT COUNT(*) FROM command_outcomes WHERE operation=? AND outcome->>'stage_id'=?`, store.ExamCorrectionResourceStageOperation, stage.ID.String()))
		require.Equal(t, 0, outcomeCount, "purged correction command outcome count")
	}}
}

func TestExamRevisionPublishedBytesSurviveDraftReplacementAndCleanup(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	filesystem := memoryvfs.New()
	content, err := filecontent.New(filesystem, filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
	require.NoError(t, err)
	resourceBytes := []byte("old resource bytes")
	workspaceBytes := []byte("old workspace")
	storetest.TestExamRevisionStoreWithRetention(t, persistence, storetest.ExamRevisionRetentionProbe{StageOriginal: func(t *testing.T, ctx context.Context, _ store.Store, fixture storetest.ExamRevisionRetentionFixture) {
		resourceSize := int64(len(resourceBytes))
		resourceKey := examRevisionResourceObjectKey(fixture.OldResourceRevisionID, fixture.OldResourceRenditionID)
		_, writeErr := filesystem.Write(ctx, resourceKey, bytes.NewReader(resourceBytes), vfs.WriteOptions{Size: &resourceSize, NoOverwrite: true})
		require.NoError(t, writeErr)
		_, stageErr := content.StageStarterWorkspaceObject(ctx, fixture.OldWorkspaceObjectID, bytes.NewReader(workspaceBytes), int64(len(workspaceBytes)), "text/plain")
		require.NoError(t, stageErr)
	}, Verify: func(t *testing.T, ctx context.Context, ss store.Store, fixture storetest.ExamRevisionRetentionFixture) {
		neighborAt := model.NowUTC().Add(-48 * time.Hour)
		neighbor, newErr := model.NewStagedStarterWorkspaceObject(model.NewStarterWorkspaceObjectID(), fixture.ExamID, fixture.ActorUserID, neighborAt, neighborAt.Add(model.StarterWorkspaceUploadLease))
		require.NoError(t, newErr)
		_, reserveErr := ss.ExamStarterWorkspace().ReserveObject(ctx, &store.ExamStarterWorkspaceReservation{Object: neighbor})
		require.NoError(t, reserveErr)
		neighborBytes := []byte("unpinned")
		_, stageErr := content.StageStarterWorkspaceObject(ctx, neighbor.ID, bytes.NewReader(neighborBytes), int64(len(neighborBytes)), "text/plain")
		require.NoError(t, stageErr)
		_, advanceErr := persistence.GetMaster().Exec(ctx, `UPDATE exam_starter_workspace_objects SET reclaim_after=created_at WHERE id=?`, fixture.OldWorkspaceObjectID.String())
		require.NoError(t, advanceErr)

		claimed, claimErr := ss.ExamStarterWorkspace().ClaimObjectsForCleanup(ctx, &store.StarterWorkspaceCleanupClaim{Limit: 100, ClaimToken: "revision-vfs-retention"}) //nolint:gosec // G101: fixed cleanup claim token label, not a credential
		require.NoError(t, claimErr)
		foundNeighbor := false
		for _, object := range claimed {
			require.NotEqual(t, fixture.OldWorkspaceObjectID, object.ID)
			if object.ID != neighbor.ID {
				continue
			}
			foundNeighbor = true
			require.NoError(t, content.RemoveStarterWorkspaceObject(ctx, object.ID))
			require.NoError(t, ss.ExamStarterWorkspace().CompleteObjectCleanup(ctx, &store.StarterWorkspaceCleanupCompletion{ObjectID: object.ID, ClaimToken: "revision-vfs-retention"})) //nolint:gosec // G101: fixed cleanup claim token label, not a credential
		}
		require.True(t, foundNeighbor, "cleanup did not claim unpinned neighbor")
		if opened, openErr := content.OpenStarterWorkspaceObject(ctx, neighbor.ID); openErr == nil {
			_ = opened.Close()
			require.FailNow(t, "cleaned neighbor bytes remain")
		}
		assertOpenedBytes(t, func() (io.ReadCloser, error) {
			return content.OpenExamResource(ctx, fixture.OldResourceRevisionID, fixture.OldResourceRenditionID)
		}, resourceBytes)
		assertOpenedBytes(t, func() (io.ReadCloser, error) {
			return content.OpenStarterWorkspaceObject(ctx, fixture.OldWorkspaceObjectID)
		}, workspaceBytes)
		assertExamRevisionDatabaseImmutability(t, ctx, persistence, fixture)
	}})
}

func assertExamRevisionDatabaseImmutability(t *testing.T, ctx context.Context, persistence *SQLStore, fixture storetest.ExamRevisionRetentionFixture) {
	t.Helper()
	resourceID, entryID, revisionID, renditionID := createExamRevisionConstraintResource(t, ctx, persistence, fixture.ExamID)
	workspaceEntryID := model.NewStarterWorkspaceEntryID()
	at := model.NowUTC()
	_, err := persistence.GetMaster().Exec(ctx, `INSERT INTO exam_starter_workspace_entries (id,exam_id,kind,path,current_object_id,created_at,updated_at,archived_at) VALUES (?,?, 'directory','appendable',NULL,?,?,NULL)`, workspaceEntryID.String(), fixture.ExamID.String(), at, at)
	require.NoError(t, err)
	queries := []struct {
		name  string
		query string
		args  []any
	}{
		{"header update", `UPDATE exam_revisions SET title='changed' WHERE id=?`, []any{fixture.RevisionID.String()}},
		{"resource update", `UPDATE exam_revision_resources SET display_name='changed' WHERE exam_revision_id=?`, []any{fixture.RevisionID.String()}},
		{"resource delete", `DELETE FROM exam_revision_resources WHERE exam_revision_id=?`, []any{fixture.RevisionID.String()}},
		{"workspace update", `UPDATE exam_revision_starter_workspace_entries SET path='changed' WHERE exam_revision_id=?`, []any{fixture.RevisionID.String()}},
		{"workspace delete", `DELETE FROM exam_revision_starter_workspace_entries WHERE exam_revision_id=?`, []any{fixture.RevisionID.String()}},
		{"resource append", `INSERT INTO exam_revision_resources (exam_revision_id,exam_id,resource_id,file_entry_id,file_revision_id,rendition_id,display_name,description_markdown,position,media_type,size_bytes,sha256) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, []any{
			fixture.RevisionID.String(), fixture.ExamID.String(), resourceID.String(), entryID.String(), revisionID.String(), renditionID.String(), "Appended", "", 1, "text/plain", 1, strings.Repeat("b", 64),
		}},
		{"workspace append", `INSERT INTO exam_revision_starter_workspace_entries (exam_revision_id,exam_id,entry_id,kind,path) VALUES (?,?,?,?,?)`, []any{
			fixture.RevisionID.String(), fixture.ExamID.String(), workspaceEntryID.String(), "directory", "appendable",
		}},
	}
	for _, test := range queries {
		t.Run(test.name, func(t *testing.T) {
			_, execErr := persistence.GetMaster().Exec(ctx, test.query, test.args...)
			assertPostgresCode(t, test.name, execErr, "55000")
		})
	}
	_, err = persistence.ExamRevision().GetSnapshot(ctx, fixture.ExamID, fixture.RevisionID)
	require.NoError(t, err)
	assertExamRevisionSealCompleteness(t, ctx, persistence, fixture)
	assertExamRevisionResourceOwnershipConstraint(t, ctx, persistence, fixture, resourceID)
}

func createExamRevisionConstraintResource(t *testing.T, ctx context.Context, persistence *SQLStore, examID model.ExamID) (model.ExamResourceID, model.FileEntryID, model.FileRevisionID, model.FileRenditionID) {
	t.Helper()
	entryID, revisionID, renditionID, resourceID := model.NewFileEntryID(), model.NewFileRevisionID(), model.NewFileRenditionID(), model.NewExamResourceID()
	at := model.NowUTC()
	_, err := persistence.GetMaster().Exec(ctx, `INSERT INTO file_entries (id,created_at,updated_at,revision,indexing_policy,purpose,purge_claimed) VALUES (?,?,?,1,'none','exam_resource',FALSE)`, entryID.String(), at, at)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO file_revisions (id,file_entry_id,created_at,availability,indexing_state) VALUES (?,?,?,'available','not_required')`, revisionID.String(), entryID.String(), at)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO file_renditions (id,file_revision_id,created_at,name,media_type,size_bytes,width,height,sha256) VALUES (?,?,?,'original','text/plain',1,0,0,?)`, renditionID.String(), revisionID.String(), at, strings.Repeat("b", 64))
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO exam_resource_identities (id,exam_id,file_entry_id) VALUES (?,?,?)`, resourceID.String(), examID.String(), entryID.String())
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `INSERT INTO exam_resources (id,exam_id,file_entry_id,selected_file_revision_id,display_name,description_markdown,position,created_at,updated_at) VALUES (?,?,?,?,'Other','',1,?,?)`, resourceID.String(), examID.String(), entryID.String(), revisionID.String(), at, at)
	require.NoError(t, err)
	return resourceID, entryID, revisionID, renditionID
}

func assertExamRevisionSealCompleteness(t *testing.T, ctx context.Context, persistence *SQLStore, fixture storetest.ExamRevisionRetentionFixture) {
	t.Helper()
	for _, test := range []struct {
		name   string
		number int
		sealed bool
		count  int
	}{
		{name: "unsealed snapshot", number: 2000, sealed: false, count: 0},
		{name: "incomplete sealed snapshot", number: 3000, sealed: true, count: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := persistence.GetMaster().DB().BeginTxx(ctx, nil)
			require.NoError(t, err)
			revisionID := model.NewExamRevisionID()
			_, err = tx.ExecContext(ctx, `INSERT INTO exam_revisions (id,exam_id,number,snapshot_schema_version,source_draft_revision,title,instructions_markdown,policy_schema_version,policy_document,policy_canonical,policy_digest,browser_policy_document,browser_policy_canonical,browser_policy_digest,starter_workspace_digest,content_digest,resource_count,starter_entry_count,starter_total_bytes,published_by_user_id,published_at,base_revision_id,publication_kind,sealed)
				SELECT $1,exam_id,number+$2,snapshot_schema_version,source_draft_revision,title,instructions_markdown,policy_schema_version,policy_document,policy_canonical,policy_digest,browser_policy_document,browser_policy_canonical,browser_policy_digest,starter_workspace_digest,content_digest,$3,0,0,published_by_user_id,published_at,NULL,publication_kind,$4 FROM exam_revisions WHERE id=$5`, revisionID.String(), test.number, test.count, test.sealed, fixture.RevisionID.String())
			if err != nil {
				_ = tx.Rollback()
				require.NoError(t, err)
			}
			err = tx.Commit()
			assertPostgresCode(t, test.name, err, "23514")
			var exists bool
			require.NoError(t, persistence.GetMaster().Get(ctx, &exists, `SELECT EXISTS (SELECT 1 FROM exam_revisions WHERE id=?)`, revisionID.String()), "%s persisted after rejected commit: exists=%v err", test.name, exists)
			require.False(t, exists, "%s persisted after rejected commit: exists=%v err", test.name, exists)
		})
	}
}

func assertExamRevisionResourceOwnershipConstraint(t *testing.T, ctx context.Context, persistence *SQLStore, fixture storetest.ExamRevisionRetentionFixture, resourceID model.ExamResourceID) {
	t.Helper()
	tx, err := persistence.GetMaster().DB().BeginTxx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	unsealedRevisionID := model.NewExamRevisionID()
	_, err = tx.ExecContext(ctx, `INSERT INTO exam_revisions (id,exam_id,number,snapshot_schema_version,source_draft_revision,title,instructions_markdown,policy_schema_version,policy_document,policy_canonical,policy_digest,browser_policy_document,browser_policy_canonical,browser_policy_digest,starter_workspace_digest,content_digest,resource_count,starter_entry_count,starter_total_bytes,published_by_user_id,published_at,base_revision_id,publication_kind,sealed)
		SELECT $1,exam_id,number+1000,snapshot_schema_version,source_draft_revision,title,instructions_markdown,policy_schema_version,policy_document,policy_canonical,policy_digest,browser_policy_document,browser_policy_canonical,browser_policy_digest,starter_workspace_digest,content_digest,resource_count,starter_entry_count,starter_total_bytes,published_by_user_id,published_at,NULL,publication_kind,FALSE FROM exam_revisions WHERE id=$2`, unsealedRevisionID.String(), fixture.RevisionID.String())
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO exam_revision_resources (exam_revision_id,exam_id,resource_id,file_entry_id,file_revision_id,rendition_id,display_name,description_markdown,position,media_type,size_bytes,sha256) VALUES ($1,$2,$3,$4,$5,$6,'Mismatched','',0,'text/plain',1,$7)`,
		unsealedRevisionID.String(), fixture.ExamID.String(), resourceID.String(), fixture.OldResourceEntryID.String(), fixture.OldResourceRevisionID.String(), fixture.OldResourceRenditionID.String(), strings.Repeat("a", 64))
	require.Error(t, err, "Exam Revision resource accepted a File Entry owned by another Exam Resource")
}

func assertPostgresCode(t *testing.T, name string, err error, want string) {
	t.Helper()
	var postgresErr *pq.Error
	require.ErrorAs(t, err, &postgresErr, "%s error", name)
	require.Equal(t, want, string(postgresErr.Code), "%s error", name)
}

func examRevisionResourceObjectKey(revisionID model.FileRevisionID, renditionID model.FileRenditionID) string {
	id := revisionID.String()
	return fmt.Sprintf("files/%s/%s/revisions/%s/renditions/%s.resource", id[:2], id[2:4], id, renditionID)
}

func assertOpenedBytes(t *testing.T, open func() (io.ReadCloser, error), want []byte) {
	t.Helper()
	reader, err := open()
	require.NoError(t, err)
	defer reader.Close()
	got, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.True(t, bytes.Equal(got, want), "opened bytes=%q want=%q", got, want)
}

func TestExamResourceStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestExamResourceStore)
}

func TestExamStarterWorkspaceStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, func(t *testing.T, persistence store.Store) {
		storetest.TestExamStarterWorkspaceStore(t, persistence, starterWorkspaceSQLProbe(persistence.(*SQLStore)))
	})
}

func starterWorkspaceSQLProbe(persistence *SQLStore) storetest.StarterWorkspaceSQLProbe {
	return storetest.StarterWorkspaceSQLProbe{MakeObjectCleanupDue: func(t *testing.T, ctx context.Context, id model.StarterWorkspaceObjectID) {
		t.Helper()
		// The row was created on this process's clock, which may lead the
		// database's; move its creation back so the due time can't precede it.
		_, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_starter_workspace_objects
			SET created_at=LEAST(created_at,statement_timestamp()-INTERVAL '1 minute'),
				updated_at=GREATEST(updated_at,statement_timestamp()),reclaim_after=statement_timestamp()-INTERVAL '1 microsecond'
			WHERE id=? AND state='reclaimable'`, id.String())
		require.NoError(t, err)
	}}
}

func TestClassStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestClassStore)
}

func TestUserStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, func(t *testing.T, persistence store.Store) {
		storetest.TestUserStore(t, persistence, userRegistrationSQLProbe(persistence.(*SQLStore)))
	})
}

func userRegistrationSQLProbe(persistence *SQLStore) storetest.UserStoreSQLProbe {
	return storetest.UserStoreSQLProbe{SetPublicRegistration: func(t *testing.T, enabled, localLogin bool) {
		t.Helper()
		_, err := persistence.GetMaster().Exec(context.Background(), `
			UPDATE access_policies
			   SET local_login_enabled=?, public_registration_enabled=?, invitation_local_credential_enabled=?, revision=revision+1,
			       updated_at=clock_timestamp()
			 WHERE singleton=1`, localLogin, enabled, localLogin)
		require.NoError(t, err)
	}, DatabaseNow: func(t *testing.T) time.Time {
		t.Helper()
		var now time.Time
		require.NoError(t, persistence.GetMaster().Get(context.Background(), &now, `SELECT clock_timestamp()`))
		return now.UTC().Truncate(time.Millisecond)
	}}
}

func TestUserSettingsStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestUserSettingsStore)
}

func TestUserSettingsRequiredRowAndCascade(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()

	missing := saveIntegrationUser(t, ctx, persistence, &model.User{
		Username: "settings-missing-row",
		Email:    "settings-missing-row@example.test",
	})
	_, err := persistence.GetMaster().Exec(
		ctx,
		"DELETE FROM user_settings_documents WHERE user_id = $1",
		missing.ID.String(),
	)
	require.NoError(t, err)
	_, err = persistence.UserSettings().Get(ctx, missing.ID)
	require.Error(t, err)
	require.False(t, store.IsNotFound(err))
	require.NotContains(t, err.Error(), missing.ID.String())

	cascaded := saveIntegrationUser(t, ctx, persistence, &model.User{
		Username: "settings-cascade",
		Email:    "settings-cascade@example.test",
	})
	_, err = persistence.GetMaster().Exec(ctx, "DELETE FROM users WHERE id = $1", cascaded.ID.String())
	require.NoError(t, err)
	var count int
	require.NoError(t, persistence.GetMaster().Get(
		ctx,
		&count,
		"SELECT count(*) FROM user_settings_documents WHERE user_id = $1",
		cascaded.ID.String(),
	))
	require.Equal(t, 0, count, "hard-deleted User retained")
}

func TestFileStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestFileStore)
}

func TestJobStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestJobStore)
}

func TestExternalIdentityStore(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, map[string]model.ProviderAdmissionMode{
		"campus-cas": model.ProviderAdmissionAutoProvision,
	}, storetest.TestExternalIdentityStore)
}

func TestExternalIdentityAdmissionModes(t *testing.T) {
	t.Parallel()
	for _, mode := range []model.ProviderAdmissionMode{
		model.ProviderAdmissionLinkedOnly,
		model.ProviderAdmissionInvitationRequired,
		model.ProviderAdmissionAutoProvision,
	} {
		t.Run(string(mode), func(t *testing.T) {
			persistence := openTestStore(t)
			resetPristineTestStore(t, persistence)
			seedTestAuthenticationPolicy(t, persistence, map[string]model.ProviderAdmissionMode{"campus-cas": mode})
			storetest.TestExternalIdentityAdmissionMode(t, persistence, mode, storetest.ExternalIdentityAdmissionSQLProbe{
				BackdateState: func(t *testing.T, id model.ExternalLoginStateID, expiresAt time.Time) {
					t.Helper()
					_, err := persistence.GetMaster().Exec(context.Background(), `UPDATE external_login_states
						SET created_at=?,updated_at=?,consumed_at=?,expires_at=? WHERE id=?`, expiresAt.Add(-2*time.Minute),
						expiresAt.Add(-time.Minute), expiresAt.Add(-time.Minute), expiresAt, id.String())
					require.NoError(t, err)
				},
			})
		})
	}
}

func TestExternalLoginStateStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, func(t *testing.T, persistence store.Store) {
		storetest.TestExternalLoginStateStore(t, persistence, externalLoginStateSQLProbe(persistence.(*SQLStore)))
	})
}

func externalLoginStateSQLProbe(sqlStore *SQLStore) storetest.ExternalLoginStateSQLProbe {
	return storetest.ExternalLoginStateSQLProbe{Backdate: func(t *testing.T, id model.ExternalLoginStateID, createdAt, expiresAt time.Time) {
		t.Helper()
		_, err := sqlStore.GetMaster().Exec(context.Background(), `UPDATE external_login_states SET created_at=?, updated_at=?, expires_at=? WHERE id=?`, createdAt, createdAt, expiresAt, id.String())
		require.NoError(t, err)
	}}
}

func TestPasswordCredentialStore(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, map[string]model.ProviderAdmissionMode{
		"campus-cas": model.ProviderAdmissionLinkedOnly,
	}, storetest.TestPasswordCredentialStore)
}

func TestUserTokenStore(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, storetest.TestUserTokenStore)
}

func TestInvitationStore(t *testing.T) {
	t.Parallel()
	sqlStore := openTestStore(t)
	resetPristineTestStore(t, sqlStore)
	seedTestAuthenticationPolicy(t, sqlStore, nil)
	storetest.TestInvitationStore(t, sqlStore, invitationAuthoritySQLProbe(t, sqlStore))
	storetest.TestInvitationHierarchyFences(t, sqlStore, invitationHierarchySQLProbe(t, sqlStore))
	storetest.TestInvitationTerminalizationSuppressesCredentialDelivery(t, sqlStore)
	requireMembershipEvent(t, sqlStore, 1)
	ctx := context.Background()
	var target struct {
		InvitationID string `db:"invitation_id"`
		DeliveryID   string `db:"delivery_id"`
	}
	require.NoError(t, sqlStore.GetMaster().Get(ctx, &target, `SELECT i.id invitation_id,d.id delivery_id FROM invitations i JOIN mail_deliveries d ON d.target_invitation_id=i.id
		WHERE i.state='accepted' AND d.state IN ('accepted','suppressed','canceled')
		  AND NOT EXISTS (SELECT 1 FROM browser_authentication_transactions bat WHERE bat.invitation_id=i.id)
		ORDER BY i.id LIMIT 1`))
	_, err := sqlStore.GetMaster().Exec(ctx, `UPDATE invitations SET created_at=created_at-interval '100 days',
		updated_at=updated_at-interval '100 days',expires_at=expires_at-interval '100 days',accepted_at=accepted_at-interval '100 days'
		WHERE id=?`, target.InvitationID)
	require.NoError(t, err)
	maintained, err := sqlStore.Invitation().Maintain(ctx, 500)
	require.NoError(t, err, "Maintain() = %#v", maintained)
	require.Equal(t, 1, maintained.Purged, "Maintain() = %#v", maintained)
	_, err = sqlStore.Invitation().Get(ctx, model.InvitationID(target.InvitationID))
	require.True(t, store.IsNotFound(err), "purged Invitation error")
	delivery, err := sqlStore.Mail().GetDelivery(ctx, model.MailDeliveryID(target.DeliveryID))
	require.NoError(t, err, "preserved historical delivery = %#v", delivery)
	require.Equal(t, model.InvitationID(target.InvitationID), delivery.TargetInvitationID, "preserved historical delivery = %#v", delivery)
	require.False(t, delivery.TargetUserID.IsValid(), "preserved historical delivery = %#v", delivery)
}

func TestPersonalAccessTokenStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestPersonalAccessTokenStore)
}

func TestMFAStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestMFAStore)
}

func TestSessionStores(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, storetest.TestSessionStores)
}

func TestDesktopRegistrationStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestDesktopRegistrationStore)
}

func TestClusterDiscoveryStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestClusterDiscoveryStore)
}

func TestAffiliationStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAffiliationStore)
}

func TestAcademicUnitMemberStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAcademicUnitMemberStore)
}

func TestClassMemberStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestClassMemberStore(t, persistence)
	requireMembershipEvent(t, persistence, 2)
}

func requireMembershipEvent(t *testing.T, persistence *SQLStore, wantClasses int) {
	t.Helper()
	var id model.DomainEventID
	require.NoError(t, persistence.GetMaster().Get(t.Context(), &id, `SELECT e.id
        FROM domain_events e
        JOIN jobs j ON j.command->>'event_id'=e.id AND j.type=?
        WHERE e.topic=? AND jsonb_array_length(e.data->'class_ids')=?
        ORDER BY e.occurred_at,e.id LIMIT 1`, string(model.JobTypeDomainEventDispatch), string(model.DomainEventTopicClassMembershipChanged), wantClasses))
	event, err := persistence.DomainEvent().Get(t.Context(), id)
	require.NoError(t, err)
	change, err := event.ClassMembershipChanged()
	require.NoError(t, err)
	require.Len(t, change.ClassIDs, wantClasses)
	require.True(t, change.UserID.IsValid())
}

func TestRoleStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestRoleStore)
}

func TestRoleBindingStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestRoleBindingStore)
}

func TestAuditStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAuditStore)
}

func TestAuditStoreAcceptsGranularAcademicResources(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	for _, test := range []struct {
		name     string
		action   model.Action
		resource model.Resource
	}{
		{
			name: "programme owner for programme level creation", action: model.ActionProgrammeLevelManage,
			resource: model.Resource{Type: model.ResourceProgramme, ID: model.NewProgrammeID().String()},
		},
		{
			name: "programme level", action: model.ActionProgrammeLevelManage,
			resource: model.Resource{Type: model.ResourceProgrammeLevel, ID: model.NewProgrammeLevelID().String()},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			event := &model.AuditEvent{
				Action: string(test.action), Resource: test.resource,
				ScopeType: model.RoleScopeAcademicUnit, ScopeID: model.NewAcademicUnitID().String(),
				Status: model.AuditStatusSuccess, NodeID: "node-test",
			}
			saved, err := persistence.Audit().Save(context.Background(), event)
			require.NoError(t, err)
			require.Equal(t, test.resource, saved.Resource, "saved resource")
		})
	}
}

func TestInstallationStore(t *testing.T) {
	t.Parallel()
	PristineStoreTest(t, storetest.TestInstallationStore)
}

func TestDesktopCompatibilityPolicyStore(t *testing.T) {
	t.Parallel()
	PristineStoreTest(t, storetest.TestDesktopCompatibilityPolicyStore)
}

func TestPluginSettingsStore(t *testing.T) {
	t.Parallel()
	PristineStoreTest(t, storetest.TestPluginSettingsStore)
}

func TestEnvironmentProfileStore(t *testing.T) {
	t.Parallel()
	PristineStoreTest(t, storetest.TestEnvironmentProfileStore)
}

func TestRetentionPolicyStore(t *testing.T) {
	t.Parallel()
	PristineStoreTest(t, storetest.TestRetentionPolicyStore)
}

func TestSessionRevocationAttemptFence(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, storetest.TestSessionRevocationAttemptFence)
}

func TestSessionExpiryAttemptFence(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, storetest.TestSessionExpiryAttemptFence)
}

func TestExamAttemptManualSuspensionStore(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, storetest.TestExamAttemptManualSuspensionStore)
}

func TestExamAttemptScreenClipStore(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, storetest.TestExamAttemptScreenClipStore)
}

func TestExamAttemptManagementLockAdmitsSittingRenewals(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, func(t *testing.T, ss store.Store) {
		sqlStore, ok := ss.(*SQLStore)
		require.True(t, ok)
		storetest.TestExamAttemptManagementLockAdmitsSittingRenewals(t, ss, func(t *testing.T, ctx context.Context,
			input *store.ExamAttemptReallow, contender func(context.Context) error,
		) error {
			t.Helper()
			var contenderErr error
			_, err := runSQLTransaction(ctx, sqlStore.GetMaster().Begin, "hold Attempt management lock", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
				if guardErr := guardExamAttemptReallowAuthority(ctx, tx, input, true); guardErr != nil {
					return struct{}{}, guardErr
				}
				// A contender queued behind the held lock times out here.
				contenderCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				contenderErr = contender(contenderCtx)
				return struct{}{}, nil
			})
			require.NoError(t, err)
			return contenderErr
		})
	})
}

func TestExamAttemptManualSuspensionBounds(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, func(t *testing.T, ss store.Store) {
		sqlStore, ok := ss.(*SQLStore)
		require.True(t, ok)
		storetest.TestExamAttemptManualSuspensionBounds(t, ss, storetest.ExamAttemptManualSuspensionSQLProbe{
			SetParticipationLeaseExpired: examAttemptSQLProbe(t, sqlStore).SetParticipationLeaseExpired,
			PassSittingScheduledEnd: func(t *testing.T, ctx context.Context, id model.ExamSittingID) {
				t.Helper()
				result, err := sqlStore.GetMaster().Exec(ctx, `UPDATE exam_sittings
					SET scheduled_end_at=GREATEST(scheduled_start_at+INTERVAL '1 microsecond',statement_timestamp()-INTERVAL '1 second')
					WHERE id=?`, id.String())
				require.NoError(t, err)
				affected, err := result.RowsAffected()
				require.NoError(t, err)
				require.Equal(t, int64(1), affected, "pass Sitting scheduled end affected")
			},
		})
	})
}

func TestAdministratorRecoveryStore(t *testing.T) {
	t.Parallel()
	PristineStoreTest(t, func(t *testing.T, persistence store.Store) {
		sqlPersistence := persistence.(*SQLStore)
		storetest.TestAdministratorRecoveryStore(t, persistence, storetest.AdministratorRecoverySQLProbe{
			HoldAuthenticationPathFence: func(t *testing.T, ctx context.Context) (int, func()) {
				t.Helper()
				return holdSystemAdministratorAuthenticationPathFence(t, ctx, sqlPersistence)
			},
			HoldServingNodeLeaseFence: func(t *testing.T, ctx context.Context) (int, func()) {
				t.Helper()
				return holdServingNodeLeaseFence(t, ctx, sqlPersistence)
			},
			WaitForBlockedTransactions: func(t *testing.T, ctx context.Context, blockerPID, want int) {
				t.Helper()
				waitForBlockedSystemAdministratorAuthenticationPathTransactions(t, ctx, sqlPersistence, blockerPID, want)
			},
		})
	})
}

func TestCommandOutcomeStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestCommandOutcomeStore)
}

func TestSecurityPreflightStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	storetest.TestSecurityPreflightStore(t, persistence, storetest.SecurityPreflightProbe{
		Expire: func(id string) {
			_, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_security_preflights SET issued_at=issued_at-interval '3 minutes',expires_at=expires_at-interval '3 minutes' WHERE preflight_id=?`, id)
			require.NoError(t, err)
		},
		HasReport: func(id string) bool {
			var present bool
			require.NoError(t, persistence.GetMaster().Get(ctx, &present, `SELECT report_canonical IS NOT NULL FROM exam_security_preflights WHERE preflight_id=?`, id))
			return present
		},
		Exists: func(id string) bool {
			var present bool
			require.NoError(t, persistence.GetMaster().Get(ctx, &present, `SELECT EXISTS(SELECT 1 FROM exam_security_preflights WHERE preflight_id=?)`, id))
			return present
		},
	})
}

func TestSecureConnectStore(t *testing.T) {
	t.Parallel()
	sqlStore := openTestStore(t)
	resetTestStore(t, sqlStore)
	mustExec := func(query string, args ...any) {
		t.Helper()
		_, err := sqlStore.GetMaster().Exec(context.Background(), query, args...)
		require.NoError(t, err)
	}
	storetest.TestSecureConnectStore(t, sqlStore, storetest.SecureConnectProbe{
		CorruptPrepared: func(id, field string) func() {
			var original []byte
			require.NoError(t, sqlStore.GetMaster().Get(context.Background(), &original, `SELECT prepared_canonical FROM exam_security_preflights WHERE preflight_id=?`, id))
			var prepared securityPreflightPreparedDocument
			require.NoError(t, json.Unmarshal(original, &prepared))
			switch field {
			case "challenge":
				prepared.Challenge.Challenge = "invalid"
			case "policy_content_digest":
				prepared.Resolved.PolicyContentDigest = model.SHA256Fingerprint([]byte("other policy"))
			case "capability_matrix_digest":
				prepared.Resolved.CapabilityMatrixDigest = model.SHA256Fingerprint([]byte("other matrix"))
			case "catalog_bindings":
				prepared.Resolved.CatalogBindings = nil
			default:
				require.FailNow(t, "unknown prepared field")
			}
			raw, err := json.Marshal(prepared)
			require.NoError(t, err)
			mustExec(`UPDATE exam_security_preflights SET prepared_canonical=? WHERE preflight_id=?`, raw, id)
			return func() {
				mustExec(`UPDATE exam_security_preflights SET prepared_canonical=? WHERE preflight_id=?`, original, id)
			}
		},
		CorruptReport: func(id string) func() {
			var original []byte
			require.NoError(t, sqlStore.GetMaster().Get(context.Background(), &original, `SELECT report_canonical FROM exam_security_preflights WHERE preflight_id=?`, id))
			mustExec(`UPDATE exam_security_preflights SET report_canonical=? WHERE preflight_id=?`, []byte(`{}`), id)
			return func() {
				mustExec(`UPDATE exam_security_preflights SET report_canonical=? WHERE preflight_id=?`, original, id)
			}
		},
		AgeReport: func(id string) func() {
			var original time.Time
			require.NoError(t, sqlStore.GetMaster().Get(context.Background(), &original, `SELECT reported_at FROM exam_security_preflights WHERE preflight_id=?`, id))
			mustExec(`UPDATE exam_security_preflights SET reported_at=reported_at-interval '31 seconds' WHERE preflight_id=?`, id)
			return func() {
				mustExec(`UPDATE exam_security_preflights SET reported_at=? WHERE preflight_id=?`, original, id)
			}
		},
		ExpireLease: func(id model.AttemptParticipationID) {
			examAttemptSQLProbe(t, sqlStore).SetParticipationLeaseExpired(t, context.Background(), id)
		},
		RefreshLease: func(id model.AttemptParticipationID) {
			refreshParticipationLease(t, context.Background(), sqlStore, id)
		},
		FillMetadata: func(id model.ExamAttemptID) {
			mustExec(`UPDATE exam_attempt_delivery_budgets SET control_metadata_bytes=2097152 WHERE exam_attempt_id=?`, id.String())
		},
		Totals: func(id model.ExamAttemptID) (int64, int64) {
			var used, owners int64
			require.NoError(t, sqlStore.GetMaster().Get(context.Background(), &used, `SELECT control_metadata_bytes FROM exam_attempt_delivery_budgets WHERE exam_attempt_id=?`, id.String()))
			require.NoError(t, sqlStore.GetMaster().Get(context.Background(), &owners, `SELECT COUNT(*) FROM exam_attempt_security_owners WHERE exam_attempt_id=?`, id.String()))
			return used, owners
		},
		Consumed: func(id string) bool {
			var consumed bool
			require.NoError(t, sqlStore.GetMaster().Get(context.Background(), &consumed, `SELECT consumed_at IS NOT NULL FROM exam_security_preflights WHERE preflight_id=?`, id))
			return consumed
		},
	})
}

func TestNativeDeliveryAppendStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestNativeDeliveryAppendStore(t, s, refillDeliveryRate(s), func(part model.AttemptParticipationID, records, flags int64) {
		var row struct {
			Records        int64  `db:"records"`
			Pending        int64  `db:"pending"`
			Flags          int64  `db:"flags"`
			Bytes          int64  `db:"bytes"`
			Counted        int64  `db:"counted"`
			Metadata       int64  `db:"metadata"`
			Interpretation []byte `db:"interpretation"`
		}
		err := s.GetMaster().Get(context.Background(), &row, `SELECT o.retained_records AS records,b.native_pending_bytes AS pending,(SELECT count(*) FROM integrity_flags WHERE exam_attempt_id=o.exam_attempt_id) AS flags,o.retained_bytes AS bytes,(SELECT sum(counted_bytes) FROM exam_native_delivery_batches WHERE participation_id=o.participation_id) AS counted,b.control_metadata_bytes AS metadata,o.native_interpretation_canonical AS interpretation FROM exam_attempt_security_owners o JOIN exam_attempt_delivery_budgets b USING(exam_attempt_id) WHERE o.participation_id=?`, part.String())
		require.NoError(t, err)
		require.Equal(t, records, row.Records)
		require.Equal(t, int64(0), row.Pending)
		require.Equal(t, flags, row.Flags)
		require.Equal(t, row.Counted, row.Bytes)
		require.Greater(t, row.Metadata, model.NativeOwnerReservationBytes)
		var interpretation model.NativeInterpretation
		require.NoError(t, json.Unmarshal(row.Interpretation, &interpretation), "the interpretation is kept with the owner")
	})
}

func TestNativeSuspensionStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestNativeSuspensionStore(t, s)
}

func TestNativeMaximumRecordStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	storetest.TestNativeMaximumRecordStore(t, persistence)
}

func TestAssistantProfileStore(t *testing.T) {
	t.Parallel()
	PristineStoreTest(t, storetest.TestAssistantProfileStore)
}

// refillDeliveryRate fills an Attempt's browser and native append allowances,
// which otherwise refill on PostgreSQL's clock.
func refillDeliveryRate(sqlStore *SQLStore) storetest.DeliveryRateRefill {
	return func(t *testing.T, attempt model.ExamAttemptID) {
		t.Helper()
		result, err := sqlStore.GetMaster().Exec(t.Context(), `UPDATE exam_attempt_delivery_budgets
			SET browser_rate_tokens = 8000, browser_rate_at = NULL, native_rate_tokens = 8000, native_rate_at = NULL
			WHERE exam_attempt_id = ?`, attempt.String())
		require.NoError(t, err)
		refilled, err := result.RowsAffected()
		require.NoError(t, err)
		require.Equal(t, int64(1), refilled, "the Attempt has a delivery budget to refill")
	}
}
