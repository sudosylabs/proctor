// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/channel_store.go
// member operations. Proctor adds serialized enrollment transfer and durable
// history with one active class per user and academic period.

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLClassMemberStore implements store.ClassMemberStore. An enrollment change
// locks the member's current enrollment row and advances each affected class's
// mail audience revision in the same transaction.
type SQLClassMemberStore struct {
	*SQLStore
	query sq.SelectBuilder
}

// classMemberRow is the class_members column layout.
type classMemberRow struct {
	ID                   string       `db:"id"`
	CreatedAt            time.Time    `db:"created_at"`
	UpdatedAt            time.Time    `db:"updated_at"`
	ArchivedAt           sql.NullTime `db:"archived_at"`
	Revision             int64        `db:"revision"`
	MailAudienceRevision int64        `db:"mail_audience_revision"`
	ClassID              string       `db:"class_id"`
	AcademicPeriodID     string       `db:"academic_period_id"`
	UserID               string       `db:"user_id"`
	StartAt              time.Time    `db:"start_at"`
	EndAt                sql.NullTime `db:"end_at"`
}

type classMemberMutationResult struct {
	Enrollment           *store.ClassEnrollmentResult
	PreviousAuditEventID string
	NoOp                 bool
}

type classMemberCommandOutcome struct {
	MembershipID         string `json:"membership_id"`
	PreviousID           string `json:"previous_id,omitempty"`
	PreviousAuditEventID string `json:"previous_audit_event_id,omitempty"`
	NoOp                 bool   `json:"no_op,omitempty"`
}

func (classMemberCommandOutcome) outcomeDocument() {}

func classMemberColumns() []string {
	return []string{
		"class_members.id",
		"class_members.created_at",
		"class_members.updated_at",
		"class_members.archived_at",
		"class_members.revision",
		"class_members.mail_audience_revision",
		"class_members.class_id",
		"class_members.academic_period_id",
		"class_members.user_id",
		"class_members.start_at",
		"class_members.end_at",
	}
}

func newSQLClassMemberStore(ss *SQLStore) store.ClassMemberStore {
	s := &SQLClassMemberStore{SQLStore: ss}
	s.query = s.getQueryBuilder().Select(classMemberColumns()...).From("class_members")
	return s
}

func (s SQLClassMemberStore) Enroll(
	ctx context.Context,
	input *store.ClassMemberEnrollment,
) (*store.ClassEnrollmentResult, error) {
	if input == nil ||
		input.Member == nil ||
		(input.Notice == nil && input.Command == nil) ||
		(input.Notice != nil && input.Recipient == nil) ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("class_member", "enrollment", nil)
	}

	transferExpected := input.ExpectedPreviousID.IsValid()
	if transferExpected != input.PreviousAuditEventID.IsValid() ||
		(transferExpected && input.PreviousAuditEventID == input.AuditEventID) ||
		input.StudentProgression != (input.ProgressionSourceAuditEventID.IsValid() &&
			input.ProgressionDestinationAuditEventID.IsValid() &&
			input.ProgressionSourceAuditEventID != input.ProgressionDestinationAuditEventID) {
		return nil, store.NewErrInvalidInput("class_member", "enrollment_audit", nil)
	}

	candidate := *input.Member
	if !candidate.ID.IsValid() ||
		candidate.CreatedAt.IsZero() ||
		candidate.UpdatedAt.IsZero() ||
		candidate.Revision <= 0 ||
		!candidate.ClassID.IsValid() ||
		!candidate.UserID.IsValid() {
		return nil, store.NewErrInvalidInput("class_member", "value", nil)
	}

	payloadKeyID := ""
	if input.Notice != nil {
		var err error
		payloadKeyID, err = validateClassMemberTransitionMail(
			input.Notice,
			candidate.UserID,
			candidate.CreatedAt,
			model.MailTemplateAcademicClassEnrolled,
			model.MailTemplateAcademicClassTransferred,
		)
		if err != nil {
			return nil, err
		}
	}

	if input.Command == nil {
		value, runErr := s.enrollWithTransition(
			ctx,
			&candidate,
			input.ExpectedPreviousID,
			input.Notice,
			payloadKeyID,
			input.Recipient,
			input.AuditEventID,
			input.PreviousAuditEventID,
			input.AuditAt,
		)
		return value, runErr
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, "idempotent class enrollment", idempotentMutation[*classMemberMutationResult]{
		command:      input.Command,
		auditEventID: input.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*classMemberMutationResult, error) {
			value, executeErr := s.enrollInTransaction(
				ctx,
				tx,
				&candidate,
				input.ExpectedPreviousID,
				input.Notice,
				payloadKeyID,
				input.Recipient,
				input.AuditEventID,
				input.PreviousAuditEventID,
				input.AuditAt,
				true,
				input.StudentProgression,
			)
			if executeErr == nil {
				executeErr = completeClassProgressionAudits(ctx, tx, input, value, false, false)
			}
			if value != nil {
				value.PreviousAuditEventID = input.PreviousAuditEventID.String()
			}

			return value, executeErr
		},
		encode:        encodeClassMemberMutationOutcome,
		decode:        decodeClassMemberMutationOutcome,
		hydrateReplay: s.hydrateClassMemberMutationOutcome,
		onboardingOutcome: func(value *classMemberMutationResult) (onboardingImportCommandResult, error) {
			return administrativeOnboardingOutcome(value.Enrollment.Membership.ID.String(), value.NoOp)
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, value *classMemberMutationResult, original string) error {
			if err := completeAdministrativeReplayAudit(
				ctx,
				tx,
				input.AuditEventID,
				input.AuditAt,
				"class_member_id",
				value.Enrollment.Membership.ID.String(),
				value.NoOp,
				original,
			); err != nil {
				return err
			}

			if input.PreviousAuditEventID != "" && value.Enrollment.Previous != nil {
				if err := completeAdministrativeReplayAudit(
					ctx,
					tx,
					input.PreviousAuditEventID,
					input.AuditAt,
					"class_member_id",
					value.Enrollment.Previous.ID.String(),
					value.NoOp,
					value.PreviousAuditEventID,
				); err != nil {
					return err
				}
			}

			return completeClassProgressionAudits(ctx, tx, input, value, true, false)
		},
		completeDuplicate: func(ctx context.Context, tx *sqlxTxWrapper, value *classMemberMutationResult, original string) error {
			if err := completeCommandBatchDuplicateAudit(ctx, tx, input.AuditEventID, original); err != nil {
				return err
			}

			if input.PreviousAuditEventID != "" && value.Enrollment.Previous != nil {
				if err := completeCommandBatchDuplicateAudit(ctx, tx, input.PreviousAuditEventID, value.PreviousAuditEventID); err != nil {
					return err
				}
			}

			return completeClassProgressionAudits(ctx, tx, input, value, true, true)
		},
	})
	if err != nil {
		return nil, err
	}

	input.Replayed, input.NoOp = result.Replayed, result.Value.NoOp
	return result.Value.Enrollment, nil
}

func completeClassProgressionAudits(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ClassMemberEnrollment,
	value *classMemberMutationResult,
	replayed, duplicate bool,
) error {
	if input == nil || !input.StudentProgression {
		return nil
	}
	if value == nil || value.Enrollment == nil || value.Enrollment.Membership == nil {
		return store.NewErrInvalidInput("class_member", "progression_audit", nil)
	}

	data, err := model.EncodeAuditData(map[string]any{
		"class_member_id": value.Enrollment.Membership.ID.String(),
		"no_op":           value.NoOp,
		"replayed":        replayed,
		"duplicate":       duplicate,
	})
	if err != nil {
		return err
	}

	status := model.AuditStatusSuccess
	code := ""
	if duplicate {
		status, code = model.AuditStatusFail, "onboarding_batch.duplicate"
	}

	for _, auditID := range []model.AuditEventID{input.ProgressionDestinationAuditEventID, input.ProgressionSourceAuditEventID} {
		if _, err = completeAuditEvent(ctx, tx, auditID, status, code, data, input.AuditAt); err != nil {
			return fmt.Errorf("complete Class progression audit: %w", err)
		}
	}

	return nil
}

func (s SQLClassMemberStore) enrollWithTransition(
	ctx context.Context,
	candidate *model.ClassMember,
	expectedPreviousID model.ClassMemberID,
	notice *store.PreparedMail,
	payloadKeyID string,
	recipient *model.User,
	auditEventID model.AuditEventID,
	previousAuditEventID model.AuditEventID,
	auditAt time.Time,
) (*store.ClassEnrollmentResult, error) {
	return s.enrollTransaction(
		ctx,
		candidate,
		expectedPreviousID,
		notice,
		payloadKeyID,
		recipient,
		auditEventID,
		previousAuditEventID,
		auditAt,
	)
}

func (s SQLClassMemberStore) enroll(
	ctx context.Context,
	candidate *model.ClassMember,
	auditEventID model.AuditEventID,
	auditAt time.Time,
) (*store.ClassEnrollmentResult, error) {
	return s.enrollTransaction(ctx, candidate, "", nil, "", nil, auditEventID, "", auditAt)
}

func (s SQLClassMemberStore) enrollTransaction(
	ctx context.Context,
	candidate *model.ClassMember,
	expectedPreviousID model.ClassMemberID,
	notice *store.PreparedMail,
	payloadKeyID string,
	recipient *model.User,
	auditEventID model.AuditEventID,
	previousAuditEventID model.AuditEventID,
	auditAt time.Time,
) (*store.ClassEnrollmentResult, error) {
	result, err := runSQLTransaction(ctx, s.GetMaster().Begin, "class enrollment", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*classMemberMutationResult, error) {
		return s.enrollInTransaction(
			ctx,
			tx,
			candidate,
			expectedPreviousID,
			notice,
			payloadKeyID,
			recipient,
			auditEventID,
			previousAuditEventID,
			auditAt,
			false,
			false,
		)
	})
	if err != nil {
		return nil, err
	}

	return result.Enrollment, nil
}

func encodeClassMemberMutationOutcome(value *classMemberMutationResult) ([]byte, error) {
	if value == nil || value.Enrollment == nil || value.Enrollment.Membership == nil || !value.Enrollment.Membership.ID.IsValid() {
		return nil, store.NewErrInvalidInput("class_member", "command_outcome", nil)
	}

	outcome := classMemberCommandOutcome{
		MembershipID:         value.Enrollment.Membership.ID.String(),
		PreviousAuditEventID: value.PreviousAuditEventID,
		NoOp:                 value.NoOp,
	}
	if value.Enrollment.Previous != nil {
		outcome.PreviousID = value.Enrollment.Previous.ID.String()
	}

	return encodeOutcome(outcome)
}

func decodeClassMemberMutationOutcome(data []byte) (*classMemberMutationResult, error) {
	var outcome classMemberCommandOutcome
	if err := decodeOutcome(data, &outcome); err != nil {
		return nil, err
	}
	id, err := model.ParseClassMemberID(outcome.MembershipID)
	if err != nil {
		return nil, invalidPersistedState("command_outcome", "class_member_id", err)
	}
	result := &store.ClassEnrollmentResult{Membership: &model.ClassMember{ID: id}}
	if outcome.PreviousID != "" {
		previousID, parseErr := model.ParseClassMemberID(outcome.PreviousID)
		if parseErr != nil {
			return nil, invalidPersistedState("command_outcome", "previous_class_member_id", parseErr)
		}
		result.Previous = &model.ClassMember{ID: previousID}
	}
	return &classMemberMutationResult{Enrollment: result, PreviousAuditEventID: outcome.PreviousAuditEventID, NoOp: outcome.NoOp}, nil
}

func (s SQLClassMemberStore) hydrateClassMemberMutationOutcome(
	ctx context.Context,
	tx *sqlxTxWrapper,
	value *classMemberMutationResult,
) (*classMemberMutationResult, error) {
	membership, err := s.getClassMemberInTransaction(ctx, tx, value.Enrollment.Membership.ID.String())
	if err != nil {
		return nil, err
	}

	value.Enrollment.Membership = membership
	if value.Enrollment.Previous != nil {
		previous, previousErr := s.getClassMemberInTransaction(ctx, tx, value.Enrollment.Previous.ID.String())
		if previousErr != nil {
			return nil, previousErr
		}

		value.Enrollment.Previous = previous
	}

	return value, nil
}

func (s SQLClassMemberStore) getClassMemberInTransaction(ctx context.Context, tx sqlxExecutor, id string) (*model.ClassMember, error) {
	var row classMemberRow
	if err := tx.GetBuilder(ctx, &row, s.query.Where(sq.Eq{"class_members.id": id, "class_members.archived_at": nil})); err != nil {
		return nil, translateError("class_member", id, err)
	}
	return row.model()
}

func (s SQLClassMemberStore) enrollInTransaction(
	ctx context.Context,
	tx *sqlxTxWrapper,
	candidate *model.ClassMember,
	expectedPreviousID model.ClassMemberID,
	notice *store.PreparedMail,
	payloadKeyID string,
	recipient *model.User,
	auditEventID model.AuditEventID,
	previousAuditEventID model.AuditEventID,
	auditAt time.Time,
	allowNoOp, studentProgression bool,
) (*classMemberMutationResult, error) {
	if err := lockClassEnrollmentPaths(ctx, tx, candidate, notice, payloadKeyID, recipient); err != nil {
		return nil, err
	}
	if err := requireClassEnrollmentStudent(ctx, tx, candidate); err != nil {
		return nil, err
	}

	if studentProgression {
		noOp, err := findProgressionDestinationEnrollment(ctx, tx, candidate, auditEventID, auditAt)
		if err != nil || noOp != nil {
			return noOp, err
		}
	}

	previous, err := lockCurrentClassEnrollment(ctx, tx, candidate)
	if err != nil {
		return nil, err
	}

	var audienceRevisions map[model.ClassID]int64
	if previous != nil {
		if previous.ClassID == candidate.ClassID {
			if allowNoOp && previous.StartsAt.Equal(candidate.StartsAt) && previous.EndsAt.Millis() == candidate.EndsAt.Millis() {
				return completeClassEnrollmentNoOp(ctx, tx, previous, auditEventID, auditAt)
			}
			return nil, store.NewErrConflict(
				"class_member",
				"class_members_one_active_class_per_period_key",
				nil,
			)
		}

		audienceRevisions, err = endPreviousClassEnrollment(ctx, tx, candidate, previous)
		if err != nil {
			return nil, err
		}
	}

	if err = validateClassEnrollmentNotice(notice, previous, expectedPreviousID, auditEventID); err != nil {
		return nil, err
	}

	if audienceRevisions == nil {
		audienceRevisions, err = advanceClassMailAudienceRevisions(ctx, tx, candidate.ClassID)
		if err != nil {
			return nil, err
		}
	}

	if err := requireNoClassEnrollmentOverlap(ctx, tx, candidate, previous); err != nil {
		return nil, err
	}
	if err := insertClassEnrollment(ctx, tx, candidate, audienceRevisions[candidate.ClassID]); err != nil {
		return nil, err
	}

	if notice != nil {
		if err := insertRecoveryMail(ctx, tx, notice.Occurrence, notice.Delivery, notice.Job, payloadKeyID); err != nil {
			return nil, fmt.Errorf("insert Class transition mail: %w", err)
		}
	}

	result := &store.ClassEnrollmentResult{Membership: candidate, Previous: previous}
	if auditEventID != "" {
		if err := completeClassEnrollmentAudit(ctx, tx, candidate, previous, auditEventID, previousAuditEventID, auditAt); err != nil {
			return nil, err
		}
	}

	classes := []model.ClassID{candidate.ClassID}
	if previous != nil {
		classes = append(classes, previous.ClassID)
	}
	if err := recordClassMembershipChanged(ctx, tx, candidate.UserID, classes...); err != nil {
		return nil, err
	}
	return &classMemberMutationResult{Enrollment: result}, nil
}

// lockClassEnrollmentPaths takes the notice, lifecycle, mail key and enrollment locks and fills the candidate's academic period.
func lockClassEnrollmentPaths(
	ctx context.Context,
	tx *sqlxTxWrapper,
	candidate *model.ClassMember,
	notice *store.PreparedMail,
	payloadKeyID string,
	recipient *model.User,
) error {
	if notice != nil {
		if err := lockClassMemberNoticeRecipient(ctx, tx, candidate.UserID, recipient, notice); err != nil {
			return err
		}
	}

	if err := lockAffiliationLifecycle(ctx, tx); err != nil {
		return err
	}
	if err := lockClassLifecycle(ctx, tx); err != nil {
		return err
	}

	if notice != nil && payloadKeyID != "" {
		if err := requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
			return err
		}
	}

	var periodRaw string
	if err := tx.Get(
		ctx,
		&periodRaw,
		`
		SELECT academic_period_id
		FROM classes
		WHERE id = ?
			AND archived_at IS NULL`,
		candidate.ClassID.String(),
	); err != nil {
		return translateError("class", candidate.ClassID.String(), err)
	}

	periodID, err := parsePersistedID("class", "academic_period_id", periodRaw, model.ParseAcademicPeriodID)
	if err != nil {
		return err
	}

	candidate.AcademicPeriodID = periodID
	return lockClassEnrollment(ctx, tx, candidate.UserID.String(), candidate.AcademicPeriodID.String())
}

// requireClassEnrollmentStudent validates the candidate and requires a current student affiliation at its start.
func requireClassEnrollmentStudent(ctx context.Context, tx *sqlxTxWrapper, candidate *model.ClassMember) error {
	if err := candidate.Validate(); err != nil {
		return store.NewErrInvalidInput("class_member", "value", nil).Wrap(err)
	}
	var student bool
	if err := tx.Get(ctx, &student, `SELECT EXISTS (
			SELECT 1
			FROM affiliations
			WHERE user_id = ?
				AND kind = ?
				AND archived_at IS NULL
				AND start_at <= ?
				AND end_at IS NULL
		)`, candidate.UserID.String(), model.AffiliationStudent, candidate.StartsAt); err != nil {
		return fmt.Errorf("validate student affiliation: %w", err)
	}
	if !student {
		return store.NewErrConflict("class_member", "class_member_student_affiliation_required", nil)
	}
	return nil
}

// findProgressionDestinationEnrollment returns a no-op result when the student already holds the progression destination enrollment.
func findProgressionDestinationEnrollment(
	ctx context.Context,
	tx *sqlxTxWrapper,
	candidate *model.ClassMember,
	auditEventID model.AuditEventID,
	auditAt time.Time,
) (*classMemberMutationResult, error) {
	startAt := candidate.StartsAt
	var existingRow classMemberRow
	err := tx.Get(
		ctx,
		&existingRow,
		`
		SELECT id, created_at, updated_at, archived_at, revision, mail_audience_revision, class_id,
			academic_period_id, user_id, start_at, end_at
		FROM class_members
		WHERE user_id = ?
			AND academic_period_id = ?
			AND class_id = ?
			AND archived_at IS NULL
			AND start_at <= ?
			AND (end_at IS NULL OR end_at > ?)
		ORDER BY start_at DESC, id
		LIMIT 1
		FOR UPDATE`,
		candidate.UserID.String(),
		candidate.AcademicPeriodID.String(),
		candidate.ClassID.String(),
		startAt,
		startAt,
	)
	switch {
	case err == nil:
		existing, modelErr := existingRow.model()
		if modelErr != nil {
			return nil, modelErr
		}

		return completeClassEnrollmentNoOp(ctx, tx, existing, auditEventID, auditAt)
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("find progression destination enrollment: %w", err)
	}

	return nil, nil
}

func completeClassEnrollmentNoOp(
	ctx context.Context,
	tx *sqlxTxWrapper,
	membership *model.ClassMember,
	auditEventID model.AuditEventID,
	auditAt time.Time,
) (*classMemberMutationResult, error) {
	if auditEventID != "" {
		if err := completeAdministrativeNoOpAudit(ctx, tx, auditEventID, auditAt, "class_member_id", membership.ID.String()); err != nil {
			return nil, err
		}
	}

	return &classMemberMutationResult{Enrollment: &store.ClassEnrollmentResult{Membership: membership}, NoOp: true}, nil
}

// lockCurrentClassEnrollment locks the student's open enrollment in the candidate's academic period, or returns nil when none exists.
func lockCurrentClassEnrollment(ctx context.Context, tx *sqlxTxWrapper, candidate *model.ClassMember) (*model.ClassMember, error) {
	var previousRow classMemberRow
	err := tx.Get(
		ctx,
		&previousRow,
		`
		SELECT id, created_at, updated_at, archived_at, revision, mail_audience_revision, class_id,
			academic_period_id, user_id, start_at, end_at
		FROM class_members
		WHERE user_id = ?
			AND academic_period_id = ?
			AND archived_at IS NULL
			AND end_at IS NULL
		ORDER BY start_at DESC, id
		LIMIT 1
		FOR UPDATE`,
		candidate.UserID.String(),
		candidate.AcademicPeriodID.String(),
	)
	switch {
	case err == nil:
		return previousRow.model()
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("find current class enrollment: %w", err)
	}

	return nil, nil
}

// endPreviousClassEnrollment ends the previous enrollment at the transfer instant and advances both classes' mail audiences.
func endPreviousClassEnrollment(
	ctx context.Context,
	tx *sqlxTxWrapper,
	candidate, previous *model.ClassMember,
) (map[model.ClassID]int64, error) {
	if !candidate.StartsAt.After(previous.StartsAt) {
		return nil, store.NewErrConflict(
			"class_member",
			"class_members_transfer_time",
			nil,
		)
	}

	audienceRevisions, err := advanceClassMailAudienceRevisions(ctx, tx, previous.ClassID, candidate.ClassID)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(
		ctx,
		`
		UPDATE class_members
		SET updated_at = GREATEST(updated_at, ?), end_at = ?, revision = revision + 1,
			mail_audience_revision = ?
		WHERE id = ?
			AND archived_at IS NULL
			AND end_at IS NULL`,
		candidate.UpdatedAt,
		candidate.StartsAt,
		audienceRevisions[previous.ClassID],
		previous.ID.String(),
	); err != nil {
		return nil, fmt.Errorf("end previous class enrollment: %w", err)
	}

	previous.UpdatedAt = latestTime(previous.UpdatedAt, candidate.UpdatedAt)
	previous.EndsAt = model.OptionalTimeFrom(candidate.StartsAt)
	previous.Revision++
	return audienceRevisions, nil
}

// validateClassEnrollmentNotice checks the transition notice matches the observed previous enrollment and the audit protocol.
func validateClassEnrollmentNotice(
	notice *store.PreparedMail,
	previous *model.ClassMember,
	expectedPreviousID model.ClassMemberID,
	auditEventID model.AuditEventID,
) error {
	actualPreviousID := model.ClassMemberID("")
	if previous != nil {
		actualPreviousID = previous.ID
	}
	if notice != nil && actualPreviousID != expectedPreviousID {
		return store.NewErrConflict("class_member", "class_member_transition_changed", nil)
	}

	if notice != nil {
		expectedKey := model.MailTemplateAcademicClassEnrolled
		if previous != nil {
			expectedKey = model.MailTemplateAcademicClassTransferred
		}
		if notice.Occurrence.TemplateKey != expectedKey {
			return store.NewErrInvalidInput("class_member", "transition_notice", nil)
		}
	}

	if notice == nil && auditEventID != "" {
		return store.NewErrInvalidInput("class_member", "transition_notice", nil)
	}

	return nil
}

func requireNoClassEnrollmentOverlap(ctx context.Context, tx *sqlxTxWrapper, candidate, previous *model.ClassMember) error {
	startAt := candidate.StartsAt
	endAt := NullTimeFromOptional(candidate.EndsAt)
	var overlaps bool
	excludedID := ""
	if previous != nil {
		excludedID = previous.ID.String()
	}

	if err := tx.Get(
		ctx,
		&overlaps,
		`
		SELECT EXISTS (
			SELECT 1
			FROM class_members
			WHERE user_id = ?
				AND academic_period_id = ?
				AND archived_at IS NULL
				AND (? = '' OR id <> ?)
				AND (end_at IS NULL OR end_at > ?)
				AND (CAST(? AS timestamptz) IS NULL OR start_at < ?)
		)`,
		candidate.UserID.String(),
		candidate.AcademicPeriodID.String(),
		excludedID,
		excludedID,
		startAt,
		endAt,
		endAt,
	); err != nil {
		return fmt.Errorf("check class enrollment overlap: %w", err)
	}

	if overlaps {
		return store.NewErrConflict(
			"class_member", "class_members_effective_range_overlap", nil,
		)
	}

	return nil
}

// insertClassEnrollment inserts the candidate enrollment at its class's advanced mail audience revision.
func insertClassEnrollment(ctx context.Context, tx *sqlxTxWrapper, candidate *model.ClassMember, audienceRevision int64) error {
	row := newClassMemberRow(candidate)
	row.MailAudienceRevision = audienceRevision
	if _, err := tx.NamedExec(ctx, `
		INSERT INTO class_members (
			id, created_at, updated_at, archived_at, revision, mail_audience_revision, class_id,
			academic_period_id, user_id, start_at, end_at
		)
		VALUES (
			:id, :created_at, :updated_at, :archived_at, :revision, :mail_audience_revision,
			:class_id, :academic_period_id, :user_id, :start_at, :end_at
		)`, &row); err != nil {
		return fmt.Errorf(
			"save class enrollment: %w",
			translateError("class_member", candidate.ID.String(), err),
		)
	}
	return nil
}

func completeClassEnrollmentAudit(
	ctx context.Context,
	tx *sqlxTxWrapper,
	candidate, previous *model.ClassMember,
	auditEventID, previousAuditEventID model.AuditEventID,
	auditAt time.Time,
) error {
	encoded, appErr := model.EncodeAuditData(candidate.Auditable())
	if appErr != nil {
		return appErr
	}
	if _, err := completeAuditEvent(ctx, tx, auditEventID, model.AuditStatusSuccess, "", encoded, auditAt); err != nil {
		return fmt.Errorf("complete class enrollment audit: %w", err)
	}

	if previous != nil {
		previousEncoded, encodeErr := model.EncodeAuditData(previous.Auditable())
		if encodeErr != nil {
			return encodeErr
		}
		if _, err := completeAuditEvent(ctx, tx, previousAuditEventID, model.AuditStatusSuccess, "", previousEncoded, auditAt); err != nil {
			return fmt.Errorf("complete previous class enrollment audit: %w", err)
		}
	}

	return nil
}

// Get returns the unarchived class member with id, or a not-found error.
func (s SQLClassMemberStore) Get(ctx context.Context, id model.ClassMemberID) (*model.ClassMember, error) {
	var row classMemberRow
	if err := s.GetMaster().GetBuilder(ctx, &row, s.query.Where(sq.Eq{
		"class_members.id":          id,
		"class_members.archived_at": nil,
	})); err != nil {
		return nil, translateError("class_member", id.String(), err)
	}

	return row.model()
}

// ListByUser returns every unarchived class membership of userID, ended or not,
// newest start first.
func (s SQLClassMemberStore) ListByUser(ctx context.Context, userID model.UserID) ([]*model.ClassMember, error) {
	return s.selectMembers(ctx, s.query.Where(sq.Eq{
		"class_members.user_id":     userID,
		"class_members.archived_at": nil,
	}).OrderBy("class_members.start_at DESC", "class_members.id"))
}

// ListByClass returns the unarchived class members of classID. A non-zero at
// restricts the result to memberships active at that
// instant; zero returns all of them.
func (s SQLClassMemberStore) ListByClass(ctx context.Context, classID model.ClassID, at time.Time) ([]*model.ClassMember, error) {
	query := s.query.Where(sq.Eq{
		"class_members.class_id":    classID,
		"class_members.archived_at": nil,
	})
	if !at.IsZero() {
		activeAt := model.TimeUTC(at)
		query = query.Where(sq.LtOrEq{"class_members.start_at": activeAt}).
			Where("(class_members.end_at IS NULL OR class_members.end_at > ?)", activeAt)
	}

	return s.selectMembers(ctx, query.OrderBy("class_members.user_id", "class_members.id"))
}

// ListActiveByUser returns the unarchived class memberships of userID active at
// at.
func (s SQLClassMemberStore) ListActiveByUser(ctx context.Context, userID model.UserID, at time.Time) ([]*model.ClassMember, error) {
	activeAt := model.TimeUTC(at)
	return s.selectMembers(ctx, s.query.Where(sq.Eq{
		"class_members.user_id":     userID,
		"class_members.archived_at": nil,
	}).Where(sq.LtOrEq{"class_members.start_at": activeAt}).
		Where("(class_members.end_at IS NULL OR class_members.end_at > ?)", activeAt).
		OrderBy("class_members.academic_period_id", "class_members.id"))
}

func (s SQLClassMemberStore) End(
	ctx context.Context,
	input *store.ClassMemberEnd,
) (*model.ClassMember, error) {
	if input == nil ||
		(input.Notice == nil && input.Command == nil) ||
		!input.ID.IsValid() ||
		input.ExpectedRevision <= 0 ||
		(input.Notice != nil && input.Recipient == nil) ||
		input.EndAt.IsZero() ||
		!input.AuditEventID.IsValid() ||
		input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("class_member", "end", nil)
	}

	execute := func(ctx context.Context, tx *sqlxTxWrapper) (*classMemberMutationResult, error) {
		var row classMemberRow
		if err := tx.GetBuilder(ctx, &row, s.query.Where(sq.Eq{
			"class_members.id":          input.ID,
			"class_members.archived_at": nil,
		})); err != nil {
			return nil, translateError("class_member", input.ID.String(), err)
		}

		current, modelErr := row.model()
		if modelErr != nil {
			return nil, modelErr
		}

		if current.EndsAt.Valid {
			if input.Command == nil {
				return nil, store.NewErrConflict("class_member", "revision", nil)
			}

			if err := completeAdministrativeNoOpAudit(
				ctx,
				tx,
				input.AuditEventID,
				input.AuditAt,
				"class_member_id",
				current.ID.String(),
			); err != nil {
				return nil, err
			}

			return &classMemberMutationResult{Enrollment: &store.ClassEnrollmentResult{Membership: current}, NoOp: true}, nil
		}

		if input.Notice == nil {
			return nil, store.NewErrInvalidInput("class_member", "transition_notice", nil)
		}

		userID, parseErr := model.ParseUserID(row.UserID)
		if parseErr != nil {
			return nil, invalidPersistedState("class_member", "user_id", parseErr)
		}
		if err := lockClassMemberNoticeRecipient(ctx, tx, userID, input.Recipient, input.Notice); err != nil {
			return nil, err
		}
		if err := lockClassEnrollment(ctx, tx, row.UserID, row.AcademicPeriodID); err != nil {
			return nil, err
		}

		payloadKeyID, err := validateClassMemberTransitionMail(
			input.Notice,
			model.UserID(row.UserID),
			model.TimeUTC(input.EndAt),
			model.MailTemplateAcademicClassEnrollmentEnded,
		)
		if err != nil {
			return nil, err
		}

		if payloadKeyID != "" {
			if requireErr := requireMailPayloadPrimary(ctx, tx, payloadKeyID); requireErr != nil {
				return nil, requireErr
			}
		}

		ended, err := s.endClassMember(ctx, tx, input.ID, input.ExpectedRevision, input.EndAt)
		if err != nil {
			return nil, err
		}
		if err := insertRecoveryMail(ctx, tx, input.Notice.Occurrence, input.Notice.Delivery, input.Notice.Job, payloadKeyID); err != nil {
			return nil, fmt.Errorf("insert Class enrollment-ended mail: %w", err)
		}

		encoded, appErr := model.EncodeAuditData(ended.Auditable())
		if appErr != nil {
			return nil, appErr
		}
		if _, err := completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", encoded, input.AuditAt); err != nil {
			return nil, fmt.Errorf("complete class member end audit: %w", err)
		}

		if err := recordClassMembershipChanged(ctx, tx, ended.UserID, ended.ClassID); err != nil {
			return nil, err
		}
		return &classMemberMutationResult{Enrollment: &store.ClassEnrollmentResult{Membership: ended}}, nil
	}
	if input.Command == nil {
		result, err := runSQLTransaction(ctx, s.GetMaster().Begin, "class member audited end", execute)
		if err != nil {
			return nil, err
		}

		input.NoOp = result.NoOp
		return result.Enrollment.Membership, nil
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, "idempotent class member end", idempotentMutation[*classMemberMutationResult]{
		command:       input.Command,
		auditEventID:  input.AuditEventID,
		execute:       execute,
		encode:        encodeClassMemberMutationOutcome,
		decode:        decodeClassMemberMutationOutcome,
		hydrateReplay: s.hydrateClassMemberMutationOutcome,
		onboardingOutcome: func(value *classMemberMutationResult) (onboardingImportCommandResult, error) {
			return administrativeOnboardingOutcome(value.Enrollment.Membership.ID.String(), value.NoOp)
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, value *classMemberMutationResult, original string) error {
			return completeAdministrativeReplayAudit(
				ctx,
				tx,
				input.AuditEventID,
				input.AuditAt,
				"class_member_id",
				value.Enrollment.Membership.ID.String(),
				value.NoOp,
				original,
			)
		},
	})
	if err != nil {
		return nil, err
	}

	input.Replayed, input.NoOp = result.Replayed, result.Value.NoOp
	return result.Value.Enrollment.Membership, nil
}

func lockClassMemberNoticeRecipient(
	ctx context.Context,
	tx *sqlxTxWrapper,
	userID model.UserID,
	prepared *model.User,
	notice *store.PreparedMail,
) error {
	return lockPreparedMailRecipient(ctx, tx, "class_member", userID, prepared, notice)
}

func lockPreparedMailRecipient(
	ctx context.Context,
	tx *sqlxTxWrapper,
	resource string,
	userID model.UserID,
	prepared *model.User,
	notice *store.PreparedMail,
) error {
	current, err := lockMailRecipientUser(ctx, tx, userID)
	if err != nil {
		return err
	}
	if !sameMailRecipient(current, prepared) {
		return store.NewErrConflict(resource, resource+"_recipient_changed", nil)
	}

	ineligibleNotice := notice != nil &&
		notice.Delivery != nil &&
		notice.Delivery.State == model.MailDeliverySuppressed &&
		notice.Delivery.PublicFailureCode == model.MailDeliveryRecipientIneligibleCode
	if current.IsActive() == ineligibleNotice {
		return store.NewErrConflict(resource, resource+"_recipient_changed", nil)
	}

	return nil
}

func validateClassMemberTransitionMail(
	prepared *store.PreparedMail,
	userID model.UserID,
	at time.Time,
	allowed ...model.MailTemplateKey,
) (string, error) {
	return validateRelationshipTransitionMail("class_member", prepared, userID, at, allowed...)
}

func validateRelationshipTransitionMail(
	resource string,
	prepared *store.PreparedMail,
	userID model.UserID,
	at time.Time,
	allowed ...model.MailTemplateKey,
) (string, error) {
	if prepared == nil ||
		prepared.Occurrence == nil ||
		prepared.Delivery == nil ||
		prepared.Job == nil ||
		!userID.IsValid() ||
		at.IsZero() ||
		prepared.Occurrence.Kind != model.MailOccurrenceAcademicAdministration ||
		prepared.Delivery.TargetUserID != userID ||
		prepared.Delivery.TargetInvitationID.IsValid() ||
		prepared.Job.Type != model.JobTypeMailDeliver ||
		!prepared.Occurrence.CreatedAt.Equal(model.TimeUTC(at)) ||
		prepared.Delivery.Deadline.Sub(prepared.Delivery.CreatedAt) != 72*time.Hour {
		return "", store.NewErrInvalidInput(resource, "transition_notice", nil)
	}

	key := prepared.Occurrence.TemplateKey
	allowedKey := false
	for _, candidate := range allowed {
		if key == candidate {
			allowedKey = true
			break
		}
	}

	if !allowedKey || prepared.Delivery.TemplateKey != key {
		return "", store.NewErrInvalidInput(resource, "transition_notice", nil)
	}
	if err := validateRecoveryMail(prepared.Occurrence, prepared.Delivery, prepared.Job); err != nil {
		return "", err
	}

	payloadKeyID, err := mailPayloadKeyID(prepared.Delivery.EncryptedPayload)
	if err != nil {
		return "", store.NewErrInvalidInput("mail_delivery", "encrypted_payload", err)
	}

	return payloadKeyID, nil
}

func (s SQLClassMemberStore) endClassMember(
	ctx context.Context,
	executor sqlxExecutor,
	id model.ClassMemberID,
	expectedRevision int64,
	endAt time.Time,
) (*model.ClassMember, error) {
	var row classMemberRow
	if err := executor.GetBuilder(ctx, &row, s.query.Where(sq.Eq{
		"class_members.id":          id,
		"class_members.archived_at": nil,
	})); err != nil {
		return nil, translateError("class_member", id.String(), err)
	}

	current, err := row.model()
	if err != nil {
		return nil, err
	}
	if current.Revision != expectedRevision {
		return nil, store.NewErrConflict("class_member", "class_member_changed", nil)
	}

	endAt = model.TimeUTC(endAt)
	if !endAt.After(current.StartsAt) || (current.EndsAt.Valid && !endAt.Before(current.EndsAt.Time)) {
		return nil, store.NewErrConflict("class_member", "class_member_end_time", nil)
	}

	at := model.TimeUTC(endAt)
	audienceRevisions, err := advanceClassMailAudienceRevisions(ctx, executor, current.ClassID)
	if err != nil {
		return nil, err
	}

	// The effective end may precede the row's creation or last update: a
	// backdated relationship, or a peer node's clock. The modification
	// time never moves backwards; the revision guard keeps current.UpdatedAt
	// exact.
	result, err := executor.Exec(
		ctx,
		`
		UPDATE class_members
		SET updated_at = GREATEST(updated_at, ?), end_at = ?, revision = revision + 1,
			mail_audience_revision = ?
		WHERE id = ?
			AND archived_at IS NULL
			AND revision = ?`,
		at,
		at,
		audienceRevisions[current.ClassID],
		id,
		expectedRevision,
	)
	if err != nil {
		return nil, fmt.Errorf("end class member: %w", err)
	}
	if err := requireAffected(result, "class_member", id.String()); err != nil {
		return nil, err
	}

	current.UpdatedAt = latestTime(current.UpdatedAt, at)
	current.EndsAt = model.OptionalTimeFrom(endAt)
	current.Revision = expectedRevision + 1
	return current, nil
}

func advanceClassMailAudienceRevisions(
	ctx context.Context,
	executor sqlxExecutor,
	classIDs ...model.ClassID,
) (map[model.ClassID]int64, error) {
	unique := make(map[model.ClassID]struct{}, len(classIDs))
	ordered := make([]string, 0, len(classIDs))
	for _, classID := range classIDs {
		if !classID.IsValid() {
			return nil, store.NewErrInvalidInput("class", "mail_audience_revision", nil)
		}
		if _, exists := unique[classID]; exists {
			continue
		}

		unique[classID] = struct{}{}
		ordered = append(ordered, classID.String())
	}

	sort.Strings(ordered)
	result := make(map[model.ClassID]int64, len(ordered))
	for _, rawID := range ordered {
		var revision int64
		if err := executor.Get(ctx, &revision, `UPDATE classes
			SET mail_audience_revision = mail_audience_revision + 1
			WHERE id = ?
			RETURNING mail_audience_revision`, rawID); err != nil {
			return nil, fmt.Errorf("advance Class mail audience revision: %w", translateError("class", rawID, err))
		}

		result[model.ClassID(rawID)] = revision
	}

	return result, nil
}

// lockCandidateUser locks the user row that a candidate-scoped advisory fence
// names before the fence itself. Invitation acceptance locks the user first and
// then the attempt admission, class-enrollment, or class lifecycle lock; every
// other path that takes one of those for the user takes the same order, so no
// side can hold a fence while waiting for the row.
func lockCandidateUser(ctx context.Context, executor sqlxExecutor, userID string) error {
	if _, err := executor.Exec(ctx, `SELECT 1 FROM users WHERE id = ? FOR SHARE`, userID); err != nil {
		return fmt.Errorf("lock candidate User: %w", err)
	}
	return nil
}

func lockClassEnrollment(ctx context.Context, executor sqlxExecutor, userID, periodID string) error {
	if err := lockAdvisory(ctx, executor, advisoryLockKey("class-enrollment", userID, periodID)); err != nil {
		return fmt.Errorf("lock class enrollment: %w", err)
	}
	return nil
}

func (s SQLClassMemberStore) selectMembers(
	ctx context.Context,
	query sq.SelectBuilder,
) ([]*model.ClassMember, error) {
	rows := []classMemberRow{}
	if err := s.GetMaster().SelectBuilder(ctx, &rows, query); err != nil {
		return nil, fmt.Errorf("list class members: %w", err)
	}
	result := make([]*model.ClassMember, 0, len(rows))
	for _, row := range rows {
		member, err := row.model()
		if err != nil {
			return nil, err
		}
		result = append(result, member)
	}
	return result, nil
}

func newClassMemberRow(m *model.ClassMember) classMemberRow {
	return classMemberRow{
		ID:               m.ID.String(),
		CreatedAt:        UTCTime(m.CreatedAt),
		UpdatedAt:        UTCTime(m.UpdatedAt),
		ArchivedAt:       NullTimeFromOptional(m.ArchivedAt),
		ClassID:          m.ClassID.String(),
		Revision:         m.Revision,
		AcademicPeriodID: m.AcademicPeriodID.String(),
		UserID:           m.UserID.String(),
		StartAt:          UTCTime(m.StartsAt),
		EndAt:            NullTimeFromOptional(m.EndsAt),
	}
}

func (r classMemberRow) model() (*model.ClassMember, error) {
	id, err := parsePersistedID("class_member", "id", r.ID, model.ParseClassMemberID)
	if err != nil {
		return nil, err
	}

	classID, err := parsePersistedID("class_member", "class_id", r.ClassID, model.ParseClassID)
	if err != nil {
		return nil, err
	}

	periodID, err := parsePersistedID("class_member", "academic_period_id", r.AcademicPeriodID, model.ParseAcademicPeriodID)
	if err != nil {
		return nil, err
	}

	userID, err := parsePersistedID("class_member", "user_id", r.UserID, model.ParseUserID)
	if err != nil {
		return nil, err
	}

	value := &model.ClassMember{
		ID:               id,
		CreatedAt:        r.CreatedAt.UTC(),
		UpdatedAt:        r.UpdatedAt.UTC(),
		ArchivedAt:       OptionalTimeFromNullTime(r.ArchivedAt),
		ClassID:          classID,
		Revision:         r.Revision,
		AcademicPeriodID: periodID,
		UserID:           userID,
		StartsAt:         r.StartAt.UTC(),
		EndsAt:           OptionalTimeFromNullTime(r.EndAt),
	}
	if err := validatePersistedModel("class_member", value); err != nil {
		return nil, err
	}

	return value, nil
}

var _ store.ClassMemberStore = (*SQLClassMemberStore)(nil)

func (s SQLClassMemberStore) ListPageByClass(ctx context.Context, options store.ClassMemberPageOptions) (*store.ClassMemberPage, error) {
	if !validClassMemberPageOptions(options) {
		return nil, store.NewErrInvalidInput("class_member", "page", nil)
	}

	query := orderMembershipPage(filterClassMemberPage(s.query, options), "class_members", options.MembershipPageKeyset, options.AfterID.String())
	members, err := s.selectMembers(ctx, query.Limit(uint64(options.Limit+1))) //nolint:gosec // G115: validClassMemberPageOptions bounds Limit to 1..200.
	if err != nil {
		return nil, err
	}

	more := len(members) > options.Limit
	if more {
		members = members[:options.Limit]
	}

	return &store.ClassMemberPage{Members: members, HasMore: more}, nil
}

// CountPageByClass counts through the same filter as ListPageByClass,
// without its keyset, order, or limit, reading at most one row past maximum.
func (s SQLClassMemberStore) CountPageByClass(ctx context.Context, options store.ClassMemberPageOptions, maximum int) (int, error) {
	options.MembershipPageKeyset, options.AfterID, options.Limit = store.MembershipPageKeyset{}, "", 1
	if !validClassMemberPageOptions(options) || !store.ValidCountMaximum(maximum) {
		return 0, store.NewErrInvalidInput("class_member", "count", nil)
	}

	return countBounded(ctx, s.GetMaster(), filterClassMemberPage(sq.Select("class_members.id").From("class_members"), options), maximum, "class members")
}

// CountCurrentByClasses counts each class's current memberships through the
// current-member index, reading at most one row past maximum per class.
func (s SQLClassMemberStore) CountCurrentByClasses(
	ctx context.Context,
	classIDs []model.ClassID,
	at time.Time,
	maximum int,
) ([]store.ClassStudentCount, error) {
	if len(classIDs) > store.MaximumClassStudentCountClasses || at.IsZero() || !store.ValidCountMaximum(maximum) || !validVisibilityIDs(classIDs) {
		return nil, store.NewErrInvalidInput("class_member", "count", nil)
	}
	if len(classIDs) == 0 {
		return []store.ClassStudentCount{}, nil
	}

	at = model.TimeUTC(at)
	rows := []struct {
		ClassID string `db:"class_id"`
		Count   int    `db:"count"`
	}{}
	if err := s.GetMaster().Select(ctx, &rows, `
		SELECT classes.id AS class_id, counted.count
		FROM unnest(?::text[]) AS classes(id)
		CROSS JOIN LATERAL (
			SELECT LEAST(count(*), `+strconv.Itoa(maximum)+`) AS count
			FROM (
				SELECT 1
				FROM class_members
				WHERE class_members.class_id = classes.id
					AND class_members.archived_at IS NULL
					AND class_members.start_at <= ?
					AND (class_members.end_at IS NULL OR class_members.end_at > ?)
				LIMIT `+strconv.Itoa(maximum+1)+`
			) bounded
		) counted
		WHERE counted.count > 0`,
		pq.Array(idStrings(classIDs)), at, at,
	); err != nil {
		return nil, fmt.Errorf("count current class members: %w", err)
	}

	counts := make([]store.ClassStudentCount, 0, len(rows))
	for _, row := range rows {
		counts = append(counts, store.ClassStudentCount{ClassID: model.ClassID(row.ClassID), Count: row.Count})
	}
	return counts, nil
}

// filterClassMemberPage applies every ListPageByClass filter but the keyset:
// the class, unarchived memberships, and the effective instant.
func filterClassMemberPage(query sq.SelectBuilder, options store.ClassMemberPageOptions) sq.SelectBuilder {
	query = query.Where(sq.Eq{"class_members.class_id": options.ClassID.String(), "class_members.archived_at": nil})
	if !options.ActiveAt.IsZero() {
		at := model.TimeUTC(options.ActiveAt)
		query = query.Where(sq.LtOrEq{"class_members.start_at": at}).
			Where("(class_members.end_at IS NULL OR class_members.end_at > ?)", at)
	}
	if term := strings.TrimSpace(options.Query); term != "" {
		pattern := directorySearchPattern(term)
		institutionFields := ""
		args := []any{pattern}
		if options.QueryMatchesEmail {
			institutionFields = " OR search_users.username ILIKE ? ESCAPE '!' OR search_users.email ILIKE ? ESCAPE '!'"
			args = append(args, pattern, pattern)
		}
		query = query.Where(`EXISTS (
			SELECT 1 FROM users search_users
			WHERE search_users.id = class_members.user_id
				AND search_users.archived_at IS NULL
				AND (
					search_users.display_name ILIKE ? ESCAPE '!'`+institutionFields+`
				)
		)`, args...)
	}
	if options.ExcludeDisabledUsers {
		query = query.Where(`EXISTS (
			SELECT 1 FROM users
			WHERE users.id = class_members.user_id AND users.disabled_at IS NULL
		)`)
	}
	return query
}

// ListTransfers reads every listed membership in one statement.
func (s SQLClassMemberStore) ListTransfers(
	ctx context.Context,
	memberIDs []model.ClassMemberID,
	visibility store.ClassVisibilityScope,
) ([]store.ClassMemberTransfer, error) {
	if len(memberIDs) > store.MaximumClassStudentCountClasses || !validVisibilityIDs(memberIDs) ||
		!validVisibilityIDs(visibility.AcademicUnitRootIDs) || !validVisibilityIDs(visibility.ClassIDs) {
		return nil, store.NewErrInvalidInput("class_member", "transfers", nil)
	}
	if len(memberIDs) == 0 {
		return []store.ClassMemberTransfer{}, nil
	}

	rows := []struct {
		ClassMemberID string    `db:"class_member_id"`
		ToClassID     string    `db:"to_class_id"`
		ToClassName   string    `db:"to_class_name"`
		At            time.Time `db:"transfer_at"`
	}{}
	query := filterClassVisibility(sq.Select(
		"DISTINCT ON (ended.id) ended.id AS class_member_id",
		"next.class_id AS to_class_id",
		"classes.display_name AS to_class_name",
		"ended.end_at AS transfer_at",
	).From("class_members ended").
		Join(`class_members next ON next.user_id = ended.user_id
			AND next.start_at = ended.end_at
			AND next.class_id <> ended.class_id
			AND next.archived_at IS NULL`).
		Join("classes ON classes.id = next.class_id").
		Where("ended.id = ANY(?)", pq.Array(idStrings(memberIDs))).
		Where("ended.archived_at IS NULL AND ended.end_at IS NOT NULL"), visibility).
		OrderBy("ended.id", "next.id")
	if err := s.GetMaster().SelectBuilder(ctx, &rows, query); err != nil {
		return nil, fmt.Errorf("list class member transfers: %w", err)
	}

	transfers := make([]store.ClassMemberTransfer, 0, len(rows))
	for _, row := range rows {
		transfers = append(transfers, store.ClassMemberTransfer{
			ClassMemberID: model.ClassMemberID(row.ClassMemberID),
			ToClassID:     model.ClassID(row.ToClassID),
			ToClassName:   row.ToClassName,
			At:            row.At.UTC(),
		})
	}
	return transfers, nil
}

func validClassMemberPageOptions(options store.ClassMemberPageOptions) bool {
	return options.ClassID.IsValid() &&
		options.Limit >= 1 &&
		options.Limit <= 200 &&
		(options.AfterID.IsZero() || options.AfterID.IsValid()) &&
		validMembershipPageKeyset(options.MembershipPageKeyset, !options.AfterID.IsZero())
}

// SeedEnroll is an unaudited fixture write for conformance and integration tests.
// Production code never calls it; an architecture test enforces that.
func (s SQLClassMemberStore) SeedEnroll(
	ctx context.Context,
	member *model.ClassMember,
) (*store.ClassEnrollmentResult, error) {
	if member == nil || !member.ID.IsZero() || !member.ClassID.IsValid() || !member.UserID.IsValid() {
		return nil, store.NewErrInvalidInput("class_member", "value", nil)
	}
	id, err := model.ParseClassMemberID(model.NewID())
	if err != nil {
		return nil, err
	}
	candidate := *member
	// AcademicPeriodID is filled from the class inside enroll before Validate.
	candidate.PrepareCreate(id, model.NowUTC())
	return s.enroll(ctx, &candidate, "", time.Time{})
}

// SeedEnd is an unaudited fixture write for conformance and integration tests.
// Production code never calls it; an architecture test enforces that.
func (s SQLClassMemberStore) SeedEnd(ctx context.Context, input *store.ClassMemberSeedEnd) (*model.ClassMember, error) {
	id := input.ID
	expectedRevision := input.ExpectedRevision
	endAt := input.EndAt
	if !id.IsValid() || expectedRevision <= 0 || endAt.IsZero() {
		return nil, store.NewErrInvalidInput("class_member", "end", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "class member end", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*model.ClassMember, error) {
		var row classMemberRow
		if err := tx.GetBuilder(ctx, &row, s.query.Where(sq.Eq{
			"class_members.id":          id,
			"class_members.archived_at": nil,
		})); err != nil {
			return nil, translateError("class_member", id.String(), err)
		}

		if err := lockClassEnrollment(ctx, tx, row.UserID, row.AcademicPeriodID); err != nil {
			return nil, err
		}

		return s.endClassMember(ctx, tx, id, expectedRevision, endAt)
	})
}
