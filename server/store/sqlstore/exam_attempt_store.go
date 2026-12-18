// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLExamAttemptParticipationStore implements store.ExamAttemptParticipationStore on PostgreSQL.
type SQLExamAttemptParticipationStore struct{ *SQLStore }

// SQLExamAttemptSupervisionStore implements store.ExamAttemptSupervisionStore on PostgreSQL.
type SQLExamAttemptSupervisionStore struct{ *SQLStore }

// SQLExamAttemptScreenClipStore implements store.ExamAttemptScreenClipStore on PostgreSQL.
type SQLExamAttemptScreenClipStore struct{ *SQLStore }

// SQLExamAttemptViewStore implements store.ExamAttemptViewStore on PostgreSQL.
type SQLExamAttemptViewStore struct{ *SQLStore }

type examAttemptManagerRow struct {
	AttemptID                 string         `db:"attempt_id"`
	ExamID                    string         `db:"exam_id"`
	SittingID                 string         `db:"exam_sitting_id"`
	CandidateID               string         `db:"candidate_user_id"`
	AdmissionRevisionID       string         `db:"admission_revision_id"`
	AttemptState              string         `db:"attempt_state"`
	AttemptCreatedAt          time.Time      `db:"attempt_created_at"`
	AttemptUpdatedAt          time.Time      `db:"attempt_updated_at"`
	SubmittedAt               sql.NullTime   `db:"submitted_at"`
	AttemptRevision           int64          `db:"attempt_revision"`
	WorkspaceID               string         `db:"workspace_id"`
	WorkspaceCursor           int64          `db:"workspace_cursor"`
	WorkspaceCreatedAt        time.Time      `db:"workspace_created_at"`
	WorkspaceUpdatedAt        time.Time      `db:"workspace_updated_at"`
	ParticipationID           sql.NullString `db:"participation_id"`
	ParticipationState        sql.NullString `db:"participation_state"`
	Generation                sql.NullInt64  `db:"generation"`
	RenewalSequence           sql.NullInt64  `db:"renewal_sequence"`
	StartedAt                 sql.NullTime   `db:"started_at"`
	ParticipationUpdatedAt    sql.NullTime   `db:"participation_updated_at"`
	LeaseExpiresAt            sql.NullTime   `db:"lease_expires_at"`
	EndedAt                   sql.NullTime   `db:"ended_at"`
	EndReason                 sql.NullString `db:"end_reason"`
	ConnectionID              sql.NullString `db:"connection_id"`
	ConnectionState           sql.NullString `db:"connection_state"`
	OpenedAt                  sql.NullTime   `db:"opened_at"`
	ClosedAt                  sql.NullTime   `db:"closed_at"`
	CloseReason               sql.NullString `db:"close_reason"`
	SuspensionID              sql.NullString `db:"suspension_id"`
	SuspensionParticipationID sql.NullString `db:"suspension_participation_id"`
	SuspensionFlagID          sql.NullString `db:"suspension_flag_id"`
	SuspensionGeneration      sql.NullInt64  `db:"suspension_generation"`
	SuspensionState           sql.NullString `db:"suspension_state"`
	SuspensionSource          sql.NullString `db:"suspension_source"`
	SuspensionReason          sql.NullString `db:"suspension_reason"`
	SuspensionStartedAt       sql.NullTime   `db:"suspension_started_at"`
	SuspensionEndedAt         sql.NullTime   `db:"suspension_ended_at"`
	SuspensionReallowedBy     sql.NullString `db:"suspension_reallowed_by"`
	SuspensionSuspendedBy     sql.NullString `db:"suspension_suspended_by"`
}

const examAttemptManagerSelect = `SELECT a.id AS attempt_id, ` + attemptIdentityColumns + `,
		a.admission_revision_id, a.state AS attempt_state,
		a.created_at AS attempt_created_at, a.updated_at AS attempt_updated_at, a.submitted_at,
		a.revision AS attempt_revision, w.id AS workspace_id, w.cursor AS workspace_cursor,
		w.created_at AS workspace_created_at, w.updated_at AS workspace_updated_at,
		p.id AS participation_id, p.state AS participation_state, p.generation, p.renewal_sequence,
		p.started_at, p.updated_at AS participation_updated_at, p.lease_expires_at, p.ended_at,
		p.end_reason, c.id AS connection_id, c.state AS connection_state, c.opened_at, c.closed_at,
		c.close_reason, su.id AS suspension_id, su.participation_id AS suspension_participation_id,
		su.integrity_flag_id AS suspension_flag_id, su.generation AS suspension_generation,
		su.state AS suspension_state, su.source AS suspension_source,
		su.candidate_reason AS suspension_reason, su.started_at AS suspension_started_at,
		su.ended_at AS suspension_ended_at, su.reallowed_by_user_id AS suspension_reallowed_by,
		su.suspended_by_user_id AS suspension_suspended_by
	FROM exam_attempts a
	JOIN exam_attempt_workspaces w ON w.exam_attempt_id = a.id
	LEFT JOIN LATERAL (
		SELECT id, state, generation, renewal_sequence, started_at, updated_at, lease_expires_at,
			ended_at, end_reason
		FROM exam_attempt_participations
		WHERE exam_attempt_id = a.id
		ORDER BY generation DESC
		LIMIT 1
	) p ON true
	LEFT JOIN LATERAL (
		SELECT id, state, opened_at, closed_at, close_reason
		FROM exam_attempt_connections
		WHERE exam_attempt_id = a.id
			AND state = 'open'
		ORDER BY opened_at DESC, id DESC
		LIMIT 1
	) c ON true
	LEFT JOIN LATERAL (
		SELECT id, participation_id, integrity_flag_id, generation, state, source, candidate_reason,
			started_at, ended_at, reallowed_by_user_id, suspended_by_user_id
		FROM exam_attempt_suspensions
		WHERE exam_attempt_id = a.id
			AND state = 'active'
		LIMIT 1
	) su ON true`

// Get returns the exam manager's snapshot of the attempt within examID, or a
// not-found error.
func (s *SQLExamAttemptViewStore) Get(
	ctx context.Context,
	examID model.ExamID,
	attemptID model.ExamAttemptID,
) (*store.ExamAttemptManagerSnapshot, error) {
	if !examID.IsValid() || !attemptID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_attempt", "identity", nil)
	}

	row, err := getOne[examAttemptManagerRow](ctx, s.GetMaster(), "exam_attempt", attemptID.String(),
		examAttemptManagerSelect+` WHERE a.exam_id = ? AND a.id = ?`, examID.String(), attemptID.String())
	if err != nil {
		return nil, err
	}
	snapshot, err := row.snapshot()
	if err != nil {
		return nil, err
	}
	help, err := examAttemptHelpSummaries(ctx, s.GetMaster(), []string{row.AttemptID})
	if err != nil {
		return nil, err
	}
	snapshot.Help = help[row.AttemptID]
	return snapshot, nil
}

// List returns one page of the sitting's Attempts for an exam manager, newest
// first, excluding ExcludeCandidateUserID and optionally filtered by state.
// Limit is 1..201 and the Before cursor fields must be set together.
func (s *SQLExamAttemptViewStore) List(
	ctx context.Context,
	options store.ExamAttemptManagerListOptions,
) ([]store.ExamAttemptManagerSnapshot, error) {
	if !options.ExamID.IsValid() ||
		!options.SittingID.IsValid() ||
		options.Limit < 1 ||
		options.Limit > 201 ||
		!options.ExcludeCandidateUserID.IsValid() ||
		(options.BeforeCreatedAt.IsZero() != options.BeforeAttemptID.IsZero()) {
		return nil, store.NewErrInvalidInput("exam_attempt", "manager_list", nil)
	}

	query := examAttemptManagerSelect + ` WHERE a.exam_id = ? AND a.exam_sitting_id = ?`
	args := []any{options.ExamID.String(), options.SittingID.String()}
	query += ` AND a.candidate_user_id <> ?`
	args = append(args, options.ExcludeCandidateUserID.String())
	if len(options.States) != 0 {
		states := make([]string, len(options.States))
		for i, state := range options.States {
			states[i] = string(state)
		}

		query += ` AND a.state = ANY(?)`
		args = append(args, pq.Array(states))
	}

	var cursor *keysetCursor
	if !options.BeforeCreatedAt.IsZero() {
		cursor = &keysetCursor{model.TimeUTC(options.BeforeCreatedAt), options.BeforeAttemptID.String()}
	}
	order := keysetOrder{first: "a.created_at", second: "a.id", descending: true}
	query, args = order.appendPage(query, args, cursor, options.Limit)
	rows, err := list[examAttemptManagerRow](ctx, s.GetMaster(), "exam_attempt", options.ExamID.String(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("list Exam Attempts: %w", err)
	}

	attemptIDs := make([]string, len(rows))
	for i, row := range rows {
		attemptIDs[i] = row.AttemptID
	}
	help, err := examAttemptHelpSummaries(ctx, s.GetMaster(), attemptIDs)
	if err != nil {
		return nil, err
	}
	result := make([]store.ExamAttemptManagerSnapshot, 0, len(rows))
	for _, row := range rows {
		snapshot, err := row.snapshot()
		if err != nil {
			return nil, err
		}
		snapshot.Help = help[row.AttemptID]
		result = append(result, *snapshot)
	}

	return result, nil
}

func (row examAttemptManagerRow) snapshot() (*store.ExamAttemptManagerSnapshot, error) {
	attemptID, err := model.ParseExamAttemptID(row.AttemptID)
	if err != nil {
		return nil, invalidPersistedState("exam_attempt", "id", err)
	}

	examID, err := model.ParseExamID(row.ExamID)
	if err != nil {
		return nil, invalidPersistedState("exam_attempt", "exam_id", err)
	}

	sittingID, err := model.ParseExamSittingID(row.SittingID)
	if err != nil {
		return nil, invalidPersistedState("exam_attempt", "exam_sitting_id", err)
	}

	candidateID, err := model.ParseUserID(row.CandidateID)
	if err != nil {
		return nil, invalidPersistedState("exam_attempt", "candidate_user_id", err)
	}

	revisionID, err := model.ParseExamRevisionID(row.AdmissionRevisionID)
	if err != nil {
		return nil, invalidPersistedState("exam_attempt", "admission_revision_id", err)
	}

	attempt := &model.ExamAttempt{
		ID:                  attemptID,
		ExamID:              examID,
		SittingID:           sittingID,
		CandidateUserID:     candidateID,
		AdmissionRevisionID: revisionID,
		State:               model.ExamAttemptState(row.AttemptState),
		CreatedAt:           model.TimeUTC(row.AttemptCreatedAt),
		UpdatedAt:           model.TimeUTC(row.AttemptUpdatedAt),
		SubmittedAt:         OptionalTimeFromNullTime(row.SubmittedAt),
		Revision:            row.AttemptRevision,
	}
	if err = attempt.Validate(); err != nil {
		return nil, invalidPersistedState("exam_attempt", "value", err)
	}

	workspaceID, err := model.ParseExamAttemptWorkspaceID(row.WorkspaceID)
	if err != nil {
		return nil, invalidPersistedState("exam_attempt_workspace", "id", err)
	}

	workspace := &model.ExamAttemptWorkspace{
		ID:        workspaceID,
		AttemptID: attemptID,
		Cursor:    row.WorkspaceCursor,
		CreatedAt: model.TimeUTC(row.WorkspaceCreatedAt),
		UpdatedAt: model.TimeUTC(row.WorkspaceUpdatedAt),
	}
	if err = workspace.Validate(); err != nil {
		return nil, invalidPersistedState("exam_attempt_workspace", "value", err)
	}

	result := &store.ExamAttemptManagerSnapshot{Attempt: attempt, Workspace: workspace}
	if row.ParticipationID.Valid {
		id, e := model.ParseAttemptParticipationID(row.ParticipationID.String)
		if e != nil {
			return nil, invalidPersistedState("attempt_participation", "id", e)
		}

		result.LatestParticipation = &store.ExamAttemptParticipationView{
			ID:              id,
			AttemptID:       attemptID,
			State:           model.AttemptParticipationState(row.ParticipationState.String),
			Generation:      row.Generation.Int64,
			RenewalSequence: row.RenewalSequence.Int64,
			StartedAt:       model.TimeUTC(row.StartedAt.Time),
			UpdatedAt:       model.TimeUTC(row.ParticipationUpdatedAt.Time),
			LeaseExpiresAt:  model.TimeUTC(row.LeaseExpiresAt.Time),
			EndedAt:         OptionalTimeFromNullTime(row.EndedAt),
			EndReason:       model.AttemptParticipationEndReason(row.EndReason.String),
		}
	}

	if row.ConnectionID.Valid {
		id, e := model.ParseAttemptConnectionID(row.ConnectionID.String)
		if e != nil {
			return nil, invalidPersistedState("attempt_connection", "id", e)
		}

		result.CurrentConnection = &store.ExamAttemptManagerConnection{
			ID:          id,
			State:       model.AttemptConnectionState(row.ConnectionState.String),
			OpenedAt:    model.TimeUTC(row.OpenedAt.Time),
			ClosedAt:    OptionalTimeFromNullTime(row.ClosedAt),
			CloseReason: model.AttemptConnectionCloseReason(row.CloseReason.String),
		}
	}

	if row.SuspensionID.Valid {
		id, e := model.ParseAttemptSuspensionID(row.SuspensionID.String)
		if e != nil {
			return nil, invalidPersistedState("attempt_suspension", "id", e)
		}

		participationID, e := model.ParseAttemptParticipationID(row.SuspensionParticipationID.String)
		if e != nil {
			return nil, invalidPersistedState("attempt_suspension", "participation_id", e)
		}

		source := model.AttemptSuspensionSource(row.SuspensionSource.String)
		reason := model.AttemptSuspensionCandidateReason(row.SuspensionReason.String)
		flagID, suspendedBy, e := suspensionProvenance(source, reason, row.SuspensionFlagID.String, row.SuspensionSuspendedBy.String)
		if e != nil {
			return nil, e
		}

		var actorID model.UserID
		if row.SuspensionReallowedBy.Valid {
			actorID, e = model.ParseUserID(row.SuspensionReallowedBy.String)
			if e != nil {
				return nil, invalidPersistedState("attempt_suspension", "reallowed_by_user_id", e)
			}
		}

		if !participationID.IsValid() ||
			row.SuspensionGeneration.Int64 < 1 ||
			row.SuspensionStartedAt.Time.IsZero() ||
			model.AttemptSuspensionState(row.SuspensionState.String) != model.AttemptSuspensionActive ||
			row.SuspensionEndedAt.Valid ||
			!actorID.IsZero() {
			return nil, invalidPersistedState("attempt_suspension", "value", errors.New("invalid active Attempt Suspension projection"))
		}

		result.ActiveSuspension = &store.ExamAttemptSuspensionView{
			ID:                id,
			AttemptID:         attemptID,
			ParticipationID:   participationID,
			FlagID:            flagID,
			Generation:        row.SuspensionGeneration.Int64,
			State:             model.AttemptSuspensionActive,
			Source:            source,
			CandidateReason:   reason,
			StartedAt:         model.TimeUTC(row.SuspensionStartedAt.Time),
			SuspendedByUserID: suspendedBy,
		}
	}

	return result, nil
}

// GetCandidatePresentation returns the sealed exam content, policies, capacity
// limits, and frozen attempt configuration the candidate sees for the live
// attempt named by access.
func (s *SQLExamAttemptViewStore) GetCandidatePresentation(
	ctx context.Context,
	access store.CandidateAttemptProof,
) (*store.CandidateExamPresentation, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "get candidate Exam presentation", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.CandidateExamPresentation, error) {
		guard, err := lockCandidateGuard(ctx, tx, access)
		if err != nil {
			return nil, err
		}

		type presentationHeader struct {
			examCapacityPolicyRow
			Title                string `db:"title"`
			Instructions         string `db:"instructions_markdown"`
			Policy               []byte `db:"policy_canonical"`
			BrowserPolicy        []byte `db:"browser_policy_canonical"`
			BrowserPolicyDigest  string `db:"browser_policy_digest"`
			PolicyRevisionNumber int64  `db:"policy_revision_number"`
			BrowserUnavailable   bool   `db:"browser_unavailable"`
			Configuration        []byte `db:"attempt_configuration_canonical"`
			ConfigurationDigest  string `db:"attempt_configuration_digest"`
			SittingState         string `db:"sitting_state"`
		}
		header, err := getOne[presentationHeader](ctx, tx, "exam_revision", guard.RevisionID,
			`SELECT r.title, r.instructions_markdown, r.policy_canonical,
				r.browser_policy_canonical, r.browser_policy_digest,
				r.number AS policy_revision_number, admitted.exam_resource_max_count,
				admitted.exam_resource_max_bytes, admitted.exam_workspace_max_entries,
				admitted.exam_workspace_max_file_bytes, admitted.exam_workspace_max_total_bytes,
				EXISTS(
					SELECT 1
					FROM exam_attempt_security_owners bo
					JOIN exam_attempt_participations bp ON bp.id = bo.participation_id
					WHERE bo.exam_attempt_id = a.id
						AND bp.state = 'active'
						AND bo.browser_source_unavailable
				) AS browser_unavailable,
				a.attempt_configuration_canonical, a.attempt_configuration_digest,
				s.state AS sitting_state
			`+attemptSittingFrom+`
			JOIN exam_revisions r ON r.id = s.exam_revision_id
			JOIN exam_revisions admitted ON admitted.id = a.admission_revision_id
				AND admitted.sealed = true
			WHERE a.id = ?
				AND r.id = ?
				AND r.sealed = true
			FOR SHARE OF r, s, a`, guard.AttemptID, guard.RevisionID)
		if err != nil {
			return nil, err
		}

		databaseNow, err := databaseWallTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		capacity, err := header.examCapacityPolicyRow.policy()
		if err != nil {
			return nil, err
		}

		configuration, err := model.DecodeAttemptConfiguration(header.Configuration, header.ConfigurationDigest)
		if err != nil {
			return nil, invalidPersistedState("exam_attempt", "attempt_configuration", err)
		}

		attemptID, parseErr := model.ParseExamAttemptID(guard.AttemptID)
		if parseErr != nil {
			return nil, invalidPersistedState("exam_attempt", "id", parseErr)
		}

		currentRevisionID, parseErr := model.ParseExamRevisionID(guard.RevisionID)
		if parseErr != nil {
			return nil, invalidPersistedState("exam_sitting", "exam_revision_id", parseErr)
		}

		liveCorrections, pendingCapabilities, err := listCandidateLiveCorrections(ctx, tx, attemptID, currentRevisionID)
		if err != nil {
			return nil, err
		}

		retention, err := getRetentionPolicy(ctx, tx, "FOR SHARE OF p")
		if err != nil {
			return nil, err
		}

		help, err := examAttemptHelpSummaries(ctx, tx, []string{guard.AttemptID})
		if err != nil {
			return nil, err
		}
		capabilities, browserPolicy, err := candidateRuntimeCapabilities(
			configuration,
			help[guard.AttemptID],
			guard.AdmissionRevisionID,
			guard.RevisionID,
			header.SittingState,
			databaseNow,
			header.Policy,
			header.BrowserPolicy,
			header.BrowserPolicyDigest,
			pendingCapabilities,
			header.PolicyRevisionNumber,
			retention,
			header.BrowserUnavailable,
		)
		if err != nil {
			return nil, err
		}

		type resourceRow struct {
			ResourceID  string `db:"resource_id"`
			DisplayName string `db:"display_name"`
			Description string `db:"description"`
			MediaType   string `db:"media_type"`
			SHA256      string `db:"sha256"`
			Position    int    `db:"position"`
			SizeBytes   int64  `db:"size_bytes"`
		}
		rows, err := list[resourceRow](ctx, tx, "exam_revision_resource", guard.RevisionID,
			`SELECT resource_id, display_name,
				description_markdown AS description, position, media_type, size_bytes, sha256
			FROM exam_revision_resources
			WHERE exam_revision_id = ?
			ORDER BY position`, guard.RevisionID)
		if err != nil {
			return nil, fmt.Errorf("list candidate Exam Resources: %w", err)
		}

		sittingID, parseErr := model.ParseExamSittingID(guard.SittingID)
		if parseErr != nil {
			return nil, invalidPersistedState("exam_attempt", "exam_sitting_id", parseErr)
		}

		classID, parseErr := model.ParseClassID(guard.ClassID)
		if parseErr != nil {
			return nil, invalidPersistedState("exam_sitting", "class_id", parseErr)
		}

		result := &store.CandidateExamPresentation{
			AttemptID:            attemptID,
			SittingID:            sittingID,
			ClassID:              classID,
			Title:                header.Title,
			InstructionsMarkdown: header.Instructions,
			Capacity:             capacity,
			RuntimeCapabilities:  capabilities,
			BrowserPolicy:        browserPolicy,
			LiveCorrections:      liveCorrections,
			Resources:            make([]store.CandidateExamResource, 0, len(rows)),
		}
		for _, row := range rows {
			resourceID, parseErr := model.ParseExamResourceID(row.ResourceID)
			if parseErr != nil {
				return nil, invalidPersistedState("exam_revision_resource", "resource_id", parseErr)
			}

			result.Resources = append(result.Resources, store.CandidateExamResource{
				ResourceID:          resourceID,
				DisplayName:         row.DisplayName,
				DescriptionMarkdown: row.Description,
				Position:            row.Position,
				MediaType:           model.ExamResourceMediaType(row.MediaType),
				SizeBytes:           row.SizeBytes,
				SHA256:              row.SHA256,
			})
		}

		return result, nil
	})
}

func (s *SQLExamAttemptViewStore) listCandidateWorkspace(
	ctx context.Context,
	options store.CandidateWorkspaceListOptions,
) (*store.CandidateAttemptWorkspacePage, error) {
	firstPage := options.ExpectedCursor == -1 && options.AfterEntryID.IsZero()
	continuation := options.ExpectedCursor >= 0 && options.AfterEntryID.IsValid()
	if options.Limit < 1 || options.Limit > model.AttemptWorkspaceJournalReadMaximum || (!firstPage && !continuation) {
		return nil, store.NewErrInvalidInput("attempt_workspace", "list_options", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "list candidate Attempt Workspace", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.CandidateAttemptWorkspacePage, error) {
		if err := lockAttemptWorkspaceReadGuard(ctx, tx, options.Access); err != nil {
			return nil, err
		}
		return listCandidateWorkspaceSnapshot(ctx, tx, options, continuation)
	})
}

func listCandidateWorkspaceSnapshot(
	ctx context.Context,
	tx *sqlxTxWrapper,
	options store.CandidateWorkspaceListOptions,
	continuation bool,
) (*store.CandidateAttemptWorkspacePage, error) {
	var workspace struct {
		ID     string `db:"id"`
		Cursor int64  `db:"cursor"`
	}
	if err := tx.Get(
		ctx,
		&workspace,
		`SELECT id, cursor
		FROM exam_attempt_workspaces
		WHERE exam_attempt_id = ?
		FOR SHARE`,
		options.Access.WorkspaceAttemptID().String(),
	); err != nil {
		return nil, translateError("attempt_workspace", options.Access.WorkspaceAttemptID().String(), err)
	}

	workspaceID, err := model.ParseExamAttemptWorkspaceID(workspace.ID)
	if err != nil {
		return nil, invalidPersistedState("attempt_workspace", "id", err)
	}
	if continuation && options.ExpectedCursor != workspace.Cursor {
		return &store.CandidateAttemptWorkspacePage{WorkspaceID: workspaceID, Cursor: workspace.Cursor, RefreshRequired: true}, nil
	}

	var afterPath string
	if continuation {
		if err = tx.Get(
			ctx,
			&afterPath,
			`SELECT path
			FROM exam_attempt_workspace_entries
			WHERE workspace_id = ?
				AND id = ?`,
			workspace.ID,
			options.AfterEntryID.String(),
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return &store.CandidateAttemptWorkspacePage{WorkspaceID: workspaceID, Cursor: workspace.Cursor, RefreshRequired: true}, nil
			}
			return nil, fmt.Errorf("resolve Attempt Workspace manifest boundary: %w", err)
		}
	}

	attemptID := options.Access.WorkspaceAttemptID().String()
	var cursor *keysetCursor
	if continuation {
		cursor = &keysetCursor{afterPath, options.AfterEntryID.String()}
	}
	order := keysetOrder{first: "e.path", second: "e.id"}
	query, args := order.appendPage(candidateWorkspaceEntrySelect, []any{attemptID}, cursor, lookaheadLimit(options.Limit))
	rows, err := list[candidateWorkspaceEntryRow](ctx, tx, "attempt_workspace", attemptID, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list candidate Attempt Workspace: %w", err)
	}
	rows, hasMore := trimLookahead(rows, options.Limit)

	result := make([]store.CandidateAttemptWorkspaceItem, 0, len(rows))
	for _, row := range rows {
		item, err := row.item()
		if err != nil {
			return nil, err
		}
		result = append(result, *item)
	}

	return &store.CandidateAttemptWorkspacePage{WorkspaceID: workspaceID, Cursor: workspace.Cursor, Items: result, HasMore: hasMore}, nil
}

// ResolveCandidateAccess verifies the candidate's live attempt access under
// the same locked checks as the presentation read and returns what it
// resolves to.
func (s *SQLExamAttemptParticipationStore) ResolveCandidateAccess(
	ctx context.Context,
	access store.CandidateAttemptProof,
) (*store.CandidateAttemptAccessTarget, error) {
	return runSQLTransaction(ctx, s.GetMaster().Begin, "resolve candidate Exam Attempt access", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.CandidateAttemptAccessTarget, error) {
		guard, err := lockCandidateGuard(ctx, tx, access)
		if err != nil {
			return nil, err
		}
		examID, err := model.ParseExamID(guard.ExamID)
		if err != nil {
			return nil, invalidPersistedState("exam_attempt", "exam_id", err)
		}
		sittingID, err := model.ParseExamSittingID(guard.SittingID)
		if err != nil {
			return nil, invalidPersistedState("exam_attempt", "exam_sitting_id", err)
		}
		classID, err := model.ParseClassID(guard.ClassID)
		if err != nil {
			return nil, invalidPersistedState("exam_sitting", "class_id", err)
		}
		participationID, err := model.ParseAttemptParticipationID(guard.ParticipationID)
		if err != nil || guard.Generation < 1 {
			return nil, invalidPersistedState("exam_attempt_participation", "id", err)
		}
		return &store.CandidateAttemptAccessTarget{
			ExamID:          examID,
			AttemptID:       access.AttemptID,
			SittingID:       sittingID,
			ClassID:         classID,
			CandidateUserID: access.CandidateUserID,
			ParticipationID: participationID,
			Generation:      guard.Generation,
		}, nil
	})
}

// ResolveCandidateResource returns the metadata and stored file rendition of an
// exam resource in the candidate's admitted exam revision, or a not-found
// error.
func (s *SQLExamAttemptViewStore) ResolveCandidateResource(
	ctx context.Context,
	access store.CandidateAttemptProof,
	resourceID model.ExamResourceID,
) (*store.CandidateResourceContent, error) {
	guard, err := readCandidateGuard(ctx, s.GetMaster(), access)
	if err != nil {
		return nil, err
	}
	if !resourceID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_resource", "id", nil)
	}

	row, err := getOne[struct {
		ResourceID     string `db:"resource_id"`
		DisplayName    string `db:"display_name"`
		Description    string `db:"description"`
		MediaType      string `db:"media_type"`
		SHA256         string `db:"sha256"`
		FileRevisionID string `db:"file_revision_id"`
		RenditionID    string `db:"rendition_id"`
		Position       int    `db:"position"`
		SizeBytes      int64  `db:"size_bytes"`
	}](ctx, s.GetMaster(), "exam_resource", resourceID.String(), `SELECT resource_id, display_name,
			description_markdown AS description, position, media_type, size_bytes, sha256,
			file_revision_id, rendition_id
		FROM exam_revision_resources
		WHERE exam_revision_id = ?
			AND resource_id = ?`, guard.RevisionID, resourceID.String())
	if err != nil {
		return nil, err
	}

	fileRevisionID, err := model.ParseFileRevisionID(row.FileRevisionID)
	if err != nil {
		return nil, invalidPersistedState("exam_resource", "file_revision_id", err)
	}

	renditionID, err := model.ParseFileRenditionID(row.RenditionID)
	if err != nil {
		return nil, invalidPersistedState("exam_resource", "rendition_id", err)
	}

	return &store.CandidateResourceContent{
		Resource: store.CandidateExamResource{
			ResourceID:          resourceID,
			DisplayName:         row.DisplayName,
			DescriptionMarkdown: row.Description,
			Position:            row.Position,
			MediaType:           model.ExamResourceMediaType(row.MediaType),
			SizeBytes:           row.SizeBytes,
			SHA256:              row.SHA256,
		},
		FileRevisionID: fileRevisionID,
		RenditionID:    renditionID,
	}, nil
}

func resolveCandidateWorkspaceFile(
	ctx context.Context,
	executor sqlxExecutor,
	attemptID model.ExamAttemptID,
	entryID model.AttemptWorkspaceEntryID,
) (*store.CandidateWorkspaceContent, error) {
	var row struct {
		EntryID   string         `db:"entry_id"`
		Kind      string         `db:"kind"`
		Path      string         `db:"path"`
		ObjectID  string         `db:"object_id"`
		Origin    string         `db:"origin"`
		Version   string         `db:"version"`
		MediaType string         `db:"media_type"`
		SHA256    string         `db:"sha256"`
		StarterID sql.NullString `db:"starter_id"`
		SizeBytes int64          `db:"size_bytes"`
	}
	err := executor.Get(ctx, &row, `SELECT e.id AS entry_id, e.kind, e.path, o.id AS object_id,
			o.storage_origin AS origin, o.starter_object_id AS starter_id,
			o.content_version AS version, o.media_type, o.size_bytes, o.sha256
		FROM exam_attempt_workspaces w
		JOIN exam_attempt_workspace_entries e ON e.workspace_id = w.id
		JOIN exam_attempt_workspace_objects o ON o.id = e.current_object_id
			AND o.workspace_id = e.workspace_id
		WHERE w.exam_attempt_id = ?
			AND e.id = ?
			AND e.kind = 'file'`, attemptID.String(), entryID.String())
	if err != nil {
		return nil, translateError("attempt_workspace_entry", entryID.String(), err)
	}

	objectID, err := model.ParseAttemptWorkspaceObjectID(row.ObjectID)
	if err != nil {
		return nil, invalidPersistedState("attempt_workspace_object", "id", err)
	}

	version, err := model.ParseWorkspaceContentVersion(row.Version)
	if err != nil {
		return nil, invalidPersistedState("attempt_workspace_object", "content_version", err)
	}

	var starterID model.StarterWorkspaceObjectID
	if row.StarterID.Valid {
		starterID, err = model.ParseStarterWorkspaceObjectID(row.StarterID.String)
		if err != nil {
			return nil, invalidPersistedState("attempt_workspace_object", "starter_object_id", err)
		}
	}

	return &store.CandidateWorkspaceContent{
		Entry: store.CandidateAttemptWorkspaceItem{
			EntryID:        entryID,
			Kind:           model.StarterWorkspaceEntryKind(row.Kind),
			Path:           row.Path,
			ContentVersion: version,
			MediaType:      row.MediaType,
			SizeBytes:      row.SizeBytes,
			SHA256:         row.SHA256,
		},
		StorageOrigin:   model.AttemptWorkspaceObjectStorage(row.Origin),
		StarterObjectID: starterID,
		AttemptObjectID: objectID,
		ContentVersion:  version,
	}, nil
}

var _ store.ExamAttemptParticipationStore = (*SQLExamAttemptParticipationStore)(nil)
var _ store.ExamAttemptSupervisionStore = (*SQLExamAttemptSupervisionStore)(nil)
var _ store.ExamAttemptScreenClipStore = (*SQLExamAttemptScreenClipStore)(nil)
var _ store.ExamAttemptViewStore = (*SQLExamAttemptViewStore)(nil)

func boundedParticipationLease(now, end time.Time) time.Time {
	deadline := now.Add(model.AttemptParticipationInitialLease)
	if end.Before(deadline) {
		deadline = end
	}
	return deadline
}

// suspensionProvenance validates the source-specific links of one persisted
// suspension episode without loading any private reason: a policy episode
// links exactly one integrity flag, and a manual episode links its suspending
// exam manager instead.
func suspensionProvenance(
	source model.AttemptSuspensionSource,
	reason model.AttemptSuspensionCandidateReason,
	flag, suspendedBy string,
) (model.IntegrityFlagID, model.UserID, error) {
	switch {
	case source == model.AttemptSuspensionSourcePolicy && reason.IsPolicy() && suspendedBy == "":
		flagID, err := model.ParseIntegrityFlagID(flag)
		if err != nil {
			return "", "", invalidPersistedState("attempt_suspension", "integrity_flag_id", err)
		}

		return flagID, "", nil
	case source == model.AttemptSuspensionSourceManual && reason == model.AttemptSuspensionCandidateReasonManagerSuspended && flag == "":
		actorID, err := model.ParseUserID(suspendedBy)
		if err != nil {
			return "", "", invalidPersistedState("attempt_suspension", "suspended_by_user_id", err)
		}

		return "", actorID, nil
	default:
		return "", "", invalidPersistedState("attempt_suspension", "source", errors.New("inconsistent Attempt Suspension provenance"))
	}
}

// persistSuspendedAttempt writes an attempt the model has just suspended, only
// over the active row at priorRevision it was read from. Every suspension
// (manager, focus loss, session fence, policy) writes through here.
func persistSuspendedAttempt(ctx context.Context, tx *sqlxTxWrapper, attempt *model.ExamAttempt, priorRevision int64) error {
	result, err := tx.Exec(ctx, `UPDATE exam_attempts
		SET state = ?, updated_at = GREATEST(updated_at, ?), revision = ?
		WHERE id = ? AND state = 'active' AND revision = ?`,
		attempt.State, attempt.UpdatedAt, attempt.Revision, attempt.ID.String(), priorRevision)
	if err != nil {
		return fmt.Errorf("suspend Exam Attempt: %w", err)
	}
	if affected, rowsErr := result.RowsAffected(); rowsErr != nil || affected != 1 {
		return store.NewErrConflict("exam_attempt", "exam_attempt_revision", rowsErr)
	}
	return nil
}
