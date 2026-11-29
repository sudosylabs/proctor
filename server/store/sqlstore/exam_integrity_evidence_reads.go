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

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func validEvidenceRead(scope store.EvidenceScope, window store.LiveEvidenceWindow, limit, sealedMaximum int) bool {
	if !scope.AttemptID.IsZero() {
		return scope.AttemptID.IsValid() && scope.SubmissionID.IsZero() &&
			limit >= 1 && limit <= store.LiveEvidenceReadMaximum && validLiveWindow(window)
	}
	return scope.SubmissionID.IsValid() && limit >= 1 && limit <= sealedMaximum &&
		window.From.IsZero() && window.To.IsZero()
}

// evidenceReadSQL scopes evidence to its attempt table. A submission read must
// find the sealed, retained submission in the same read that lists evidence.
func evidenceReadSQL(scope store.EvidenceScope, attemptColumn string) (join, predicate string, args []any) {
	if !scope.AttemptID.IsZero() {
		return "", attemptColumn + ` = ? AND NOT ` + liveEvidenceRetiredSQL,
			[]any{scope.AttemptID.String(), scope.AttemptID.String()}
	}
	return `JOIN exam_submissions sub ON sub.exam_attempt_id = ` + attemptColumn,
		`sub.id = ? AND sub.sealed = true AND sub.integrity_retired_at IS NULL`,
		[]any{scope.SubmissionID.String()}
}

func invalidEvidenceRead(scope store.EvidenceScope, resource, field string) error {
	if !scope.AttemptID.IsZero() {
		field = "live_list_options"
	}
	return store.NewErrInvalidInput(resource, field, nil)
}

func (s *SQLExamIntegrityReviewStore) ListFlags(
	ctx context.Context,
	options store.ExamIntegrityFlagListOptions,
) (*store.ExamIntegrityFlagPage, error) {
	if !validEvidenceRead(options.Scope, options.Window, options.Limit, store.ExamIntegrityReviewFlagReadMaximum) ||
		!options.AfterFlagID.IsZero() && !options.AfterFlagID.IsValid() {
		return nil, invalidEvidenceRead(options.Scope, "integrity_flag", "list_options")
	}
	join, predicate, args := evidenceReadSQL(options.Scope, "f.exam_attempt_id")
	query := `SELECT ` + integrityFlagSummaryColumns + ` FROM integrity_flags f ` + join +
		" " + integrityFlagSummaryJoins + ` WHERE ` + predicate
	if !options.Scope.AttemptID.IsZero() || !options.AfterFlagID.IsZero() {
		query += " AND " + (keysetOrder{first: "f.id"}).predicate()
		args = append(args, options.AfterFlagID.String())
	}
	window, windowArgs := liveWindowSQL("f.created_at", options.Window)
	query += window + ` GROUP BY ` + integrityFlagSummaryGroup + ` ORDER BY f.id LIMIT ?`
	args = append(args, windowArgs...)
	args = append(args, lookaheadLimit(options.Limit))
	rows, err := list[integrityFlagSummaryRow](ctx, s.GetMaster(), "integrity_flag", "", query, args...)
	if err != nil {
		if !options.Scope.AttemptID.IsZero() {
			return nil, fmt.Errorf("list live Integrity Flags: %w", err)
		}
		return nil, fmt.Errorf("list Integrity Flags: %w", err)
	}
	rows, hasMore := trimLookahead(rows, options.Limit)
	page := &store.ExamIntegrityFlagPage{HasMore: hasMore, Items: make([]store.ExamIntegrityFlagSummary, 0, len(rows))}
	for _, row := range rows {
		summary, err := row.summary()
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, summary)
	}
	return page, nil
}

func (s *SQLExamIntegrityReviewStore) ListEvidence(
	ctx context.Context,
	options store.ExamIntegrityEvidenceListOptions,
) (*store.ExamIntegrityEvidencePage, error) {
	if !validEvidenceRead(options.Scope, options.Window, options.Limit, store.ExamIntegrityReviewEvidenceReadMaximum) ||
		!options.FlagID.IsValid() || !options.AfterEvidenceID.IsZero() && !options.AfterEvidenceID.IsValid() {
		return nil, invalidEvidenceRead(options.Scope, "integrity_evidence", "list_options")
	}
	join, predicate, args := evidenceReadSQL(options.Scope, "ev.exam_attempt_id")
	query := `SELECT ` + integrityEvidenceColumns + ` FROM integrity_evidence ev ` + join +
		` WHERE ` + predicate + ` AND ev.integrity_flag_id = ?`
	args = append(args, options.FlagID.String())
	if !options.Scope.AttemptID.IsZero() || !options.AfterEvidenceID.IsZero() {
		query += " AND " + (keysetOrder{first: "ev.id"}).predicate()
		args = append(args, options.AfterEvidenceID.String())
	}
	window, windowArgs := liveWindowSQL("ev.observed_at", options.Window)
	query += window + ` ORDER BY ev.id LIMIT ?`
	args = append(args, windowArgs...)
	args = append(args, lookaheadLimit(options.Limit))
	rows, err := list[examIntegrityEvidenceRow](ctx, s.GetMaster(), "integrity_evidence", options.FlagID.String(), query, args...)
	if err != nil {
		if !options.Scope.AttemptID.IsZero() {
			return nil, fmt.Errorf("list live Integrity Evidence: %w", err)
		}
		return nil, fmt.Errorf("list Integrity Evidence: %w", err)
	}
	rows, hasMore := trimLookahead(rows, options.Limit)
	page := &store.ExamIntegrityEvidencePage{HasMore: hasMore, Items: make([]model.IntegrityEvidence, 0, len(rows))}
	for _, row := range rows {
		evidence, err := row.value()
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, *evidence)
	}
	return page, nil
}

func (s *SQLExamIntegrityReviewStore) ListNativeConditions(
	ctx context.Context,
	options store.NativeConditionListOptions,
) (*store.NativeConditionPage, error) {
	if !validEvidenceRead(options.Scope, options.Window, options.Limit, 100) ||
		!options.AfterID.IsZero() && !options.AfterID.IsValid() {
		return nil, invalidEvidenceRead(options.Scope, "native_condition", "list")
	}
	join, predicate, args := evidenceReadSQL(options.Scope, "e.exam_attempt_id")
	window, windowArgs := liveWindowSQL(nativeConditionAtSQL, options.Window)
	query := `SELECT e.canonical FROM native_condition_evidence e ` + join +
		` WHERE ` + predicate + " AND " + (keysetOrder{first: "e.id"}).predicate() + window + ` ORDER BY e.id LIMIT ?`
	args = append(args, options.AfterID.String())
	args = append(args, windowArgs...)
	args = append(args, lookaheadLimit(options.Limit))
	rows, err := list[[]byte](ctx, s.GetMaster(), "native_condition", "", query, args...)
	if err != nil {
		if !options.Scope.AttemptID.IsZero() {
			return nil, fmt.Errorf("list live native conditions: %w", err)
		}
		return nil, err
	}
	rows, hasMore := trimLookahead(rows, options.Limit)
	page := &store.NativeConditionPage{HasMore: hasMore, Items: make([]model.NativeConditionEvidence, 0, len(rows))}
	for _, raw := range rows {
		value, err := nativeConditionValue(raw)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, value)
	}
	return page, nil
}
