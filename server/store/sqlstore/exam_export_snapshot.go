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
	"slices"

	"github.com/lib/pq"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// This is a deliberate persistence projection, not a dump of tables. Each
// collection names its columns deliberately so a future credential/internal
// column can never silently enter the portable records format.
type examExportRecords struct {
	ExportID    model.ExamExportID        `json:"export_id"`
	CapturedAt  string                    `json:"captured_at"`
	ExamID      model.ExamID              `json:"exam_id"`
	SittingID   model.ExamSittingID       `json:"exam_sitting_id"`
	Categories  []model.RetentionCategory `json:"categories"`
	Submissions []map[string]any          `json:"submissions"`
}

// Each collection is read for the full selection in one statement. The
// grouping key belongs to the query only and never enters portable JSON.
type exportCollection struct {
	name      string
	byAttempt bool
	query     string
}

type exportSelection struct {
	submissions, attempts []string
	rows, bytes           int
}

func selectExportSources(selected []store.ExamSubmissionAuthorization) *exportSelection {
	sources := &exportSelection{}
	for _, a := range selected {
		sources.submissions = append(sources.submissions, a.SubmissionID.String())
		sources.attempts = append(sources.attempts, a.AttemptID.String())
	}
	return sources
}

type exportReader interface {
	sqlxExecutor
	readExportRows(context.Context, string, func(string, []byte) error, ...any) error
}

// Read each JSON projection into its own byte slice. Stop retaining rows as
// soon as the global budget is spent, even for one large evidence collection.
func (w *sqlxTxWrapper) readExportRows(ctx context.Context, query string, consume func(string, []byte) error, args ...any) error {
	queryCtx, cancel := w.queryContext(ctx)
	defer cancel()
	rows, err := w.tx.QueryContext(queryCtx, w.rebind(query), args...)
	if err != nil {
		return translateIntegrityError(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var owner string
		var body []byte
		if err = rows.Scan(&owner, &body); err != nil {
			return translateIntegrityError(err)
		}
		if err = consume(owner, body); err != nil {
			return err
		}
	}
	return translateIntegrityError(rows.Err())
}

func (s *exportSelection) collect(ctx context.Context, tx exportReader, q exportCollection) (map[string][]json.RawMessage, error) {
	ids := s.submissions
	if q.byAttempt {
		ids = s.attempts
	}
	groups := make(map[string][]json.RawMessage, len(ids))
	for _, id := range ids {
		groups[id] = []json.RawMessage{}
	}
	consume := func(owner string, body []byte) error {
		if s.rows >= model.ExamExportMaximumRecords || len(body) > model.ExamExportMaximumSnapshotBytes-s.bytes {
			return store.NewErrConflict("exam_export", "limit", nil)
		}
		s.rows++
		s.bytes += len(body)
		groups[owner] = append(groups[owner], body)
		return nil
	}
	query := `SELECT owner_id, to_jsonb(r) - 'owner_id' AS body FROM (` + q.query + ` LIMIT ?) r`
	if err := tx.readExportRows(ctx, query, consume, pq.Array(ids), lookaheadLimit(model.ExamExportMaximumRecords-s.rows)); err != nil {
		return nil, translateError("exam_export", "", err)
	}
	return groups, nil
}

func (s *exportSelection) checkAvailable(ctx context.Context, tx exportReader, e *model.ExamExport) error {
	var retired bool
	work := slices.Contains(e.Categories, model.RetentionCategoryWork)
	integrity := slices.Contains(e.Categories, model.RetentionCategoryIntegrity)
	browser := slices.Contains(e.Categories, model.RetentionCategoryBrowserActivity)
	err := tx.Get(ctx, &retired, `SELECT EXISTS(
        SELECT 1 FROM exam_submissions sub
        LEFT JOIN exam_attempt_delivery_budgets b ON b.exam_attempt_id = sub.exam_attempt_id
        WHERE sub.id = ANY(?) AND ((? AND sub.work_retired_at IS NOT NULL)
            OR (? AND sub.integrity_retired_at IS NOT NULL)
            OR (? AND b.browser_retired_at IS NOT NULL)))`, pq.Array(s.submissions), work, integrity, browser)
	if err != nil {
		return err
	}
	if retired {
		return store.NewErrConflict("exam_export", "source_retired", nil)
	}
	if !integrity {
		return nil
	}

	// Seal creates even the empty inventory. Late input takes this same
	// row for update before appending. Hold a shared lock across both reads
	// in the creation transaction, including empty and overflow inventories.
	var locked []string
	if err := tx.Select(ctx, &locked, `SELECT submission_id FROM exam_attempt_evidence_inventories
        WHERE submission_id = ANY(?) ORDER BY submission_id FOR SHARE`, pq.Array(s.submissions)); err != nil {
		return err
	}
	if len(locked) != len(s.submissions) {
		return store.NewErrConflict("exam_export", "source_changed", nil)
	}
	return nil
}

func captureExamExportSnapshot(ctx context.Context, tx exportReader, e *model.ExamExport, selected []store.ExamSubmissionAuthorization) ([]byte, error) {
	sources := selectExportSources(selected)
	if err := sources.checkAvailable(ctx, tx, e); err != nil {
		return nil, err
	}
	headers, err := sources.collect(ctx, tx, exportCollection{"submission", false, `SELECT id AS owner_id, id AS submission_id, exam_attempt_id,
        exam_revision_id, provenance, submitted_at FROM exam_submissions WHERE id = ANY(?)`})
	if err != nil {
		return nil, err
	}
	document := examExportRecords{
		ExportID: e.ID, CapturedAt: e.CreatedAt.Format("2006-01-02T15:04:05.999999999Z07:00"),
		ExamID: e.Scope.ExamID, SittingID: e.Scope.SittingID, Categories: slices.Clone(e.Categories),
		Submissions: make([]map[string]any, len(selected)),
	}
	for i, a := range selected {
		h := headers[a.SubmissionID.String()]
		if len(h) != 1 {
			return nil, store.NewErrNotFound("exam_export", "submission")
		}
		document.Submissions[i] = map[string]any{"submission": h[0], "candidate_user_id": a.CandidateUserID}
	}
	for _, category := range e.Categories {
		switch category {
		case model.RetentionCategoryWork:
			err = sources.captureWork(ctx, tx, e, document.Submissions)
		case model.RetentionCategoryIntegrity:
			err = sources.captureCollections(ctx, tx, document.Submissions, "integrity", integrityExportCollections)
		case model.RetentionCategoryBrowserActivity:
			err = sources.captureCollections(ctx, tx, document.Submissions, "browser_activity", browserExportCollections)
		default:
			return nil, store.NewErrInvalidInput("exam_export", "category", nil)
		}
		if err != nil {
			return nil, err
		}
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, err
	}
	if len(encoded) > model.ExamExportMaximumSnapshotBytes {
		return nil, store.NewErrConflict("exam_export", "limit", nil)
	}

	// PostgreSQL's canonical JSON representation includes additional spaces.
	// Check that exact durable representation before the named insert.
	var persistedBytes int
	if err = tx.Get(ctx, &persistedBytes, `SELECT octet_length(?::jsonb::text)`, string(encoded)); err != nil {
		return nil, err
	}
	if persistedBytes > model.ExamExportMaximumSnapshotBytes {
		return nil, store.NewErrConflict("exam_export", "limit", nil)
	}

	return encoded, nil
}

func (s *exportSelection) captureCollections(
	ctx context.Context, tx exportReader, records []map[string]any,
	category string, queries []exportCollection,
) error {
	groups := make([]map[string][]json.RawMessage, len(records))
	for i := range records {
		groups[i] = make(map[string][]json.RawMessage, len(queries))
		records[i][category] = groups[i]
	}
	for _, q := range queries {
		values, err := s.collect(ctx, tx, q)
		if err != nil {
			return err
		}
		for i, id := range s.submissions {
			if q.byAttempt {
				id = s.attempts[i]
			}
			groups[i][q.name] = values[id]
		}
	}
	return nil
}

func (s *exportSelection) captureWork(ctx context.Context, tx exportReader, e *model.ExamExport, records []map[string]any) error {
	work, err := s.collect(ctx, tx, exportCollection{"manifest", false, `SELECT id AS owner_id, manifest_schema_version, workspace_cursor,
        manifest_digest, manifest_entry_count, manifest_total_file_bytes FROM exam_submissions WHERE id = ANY(?)`})
	if err != nil {
		return err
	}
	entries, err := loadExamExportEntries(ctx, tx, s.submissions)
	if err != nil {
		return err
	}
	for i, id := range s.submissions {
		if len(work[id]) != 1 {
			return store.NewErrNotFound("exam_export", "manifest")
		}
		records[i]["work"], err = portableExportWork(e, id, work[id][0], entries[id])
		if err != nil {
			return err
		}
	}
	return nil
}

func portableExportWork(e *model.ExamExport, id string, manifest json.RawMessage, entries []model.ExamSubmissionManifestEntry) (map[string]any, error) {
	portable := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		item := map[string]any{"entry_id": entry.EntryID, "kind": entry.Kind, "path": entry.Path}
		if entry.Kind == model.StarterWorkspaceEntryFile {
			e.FileCount++
			e.SourceBytes += entry.SizeBytes
			if e.SourceBytes > model.ExamExportMaximumSourceBytes {
				return nil, store.NewErrConflict("exam_export", "limit", nil)
			}

			item["content_version"] = entry.ContentVersion
			item["media_type"] = entry.MediaType
			item["size_bytes"] = entry.SizeBytes
			item["sha256"] = entry.SHA256
			item["archive_path"] = "files/" + id + "/" + entry.EntryID.String()
		}

		portable = append(portable, item)
	}

	return map[string]any{"manifest": manifest, "entries": portable}, nil
}

var integrityExportCollections = []exportCollection{
	{"submission", false, `SELECT id AS owner_id, final_focus_loss_sequence, integrity_state,
				unresolved_integrity_count
			FROM exam_submissions
			WHERE id = ANY(?)`},
	{"flags", true, `SELECT exam_attempt_id AS owner_id, id, generation, policy_kind, state, created_at
			FROM integrity_flags
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, id`},
	{"native_conditions", true, `SELECT exam_attempt_id AS owner_id, id, convert_from(canonical, 'UTF8')::jsonb AS condition
			FROM native_condition_evidence
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, id`},
	{"evidence", true, `SELECT exam_attempt_id AS owner_id, id, integrity_flag_id, participation_id, generation, policy_kind,
				focus_loss_signal_id, sequence, duration_milliseconds, source, missing_before,
				observed_at, recorded_at,
                CASE WHEN browser_detail_canonical IS NOT NULL THEN
                    jsonb_build_object(
                        'source_session_id', convert_from(browser_detail_canonical, 'UTF8')::jsonb -> 'source_session_id',
                        'rule_id', convert_from(browser_detail_canonical, 'UTF8')::jsonb -> 'rule_id',
                        'policy_revision_id', convert_from(browser_detail_canonical, 'UTF8')::jsonb -> 'policy_revision_id'
                    )
                END AS browser, detail
			FROM integrity_evidence
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, id`},
	// Attempt evidence raises no flag. Its records and the inventory
	// the seal fixed travel together, so a reader can check the counts
	// and see refused appends. The model's per-attempt bounds (4,096
	// records, 8 MiB) keep one submission within the export's limits.
	{"attempt_evidence", true, `SELECT exam_attempt_id AS owner_id, convert_from(canonical, 'UTF8')::jsonb AS record
			FROM exam_attempt_evidence
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, id`},
	{"attempt_evidence_inventory", false, `SELECT submission_id AS owner_id, records, bytes, gaps, overflow, digest
			FROM exam_attempt_evidence_inventories
			WHERE submission_id = ANY(?)`},
	{"assistant_transcript", true, `SELECT exam_attempt_id AS owner_id, convert_from(canonical,'UTF8')::jsonb AS record FROM (
 SELECT exam_attempt_id,sequence,canonical FROM exam_attempt_assistant_turns
 UNION ALL SELECT exam_attempt_id,sequence,canonical FROM exam_attempt_assistant_calls
 ) history WHERE exam_attempt_id= ANY(?) ORDER BY owner_id, sequence`},
	{"assistant_inventory", false, `SELECT submission_id AS owner_id, records,bytes,gaps,digest FROM exam_attempt_assistant_inventories WHERE submission_id= ANY(?)`},

	{"discrepancies", false, `SELECT submission_id AS owner_id, id, generation, kind, focus_loss_signal_id, sequence,
				duration_milliseconds, source, missing_before, correction_revision_id,
				browser_activity_source_session_id, final_sequence, gap_reason, unresolved_count,
				received_at
			FROM integrity_discrepancies
			WHERE submission_id = ANY(?)
			ORDER BY owner_id, id`},
	{"review_finalizations", true, `SELECT exam_attempt_id AS owner_id, finalization_revision,
				convert_from(snapshot_canonical, 'UTF8')::jsonb AS snapshot
			FROM submission_review_finalizations
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, submission_review_id, finalization_revision`},
	{"reviews", false, `SELECT submission_id AS owner_id, id, state, release_state, revision, created_by_user_id, manager_notes,
				student_remarks_markdown, flag_count, evidence_count, discrepancy_count,
				evidence_inventory_digest, created_at, updated_at, finalized_at,
				finalized_by_user_id, released_at, released_by_user_id
			FROM submission_reviews
			WHERE submission_id = ANY(?)
			ORDER BY owner_id, id`},
	{"decisions", true, `SELECT exam_attempt_id AS owner_id, id, submission_review_id, integrity_flag_id, outcome, revision,
				actor_user_id, private_rationale, decided_at, inventory_stale
			FROM integrity_review_decisions
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, id`},
	{"review_inventory_flags", true, `SELECT exam_attempt_id AS owner_id, submission_review_id, finalization_revision,
				integrity_flag_id, decision_id, decision_revision
			FROM submission_review_inventory_flags
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, submission_review_id, integrity_flag_id`},
	{"review_inventory_evidence", true, `SELECT exam_attempt_id AS owner_id, submission_review_id, finalization_revision,
				integrity_flag_id, integrity_evidence_id
			FROM submission_review_inventory_evidence
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, submission_review_id, integrity_evidence_id`},
	{"review_inventory_discrepancies", false, `SELECT submission_id AS owner_id, submission_review_id, finalization_revision,
				integrity_discrepancy_id
			FROM submission_review_inventory_discrepancies
			WHERE submission_id = ANY(?)
			ORDER BY owner_id, submission_review_id, integrity_discrepancy_id`},
	{"review_waivers", false, `SELECT submission_id AS owner_id, revision, review_revision, discrepancy_count, actor_user_id,
				recorded_at, reason_code, private_reason, inventory_invalidated,
				delivery_inventory_revision
			FROM submission_review_waivers
			WHERE submission_id = ANY(?)`},
	{"suspensions", true, `SELECT exam_attempt_id AS owner_id, id, integrity_flag_id, generation, state, source, candidate_reason,
				started_at, ended_at, reallowed_by_user_id, private_reason, suspended_by_user_id,
				suspension_private_reason
			FROM exam_attempt_suspensions
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, id`},
	{"help_requests", true, `SELECT exam_attempt_id AS owner_id, id, generation, sequence, state, requested_at, answered_at,
				answered_by_user_id
			FROM exam_attempt_help_requests
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, sequence`},
	{"manager_end_actions", false, `SELECT submission_id AS owner_id, actor_user_id, private_reason, ended_at
			FROM exam_attempt_manager_end_actions
			WHERE submission_id = ANY(?)`},
	{"browser_groups", true, `SELECT exam_attempt_id AS owner_id, integrity_flag_id, participation_id, policy_revision_id, rule_id,
				retained_details, overflow_count, overflow_first_received_at,
				overflow_last_received_at
			FROM browser_integrity_groups
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, integrity_flag_id`},
	{"browser_evidence_overflow", true, `SELECT exam_attempt_id AS owner_id, validated_event_count, first_received_at,
				last_received_at, reason
			FROM browser_integrity_overflow
			WHERE exam_attempt_id = ANY(?)`},
	{"focus_loss_accounting", true, `SELECT exam_attempt_id AS owner_id, generation, accepted_sequence, unresolved_missing_count,
				retained_evidence_count, overflow_count, overflow_first_received_at,
				overflow_last_received_at, overflow_maximum_duration_milliseconds
			FROM exam_attempt_focus_loss_evaluations
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, generation`},
}

var browserExportCollections = []exportCollection{
	{"events", true, `SELECT exam_attempt_id AS owner_id, source_session_id, sequence, participation_id, generation,
				policy_revision_id, kind, client_occurred_at, location_scheme, location_host,
				location_port, location_path, matched_rule_id, block_reason, redirect_from_sequence,
				received_at
			FROM browser_activity_events
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, source_session_id, sequence`},
	{"sources", true, `SELECT exam_attempt_id AS owner_id, id, participation_id, generation, policy_revision_id, policy_digest,
				start_ordinal, start_transition, predecessor_id, reset_reason, state,
				highest_contiguous, highest_seen, allocated_through_sequence,
				terminal_missing_through_sequence, settled_through_sequence, started_at, ended_at,
				convert_from(closure_canonical, 'UTF8')::jsonb AS closure,
				convert_from(summary_canonical, 'UTF8')::jsonb AS summary
			FROM browser_activity_sources
			WHERE exam_attempt_id = ANY(?)
			ORDER BY owner_id, participation_id, start_ordinal`},
	{"declarations", true, `SELECT src.exam_attempt_id AS owner_id, d.source_session_id, d.declaration_id, d.kind,
                convert_from(d.canonical, 'UTF8')::jsonb AS declaration
            FROM browser_delivery_declarations d
            JOIN browser_activity_sources src ON src.id = d.source_session_id
            WHERE src.exam_attempt_id = ANY(?)
            ORDER BY owner_id, source_session_id, declaration_id`},
	{"settlement", true, `SELECT exam_attempt_id AS owner_id, browser_state AS state,
				browser_inventory_revision AS inventory_revision,
				browser_source_count AS source_count, browser_pending_count AS pending_source_count,
				browser_incomplete_count AS incomplete_source_count
			FROM exam_attempt_delivery_budgets
			WHERE exam_attempt_id = ANY(?)`},
}

func loadExamExportEntries(ctx context.Context, tx sqlxExecutor, ids []string) (map[string][]model.ExamSubmissionManifestEntry, error) {
	const limit = model.ExamExportMaximumEntries
	rows, err := list[struct {
		SubmissionID string `db:"submission_id"`
		examSubmissionManifestPersistenceRow
	}](ctx, tx, "exam_export", "", `SELECT submission_id, entry_id, kind, path, workspace_object_id,
        content_version, media_type, size_bytes, sha256, storage_origin, starter_object_id,
        attempt_object_id, author_kind, author_ref
        FROM exam_submission_manifest_entries
        WHERE submission_id = ANY(?)
        ORDER BY submission_id, entry_id LIMIT ?`, pq.Array(ids), lookaheadLimit(limit))
	if err != nil {
		return nil, err
	}
	if len(rows) > limit {
		return nil, store.NewErrConflict("exam_export", "limit", nil)
	}
	result := make(map[string][]model.ExamSubmissionManifestEntry, len(ids))
	for _, row := range rows {
		entry, err := row.model()
		if err != nil {
			return nil, err
		}
		result[row.SubmissionID] = append(result[row.SubmissionID], entry)
	}
	return result, nil
}
