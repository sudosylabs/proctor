//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestExamExportStore(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	peer := openTestStore(t)
	for _, test := range []struct {
		name     string
		decorate func(*testing.T, *SQLStore) store.Store
	}{
		{"SQL", func(_ *testing.T, s *SQLStore) store.Store { return s }},
		{"LocalCache", newLocalCacheConformanceStore}, {"Retry", newRetryConformanceStore}, {"Timer", newTimerConformanceStore},
	} {
		t.Run(test.name, func(t *testing.T) {
			resetTestStore(t, persistence)
			storetest.TestExamExportStore(t, test.decorate(t, persistence), storetest.ExamExportSQLProbe{Peer: peer.ExamExport(),
				SetPolicy: func(t *testing.T, ctx context.Context, days int) {
					t.Helper()
					_, err := persistence.GetMaster().Exec(ctx, `UPDATE retention_policies SET export_retention_days=?`, days)
					require.NoError(t, err)
				},
				SourceProtectionCount: func(t *testing.T, ctx context.Context, id model.ExamExportID) int {
					t.Helper()
					var count int
					require.NoError(t, persistence.GetMaster().Get(ctx, &count, `SELECT count(*) FROM retention_source_protections WHERE export_id=?`, id.String()))
					return count
				},
				Expire: func(t *testing.T, ctx context.Context, id model.ExamExportID) {
					t.Helper()
					_, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_exports SET created_at=created_at-interval '2 days',expires_at=expires_at-interval '2 days',source_expires_at=source_expires_at-interval '2 days',ready_at=ready_at-interval '2 days' WHERE id=?`, id.String())
					require.NoError(t, err)
				},
				ArtifactCount: func(t *testing.T, ctx context.Context, id model.ExamExportID) int {
					t.Helper()
					var count int
					require.NoError(t, persistence.GetMaster().Get(ctx, &count, `SELECT count(*) FROM exam_export_artifacts WHERE export_id=?`, id.String()))
					return count
				},
			})
		})
	}
}

func TestExamExportRetention(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	peer := openTestStore(t)
	for _, test := range []struct {
		name     string
		decorate func(*testing.T, *SQLStore) store.Store
	}{
		{"SQL", func(_ *testing.T, s *SQLStore) store.Store { return s }},
		{"LocalCache", newLocalCacheConformanceStore}, {"Retry", newRetryConformanceStore}, {"Timer", newTimerConformanceStore},
	} {
		t.Run(test.name, func(t *testing.T) {
			resetTestStore(t, persistence)
			storetest.TestExamExportRetention(t, test.decorate(t, persistence), retentionSQLProbe(persistence), storetest.ExamExportRetentionSQLProbe{
				Peer: peer.Retention(),
				SeedExpiryGrace: func(t *testing.T, ctx context.Context, scope model.RetentionHoldScope) string {
					t.Helper()
					var id string
					require.NoError(t, persistence.GetMaster().Get(ctx, &id, `SELECT id FROM audit_events WHERE resource_type='submission' AND resource_id=? AND status='success' ORDER BY id LIMIT 1`, scope.SubmissionID.String()))
					_, err := persistence.GetMaster().Exec(ctx, `INSERT INTO retention_expiry_schedules(record_kind,record_id,policy_revision,control_revision,scheduled_at,expires_after) VALUES ('audit',?,1,1,clock_timestamp()-interval '2 days',clock_timestamp()-interval '1 day')`, id)
					require.NoError(t, err)
					return id
				},
				HasExpiryGrace: func(t *testing.T, ctx context.Context, id string) bool {
					t.Helper()
					var found bool
					require.NoError(t, persistence.GetMaster().Get(ctx, &found, `SELECT EXISTS(SELECT 1 FROM retention_expiry_schedules WHERE record_kind='audit' AND record_id=?)`, id))
					return found
				},
			})
		})
	}
}

// Project synthetic rows through PostgreSQL, including a real nested browser
// location. Count round trips separately from latency on a shared runner.
func TestExportSnapshotBatches(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	tx, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	selected := make([]store.ExamSubmissionAuthorization, model.ExamExportMaximumSubmissions)
	for i := range selected {
		selected[i] = store.ExamSubmissionAuthorization{SubmissionID: model.NewSubmissionID(), AttemptID: model.NewExamAttemptID(), CandidateUserID: model.NewUserID()}
	}
	all := selectExportSources(selected)
	_, err = tx.Exec(ctx, `CREATE TEMP TABLE exam_submissions ON COMMIT DROP AS
        SELECT id, exam_attempt_id, null::timestamptz AS work_retired_at, null::timestamptz AS integrity_retired_at,
            'revision' AS exam_revision_id, 'voluntary' AS provenance, now() AS submitted_at,
            1 AS manifest_schema_version, 0 AS workspace_cursor, 'digest' AS manifest_digest,
            0 AS manifest_entry_count, 0 AS manifest_total_file_bytes, 0 AS final_focus_loss_sequence,
            'clear' AS integrity_state, 0 AS unresolved_integrity_count
        FROM unnest(?::text[], ?::text[]) AS selected(id,exam_attempt_id)`, pq.Array(all.submissions), pq.Array(all.attempts))
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `CREATE TEMP TABLE exam_attempt_evidence_inventories ON COMMIT DROP AS
        SELECT id AS submission_id, 0 AS records, 0 AS bytes, 0 AS gaps, 0 AS overflow, 'empty' AS digest FROM exam_submissions`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `CREATE TEMP TABLE integrity_evidence ON COMMIT DROP AS SELECT * FROM public.integrity_evidence WHERE false`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO integrity_evidence (id,exam_attempt_id,browser_detail_canonical)
        SELECT id,exam_attempt_id,convert_to('{"rule_id":"rule","event":{"location":{"host":"private.invalid","path":"/sensitive"}}}','UTF8') FROM exam_submissions`)
	require.NoError(t, err)
	t.Run("stop at aggregate byte limit", func(t *testing.T) {
		sources := selectExportSources(selected)
		sources.bytes = model.ExamExportMaximumSnapshotBytes - 1
		data, readErr := sources.collect(ctx, tx, exportCollection{"ids", false, `SELECT id AS owner_id, id FROM exam_submissions WHERE id=ANY(?)`})
		require.True(t, store.IsConflict(readErr), "budget error: %v", readErr)
		require.Nil(t, data)
		require.Zero(t, sources.rows)
	})
	var first int
	for _, n := range []int{1, 10, 100, 200} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			probe := &exportQueryProbe{exportReader: tx}
			data, err := captureExamExportSnapshot(ctx, probe, &model.ExamExport{ID: model.NewExamExportID(), Categories: []model.RetentionCategory{
				model.RetentionCategoryWork, model.RetentionCategoryIntegrity}}, selected[:n])
			require.NoError(t, err)
			require.NotContains(t, string(data), "private.invalid")
			require.NotContains(t, string(data), "/sensitive")
			require.Contains(t, string(data), `"rule_id":"rule"`)
			var doc struct {
				Submissions []struct {
					Submission struct {
						ID string `json:"submission_id"`
					} `json:"submission"`
					Integrity struct {
						Evidence []struct {
							ID string `json:"id"`
						} `json:"evidence"`
					} `json:"integrity"`
				} `json:"submissions"`
			}
			require.NoError(t, json.Unmarshal(data, &doc))
			require.Len(t, doc.Submissions, n)
			for i, record := range doc.Submissions {
				require.Equal(t, all.submissions[i], record.Submission.ID)
				require.Len(t, record.Integrity.Evidence, 1)
				require.Equal(t, record.Submission.ID, record.Integrity.Evidence[0].ID)
			}
			if first == 0 {
				first = probe.statements
			}
			require.Equal(t, first, probe.statements)
			require.LessOrEqual(t, probe.statements, 30)
			t.Logf("%d submissions in %d snapshot statements", n, probe.statements)
		})
	}
}
