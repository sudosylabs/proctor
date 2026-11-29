// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ListInvalidationTargets finds the boards and activity views that need a
// post-commit refresh. Each scope keeps its own cursor and authority predicate.
func (s SQLExamSittingStore) ListInvalidationTargets(
	ctx context.Context,
	scope store.InvalidationScope,
) ([]store.ExamSittingInvalidationTarget, error) {
	switch scope := scope.(type) {
	case store.ClassBoardInvalidationScope:
		if !scope.ClassID.IsValid() || scope.Limit < 1 || scope.Limit > 201 {
			return nil, store.NewErrInvalidInput("exam_sitting", "class_invalidation_targets", nil)
		}
		return s.listBoardInvalidationTargets(ctx, `class_id = ?`, scope.ClassID.String(), scope.AfterSittingID, scope.Limit, "")
	case store.ExamBoardInvalidationScope:
		if !scope.ExamID.IsValid() || scope.Limit < 1 || scope.Limit > 201 {
			return nil, store.NewErrInvalidInput("exam_sitting", "exam_invalidation_targets", nil)
		}
		return s.listBoardInvalidationTargets(ctx, `exam_id = ?`, scope.ExamID.String(), scope.AfterSittingID, scope.Limit, scope.ExamID)
	case store.SittingCandidateInvalidationScope:
		return s.listCandidateInvalidationTargets(ctx, scope)
	case store.SessionRevocationInvalidationScope:
		return s.listRevocationInvalidationTargets(ctx, scope.UserID, scope.SessionIDs)
	default:
		return nil, store.NewErrInvalidInput("exam_sitting", "invalidation_scope", nil)
	}
}

func (s SQLExamSittingStore) listBoardInvalidationTargets(
	ctx context.Context,
	predicate, id string,
	after model.ExamSittingID,
	limit int,
	expectedExamID model.ExamID,
) ([]store.ExamSittingInvalidationTarget, error) {
	query := `SELECT exam_id, id FROM exam_sittings WHERE ` + predicate
	args := []any{id}
	if after.IsValid() {
		query += ` AND ` + (keysetOrder{first: "id"}).predicate()
		args = append(args, after.String())
	}
	query += ` ORDER BY id LIMIT ?`
	args = append(args, limit)

	type boardRow struct {
		ExamID    string `db:"exam_id"`
		SittingID string `db:"id"`
	}
	rows, err := list[boardRow](ctx, s.GetMaster(), "exam_sitting", id, query, args...)
	if err != nil {
		if expectedExamID.IsZero() {
			return nil, fmt.Errorf("list Class Exam Sitting invalidation targets: %w", err)
		}
		return nil, fmt.Errorf("list Exam Sitting invalidation targets: %w", err)
	}

	targets := make([]store.ExamSittingInvalidationTarget, 0, len(rows))
	for _, row := range rows {
		examID, parseErr := model.ParseExamID(row.ExamID)
		if parseErr != nil || !expectedExamID.IsZero() && examID != expectedExamID {
			return nil, invalidPersistedState("exam_sitting", "exam_id", parseErr)
		}
		sittingID, parseErr := model.ParseExamSittingID(row.SittingID)
		if parseErr != nil {
			return nil, invalidPersistedState("exam_sitting", "id", parseErr)
		}
		targets = append(targets, store.ExamSittingInvalidationTarget{ExamID: examID, SittingID: sittingID})
	}

	return targets, nil
}

func (s SQLExamSittingStore) listCandidateInvalidationTargets(
	ctx context.Context,
	scope store.SittingCandidateInvalidationScope,
) ([]store.ExamSittingInvalidationTarget, error) {
	if !scope.SittingID.IsValid() || scope.Limit < 1 || scope.Limit > 201 {
		return nil, store.NewErrInvalidInput("exam_sitting", "candidate_invalidation_targets", nil)
	}

	query := `
		WITH candidates AS (
			SELECT member.user_id
			FROM exam_sittings sitting
			JOIN class_members member ON member.class_id = sitting.class_id
			WHERE sitting.id = ?
			UNION
			SELECT attempt.candidate_user_id
			FROM exam_attempts attempt
			WHERE attempt.exam_sitting_id = ?
		)
		SELECT user_id
		FROM candidates`
	args := []any{scope.SittingID.String(), scope.SittingID.String()}
	if scope.AfterUserID.IsValid() {
		query += ` WHERE ` + (keysetOrder{first: "user_id"}).predicate()
		args = append(args, scope.AfterUserID.String())
	}
	query += ` ORDER BY user_id LIMIT ?`
	args = append(args, scope.Limit)

	rows, err := list[string](ctx, s.GetMaster(), "exam_sitting", scope.SittingID.String(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("list candidate Exam activity invalidation targets: %w", err)
	}

	targets := make([]store.ExamSittingInvalidationTarget, 0, len(rows))
	for _, row := range rows {
		userID, parseErr := model.ParseUserID(row)
		if parseErr != nil {
			return nil, invalidPersistedState("exam_sitting", "candidate_user_id", parseErr)
		}
		targets = append(targets, store.ExamSittingInvalidationTarget{CandidateUserID: userID})
	}

	return targets, nil
}

// A revoked Session can have an active suspension left by a manager's kick
// even when this revocation caused no new participation-ended event.
func (s SQLExamSittingStore) listRevocationInvalidationTargets(
	ctx context.Context,
	candidateID model.UserID,
	sessionIDs []model.SessionID,
) ([]store.ExamSittingInvalidationTarget, error) {
	if !candidateID.IsValid() || len(sessionIDs) == 0 || len(sessionIDs) > 1000 {
		return nil, store.NewErrInvalidInput("exam_attempt", "session_revocation_invalidation_targets", nil)
	}

	encoded := make([]string, len(sessionIDs))
	for index, sessionID := range sessionIDs {
		if !sessionID.IsValid() {
			return nil, store.NewErrInvalidInput("exam_attempt", "session_revocation_invalidation_targets", nil)
		}

		encoded[index] = sessionID.String()
	}

	rows, err := list[struct {
		ExamID          string `db:"exam_id"`
		SittingID       string `db:"exam_sitting_id"`
		CandidateUserID string `db:"candidate_user_id"`
	}](ctx, s.GetMaster(), "exam_invalidation", "", `
		SELECT DISTINCT a.exam_id, a.exam_sitting_id, a.candidate_user_id
		FROM exam_attempt_participations p
		JOIN exam_attempts a ON a.id = p.exam_attempt_id
		JOIN exam_attempt_suspensions sus ON sus.exam_attempt_id = a.id
			AND sus.participation_id = p.id
			AND sus.state = 'active'
		WHERE a.candidate_user_id = ?
			AND a.state = 'suspended'
			AND p.session_id = ANY(?)
			AND p.end_reason IN ('policy_suspended', 'kicked')
		ORDER BY a.exam_id, a.exam_sitting_id`, candidateID.String(), pq.Array(encoded))
	if err != nil {
		return nil, fmt.Errorf("list Session revocation Attempt invalidation targets: %w", err)
	}

	targets := make([]store.ExamSittingInvalidationTarget, 0, len(rows))
	for _, row := range rows {
		examID, err := model.ParseExamID(row.ExamID)
		if err != nil {
			return nil, invalidPersistedState("exam_attempt", "exam_id", err)
		}

		sittingID, err := model.ParseExamSittingID(row.SittingID)
		if err != nil {
			return nil, invalidPersistedState("exam_attempt", "exam_sitting_id", err)
		}

		rowCandidateID, err := model.ParseUserID(row.CandidateUserID)
		if err != nil || rowCandidateID != candidateID {
			return nil, invalidPersistedState("exam_attempt", "candidate_user_id", err)
		}

		targets = append(targets, store.ExamSittingInvalidationTarget{
			ExamID:          examID,
			SittingID:       sittingID,
			CandidateUserID: rowCandidateID,
		})
	}

	return targets, nil
}
