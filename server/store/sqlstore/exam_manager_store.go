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

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type examManagerRow struct {
	ExamID          string    `db:"exam_id"`
	UserID          string    `db:"user_id"`
	GrantedByUserID string    `db:"granted_by_user_id"`
	GrantedAt       time.Time `db:"granted_at"`
	IsCreator       bool      `db:"is_creator"`
	IsOwner         bool      `db:"is_owner"`
}

type examManagerOutcome struct {
	Exam    examDocument        `json:"exam"`
	Manager examManagerDocument `json:"manager"`
}

// examManagerDocument spells model.ExamManager inside a persisted outcome.
type examManagerDocument struct {
	ExamID          model.ExamID `json:"exam_id"`
	UserID          model.UserID `json:"user_id"`
	GrantedByUserID model.UserID `json:"granted_by_user_id"`
	GrantedAt       time.Time    `json:"granted_at"`
}

func (examManagerOutcome) outcomeDocument() {}

func (s SQLExamAuthoringStore) ListManagers(ctx context.Context, options store.ExamManagerListOptions) ([]store.ExamManagerSummary, error) {
	if !options.ExamID.IsValid() ||
		options.Limit < 1 ||
		options.Limit > 201 ||
		(options.BeforeGrantedAt.IsZero() != options.BeforeUserID.IsZero()) {
		return nil, store.NewErrInvalidInput("exam_manager", "list_options", nil)
	}

	query := `SELECT m.exam_id, m.user_id, m.granted_by_user_id, m.granted_at,
			(m.user_id = e.creator_user_id) AS is_creator, (m.user_id = e.owner_user_id) AS is_owner
		FROM exam_managers m
		JOIN exams e ON e.id = m.exam_id
		WHERE m.exam_id = ? AND e.copying_until IS NULL`
	args := []any{options.ExamID.String()}
	var cursor *keysetCursor
	if !options.BeforeGrantedAt.IsZero() {
		cursor = &keysetCursor{model.TimeUTC(options.BeforeGrantedAt), options.BeforeUserID.String()}
	}
	order := keysetOrder{first: "m.granted_at", second: "m.user_id", descending: true}
	query, args = order.appendPage(query, args, cursor, options.Limit)
	rows, err := list[examManagerRow](ctx, s.GetMaster(), "exam_manager", options.ExamID.String(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("list Exam Managers: %w", err)
	}

	items := make([]store.ExamManagerSummary, 0, len(rows))
	for _, row := range rows {
		manager, err := row.manager()
		if err != nil {
			return nil, err
		}

		items = append(items, store.ExamManagerSummary{Manager: *manager, IsCreator: row.IsCreator, IsOwner: row.IsOwner})
	}

	return items, nil
}

func (s SQLExamAuthoringStore) AddManager(
	ctx context.Context,
	input *store.ExamManagerMutation,
	command *store.CommandIdempotency,
) (*store.ExamManagerCommandResult, error) {
	return s.runManagerMutation(ctx, "Exam Manager addition", input, command, true, addExamManager)
}

func (s SQLExamAuthoringStore) RemoveManager(
	ctx context.Context,
	input *store.ExamManagerMutation,
	command *store.CommandIdempotency,
) (*store.ExamManagerCommandResult, error) {
	return s.runManagerMutation(ctx, "Exam Manager removal", input, command, false, removeExamManager)
}

func (s SQLExamAuthoringStore) TransferOwner(
	ctx context.Context,
	input *store.ExamManagerMutation,
	command *store.CommandIdempotency,
) (*store.ExamManagerCommandResult, error) {
	return s.runManagerMutation(ctx, "Exam ownership transfer", input, command, true, transferExamOwner)
}

// executeManagerMutation changes who manages or owns the exam and returns the
// manager it concerned. runManagerMutation saves the exam.
type executeManagerMutation func(context.Context, *sqlxTxWrapper, *store.ExamManagerMutation, *lockedExam) (*model.ExamManager, error)

func (s SQLExamAuthoringStore) runManagerMutation(
	ctx context.Context,
	label string,
	input *store.ExamManagerMutation,
	command *store.CommandIdempotency,
	targetBecomesManager bool,
	execute executeManagerMutation,
) (*store.ExamManagerCommandResult, error) {
	if input == nil ||
		!input.ExamID.IsValid() ||
		!input.Authority.IsFor(model.ActionExamManage) ||
		!input.TargetUserID.IsValid() ||
		input.ExpectedRevision < 1 ||
		!input.AuditEventID.IsValid() ||
		command == nil {
		return nil, store.NewErrInvalidInput("exam_manager", "mutation", nil)
	}

	result, err := runIdempotentMutation(ctx, s.SQLStore, label, idempotentMutation[*store.ExamManagerCommandResult]{
		command:      command,
		auditEventID: input.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamManagerCommandResult, error) {
			if targetBecomesManager {
				// Admission to an exam locks the candidate before the exam too.
				if err := lockCandidateUser(ctx, tx, input.TargetUserID.String()); err != nil {
					return nil, err
				}
				if err := lockExamManagerCandidateFence(ctx, tx, input.TargetUserID); err != nil {
					return nil, err
				}
			}
			return changeActiveExam(ctx, tx, input.ExamID, input.Authority, lockExamToChange, func(exam *lockedExam) (*store.ExamManagerCommandResult, error) {
				if exam.Revision != input.ExpectedRevision {
					return nil, store.NewErrConflict("exam", "exam_revision", nil)
				}
				if targetBecomesManager {
					if err := requireExamManagerEligible(ctx, tx, exam.Exam, input.TargetUserID); err != nil {
						return nil, err
					}
				}
				manager, err := execute(ctx, tx, input, exam)
				if err != nil {
					return nil, err
				}
				return completeExamManagerMutation(ctx, tx, exam, manager, input)
			})
		},
		encode: func(result *store.ExamManagerCommandResult) ([]byte, error) {
			return encodeOutcome(examManagerOutcome{Exam: newExamDocument(result.Exam), Manager: examManagerDocument{
				ExamID:          result.Manager.ExamID,
				UserID:          result.Manager.UserID,
				GrantedByUserID: result.Manager.GrantedByUserID,
				GrantedAt:       result.Manager.GrantedAt,
			}})
		},
		decode: func(data []byte) (*store.ExamManagerCommandResult, error) {
			var outcome examManagerOutcome
			if decodeErr := decodeOutcome(data, &outcome); decodeErr != nil {
				return nil, decodeErr
			}

			exam, examErr := outcome.Exam.model()
			if examErr != nil {
				return nil, fmt.Errorf("decode Exam Manager outcome Exam: %w", examErr)
			}

			manager := &model.ExamManager{
				ExamID:          outcome.Manager.ExamID,
				UserID:          outcome.Manager.UserID,
				GrantedByUserID: outcome.Manager.GrantedByUserID,
				GrantedAt:       outcome.Manager.GrantedAt,
			}
			if validateErr := manager.Validate(); validateErr != nil {
				return nil, fmt.Errorf("decode Exam Manager outcome relationship: %w", validateErr)
			}

			return &store.ExamManagerCommandResult{Exam: exam, Manager: manager}, nil
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, result *store.ExamManagerCommandResult, originalAuditID string) error {
			return completeCommandAuditNow(ctx, tx, input.AuditEventID, commandAudit{result: map[string]any{
				"exam_id":                 result.Exam.ID.String(),
				"user_id":                 result.Manager.UserID.String(),
				"exam_revision":           result.Exam.Revision,
				"idempotency_replayed":    true,
				"original_audit_event_id": originalAuditID,
			}})
		},
	})
	if err != nil {
		return nil, err
	}

	result.Value.Replayed = result.Replayed
	return result.Value, nil
}

func addExamManager(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamManagerMutation, exam *lockedExam) (*model.ExamManager, error) {
	manager, err := model.NewExamManager(exam.ID, input.TargetUserID, input.Authority.UserID(), exam.at)
	if err != nil {
		return nil, store.NewErrInvalidInput("exam_manager", "value", nil).Wrap(err)
	}
	if _, err = tx.Exec(
		ctx,
		`INSERT INTO exam_managers (exam_id, user_id, granted_by_user_id, granted_at)
		VALUES (?, ?, ?, ?)`,
		manager.ExamID.String(),
		manager.UserID.String(),
		manager.GrantedByUserID.String(),
		manager.GrantedAt,
	); err != nil {
		translated := translateError("exam_manager", manager.UserID.String(), err)
		var conflict *store.ErrConflict
		if errors.As(translated, &conflict) && conflict.Constraint == "exam_managers_pkey" {
			return nil, store.NewErrConflict("exam_manager", "exam_manager_exists", nil)
		}
		return nil, fmt.Errorf("add Exam Manager: %w", translated)
	}
	return manager, insertExamManagerMail(ctx, tx, input.Notices,
		[]examManagerMailExpectation{{userID: input.TargetUserID, key: model.MailTemplateExamManagerAdded}})
}

func removeExamManager(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamManagerMutation, exam *lockedExam) (*model.ExamManager, error) {
	manager, err := getExamManager(ctx, tx, exam.ID, input.TargetUserID)
	if err != nil {
		return nil, err
	}
	if exam.OwnerUserID == input.TargetUserID {
		return nil, store.NewErrConflict("exam_manager", "exam_owner_manager", nil)
	}
	if _, err = tx.Exec(ctx, `DELETE FROM exam_managers
		WHERE exam_id = ?
			AND user_id = ?`, exam.ID.String(), input.TargetUserID.String()); err != nil {
		return nil, fmt.Errorf("remove Exam Manager: %w", err)
	}
	return manager, insertExamManagerMail(ctx, tx, input.Notices,
		[]examManagerMailExpectation{{userID: input.TargetUserID, key: model.MailTemplateExamManagerRemoved}})
}

func transferExamOwner(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamManagerMutation, exam *lockedExam) (*model.ExamManager, error) {
	if exam.OwnerUserID == input.TargetUserID {
		return nil, store.NewErrConflict("exam", "exam_owner_no_changes", nil)
	}
	manager, err := getExamManager(ctx, tx, exam.ID, input.TargetUserID)
	if err != nil {
		return nil, err
	}
	previousOwnerID := exam.OwnerUserID
	exam.OwnerUserID = input.TargetUserID
	return manager, insertExamManagerMail(ctx, tx, input.Notices, []examManagerMailExpectation{
		{userID: previousOwnerID, key: model.MailTemplateExamOwnershipTransferredFromYou},
		{userID: input.TargetUserID, key: model.MailTemplateExamOwnershipTransferredToYou},
	})
}

type examManagerMailExpectation struct {
	userID model.UserID
	key    model.MailTemplateKey
}

func insertExamManagerMail(
	ctx context.Context,
	tx *sqlxTxWrapper,
	notices []store.ExamManagerMail,
	expected []examManagerMailExpectation,
) error {
	if len(notices) != len(expected) {
		return store.NewErrInvalidInput("exam_manager", "mail_count", nil)
	}

	seenUsers := make(map[model.UserID]struct{}, len(expected))
	for index, expectation := range expected {
		notice := notices[index]
		if _, exists := seenUsers[expectation.userID]; exists ||
			notice.Occurrence == nil ||
			notice.Delivery == nil ||
			notice.Job == nil ||
			notice.Occurrence.Kind != model.MailOccurrenceExamManagement ||
			notice.Occurrence.TemplateKey != expectation.key ||
			notice.Occurrence.ActorUserID != expectation.userID ||
			notice.Delivery.TargetUserID != expectation.userID ||
			notice.Delivery.TemplateKey != expectation.key ||
			notice.Job.Type != model.JobTypeMailDeliver ||
			notice.Delivery.Deadline.Sub(notice.Delivery.CreatedAt) != 72*time.Hour {
			return store.NewErrInvalidInput("exam_manager", "mail", nil)
		}

		seenUsers[expectation.userID] = struct{}{}
		if err := validateRecoveryMail(notice.Occurrence, notice.Delivery, notice.Job); err != nil {
			return err
		}

		payloadKeyID, err := mailPayloadKeyID(notice.Delivery.EncryptedPayload)
		if err != nil {
			return store.NewErrInvalidInput("mail_delivery", "encrypted_payload", err)
		}

		if payloadKeyID != "" {
			if err = requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
				return err
			}
		}

		if err = insertRecoveryMail(ctx, tx, notice.Occurrence, notice.Delivery, notice.Job, payloadKeyID); err != nil {
			return fmt.Errorf("insert Exam Manager mail: %w", err)
		}
	}

	return nil
}

// requireExamManagerEligible refuses a manager who is sitting an attempt of the
// exam or is not a current member of its unit.
func requireExamManagerEligible(ctx context.Context, tx *sqlxTxWrapper, exam *model.Exam, userID model.UserID) error {
	var unresolved bool
	if err := tx.Get(
		ctx,
		&unresolved,
		`SELECT EXISTS(
			SELECT 1
			FROM exam_attempts
			WHERE exam_id = ?
				AND candidate_user_id = ?
				AND state IN ('ready', 'active', 'suspended')
		)`,
		exam.ID.String(),
		userID.String(),
	); err != nil {
		return fmt.Errorf("inspect target User unresolved Exam Attempt: %w", err)
	}

	if unresolved {
		return store.NewErrConflict("exam_manager", "exam_manager_candidate_conflict", nil)
	}

	var memberships []struct {
		Start time.Time    `db:"start_at"`
		End   sql.NullTime `db:"end_at"`
	}
	if err := tx.Select(ctx, &memberships, `SELECT m.start_at, m.end_at
		FROM users u
		JOIN academic_unit_members m ON m.user_id = u.id
		WHERE u.id = ?
			AND u.archived_at IS NULL
			AND u.disabled_at IS NULL
			AND m.academic_unit_id = ?
			AND m.archived_at IS NULL
		ORDER BY m.id FOR SHARE OF u, m`, userID.String(), exam.AcademicUnitID.String()); err != nil {
		return fmt.Errorf("lock Exam Manager eligibility: %w", err)
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	for _, membership := range memberships {
		if !at.Before(membership.Start) && (!membership.End.Valid || at.Before(membership.End.Time)) {
			return nil
		}
	}
	return store.NewErrConflict("exam_manager", "exam_manager_ineligible", nil)
}

func lockExamManagerCandidateFence(ctx context.Context, tx *sqlxTxWrapper, userID model.UserID) error {
	lockKey := advisoryLockKey("exam-attempt-admission", userID.String())
	if err := lockAdvisory(ctx, tx, lockKey); err != nil {
		return fmt.Errorf("lock Exam Manager candidate fence: %w", err)
	}
	return nil
}

func getExamManager(ctx context.Context, tx *sqlxTxWrapper, examID model.ExamID, userID model.UserID) (*model.ExamManager, error) {
	var row examManagerRow
	if err := tx.Get(ctx, &row, `SELECT exam_id, user_id, granted_by_user_id, granted_at,
			false AS is_creator, false AS is_owner
		FROM exam_managers
		WHERE exam_id = ?
			AND user_id = ?`, examID.String(), userID.String()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.NewErrConflict("exam_manager", "exam_manager_missing", nil)
		}
		return nil, fmt.Errorf("get Exam Manager: %w", err)
	}

	return row.manager()
}

func completeExamManagerMutation(
	ctx context.Context,
	tx *sqlxTxWrapper,
	exam *lockedExam,
	manager *model.ExamManager,
	input *store.ExamManagerMutation,
) (*store.ExamManagerCommandResult, error) {
	exam.UpdatedAt = latestTime(exam.UpdatedAt, exam.at)
	exam.Revision++
	if err := saveExam(ctx, tx, exam.Exam); err != nil {
		return nil, err
	}
	return &store.ExamManagerCommandResult{Exam: exam.Exam, Manager: manager},
		completeCommandAudit(ctx, tx, input.AuditEventID, exam.at, commandAudit{operation: "Exam management", result: map[string]any{
			"exam_id":       exam.ID.String(),
			"user_id":       manager.UserID.String(),
			"exam_revision": exam.Revision,
		}})
}

func (r examManagerRow) manager() (*model.ExamManager, error) {
	examID, err := model.ParseExamID(r.ExamID)
	if err != nil {
		return nil, invalidPersistedState("exam_manager", "exam_id", err)
	}
	userID, err := model.ParseUserID(r.UserID)
	if err != nil {
		return nil, invalidPersistedState("exam_manager", "user_id", err)
	}
	grantedBy, err := model.ParseUserID(r.GrantedByUserID)
	if err != nil {
		return nil, invalidPersistedState("exam_manager", "granted_by_user_id", err)
	}
	manager := &model.ExamManager{ExamID: examID, UserID: userID, GrantedByUserID: grantedBy, GrantedAt: model.TimeUTC(r.GrantedAt)}
	if err := manager.Validate(); err != nil {
		return nil, invalidPersistedState("exam_manager", "value", err)
	}
	return manager, nil
}
