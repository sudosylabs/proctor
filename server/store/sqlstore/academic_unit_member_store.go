// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/team_store.go member
// operations for Proctor's time-bounded academic-unit membership.

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLAcademicUnitMemberStore implements store.AcademicUnitMemberStore. A
// membership change writes academic_unit_members and the role_bindings it
// grants in one transaction.
type SQLAcademicUnitMemberStore struct {
	*SQLStore
	query sq.SelectBuilder
}

type academicUnitMemberRow struct {
	ID             string       `db:"id"`
	CreatedAt      time.Time    `db:"created_at"`
	UpdatedAt      time.Time    `db:"updated_at"`
	ArchivedAt     sql.NullTime `db:"archived_at"`
	Revision       int64        `db:"revision"`
	AcademicUnitID string       `db:"academic_unit_id"`
	UserID         string       `db:"user_id"`
	StartAt        time.Time    `db:"start_at"`
	EndAt          sql.NullTime `db:"end_at"`
}

type academicUnitMemberMutationResult struct {
	Value *model.AcademicUnitMember
	NoOp  bool
}

type academicUnitMemberCommandOutcome struct {
	ID   string `json:"id"`
	NoOp bool   `json:"no_op,omitempty"`
}

func (academicUnitMemberCommandOutcome) outcomeDocument() {}

func academicUnitMemberColumns() []string {
	return []string{
		"academic_unit_members.id",
		"academic_unit_members.created_at",
		"academic_unit_members.updated_at",
		"academic_unit_members.archived_at",
		"academic_unit_members.revision",
		"academic_unit_members.academic_unit_id",
		"academic_unit_members.user_id",
		"academic_unit_members.start_at",
		"academic_unit_members.end_at",
	}
}

const academicUnitMemberLifecycleLock = "proctor:academic-unit-member-lifecycle"

func (s SQLAcademicUnitMemberStore) Create(
	ctx context.Context,
	input *store.AcademicUnitMemberCreation,
) (*model.AcademicUnitMember, error) {
	if input == nil || input.Member == nil || !input.AuditEventID.IsValid() || input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("academic_unit_member", "creation", nil)
	}
	if !input.Member.ID.IsValid() {
		return nil, store.NewErrInvalidInput("academic_unit_member", "id", input.Member.ID.String())
	}

	candidate := *input.Member

	payloadKeyID := ""
	if input.Notice != nil {
		var err error
		payloadKeyID, err = validateRelationshipTransitionMail(
			"academic_unit_member",
			input.Notice,
			candidate.UserID,
			candidate.CreatedAt,
			model.MailTemplateAcademicUnitAssigned,
		)
		if err != nil {
			return nil, err
		}
	}

	execute := func(ctx context.Context, tx *sqlxTxWrapper) (*academicUnitMemberMutationResult, error) {
		if err := lockAcademicUnitMemberLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockAcademicUnitMember(ctx, tx, candidate.AcademicUnitID.String(), candidate.UserID.String()); err != nil {
			return nil, err
		}
		if input.Immediate {
			// After the locks that can wait, by the clock a class-scope grant
			// reads when it looks for this membership at its own start.
			startsAt, err := databaseWallTime(ctx, tx)
			if err != nil {
				return nil, err
			}
			candidate.StartsAt = startsAt
			if err = candidate.Validate(); err != nil {
				return nil, store.NewErrInvalidInput("academic_unit_member", "value", nil).Wrap(err)
			}
		}

		existing, err := findExactAcademicUnitMember(ctx, tx, &candidate)
		if err != nil {
			return nil, err
		}

		if existing != nil && input.Command != nil {
			if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt,
				commandAudit{result: map[string]any{"academic_unit_member_id": existing.ID.String(), "no_op": true}, operation: "administrative no-op"},
			); err != nil {
				return nil, err
			}

			return &academicUnitMemberMutationResult{Value: existing, NoOp: true}, nil
		}

		if input.Notice != nil {
			if err = lockPreparedMailRecipient(
				ctx,
				tx,
				"academic_unit_member",
				candidate.UserID,
				input.Recipient,
				input.Notice,
			); err != nil {
				return nil, err
			}

			if payloadKeyID != "" {
				if err = requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
					return nil, err
				}
			}
		}

		if err = insertAcademicUnitMember(ctx, tx, &candidate); err != nil {
			return nil, fmt.Errorf("create academic unit member: %w", err)
		}

		if input.Notice != nil {
			if err = insertRecoveryMail(ctx, tx, input.Notice.Occurrence, input.Notice.Delivery, input.Notice.Job, payloadKeyID); err != nil {
				return nil, fmt.Errorf("insert Academic Unit assignment mail: %w", err)
			}
		}

		encoded, appErr := model.EncodeAuditData(candidate.Auditable())
		if appErr != nil {
			return nil, appErr
		}
		if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt); err != nil {
			return nil, fmt.Errorf("complete academic unit member creation audit: %w", err)
		}

		return &academicUnitMemberMutationResult{Value: &candidate}, nil
	}
	return s.runAcademicUnitMemberMutation(
		ctx,
		"academic unit member creation",
		input.Command,
		input.AuditEventID,
		input.AuditAt,
		func(replayed, noOp bool) { input.Replayed, input.NoOp = replayed, noOp },
		execute,
	)
}

func newSQLAcademicUnitMemberStore(ss *SQLStore) store.AcademicUnitMemberStore {
	s := &SQLAcademicUnitMemberStore{SQLStore: ss}
	s.query = s.getQueryBuilder().
		Select(academicUnitMemberColumns()...).
		From("academic_unit_members")
	return s
}

func (s SQLAcademicUnitMemberStore) Save(
	ctx context.Context,
	member *model.AcademicUnitMember,
) (*model.AcademicUnitMember, error) {
	if member == nil {
		return nil, store.NewErrInvalidInput("academic_unit_member", "value", nil)
	}
	if !member.ID.IsZero() {
		return nil, store.NewErrInvalidInput("academic_unit_member", "id", member.ID.String())
	}

	id, err := model.ParseAcademicUnitMemberID(model.NewID())
	if err != nil {
		return nil, err
	}

	candidate := *member
	candidate.PrepareCreate(id, model.NowUTC())
	if err := candidate.Validate(); err != nil {
		return nil, store.NewErrInvalidInput("academic_unit_member", "value", nil).Wrap(err)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "academic unit member save", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.AcademicUnitMember, error) {
		if err := lockAcademicUnitMemberLifecycle(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockAcademicUnitMember(ctx, tx, candidate.AcademicUnitID.String(), candidate.UserID.String()); err != nil {
			return nil, err
		}
		if err := insertAcademicUnitMember(ctx, tx, &candidate); err != nil {
			return nil, fmt.Errorf("save academic unit member: %w", err)
		}

		return &candidate, nil
	})
}

// Get returns a not-found error when the membership is absent or archived.
func (s SQLAcademicUnitMemberStore) Get(ctx context.Context, id model.AcademicUnitMemberID) (*model.AcademicUnitMember, error) {
	row, readErr := getOneBuilder[academicUnitMemberRow](ctx, s.GetMaster(), "academic_unit_member", id.String(), s.query.Where(sq.Eq{
		"academic_unit_members.id":          id,
		"academic_unit_members.archived_at": nil,
	}))
	if readErr != nil {
		return nil, readErr
	}
	return row.model()
}

// ListByUser returns every unarchived academic unit membership of userID, ended
// or not, newest start first.
func (s SQLAcademicUnitMemberStore) ListByUser(ctx context.Context, userID model.UserID) ([]*model.AcademicUnitMember, error) {
	return s.selectMembers(ctx, s.query.Where(sq.Eq{
		"academic_unit_members.user_id":     userID,
		"academic_unit_members.archived_at": nil,
	}).OrderBy("academic_unit_members.start_at DESC", "academic_unit_members.id"))
}

// ListByAcademicUnit returns the unarchived memberships of unitID. A non-zero
// at restricts the result to memberships active at that
// instant; zero returns all of them.
func (s SQLAcademicUnitMemberStore) ListByAcademicUnit(
	ctx context.Context,
	unitID model.AcademicUnitID,
	at time.Time,
) ([]*model.AcademicUnitMember, error) {
	query := s.query.Where(sq.Eq{
		"academic_unit_members.academic_unit_id": unitID,
		"academic_unit_members.archived_at":      nil,
	})
	if !at.IsZero() {
		activeAt := model.TimeUTC(at)
		query = query.Where(sq.LtOrEq{"academic_unit_members.start_at": activeAt}).
			Where("(academic_unit_members.end_at IS NULL OR academic_unit_members.end_at > ?)", activeAt)
	}

	return s.selectMembers(ctx, query.OrderBy("academic_unit_members.user_id", "academic_unit_members.id"))
}

// IsCurrentMember tests the exact unit at the same clock that starts and
// ends immediate memberships. This read takes no row locks.
func (s SQLAcademicUnitMemberStore) IsCurrentMember(ctx context.Context, userID model.UserID, unitID model.AcademicUnitID) (bool, error) {
	if !userID.IsValid() || !unitID.IsValid() {
		return false, store.NewErrInvalidInput("academic_unit_member", "identity", nil)
	}
	db := s.GetMaster()
	var current bool
	err := db.Get(ctx, &current, `WITH decision AS MATERIALIZED (SELECT `+sqlClockNow+` AS at)
		SELECT EXISTS (
			SELECT 1 FROM academic_unit_members m CROSS JOIN decision
			WHERE m.user_id = ? AND m.academic_unit_id = ? AND m.archived_at IS NULL
			  AND m.start_at <= decision.at AND (m.end_at IS NULL OR decision.at < m.end_at)
		)`, db.clock().offsetMicroseconds(), userID.String(), unitID.String())
	if err != nil {
		return false, fmt.Errorf("check current academic unit membership: %w", err)
	}
	return current, nil
}

// ListActiveByUser returns the unarchived academic unit memberships of userID
// that are active at at.
func (s SQLAcademicUnitMemberStore) ListActiveByUser(
	ctx context.Context,
	userID model.UserID,
	at time.Time,
) ([]*model.AcademicUnitMember, error) {
	activeAt := model.TimeUTC(at)
	return s.selectMembers(ctx, s.query.Where(sq.Eq{
		"academic_unit_members.user_id":     userID,
		"academic_unit_members.archived_at": nil,
	}).Where(sq.LtOrEq{"academic_unit_members.start_at": activeAt}).
		Where("(academic_unit_members.end_at IS NULL OR academic_unit_members.end_at > ?)", activeAt).
		OrderBy("academic_unit_members.academic_unit_id", "academic_unit_members.id"))
}

// End ends the academic unit membership at input.EndAt, or at database time
// with input.Immediate, fenced on
// ExpectedRevision, and may enqueue an assignment-ended notice mail in the same
// transaction. Ending an already-ended membership is a conflict without
// input.Command, and an audited no-op (input.NoOp set) under a command
// idempotency key.
func (s SQLAcademicUnitMemberStore) End(ctx context.Context, input *store.AcademicUnitMemberEnd) (*model.AcademicUnitMember, error) {
	if input == nil ||
		!input.ID.IsValid() ||
		input.ExpectedRevision <= 0 ||
		input.EndAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("academic_unit_member", "end", nil)
	}

	execute := func(ctx context.Context, tx *sqlxTxWrapper) (*academicUnitMemberMutationResult, error) {
		if err := lockAcademicUnitMemberLifecycle(ctx, tx); err != nil {
			return nil, err
		}

		before, err := s.getAcademicUnitMemberInTransaction(ctx, tx, input.ID)
		if err != nil {
			return nil, err
		}

		if before.EndsAt.Valid {
			if input.Command == nil {
				return nil, store.NewErrConflict("academic_unit_member", "revision", nil)
			}

			if err = completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt,
				commandAudit{result: map[string]any{"academic_unit_member_id": before.ID.String(), "no_op": true}, operation: "administrative no-op"},
			); err != nil {
				return nil, err
			}

			return &academicUnitMemberMutationResult{Value: before, NoOp: true}, nil
		}

		payloadKeyID := ""
		if input.Notice != nil {
			if err = lockPreparedMailRecipient(
				ctx,
				tx,
				"academic_unit_member",
				before.UserID,
				input.Recipient,
				input.Notice,
			); err != nil {
				return nil, err
			}

			payloadKeyID, err = validateRelationshipTransitionMail(
				"academic_unit_member",
				input.Notice,
				before.UserID,
				model.TimeUTC(input.EndAt),
				model.MailTemplateAcademicUnitAssignmentEnded,
			)
			if err != nil {
				return nil, err
			}

			if payloadKeyID != "" {
				if err = requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
					return nil, err
				}
			}
		}

		endAt := input.EndAt
		if input.Immediate {
			// Under the lifecycle lock, by the clock authorization reads: the
			// membership and the Invitation-origin grants it ends stop applying
			// when this commits, not when a fast node's clock says so.
			if endAt, err = databaseWallTime(ctx, tx); err != nil {
				return nil, err
			}
		}
		ended, err := s.endAcademicUnitMember(ctx, tx, input.ID, input.ExpectedRevision, endAt)
		if err != nil {
			return nil, err
		}

		if input.Notice != nil {
			if err = insertRecoveryMail(ctx, tx, input.Notice.Occurrence, input.Notice.Delivery, input.Notice.Job, payloadKeyID); err != nil {
				return nil, fmt.Errorf("insert Academic Unit assignment-ended mail: %w", err)
			}
		}

		encoded, appErr := model.EncodeAuditData(ended.Auditable())
		if appErr != nil {
			return nil, appErr
		}
		if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt); err != nil {
			return nil, fmt.Errorf("complete academic unit member end audit: %w", err)
		}

		return &academicUnitMemberMutationResult{Value: ended}, nil
	}
	return s.runAcademicUnitMemberMutation(
		ctx,
		"academic unit member audited end",
		input.Command,
		input.AuditEventID,
		input.AuditAt,
		func(replayed, noOp bool) { input.Replayed, input.NoOp = replayed, noOp },
		execute,
	)
}

func (s SQLAcademicUnitMemberStore) runAcademicUnitMemberMutation(
	ctx context.Context,
	operation string,
	command *store.CommandIdempotency,
	auditID model.AuditEventID,
	auditAt time.Time,
	setOutput func(bool, bool),
	execute func(context.Context, *sqlxTxWrapper) (*academicUnitMemberMutationResult, error),
) (*model.AcademicUnitMember, error) {
	if command == nil {
		result, err := runSQLTransaction(ctx, s.GetMaster().Begin, operation, execute)
		if err != nil {
			return nil, err
		}

		setOutput(false, result.NoOp)
		return result.Value, nil
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, "idempotent "+operation, idempotentMutation[*academicUnitMemberMutationResult]{
		command:       command,
		auditEventID:  auditID,
		execute:       execute,
		encode:        encodeAcademicUnitMemberMutationOutcome,
		decode:        decodeAcademicUnitMemberMutationOutcome,
		hydrateReplay: s.hydrateAcademicUnitMemberMutationOutcome,
		onboardingOutcome: func(value *academicUnitMemberMutationResult) (onboardingImportCommandResult, error) {
			return administrativeOnboardingOutcome(value.Value.ID.String(), value.NoOp)
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, value *academicUnitMemberMutationResult, original string) error {
			return completeCommandAudit(ctx, tx, auditID, auditAt,
				administrativeReplayAudit("academic_unit_member_id", value.Value.ID.String(), value.NoOp, original),
			)
		},
	})
	if err != nil {
		return nil, err
	}

	setOutput(result.Replayed, result.Value.NoOp)
	return result.Value.Value, nil
}

func findExactAcademicUnitMember(
	ctx context.Context,
	tx sqlxExecutor,
	candidate *model.AcademicUnitMember,
) (*model.AcademicUnitMember, error) {
	var row academicUnitMemberRow
	err := tx.Get(
		ctx,
		&row,
		`SELECT id, created_at, updated_at, archived_at, revision, academic_unit_id, user_id,
			start_at, end_at
		FROM academic_unit_members
		WHERE academic_unit_id = ?
			AND user_id = ?
			AND start_at = ?
			AND end_at IS NULL
			AND archived_at IS NULL
		ORDER BY id
		LIMIT 1`,
		candidate.AcademicUnitID.String(),
		candidate.UserID.String(),
		candidate.StartsAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find exact academic unit member: %w", err)
	}

	return row.model()
}

func encodeAcademicUnitMemberMutationOutcome(value *academicUnitMemberMutationResult) ([]byte, error) {
	if value == nil || value.Value == nil || !value.Value.ID.IsValid() {
		return nil, store.NewErrInvalidInput("academic_unit_member", "command_outcome", nil)
	}
	return encodeOutcome(academicUnitMemberCommandOutcome{ID: value.Value.ID.String(), NoOp: value.NoOp})
}
func decodeAcademicUnitMemberMutationOutcome(data []byte) (*academicUnitMemberMutationResult, error) {
	var outcome academicUnitMemberCommandOutcome
	if err := decodeOutcome(data, &outcome); err != nil {
		return nil, err
	}
	id, err := model.ParseAcademicUnitMemberID(outcome.ID)
	if err != nil {
		return nil, invalidPersistedState("command_outcome", "academic_unit_member_id", err)
	}
	return &academicUnitMemberMutationResult{Value: &model.AcademicUnitMember{ID: id}, NoOp: outcome.NoOp}, nil
}
func (s SQLAcademicUnitMemberStore) hydrateAcademicUnitMemberMutationOutcome(
	ctx context.Context,
	tx *sqlxTxWrapper,
	value *academicUnitMemberMutationResult,
) (*academicUnitMemberMutationResult, error) {
	hydrated, err := s.getAcademicUnitMemberInTransaction(ctx, tx, value.Value.ID)
	if err != nil {
		return nil, err
	}

	value.Value = hydrated
	return value, nil
}
func (s SQLAcademicUnitMemberStore) getAcademicUnitMemberInTransaction(
	ctx context.Context,
	tx sqlxExecutor,
	id model.AcademicUnitMemberID,
) (*model.AcademicUnitMember, error) {
	var row academicUnitMemberRow
	if err := tx.GetBuilder(
		ctx,
		&row,
		s.query.Where(sq.Eq{"academic_unit_members.id": id, "academic_unit_members.archived_at": nil}),
	); err != nil {
		return nil, translateError("academic_unit_member", id.String(), err)
	}

	return row.model()
}

func (s SQLAcademicUnitMemberStore) endAcademicUnitMember(
	ctx context.Context,
	tx sqlxExecutor,
	id model.AcademicUnitMemberID,
	expectedRevision int64,
	endAt time.Time,
) (*model.AcademicUnitMember, error) {
	var row academicUnitMemberRow
	if err := tx.GetBuilder(
		ctx,
		&row,
		s.query.Where(sq.Eq{"academic_unit_members.id": id, "academic_unit_members.archived_at": nil}),
	); err != nil {
		return nil, translateError("academic_unit_member", id.String(), err)
	}

	current, err := row.model()
	if err != nil {
		return nil, err
	}
	if current.Revision != expectedRevision {
		return nil, store.NewErrConflict("academic_unit_member", "academic_unit_member_changed", nil)
	}

	endAt = model.TimeUTC(endAt)
	if !endAt.After(current.StartsAt) || (current.EndsAt.Valid && !endAt.Before(current.EndsAt.Time)) {
		return nil, store.NewErrConflict("academic_unit_member", "academic_unit_member_end_time", nil)
	}

	at := model.TimeUTC(endAt)
	result, err := tx.Exec(
		ctx,
		`UPDATE academic_unit_members
		SET updated_at = GREATEST(updated_at, ?), end_at = ?, revision = revision + 1
		WHERE id = ?
			AND archived_at IS NULL
			AND revision = ?`,
		at,
		at,
		id,
		expectedRevision,
	)
	if err != nil {
		return nil, fmt.Errorf("end academic unit member: %w", err)
	}
	if err = requireAffected(result, "academic_unit_member", id.String()); err != nil {
		return nil, err
	}

	// Checking what a role allows locks its bindings by ID, so they are locked in
	// that order here too. An update alone would take them in any order.
	if _, err = tx.Exec(ctx, `SELECT rb.id
		FROM role_bindings rb
		WHERE rb.origin_academic_unit_member_id = ?
			AND rb.origin_invitation_id IS NOT NULL
			AND rb.archived_at IS NULL
		ORDER BY rb.id
		FOR UPDATE`, id); err != nil {
		return nil, fmt.Errorf("lock Invitation-origin Role Bindings: %w", err)
	}
	if _, err = tx.Exec(ctx, `UPDATE role_bindings rb
		SET updated_at = GREATEST(rb.updated_at, ?), end_at = ?
		WHERE rb.origin_academic_unit_member_id = ?
			AND rb.origin_invitation_id IS NOT NULL
			AND rb.archived_at IS NULL
			AND rb.start_at < ?
			AND (rb.end_at IS NULL OR rb.end_at > ?)`, at, at, id, at, at); err != nil {
		return nil, fmt.Errorf("end Invitation-origin Role Bindings: %w", err)
	}

	if _, err = tx.Exec(ctx, `UPDATE role_bindings rb
		SET updated_at = GREATEST(rb.updated_at, ?), archived_at = ?
		WHERE rb.origin_academic_unit_member_id = ?
			AND rb.origin_invitation_id IS NOT NULL
			AND rb.archived_at IS NULL
			AND rb.start_at >= ?
			AND (rb.end_at IS NULL OR rb.end_at > ?)`, at, at, id, at, at); err != nil {
		return nil, fmt.Errorf("archive future Invitation-origin Role Bindings: %w", err)
	}

	current.UpdatedAt = latestTime(current.UpdatedAt, at)
	current.EndsAt = model.OptionalTimeFrom(endAt)
	current.Revision = expectedRevision + 1
	return current, nil
}

func lockAcademicUnitMemberLifecycle(ctx context.Context, executor sqlxExecutor) error {
	if err := lockAdvisory(ctx, executor, academicUnitMemberLifecycleLock); err != nil {
		return fmt.Errorf("lock academic unit member lifecycle: %w", err)
	}
	return nil
}

func lockAcademicUnitMember(ctx context.Context, executor sqlxExecutor, unitID, userID string) error {
	if err := lockAdvisory(ctx, executor, advisoryLockKey("academic-unit-member", unitID, userID)); err != nil {
		return fmt.Errorf("lock academic unit member: %w", err)
	}
	return nil
}

// insertAcademicUnitMember adds a membership to a unit that stays active until
// the transaction ends. The caller holds the membership's locks.
func insertAcademicUnitMember(ctx context.Context, tx *sqlxTxWrapper, member *model.AcademicUnitMember) error {
	if err := ensureAcademicUnitMemberRangeAvailable(ctx, tx, member); err != nil {
		return err
	}
	active, err := holdActiveRow(ctx, tx, "academic_units", member.AcademicUnitID.String())
	if err != nil {
		return err
	}
	if !active {
		return store.NewErrReference("academic_unit_member", "academic_unit_members_academic_unit_id_fkey", nil)
	}

	row := newAcademicUnitMemberRow(member)
	if _, err = tx.NamedExec(ctx, `
		INSERT INTO academic_unit_members (
			id, created_at, updated_at, archived_at, revision, academic_unit_id, user_id,
			start_at, end_at
		)
		VALUES (
			:id, :created_at, :updated_at, :archived_at, :revision, :academic_unit_id, :user_id,
			:start_at, :end_at
		)`, &row); err != nil {
		return translateError("academic_unit_member", member.ID.String(), err)
	}
	return nil
}

func ensureAcademicUnitMemberRangeAvailable(ctx context.Context, executor sqlxExecutor, candidate *model.AcademicUnitMember) error {
	startAt := candidate.StartsAt
	endAt := NullTimeFromOptional(candidate.EndsAt)
	var overlaps bool
	if err := executor.Get(ctx, &overlaps, `SELECT EXISTS (
			SELECT 1
			FROM academic_unit_members
			WHERE academic_unit_id = ?
				AND user_id = ?
				AND archived_at IS NULL
				AND (end_at IS NULL OR end_at > ?)
				AND (CAST(? AS timestamptz) IS NULL OR start_at < ?)
		)`, candidate.AcademicUnitID.String(), candidate.UserID.String(), startAt, endAt, endAt); err != nil {
		return fmt.Errorf("check academic unit member overlap: %w", err)
	}
	if overlaps {
		return store.NewErrConflict("academic_unit_member", "academic_unit_members_effective_range_overlap", nil)
	}
	return nil
}

func (s SQLAcademicUnitMemberStore) selectMembers(
	ctx context.Context,
	query sq.SelectBuilder,
) ([]*model.AcademicUnitMember, error) {
	rows, readErr2 := listBuilder[academicUnitMemberRow](ctx, s.GetMaster(), "academic_unit_member", "", query)
	if readErr2 != nil {
		return nil, fmt.Errorf("list academic unit members: %w", readErr2)
	}
	result := make([]*model.AcademicUnitMember, 0, len(rows))
	for _, row := range rows {
		member, err := row.model()
		if err != nil {
			return nil, err
		}
		result = append(result, member)
	}
	return result, nil
}

func newAcademicUnitMemberRow(m *model.AcademicUnitMember) academicUnitMemberRow {
	return academicUnitMemberRow{
		ID:             m.ID.String(),
		CreatedAt:      UTCTime(m.CreatedAt),
		UpdatedAt:      UTCTime(m.UpdatedAt),
		ArchivedAt:     NullTimeFromOptional(m.ArchivedAt),
		AcademicUnitID: m.AcademicUnitID.String(),
		Revision:       m.Revision,
		UserID:         m.UserID.String(),
		StartAt:        UTCTime(m.StartsAt),
		EndAt:          NullTimeFromOptional(m.EndsAt),
	}
}

func (r academicUnitMemberRow) model() (*model.AcademicUnitMember, error) {
	id, err := parsePersistedID("academic_unit_member", "id", r.ID, model.ParseAcademicUnitMemberID)
	if err != nil {
		return nil, err
	}
	unitID, err := parsePersistedID("academic_unit_member", "academic_unit_id", r.AcademicUnitID, model.ParseAcademicUnitID)
	if err != nil {
		return nil, err
	}
	userID, err := parsePersistedID("academic_unit_member", "user_id", r.UserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}
	value := &model.AcademicUnitMember{
		ID:             id,
		CreatedAt:      r.CreatedAt.UTC(),
		UpdatedAt:      r.UpdatedAt.UTC(),
		ArchivedAt:     OptionalTimeFromNullTime(r.ArchivedAt),
		AcademicUnitID: unitID,
		Revision:       r.Revision,
		UserID:         userID,
		StartsAt:       r.StartAt.UTC(),
		EndsAt:         OptionalTimeFromNullTime(r.EndAt),
	}
	if err := validatePersistedModel("academic_unit_member", value); err != nil {
		return nil, err
	}
	return value, nil
}

var _ store.AcademicUnitMemberStore = (*SQLAcademicUnitMemberStore)(nil)

func (s SQLAcademicUnitMemberStore) ListPageByAcademicUnit(
	ctx context.Context,
	options store.AcademicUnitMemberPageOptions,
) (*store.AcademicUnitMemberPage, error) {
	if !validAcademicUnitMemberPageOptions(options) {
		return nil, store.NewErrInvalidInput("academic_unit_member", "page", nil)
	}

	query := orderMembershipPage(
		filterAcademicUnitMemberPage(s.query, options),
		"academic_unit_members",
		options.MembershipPageKeyset,
		options.AfterID.String(),
	)
	probe := uint64(lookaheadLimit(options.Limit)) //nolint:gosec // G115: validAcademicUnitMemberPageOptions bounds Limit to 1..200.
	members, err := s.selectMembers(ctx, query.Limit(probe))
	if err != nil {
		return nil, err
	}

	members, more := trimLookahead(members, options.Limit)

	return &store.AcademicUnitMemberPage{Members: members, HasMore: more}, nil
}

// CountPageByAcademicUnit counts through the same filter as
// ListPageByAcademicUnit, without its keyset, order, or limit, reading at most
// one row past maximum.
func (s SQLAcademicUnitMemberStore) CountPageByAcademicUnit(
	ctx context.Context,
	options store.AcademicUnitMemberPageOptions,
	maximum int,
) (int, error) {
	options.MembershipPageKeyset, options.AfterID, options.Limit = store.MembershipPageKeyset{}, "", 1
	if !validAcademicUnitMemberPageOptions(options) || !store.ValidCountMaximum(maximum) {
		return 0, store.NewErrInvalidInput("academic_unit_member", "count", nil)
	}

	rows := filterAcademicUnitMemberPage(sq.Select("academic_unit_members.id").From("academic_unit_members"), options)
	return countBounded(ctx, s.GetMaster(), rows, maximum, "academic unit members")
}

// filterAcademicUnitMemberPage applies every ListPageByAcademicUnit filter
// but the keyset: the unit, unarchived memberships, the effective instant,
// and, when asked, members whose account isn't disabled.
func filterAcademicUnitMemberPage(query sq.SelectBuilder, options store.AcademicUnitMemberPageOptions) sq.SelectBuilder {
	query = query.Where(sq.Eq{
		"academic_unit_members.academic_unit_id": options.AcademicUnitID.String(),
		"academic_unit_members.archived_at":      nil,
	})
	if !options.ActiveAt.IsZero() {
		at := model.TimeUTC(options.ActiveAt)
		query = query.Where(sq.LtOrEq{"academic_unit_members.start_at": at}).
			Where("(academic_unit_members.end_at IS NULL OR academic_unit_members.end_at > ?)", at)
	}
	if len(options.Affiliations) > 0 {
		at := model.TimeUTC(options.AffiliationsAt)
		query = query.Where(`EXISTS (
			SELECT 1 FROM affiliations
			WHERE affiliations.user_id = academic_unit_members.user_id
				AND affiliations.kind = ANY(?)
				AND affiliations.archived_at IS NULL
				AND affiliations.start_at <= ?
				AND (affiliations.end_at IS NULL OR affiliations.end_at > ?)
		)`, pq.Array(idStrings(options.Affiliations)), at, at)
	}
	if options.ExcludeDisabledUsers {
		query = query.Where(`EXISTS (
			SELECT 1 FROM users
			WHERE users.id = academic_unit_members.user_id AND users.disabled_at IS NULL
		)`)
	}
	return query
}

func validAcademicUnitMemberPageOptions(options store.AcademicUnitMemberPageOptions) bool {
	return options.AcademicUnitID.IsValid() &&
		options.Limit >= 1 &&
		options.Limit <= 200 &&
		(options.AfterID.IsZero() || options.AfterID.IsValid()) &&
		validMembershipPageKeyset(options.MembershipPageKeyset, !options.AfterID.IsZero()) &&
		validAffiliationFilter(options.Affiliations, options.AffiliationsAt)
}

func validAffiliationFilter(kinds []model.AffiliationKind, at time.Time) bool {
	if len(kinds) == 0 {
		return true
	}
	if at.IsZero() || len(kinds) > len(store.CountedAffiliationKinds) {
		return false
	}
	for _, kind := range kinds {
		if !slices.Contains(store.CountedAffiliationKinds, kind) {
			return false
		}
	}
	return true
}
