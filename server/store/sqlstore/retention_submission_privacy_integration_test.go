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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestRetentionSubmissionPrivacy(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	base := retentionSQLProbe(s)
	var retainedRecords, retainedBytes, positions, metadata int64
	var reviewID string
	storetest.TestRetentionSubmissionPrivacy(t, s, storetest.RetentionSubmissionPrivacyProbe{
		AgeCompletion: base.AgeCompletion, ExpireGrace: base.ExpireGrace,

		InspectDelivery: func(t *testing.T, ctx context.Context, id model.SubmissionID, retired bool) {
			var row struct {
				Records   int64 `db:"records"`
				Bytes     int64 `db:"bytes"`
				Positions int64 `db:"positions"`
				Metadata  int64 `db:"metadata"`
				Browser   bool  `db:"browser"`
				Security  bool  `db:"security"`
			}
			require.NoError(t, s.GetMaster().Get(ctx, &row, `SELECT browser_retained_records AS records,browser_retained_bytes AS bytes,browser_allocated_positions AS positions,control_metadata_bytes AS metadata,browser_retired_at IS NOT NULL AS browser,security_retired_at IS NOT NULL AS security FROM exam_attempt_delivery_budgets WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`, id.String()))
			if !retired {
				retainedRecords, retainedBytes, positions, metadata = row.Records, row.Bytes, row.Positions, row.Metadata
				return
			}
			require.Equal(t, retainedRecords, row.Records)
			require.Equal(t, retainedBytes, row.Bytes)
			require.Equal(t, positions, row.Positions)
			require.Equal(t, metadata, row.Metadata)
			require.True(t, row.Browser)
			require.True(t, row.Security)
			for _, query := range []string{
				`SELECT count(*) FROM browser_activity_events WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`,
				`SELECT count(*) FROM browser_activity_sources WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`,
				`SELECT count(*) FROM exam_attempt_security_owners WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?) AND (octet_length(binding_canonical)>2 OR control_body_canonical IS NOT NULL OR summary_canonical IS NOT NULL)`,
			} {
				var count int
				require.NoError(t, s.GetMaster().Get(ctx, &count, query, id.String()))
				require.Equal(t, 0, count, "private delivery payload survived retirement")
			}
			var stubs int
			require.NoError(t, s.GetMaster().Get(ctx, &stubs, `SELECT count(*) FROM browser_delivery_retired_sources WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`, id.String()), "minimal owner stubs")
			require.Equal(t, 2, stubs, "minimal owner stubs")
		},
		Inspect: func(t *testing.T, ctx context.Context, id model.SubmissionID, retired bool) {
			t.Helper()
			var sources, privateOutcomes int
			require.NoError(t, s.GetMaster().Get(ctx, &sources, `SELECT count(*) FROM browser_activity_sources WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`, id.String()))
			require.NoError(t, s.GetMaster().Get(ctx, &privateOutcomes, `SELECT count(*) FROM command_outcomes o JOIN audit_events a ON a.id=o.original_audit_event_id WHERE a.resource_type='submission' AND a.resource_id=? AND o.outcome::text LIKE '%private-retirement-review-note%'`, id.String()))
			var nativeCopies, nativeDeliveryCopies int
			require.NoError(t, s.GetMaster().Get(ctx, &nativeCopies, `SELECT count(*) FROM native_condition_evidence WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`, id.String()))
			require.NoError(t, s.GetMaster().Get(ctx, &nativeDeliveryCopies, `SELECT count(*) FROM exam_native_delivery_records WHERE kind IN ('capability_fact','rule_status') AND participation_id IN (SELECT participation_id FROM exam_attempt_security_owners WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?))`, id.String()))
			// Start's two readiness rule statuses, and Desktop's one rule status.
			expectedCopies, expectedRecords := 2, 1
			if retired {
				expectedCopies, expectedRecords = 0, 0
			}
			require.Equal(t, expectedCopies, nativeCopies, "native condition retirement copies")
			require.Equal(t, expectedRecords, nativeDeliveryCopies, "native condition retirement copies")
			// The seal binds an assistant inventory to every Submission, so the
			// integrity retirement must remove it.
			var assistantInventories int
			require.NoError(t, s.GetMaster().Get(ctx, &assistantInventories, `SELECT count(*) FROM exam_attempt_assistant_inventories WHERE submission_id=?`, id.String()))
			expectedInventories := 1
			if retired {
				expectedInventories = 0
			}
			require.Equal(t, expectedInventories, assistantInventories, "assistant transcript retirement")
			var previewPorts int
			require.NoError(t, s.GetMaster().Get(ctx, &previewPorts, `SELECT count(*) FROM exam_attempt_preview_usage
				WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`, id.String()))
			if retired {
				require.Zero(t, previewPorts, "retirement removes the underlying preview rows")
			} else {
				require.Equal(t, 2, previewPorts)
			}
			if !retired {
				// Seed mutable session metadata to prove the retirement deletes it.
				_, err := s.GetMaster().Exec(ctx, `INSERT INTO exam_attempt_assistant_sessions
					(exam_attempt_id,tag,call_id,conversation_id,connection_id,reserved_milliseconds,state,started_at,ended_at)
					SELECT submission.exam_attempt_id,'assistant:1',?,?,
						(SELECT id FROM exam_attempt_connections WHERE exam_attempt_id=submission.exam_attempt_id ORDER BY opened_at DESC,id DESC LIMIT 1),
						1000,'ended',statement_timestamp(),statement_timestamp()
					FROM exam_submissions submission WHERE submission.id=? ON CONFLICT DO NOTHING`,
					model.NewAssistantCallID().String(), model.NewAssistantConversationID().String(), id.String())
				require.NoError(t, err)
			}
			var assistantSessions int
			require.NoError(t, s.GetMaster().Get(ctx, &assistantSessions, `SELECT count(*) FROM exam_attempt_assistant_sessions
				WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`, id.String()))
			require.Equal(t, expectedInventories, assistantSessions, "assistant session retirement")
			if !retired {
				// Seed an answered help request to prove the retirement deletes it.
				_, err := s.GetMaster().Exec(ctx, `INSERT INTO exam_attempt_help_requests
					(id,exam_attempt_id,participation_id,generation,sequence,state,requested_at,answered_at,answered_by_user_id)
					SELECT ?,p.exam_attempt_id,p.id,p.generation,1,'acknowledged',statement_timestamp(),statement_timestamp(),a.candidate_user_id
					FROM exam_submissions submission
					JOIN exam_attempts a ON a.id=submission.exam_attempt_id
					JOIN exam_attempt_participations p ON p.exam_attempt_id=a.id
					WHERE submission.id=? ORDER BY p.generation LIMIT 1
					ON CONFLICT DO NOTHING`, model.NewHelpRequestID().String(), id.String())
				require.NoError(t, err)
			}
			var helpRequests int
			require.NoError(t, s.GetMaster().Get(ctx, &helpRequests, `SELECT count(*) FROM exam_attempt_help_requests
				WHERE exam_attempt_id=(SELECT exam_attempt_id FROM exam_submissions WHERE id=?)`, id.String()))
			require.Equal(t, expectedInventories, helpRequests, "help request retirement")

			if !retired {
				require.NoError(t, s.GetMaster().Get(ctx, &reviewID, `SELECT id FROM submission_reviews WHERE submission_id = ?`, id.String()))
			}
			assertIntegrityRetirementChildren(t, ctx, s, id, reviewID, retired)
			if !retired {
				require.Equal(t, 2, sources, "fixture lacks source chain or replay copies")
				require.GreaterOrEqual(t, privateOutcomes, 1, "fixture lacks source chain or replay copies")
				return
			}
			require.Equal(t, 2, sources, "independent Browser source chain lost or retired Review copies survived")
			require.Equal(t, 0, privateOutcomes, "independent Browser source chain lost or retired Review copies survived")
			var redacted bool
			require.NoError(t, s.GetMaster().Get(ctx, &redacted, `SELECT integrity_retired_at IS NOT NULL AND integrity_state='retired'
				AND final_focus_loss_sequence IS NULL AND unresolved_integrity_count IS NULL
				AND work_retired_at IS NULL AND manifest_digest IS NOT NULL AND workspace_cursor IS NOT NULL
				AND manifest_entry_count IS NOT NULL AND manifest_total_file_bytes IS NOT NULL FROM exam_submissions WHERE id=?`, id.String()), "physical integrity-header redaction failed")
			require.True(t, redacted, "physical integrity-header redaction failed")
		},
	})
}

func assertIntegrityRetirementChildren(t *testing.T, ctx context.Context, s *SQLStore, id model.SubmissionID, reviewID string, retired bool) {
	t.Helper()
	const attemptID = `(SELECT exam_attempt_id FROM exam_submissions WHERE id = ?)`
	expected := 0
	if !retired {
		expected = 1
		// Use the existing submitted Attempt and finalized Review. These
		// physical fixtures exercise dependents that need not affect the
		// sealed evidence inventory used by the rest of this test.
		for _, fixture := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO exam_attempt_focus_loss_evaluations (exam_attempt_id, participation_id, generation, updated_at)
				SELECT exam_attempt_id, id, generation, clock_timestamp() FROM exam_attempt_participations WHERE exam_attempt_id = ` + attemptID + `
				ORDER BY generation DESC LIMIT 1 ON CONFLICT DO NOTHING`, []any{id.String()}},
			{`INSERT INTO exam_attempt_focus_loss_pending
				(exam_attempt_id, participation_id, generation, sequence, signal_id, evidence_id, duration_milliseconds, missing_before, received_at)
				SELECT exam_attempt_id, participation_id, generation, 1, ?, ?, 1, 0, clock_timestamp()
				FROM exam_attempt_focus_loss_evaluations WHERE exam_attempt_id = ` + attemptID + `
				ORDER BY generation DESC LIMIT 1`, []any{model.NewID(), model.NewID(), id.String()}},
			{`INSERT INTO exam_attempt_assistant_calls (exam_attempt_id, sequence, turn_id, call_id, tool, phase, canonical, created_at)
				VALUES (` + attemptID + `, 1, ?, ?, 'write', 'completed', convert_to('{}', 'UTF8'), clock_timestamp())`,
				[]any{id.String(), model.NewID(), model.NewAssistantCallID().String()}},
			{`INSERT INTO exam_attempt_assistant_proposals
				(exam_attempt_id, call_id, sequence, conversation_id, duration_milliseconds, path, base_content_version, sha256, size_bytes)
				SELECT exam_attempt_id, call_id, sequence, ?, 0, 'answer.txt', '', repeat('a', 64), 1
				FROM exam_attempt_assistant_calls WHERE sequence = 1 AND exam_attempt_id = ` + attemptID,
				[]any{model.NewAssistantConversationID().String(), id.String()}},
			{`INSERT INTO submission_review_release_preparations (submission_review_id, submission_id, expected_review_revision, release_at)
				SELECT id, submission_id, revision, clock_timestamp() FROM submission_reviews WHERE submission_id = ?`, []any{id.String()}},
			{`INSERT INTO submission_review_reopenings (submission_review_id, review_revision, actor_user_id, reason, reopened_at)
				SELECT id, revision, finalized_by_user_id, 'Earlier review reopened', finalized_at FROM submission_reviews WHERE submission_id = ?`, []any{id.String()}},
		} {
			_, err := s.GetMaster().Exec(ctx, fixture.query, fixture.args...)
			require.NoError(t, err)
		}
	}
	for _, query := range []string{
		`SELECT count(*) FROM exam_attempt_focus_loss_pending WHERE exam_attempt_id = ` + attemptID,
		`SELECT count(*) FROM exam_attempt_assistant_proposals WHERE exam_attempt_id = ` + attemptID,
		`SELECT count(*) FROM submission_review_release_preparations WHERE submission_id = ?`,
	} {
		var count int
		require.NoError(t, s.GetMaster().Get(ctx, &count, query, id.String()))
		require.Equal(t, expected, count, "%s", query)
	}
	var reopenings int
	require.NoError(t, s.GetMaster().Get(ctx, &reopenings, `SELECT count(*) FROM submission_review_reopenings WHERE submission_review_id = ?`, reviewID))
	require.Equal(t, expected, reopenings, "review reopenings")
}

func TestRetentionNativeOperationalIndependence(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	base := retentionSQLProbe(s)
	storetest.TestRetentionNativeOperationalIndependence(t, s, storetest.RetentionSubmissionPrivacyProbe{
		AgeCompletion: base.AgeCompletion, ExpireGrace: base.ExpireGrace,
		Inspect: func(t *testing.T, ctx context.Context, id model.SubmissionID, retired bool) {},
		InspectOperational: func(t *testing.T, ctx context.Context, id model.SubmissionID) {
			var row struct {
				Copies            int  `db:"copies"`
				Raw               int  `db:"raw"`
				Retired           bool `db:"retired"`
				IntegrityRetained bool `db:"integrity_retained"`
			}
			require.NoError(t, s.GetMaster().Get(ctx, &row, `SELECT
			(SELECT count(*) FROM native_condition_evidence WHERE exam_attempt_id=sub.exam_attempt_id) AS copies,
			(SELECT count(*) FROM exam_native_delivery_records r JOIN exam_attempt_security_owners o ON o.participation_id=r.participation_id WHERE o.exam_attempt_id=sub.exam_attempt_id) AS raw,
			b.security_retired_at IS NOT NULL AS retired, sub.integrity_retired_at IS NULL AS integrity_retained
			FROM exam_submissions sub JOIN exam_attempt_delivery_budgets b ON b.exam_attempt_id=sub.exam_attempt_id WHERE sub.id=?`, id.String()))
			require.Equal(t, 2, row.Copies)
			require.Equal(t, 0, row.Raw)
			require.True(t, row.Retired)
			require.True(t, row.IntegrityRetained)
		},
	})
}

func TestRetentionBrowserEvidenceIndependence(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	base := retentionSQLProbe(s)
	storetest.TestRetentionBrowserEvidenceIndependence(t, s, storetest.RetentionSubmissionPrivacyProbe{
		AgeCompletion: base.AgeCompletion, ExpireGrace: base.ExpireGrace,
		Inspect: func(*testing.T, context.Context, model.SubmissionID, bool) {},
		InspectBrowser: func(t *testing.T, ctx context.Context, id model.SubmissionID) {
			var row struct {
				Copies  int  `db:"copies"`
				History int  `db:"history"`
				Sources int  `db:"sources"`
				Retired bool `db:"retired"`
			}
			require.NoError(t, s.GetMaster().Get(ctx, &row, `SELECT (SELECT count(*) FROM integrity_evidence WHERE exam_attempt_id=sub.exam_attempt_id AND browser_detail_canonical IS NOT NULL) AS copies,(SELECT count(*) FROM browser_activity_events WHERE exam_attempt_id=sub.exam_attempt_id) AS history,(SELECT count(*) FROM browser_activity_sources WHERE exam_attempt_id=sub.exam_attempt_id) AS sources,b.browser_retired_at IS NOT NULL AS retired FROM exam_submissions sub JOIN exam_attempt_delivery_budgets b ON b.exam_attempt_id=sub.exam_attempt_id WHERE sub.id=?`, id.String()))
			require.Equal(t, 1, row.Copies)
			require.Equal(t, 0, row.History)
			require.Equal(t, 0, row.Sources)
			require.True(t, row.Retired)
		},
	})
}
