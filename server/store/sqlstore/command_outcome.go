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
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type commandOutcomeRow struct {
	Fingerprint       []byte         `db:"fingerprint"`
	Outcome           jsonValue      `db:"outcome"`
	OriginalAuditID   sql.NullString `db:"original_audit_event_id"`
	BatchGroupDigest  []byte         `db:"batch_group_digest"`
	DuplicateOfDigest []byte         `db:"duplicate_of_key_digest"`
}

// SQLCommandOutcomeStore implements store.CommandOutcomeStore: it prunes
// expired command_outcomes rows. Each aggregate mutation writes its own outcome
// in its own transaction.
type SQLCommandOutcomeStore struct{ *SQLStore }

func newSQLCommandOutcomeStore(sqlStore *SQLStore) store.CommandOutcomeStore {
	return &SQLCommandOutcomeStore{SQLStore: sqlStore}
}

func (s SQLCommandOutcomeStore) Has(ctx context.Context, command *store.CommandIdempotency) (bool, error) {
	if command == nil ||
		!command.UserID.IsValid() ||
		command.Operation == "" ||
		command.KeyDigest == ([sha256.Size]byte{}) ||
		command.Retention <= 0 ||
		command.Wait <= 0 {
		return false, store.NewErrInvalidInput("command_outcome", "lookup", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "retain command outcome", func(ctx context.Context, tx *sqlxTxWrapper) (bool, error) {
		if err := lockCommandIdempotency(ctx, tx, command); err != nil {
			return false, err
		}

		var found bool
		// The clock records a retention extension.
		err := tx.Get(ctx, &found, `UPDATE command_outcomes
			SET expires_at = GREATEST(
				expires_at, `+sqlClockNow+` + (? * interval '1 millisecond')
			)
			WHERE user_id = ?
				AND operation = ?
				AND key_digest = ?
			RETURNING true`, tx.clock().offsetMicroseconds(), command.Retention.Milliseconds(), command.UserID.String(), command.Operation, command.KeyDigest[:])
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("retain command outcome: %w", err)
		}

		return found, nil
	})
}

func (s SQLCommandOutcomeStore) DeleteExpired(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 500 {
		return 0, store.NewErrInvalidInput("command_outcome", "limit", limit)
	}
	at, err := databaseWallTime(ctx, s.GetMaster())
	if err != nil {
		return 0, err
	}
	result, err := s.GetMaster().Exec(ctx, `WITH expired AS (
			SELECT ctid
			FROM command_outcomes
			WHERE expires_at <= ?
			ORDER BY expires_at, user_id, operation
			FOR UPDATE SKIP LOCKED
			LIMIT ?
		)
		DELETE FROM command_outcomes AS outcomes USING expired
		WHERE outcomes.ctid = expired.ctid`, at, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired command outcomes: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted command outcomes: %w", err)
	}
	return deleted, nil
}

type idempotentMutation[T any] struct {
	command           *store.CommandIdempotency
	auditEventID      model.AuditEventID
	execute           func(context.Context, *sqlxTxWrapper) (T, error)
	encode            func(T) ([]byte, error)
	decode            func([]byte) (T, error)
	hydrateReplay     func(context.Context, *sqlxTxWrapper, T) (T, error)
	completeReplay    func(context.Context, *sqlxTxWrapper, T, string) error
	completeDuplicate func(context.Context, *sqlxTxWrapper, T, string) error
	freshAuditEventID func(T) (model.AuditEventID, error)
	onboardingOutcome func(T) (onboardingImportCommandResult, error)
}

type idempotentResult[T any] struct {
	Value    T
	Replayed bool
}

// runCommandMutation keeps the same transaction body for commands that can run
// without a durable outcome. Unkeyed writes never enter the replay path.
func runCommandMutation[T any](
	ctx context.Context,
	sqlStore *SQLStore,
	operation string,
	mutation idempotentMutation[T],
) (*idempotentResult[T], error) {
	if mutation.command != nil {
		return runIdempotentMutation(ctx, sqlStore, "idempotent "+operation, mutation)
	}

	value, err := runSQLTransaction(ctx, sqlStore.GetMaster().Begin, operation, mutation.execute)
	if err != nil {
		return nil, err
	}
	return &idempotentResult[T]{Value: value}, nil
}

func runIdempotentMutation[T any](
	ctx context.Context,
	sqlStore *SQLStore,
	operation string,
	mutation idempotentMutation[T],
) (*idempotentResult[T], error) {
	command := mutation.command
	if command == nil ||
		!command.UserID.IsValid() ||
		command.Operation == "" ||
		command.Retention <= 0 ||
		command.Wait <= 0 ||
		mutation.execute == nil ||
		mutation.encode == nil ||
		mutation.decode == nil ||
		(command.OnboardingImportID.IsValid() != (command.OnboardingImportRowNumber > 0)) ||
		!validCommandAuthorization(command.Authorization) ||
		!validCommandBatch(command.Batch, command.KeyDigest) ||
		(mutation.freshAuditEventID == nil &&
			(mutation.completeReplay == nil || !mutation.auditEventID.IsValid())) {
		return nil, store.NewErrInvalidInput("command_outcome", "mutation", nil)
	}

	return runSQLTransaction(ctx, sqlStore.GetMaster().Begin, operation, func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*idempotentResult[T], error) {
		return runIdempotentMutationInTransaction(ctx, tx, mutation)
	})
}

// runIdempotentMutationInTransaction serializes the command namespace, then
// replays its recorded outcome, records a duplicate batch member against its
// canonical outcome, or executes the mutation and records its outcome.
func runIdempotentMutationInTransaction[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	mutation idempotentMutation[T],
) (*idempotentResult[T], error) {
	command := mutation.command
	// Duplicate is this run's output; a retried transaction starts afresh.
	if command.Batch != nil {
		command.Batch.Duplicate = false
	}
	if err := lockIdempotentCommand(ctx, tx, command); err != nil {
		return nil, err
	}

	row, err := findCommandOutcome(ctx, tx, command)
	if err != nil {
		return nil, err
	}
	if row != nil {
		return replayRecordedOutcome(ctx, tx, mutation, *row)
	}

	if command.Batch != nil && command.Batch.DuplicateOfKeyDigest != ([sha256.Size]byte{}) {
		return recordDuplicateBatchOutcome(ctx, tx, mutation)
	}

	return executeAndRecordOutcome(ctx, tx, mutation)
}

// isPlainCommand reports whether a command asks only to be repeatable. Batch,
// onboarding and authorization work is done by runIdempotentMutation alone, so
// a store method that handles its own outcome refuses a command that asks for
// it.
func isPlainCommand(command *store.CommandIdempotency) bool {
	return command != nil &&
		command.UserID.IsValid() &&
		command.Operation != "" &&
		command.Retention > 0 &&
		command.Wait > 0 &&
		!command.LockAdministratorAuthenticationPaths &&
		command.OnboardingImportID.IsZero() &&
		command.OnboardingImportRowNumber == 0 &&
		command.Authorization == nil &&
		command.Batch == nil
}

// findCommandOutcome returns what an earlier submission of the command
// recorded, or nil for a new command. A key that was used for a different
// request is an idempotency conflict. Hold the command's lock, or a
// concurrent submission can record its outcome in between.
func findCommandOutcome(ctx context.Context, tx *sqlxTxWrapper, command *store.CommandIdempotency) (*commandOutcomeRow, error) {
	var row commandOutcomeRow
	err := tx.Get(
		ctx,
		&row,
		`SELECT fingerprint, outcome, original_audit_event_id, batch_group_digest,
			duplicate_of_key_digest
		FROM command_outcomes
		WHERE user_id = ?
			AND operation = ?
			AND key_digest = ?`,
		command.UserID.String(),
		command.Operation,
		command.KeyDigest[:],
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find idempotent command outcome: %w", err)
	}
	if !bytes.Equal(row.Fingerprint, command.Fingerprint[:]) {
		return nil, &store.ErrIdempotencyConflict{}
	}
	return &row, nil
}

// recordCommandOutcome keeps a command's outcome for its replays. Commit it
// with the command's own changes, so that one never exists without the other.
// originalAuditID may be empty for a command with no audit event.
func recordCommandOutcome(
	ctx context.Context,
	tx *sqlxTxWrapper,
	command *store.CommandIdempotency,
	originalAuditID model.AuditEventID,
	outcome []byte,
) error {
	if len(outcome) == 0 || len(outcome) > store.CommandOutcomeMaxBytes || !json.Valid(outcome) {
		return store.NewErrInvalidInput("command_outcome", "outcome", len(outcome))
	}
	var persistedAuditID any
	switch {
	case originalAuditID == "":
	case originalAuditID.IsValid():
		persistedAuditID = originalAuditID
	default:
		return store.NewErrInvalidInput("command_outcome", "audit_event_id", nil)
	}
	var batchGroup any
	if command.Batch != nil {
		batchGroup = command.Batch.GroupDigest[:]
	}

	// The clock records the outcome lifetime after the command has run.
	if _, err := tx.Exec(
		ctx,
		`WITH decision AS MATERIALIZED (SELECT `+sqlClockNow+` AS at)
		INSERT INTO command_outcomes (
			user_id, operation, key_digest, fingerprint, outcome, batch_group_digest,
			original_audit_event_id, created_at, expires_at
		)
		SELECT ?, ?, ?, ?, ?::jsonb, ?, ?, decision.at, decision.at + (? * interval '1 millisecond')
		FROM decision`,
		tx.clock().offsetMicroseconds(),
		command.UserID.String(),
		command.Operation,
		command.KeyDigest[:],
		command.Fingerprint[:],
		outcome,
		batchGroup,
		persistedAuditID,
		command.Retention.Milliseconds(),
	); err != nil {
		return fmt.Errorf("persist idempotent command outcome: %w", err)
	}
	return nil
}

// lockIdempotentCommand takes the command's idempotency, administrator
// authentication-path, onboarding import and authorization locks in order.
func lockIdempotentCommand(ctx context.Context, tx *sqlxTxWrapper, command *store.CommandIdempotency) error {
	if err := lockCommandIdempotency(ctx, tx, command); err != nil {
		return err
	}
	if command.LockAdministratorAuthenticationPaths {
		if err := lockSystemAdministratorAuthenticationPaths(ctx, tx); err != nil {
			return err
		}
	}
	if err := lockOnboardingImportCommand(ctx, tx, command); err != nil {
		return err
	}
	return lockCommandAuthorization(ctx, tx, command.Authorization)
}

// replayRecordedOutcome checks that the recorded outcome belongs to the same
// batch, decodes and hydrates it, and completes the replay or duplicate
// audit.
func replayRecordedOutcome[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	mutation idempotentMutation[T],
	row commandOutcomeRow,
) (*idempotentResult[T], error) {
	command := mutation.command
	if command.Batch != nil && !bytes.Equal(row.BatchGroupDigest, command.Batch.GroupDigest[:]) ||
		command.Batch == nil && len(row.BatchGroupDigest) != 0 {
		return nil, &store.ErrIdempotencyConflict{}
	}

	value, decodeErr := mutation.decode([]byte(row.Outcome))
	if decodeErr != nil {
		return nil, invalidPersistedState("command_outcome", "outcome", decodeErr)
	}

	if mutation.hydrateReplay != nil {
		value, decodeErr = mutation.hydrateReplay(ctx, tx, value)
		if decodeErr != nil {
			return nil, fmt.Errorf("hydrate idempotent command outcome: %w", decodeErr)
		}
	}

	var err error
	duplicate := len(row.DuplicateOfDigest) == sha256.Size
	if duplicate {
		if mutation.completeDuplicate != nil {
			err = mutation.completeDuplicate(ctx, tx, value, row.OriginalAuditID.String)
		} else {
			err = recordCommandBatchDuplicateAudit(ctx, tx, mutation.auditEventID, row.OriginalAuditID.String)
		}

		if err != nil {
			return nil, err
		}
	} else if mutation.completeReplay != nil &&
		row.OriginalAuditID.Valid &&
		mutation.auditEventID.String() != row.OriginalAuditID.String {
		if completeErr := mutation.completeReplay(ctx, tx, value, row.OriginalAuditID.String); completeErr != nil {
			return nil, completeErr
		}
	}

	if err = completeOnboardingImportCommand(ctx, tx, command, value, mutation.onboardingOutcome); err != nil {
		return nil, err
	}
	if command.Batch != nil {
		command.Batch.Duplicate = duplicate
	}

	return &idempotentResult[T]{Value: value, Replayed: true}, nil
}

// recordDuplicateBatchOutcome records a duplicate batch member against its
// canonical member's outcome and completes the duplicate audit.
func recordDuplicateBatchOutcome[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	mutation idempotentMutation[T],
) (*idempotentResult[T], error) {
	command := mutation.command
	var canonical commandOutcomeRow
	if err := tx.Get(
		ctx,
		&canonical,
		`SELECT fingerprint, outcome, original_audit_event_id, batch_group_digest,
			duplicate_of_key_digest
		FROM command_outcomes
		WHERE user_id = ?
			AND operation = ?
			AND key_digest = ?`,
		command.UserID.String(),
		command.Operation,
		command.Batch.DuplicateOfKeyDigest[:],
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.NewErrConflict("command_outcome", "batch_canonical_missing", nil)
		}
		return nil, fmt.Errorf("find canonical batch outcome: %w", err)
	}

	if len(canonical.DuplicateOfDigest) != 0 || !bytes.Equal(canonical.BatchGroupDigest, command.Batch.GroupDigest[:]) {
		return nil, &store.ErrIdempotencyConflict{}
	}

	value, decodeErr := mutation.decode([]byte(canonical.Outcome))
	if decodeErr != nil {
		return nil, invalidPersistedState("command_outcome", "canonical_outcome", decodeErr)
	}

	if mutation.hydrateReplay != nil {
		value, decodeErr = mutation.hydrateReplay(ctx, tx, value)
		if decodeErr != nil {
			return nil, fmt.Errorf("hydrate canonical batch outcome: %w", decodeErr)
		}
	}

	var err error
	if mutation.completeDuplicate != nil {
		err = mutation.completeDuplicate(ctx, tx, value, "")
	} else {
		err = recordCommandBatchDuplicateAudit(ctx, tx, mutation.auditEventID, "")
	}

	if err != nil {
		return nil, err
	}

	// The clock records the outcome lifetime after the command has run.
	if _, err = tx.Exec(
		ctx,
		`WITH decision AS MATERIALIZED (SELECT `+sqlClockNow+` AS at)
		INSERT INTO command_outcomes (
			user_id, operation, key_digest, fingerprint, outcome, batch_group_digest,
			duplicate_of_key_digest, original_audit_event_id, created_at, expires_at
		)
		SELECT ?, ?, ?, ?, ?::jsonb, ?, ?, ?, decision.at, decision.at + (? * interval '1 millisecond')
		FROM decision`,
		tx.clock().offsetMicroseconds(),
		command.UserID.String(),
		command.Operation,
		command.KeyDigest[:],
		command.Fingerprint[:],
		canonical.Outcome,
		command.Batch.GroupDigest[:],
		command.Batch.DuplicateOfKeyDigest[:],
		mutation.auditEventID,
		command.Retention.Milliseconds(),
	); err != nil {
		return nil, fmt.Errorf("persist duplicate batch outcome: %w", err)
	}

	command.Batch.Duplicate = true
	return &idempotentResult[T]{Value: value}, nil
}

// executeAndRecordOutcome executes the mutation and records its bounded
// outcome with the original audit identity and expiry.
func executeAndRecordOutcome[T any](ctx context.Context, tx *sqlxTxWrapper, mutation idempotentMutation[T]) (*idempotentResult[T], error) {
	command := mutation.command
	value, err := mutation.execute(ctx, tx)
	if err != nil {
		return nil, err
	}

	encoded, err := mutation.encode(value)
	if err != nil {
		return nil, fmt.Errorf("encode idempotent command outcome: %w", err)
	}

	originalAuditID := mutation.auditEventID
	if mutation.freshAuditEventID != nil {
		originalAuditID, err = mutation.freshAuditEventID(value)
		if err != nil {
			return nil, fmt.Errorf("resolve idempotent command audit: %w", err)
		}
	}

	if err = recordCommandOutcome(ctx, tx, command, originalAuditID, encoded); err != nil {
		return nil, err
	}

	if err = completeOnboardingImportCommand(ctx, tx, command, value, mutation.onboardingOutcome); err != nil {
		return nil, err
	}

	return &idempotentResult[T]{Value: value}, nil
}

func replayIdempotentMutation[T any](
	ctx context.Context,
	sqlStore *SQLStore,
	operation string,
	mutation idempotentMutation[T],
) (*idempotentResult[T], error) {
	var zero T
	mutation.execute = func(context.Context, *sqlxTxWrapper) (T, error) {
		return zero, store.NewErrNotFound("command_outcome", "idempotency_key")
	}
	mutation.encode = func(T) ([]byte, error) { return nil, nil }
	return runIdempotentMutation(ctx, sqlStore, operation, mutation)
}

// outcomeDocument marks a persisted command outcome: the document an
// idempotent replay decodes from command_outcomes.outcome. Only sqlstore types
// can implement it. Give every field an explicit json name: a stored replay
// outlives the Go field names, and a rename must not change what it decodes
// to.
type outcomeDocument interface{ outcomeDocument() }

// encodeOutcome is the one encoder of persisted command outcomes. The column
// is jsonb, which normalizes key order and spacing itself.
func encodeOutcome(value outcomeDocument) ([]byte, error) { return json.Marshal(value) }

// decodeOutcome is the one decoder of persisted command outcomes. It is
// strict: an unknown member or trailing data means the stored document is not
// this build's format, and the caller reports invalid persisted state rather
// than replaying a partly decoded outcome.
func decodeOutcome(data []byte, target outcomeDocument) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after command outcome")
	}
	return nil
}

// outcomeString spells a nullable text column in an outcome document, where
// absence is the empty string.
func outcomeString(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return value.String
}

// outcomeNullString reads an outcome document's optional text back into its
// nullable column form.
func outcomeNullString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}

func validCommandBatch(batch *store.CommandBatch, keyDigest [sha256.Size]byte) bool {
	if batch == nil {
		return true
	}
	if batch.GroupDigest == ([sha256.Size]byte{}) || batch.DuplicateOfKeyDigest == keyDigest {
		return false
	}
	return true
}

func recordCommandBatchDuplicateAudit(ctx context.Context, tx *sqlxTxWrapper, auditID model.AuditEventID, originalAuditID string) error {
	if !auditID.IsValid() {
		return store.NewErrInvalidInput("command_outcome", "duplicate_audit_event_id", nil)
	}
	data := map[string]any{"batch_duplicate": true}
	if model.AuditEventID(originalAuditID).IsValid() {
		data["idempotency_replayed"] = true
		data["original_audit_event_id"] = originalAuditID
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	return completeCommandAudit(ctx, tx, auditID, at, commandAudit{
		result:    data,
		status:    model.AuditStatusFail,
		errorCode: "onboarding_batch.duplicate",
		operation: "batch duplicate",
	})
}

func administrativeReplayAudit(idField, id string, noOp bool, originalAuditID string) commandAudit {
	data := map[string]any{idField: id, "idempotency_replayed": true, "original_audit_event_id": originalAuditID}
	if noOp {
		data["no_op"] = true
	}
	return commandAudit{result: data, operation: "administrative replay"}
}

// markReplayAudit adds to a replayed command's audit result what every replay
// records: that it replayed, and the audit event of the run it repeats when
// one was recorded. A command written as an explicit sequence (draft edits,
// Exam Resources) closes its replay's audit with this, so a replay is never
// left open for the abandonment sweep.
func markReplayAudit(result map[string]any, earlier *commandOutcomeRow) map[string]any {
	result["idempotency_replayed"] = true
	if earlier.OriginalAuditID.Valid && earlier.OriginalAuditID.String != "" {
		result["original_audit_event_id"] = earlier.OriginalAuditID.String
	}
	return result
}
