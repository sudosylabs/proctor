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

// helpRequestColumns reads a help request under the alias r.
const helpRequestColumns = `r.id, r.exam_attempt_id, r.participation_id, r.generation, r.sequence, r.state,
	r.requested_at, r.answered_at, r.answered_by_user_id`

type helpRequestRow struct {
	ID               string         `db:"id"`
	AttemptID        string         `db:"exam_attempt_id"`
	ParticipationID  string         `db:"participation_id"`
	Generation       int64          `db:"generation"`
	Sequence         int            `db:"sequence"`
	State            string         `db:"state"`
	RequestedAt      time.Time      `db:"requested_at"`
	AnsweredAt       sql.NullTime   `db:"answered_at"`
	AnsweredByUserID sql.NullString `db:"answered_by_user_id"`
}

func (r helpRequestRow) model() (model.HelpRequest, error) {
	request := model.HelpRequest{
		ID:               model.HelpRequestID(r.ID),
		AttemptID:        model.ExamAttemptID(r.AttemptID),
		ParticipationID:  model.AttemptParticipationID(r.ParticipationID),
		Generation:       r.Generation,
		Sequence:         r.Sequence,
		State:            model.HelpRequestState(r.State),
		RequestedAt:      model.TimeUTC(r.RequestedAt),
		AnsweredByUserID: model.UserID(r.AnsweredByUserID.String),
	}
	if r.AnsweredAt.Valid {
		request.AnsweredAt = model.OptionalTimeFrom(model.TimeUTC(r.AnsweredAt.Time))
	}
	if err := request.Validate(); err != nil {
		return model.HelpRequest{}, invalidPersistedState("exam_attempt_help_request", "row", err)
	}
	return request, nil
}

// helpRequestOutcome is the stored outcome of a help request command. The
// request is kept as it was created, so a replay answers what the first call
// answered.
type helpRequestOutcome struct {
	ExamID               model.ExamID                 `json:"exam_id"`
	SittingID            model.ExamSittingID          `json:"exam_sitting_id"`
	ClassID              model.ClassID                `json:"class_id"`
	CandidateUserID      model.UserID                 `json:"candidate_user_id"`
	RequestID            model.HelpRequestID          `json:"help_request_id"`
	AttemptID            model.ExamAttemptID          `json:"exam_attempt_id"`
	ParticipationID      model.AttemptParticipationID `json:"participation_id"`
	Generation           int64                        `json:"generation"`
	Sequence             int                          `json:"sequence"`
	RequestedAt          time.Time                    `json:"requested_at"`
	Limit                int                          `json:"limit"`
	MutationAuditEventID model.AuditEventID           `json:"mutation_audit_event_id"`
}

func (helpRequestOutcome) outcomeDocument() {}

func (o helpRequestOutcome) result() *store.ExamAttemptHelpRequestResult {
	return &store.ExamAttemptHelpRequestResult{
		ExamID: o.ExamID, SittingID: o.SittingID, ClassID: o.ClassID, CandidateUserID: o.CandidateUserID,
		Request: model.HelpRequest{
			ID: o.RequestID, AttemptID: o.AttemptID, ParticipationID: o.ParticipationID, Generation: o.Generation,
			Sequence: o.Sequence, State: model.HelpRequestWaiting, RequestedAt: o.RequestedAt,
		},
		Limit:                o.Limit,
		MutationAuditEventID: o.MutationAuditEventID,
	}
}

// RequestHelp records a candidate's help request. The attempt's advisory lock
// serializes requests of one attempt, so the waiting check and the count are
// exact; the partial unique index backs the one-waiting rule.
func (s *SQLExamAttemptParticipationStore) RequestHelp(
	ctx context.Context,
	input *store.ExamAttemptHelpRequestCreation,
	command *store.CommandIdempotency,
) (*store.ExamAttemptHelpRequestResult, error) {
	if input == nil || !input.Access.Valid() || !input.RequestID.IsValid() ||
		input.AuditEvent == nil || !input.AuditEvent.ID.IsZero() || input.AuditEvent.Status != model.AuditStatusAttempt {
		return nil, store.NewErrInvalidInput("exam_attempt_help_request", "request", nil)
	}
	if command == nil || command.Operation != store.ExamAttemptHelpRequestOperation || command.UserID != input.Access.CandidateUserID {
		return nil, store.NewErrInvalidInput("exam_attempt_help_request", "idempotency", nil)
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, "request Exam Attempt help", idempotentMutation[helpRequestOutcome]{
		command: command,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (helpRequestOutcome, error) {
			return requestHelp(ctx, tx, input)
		},
		encode: func(value helpRequestOutcome) ([]byte, error) { return encodeOutcome(value) },
		decode: func(data []byte) (helpRequestOutcome, error) {
			var value helpRequestOutcome
			if err := decodeOutcome(data, &value); err != nil {
				return value, err
			}
			if !value.result().ConsistentWith(input.Access.AttemptID) || !value.MutationAuditEventID.IsValid() {
				return value, errors.New("invalid help request outcome")
			}
			return value, nil
		},
		// A replay must still come through the live participation that the
		// first call used.
		hydrateReplay: func(ctx context.Context, tx *sqlxTxWrapper, value helpRequestOutcome) (helpRequestOutcome, error) {
			if _, err := lockHelpRequestGuard(ctx, tx, input.Access); err != nil {
				return value, err
			}
			return value, nil
		},
		freshAuditEventID: func(value helpRequestOutcome) (model.AuditEventID, error) {
			return value.MutationAuditEventID, nil
		},
	})
	if err != nil {
		return nil, err
	}
	value := result.Value.result()
	value.Replayed = result.Replayed
	return value, nil
}

func lockHelpRequestGuard(ctx context.Context, tx *sqlxTxWrapper, proof store.CandidateAttemptProof) (candidateAttemptGuard, error) {
	guard, err := lockCandidateGuard(ctx, tx, proof)
	if err != nil {
		return guard, err
	}
	if guard.ParticipationID != proof.ParticipationID.String() || guard.Generation != proof.Generation {
		return guard, store.NewErrConflict("exam_attempt_help_request", "attempt_participation_generation", nil)
	}
	return guard, nil
}

func requestHelp(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamAttemptHelpRequestCreation) (helpRequestOutcome, error) {
	var zero helpRequestOutcome
	if err := lockAdvisory(ctx, tx, advisoryLockKey("exam-attempt-help", input.Access.AttemptID.String())); err != nil {
		return zero, fmt.Errorf("lock Exam Attempt help: %w", err)
	}
	guard, err := lockHelpRequestGuard(ctx, tx, input.Access)
	if err != nil {
		return zero, err
	}

	var canonical []byte
	if err = tx.Get(ctx, &canonical, `SELECT policy_canonical FROM exam_revisions WHERE id = ? AND exam_id = ?`,
		guard.AdmissionRevisionID, guard.ExamID); err != nil {
		return zero, fmt.Errorf("read Exam Attempt help policy: %w", err)
	}
	policy, err := model.DecodeExamPolicySet(canonical)
	if err != nil {
		return zero, invalidPersistedState("exam_revision", "policy_canonical", err)
	}
	if !policy.Help.Enabled {
		return zero, store.NewErrConflict("exam_attempt_help_request", "help_disabled", nil)
	}

	var used struct {
		Count   int  `db:"count"`
		Waiting bool `db:"waiting"`
	}
	if err = tx.Get(ctx, &used, `SELECT count(*) AS count, COALESCE(bool_or(state = 'waiting'), false) AS waiting
		FROM exam_attempt_help_requests
		WHERE exam_attempt_id = ?`, guard.AttemptID); err != nil {
		return zero, fmt.Errorf("count Exam Attempt help requests: %w", err)
	}
	if used.Waiting {
		return zero, store.NewErrConflict("exam_attempt_help_request", "help_request_waiting", nil)
	}
	if used.Count >= policy.Help.Requests {
		return zero, store.NewErrConflict("exam_attempt_help_request", "help_limit", nil)
	}

	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return zero, err
	}
	now = model.TimeUTC(now)
	audit, err := insertAuditEventAt(ctx, tx, input.AuditEvent, now)
	if err != nil {
		return zero, fmt.Errorf("insert Exam Attempt help audit: %w", err)
	}
	outcome := helpRequestOutcome{
		ExamID:               model.ExamID(guard.ExamID),
		SittingID:            model.ExamSittingID(guard.SittingID),
		ClassID:              model.ClassID(guard.ClassID),
		CandidateUserID:      input.Access.CandidateUserID,
		RequestID:            input.RequestID,
		AttemptID:            input.Access.AttemptID,
		ParticipationID:      input.Access.ParticipationID,
		Generation:           input.Access.Generation,
		Sequence:             used.Count + 1,
		RequestedAt:          now,
		Limit:                policy.Help.Requests,
		MutationAuditEventID: audit.ID,
	}
	if _, err = tx.Exec(ctx, `INSERT INTO exam_attempt_help_requests (
			id, exam_attempt_id, participation_id, generation, sequence, state, requested_at
		) VALUES (?, ?, ?, ?, ?, 'waiting', ?)`,
		outcome.RequestID.String(), outcome.AttemptID.String(), outcome.ParticipationID.String(),
		outcome.Generation, outcome.Sequence, now); err != nil {
		return zero, fmt.Errorf("insert Exam Attempt help request: %w", translateError("exam_attempt_help_request", outcome.RequestID.String(), err))
	}
	if err = insertAttemptAttentionEvent(ctx, tx, outcome.AttemptID, model.AttemptAttentionHelpRequested, now); err != nil {
		return zero, err
	}
	if !outcome.result().ConsistentWith(input.Access.AttemptID) {
		return zero, invalidPersistedState("exam_attempt_help_request", "outcome", errors.New("inconsistent help request"))
	}
	err = completeCommandAudit(ctx, tx, audit.ID, now, commandAudit{result: map[string]any{
		"exam_attempt_id": outcome.AttemptID.String(),
		"help_request_id": outcome.RequestID.String(),
		"sequence":        outcome.Sequence,
		"limit":           outcome.Limit,
	}})
	return outcome, err
}

// helpAnswerOutcome is the stored outcome of an answer: the request as the
// answer left it.
type helpAnswerOutcome struct {
	ExamID           model.ExamID                 `json:"exam_id"`
	SittingID        model.ExamSittingID          `json:"exam_sitting_id"`
	ClassID          model.ClassID                `json:"class_id"`
	CandidateUserID  model.UserID                 `json:"candidate_user_id"`
	RequestID        model.HelpRequestID          `json:"help_request_id"`
	AttemptID        model.ExamAttemptID          `json:"exam_attempt_id"`
	ParticipationID  model.AttemptParticipationID `json:"participation_id"`
	Generation       int64                        `json:"generation"`
	Sequence         int                          `json:"sequence"`
	State            model.HelpRequestState       `json:"state"`
	RequestedAt      time.Time                    `json:"requested_at"`
	AnsweredAt       time.Time                    `json:"answered_at"`
	AnsweredByUserID model.UserID                 `json:"answered_by_user_id"`
}

func (helpAnswerOutcome) outcomeDocument() {}

func (o helpAnswerOutcome) result() *store.ExamAttemptHelpAnswerResult {
	return &store.ExamAttemptHelpAnswerResult{
		ExamID: o.ExamID, SittingID: o.SittingID, ClassID: o.ClassID, CandidateUserID: o.CandidateUserID,
		Request: model.HelpRequest{
			ID: o.RequestID, AttemptID: o.AttemptID, ParticipationID: o.ParticipationID, Generation: o.Generation,
			Sequence: o.Sequence, State: o.State, RequestedAt: o.RequestedAt,
			AnsweredAt: model.OptionalTimeFrom(o.AnsweredAt), AnsweredByUserID: o.AnsweredByUserID,
		},
	}
}

// AnswerHelpRequest acknowledges or disregards a waiting request. The
// attempt's row lock, taken by the manager guard, orders the answer after any
// request of the same attempt.
func (s *SQLExamAttemptSupervisionStore) AnswerHelpRequest(
	ctx context.Context,
	input *store.ExamAttemptHelpAnswer,
	command *store.CommandIdempotency,
) (*store.ExamAttemptHelpAnswerResult, error) {
	if input == nil || !input.ExamID.IsValid() || !input.SittingID.IsValid() || !input.AttemptID.IsValid() ||
		!input.RequestID.IsValid() || !input.State.IsAnswer() || !input.ActorUserID.IsValid() ||
		!input.AuditEventID.IsValid() || input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("exam_attempt_help_request", "answer", nil)
	}
	if command == nil || command.Operation != store.ExamAttemptHelpAnswerOperation || command.UserID != input.ActorUserID {
		return nil, store.NewErrInvalidInput("exam_attempt_help_request", "idempotency", nil)
	}
	guard := attemptManagerScope{
		ExamID: input.ExamID, SittingID: input.SittingID, AttemptID: input.AttemptID,
		ActorUserID: input.ActorUserID, ManagerOverride: input.ManagerOverride,
	}
	result, err := runIdempotentMutation(ctx, s.SQLStore, "answer Exam Attempt help request", idempotentMutation[helpAnswerOutcome]{
		command:      command,
		auditEventID: input.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (helpAnswerOutcome, error) {
			if err := guardAttemptManagerAuthority(ctx, tx, guard, true); err != nil {
				return helpAnswerOutcome{}, err
			}
			return answerHelpRequest(ctx, tx, input)
		},
		encode: func(value helpAnswerOutcome) ([]byte, error) { return encodeOutcome(value) },
		decode: func(data []byte) (helpAnswerOutcome, error) {
			var value helpAnswerOutcome
			return value, decodeOutcome(data, &value)
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, value helpAnswerOutcome, originalAuditID string) error {
			if err := guardAttemptManagerAuthority(ctx, tx, guard, false); err != nil {
				return err
			}
			return completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt, commandAudit{result: map[string]any{
				"exam_attempt_id":         input.AttemptID.String(),
				"help_request_id":         input.RequestID.String(),
				"state":                   value.State,
				"idempotency_replayed":    true,
				"original_audit_event_id": originalAuditID,
			}})
		},
	})
	if err != nil {
		return nil, err
	}
	answer := result.Value.result()
	answer.Replayed = result.Replayed
	if !answer.ConsistentWith(input) {
		return nil, invalidPersistedState("exam_attempt_help_request", "outcome", errors.New("inconsistent help answer"))
	}
	return answer, nil
}

func answerHelpRequest(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamAttemptHelpAnswer) (helpAnswerOutcome, error) {
	var zero helpAnswerOutcome
	var row struct {
		helpRequestRow
		AttemptState string `db:"attempt_state"`
		ClassID      string `db:"class_id"`
		CandidateID  string `db:"candidate_user_id"`
	}
	err := tx.Get(ctx, &row, `SELECT `+helpRequestColumns+`, a.state AS attempt_state, s.class_id, a.candidate_user_id
		FROM exam_attempt_help_requests r
		JOIN exam_attempts a ON a.id = r.exam_attempt_id`+attemptSittingJoin+`
		WHERE r.id = ?
			AND r.exam_attempt_id = ?
			AND a.exam_id = ?
			AND a.exam_sitting_id = ?
		FOR UPDATE OF r`,
		input.RequestID.String(), input.AttemptID.String(), input.ExamID.String(), input.SittingID.String())
	if errors.Is(err, sql.ErrNoRows) {
		return zero, store.NewErrNotFound("exam_attempt_help_request", input.RequestID.String())
	}
	if err != nil {
		return zero, fmt.Errorf("lock Exam Attempt help request: %w", err)
	}
	if !model.ExamAttemptState(row.AttemptState).IsUnresolved() {
		return zero, store.NewErrConflict("exam_attempt", "exam_attempt_state", nil)
	}
	if row.State != string(model.HelpRequestWaiting) {
		return zero, store.NewErrConflict("exam_attempt_help_request", "help_request_state", nil)
	}

	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return zero, err
	}
	now = model.TimeUTC(now)
	if now.Before(row.RequestedAt) {
		now = model.TimeUTC(row.RequestedAt)
	}
	if _, err = tx.Exec(ctx, `UPDATE exam_attempt_help_requests
		SET state = ?, answered_at = ?, answered_by_user_id = ?
		WHERE id = ? AND state = 'waiting'`,
		string(input.State), now, input.ActorUserID.String(), input.RequestID.String()); err != nil {
		return zero, fmt.Errorf("answer Exam Attempt help request: %w", err)
	}
	if err = insertAttemptAttentionEvent(ctx, tx, input.AttemptID, model.AttemptAttentionHelpAnswered, now); err != nil {
		return zero, err
	}
	outcome := helpAnswerOutcome{
		ExamID: input.ExamID, SittingID: input.SittingID, ClassID: model.ClassID(row.ClassID),
		CandidateUserID: model.UserID(row.CandidateID), RequestID: input.RequestID, AttemptID: input.AttemptID,
		ParticipationID: model.AttemptParticipationID(row.ParticipationID), Generation: row.Generation,
		Sequence: row.Sequence, State: input.State, RequestedAt: model.TimeUTC(row.RequestedAt),
		AnsweredAt: now, AnsweredByUserID: input.ActorUserID,
	}
	err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt, commandAudit{result: map[string]any{
		"exam_attempt_id": input.AttemptID.String(),
		"help_request_id": input.RequestID.String(),
		"sequence":        row.Sequence,
		"state":           string(input.State),
	}})
	return outcome, err
}

// examAttemptHelpSummaries reads how each attempt has used its help requests
// against the limit its admission revision set. A waiting request is reported
// only while its attempt can still be answered.
func examAttemptHelpSummaries(ctx context.Context, executor sqlxExecutor, attemptIDs []string) (map[string]store.ExamAttemptHelpSummary, error) {
	summaries := make(map[string]store.ExamAttemptHelpSummary, len(attemptIDs))
	if len(attemptIDs) == 0 {
		return summaries, nil
	}
	var policies []struct {
		AttemptID string `db:"exam_attempt_id"`
		Canonical []byte `db:"policy_canonical"`
	}
	if err := executor.Select(ctx, &policies, `SELECT a.id AS exam_attempt_id, r.policy_canonical
		FROM exam_attempts a
		JOIN exam_revisions r ON r.id = a.admission_revision_id
		WHERE a.id = ANY(?)`, pq.Array(attemptIDs)); err != nil {
		return nil, fmt.Errorf("read Exam Attempt help policies: %w", err)
	}
	for _, row := range policies {
		policy, err := model.DecodeExamPolicySet(row.Canonical)
		if err != nil {
			return nil, invalidPersistedState("exam_revision", "policy_canonical", err)
		}
		summaries[row.AttemptID] = store.ExamAttemptHelpSummary{Limit: policy.Help.Requests}
	}
	var rows []struct {
		helpRequestRow
		AttemptState string `db:"attempt_state"`
	}
	if err := executor.Select(ctx, &rows, `SELECT `+helpRequestColumns+`, a.state AS attempt_state
		FROM exam_attempt_help_requests r
		JOIN exam_attempts a ON a.id = r.exam_attempt_id
		WHERE r.exam_attempt_id = ANY(?)
		ORDER BY r.exam_attempt_id, r.sequence`, pq.Array(attemptIDs)); err != nil {
		return nil, fmt.Errorf("read Exam Attempt help requests: %w", err)
	}
	for _, row := range rows {
		request, err := row.model()
		if err != nil {
			return nil, err
		}
		summary := summaries[row.AttemptID]
		summary.Used++
		switch {
		case request.State == model.HelpRequestWaiting:
			if model.ExamAttemptState(row.AttemptState).IsUnresolved() {
				summary.Waiting = &request
			}
		case summary.LastAnswer == nil || request.Sequence > summary.LastAnswer.Sequence:
			summary.LastAnswer = &request
		}
		summaries[row.AttemptID] = summary
	}
	return summaries, nil
}
