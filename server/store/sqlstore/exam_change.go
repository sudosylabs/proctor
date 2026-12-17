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
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// lockedExam is an exam that the transaction holds, with the authority to act
// on it.
type lockedExam struct {
	*model.Exam
	// at is when the authority was found to hold. A change is made then.
	at        time.Time
	authority *lockedAuthority
}

type examLock string

const (
	// lockExamToChange is for a change to the exam, its draft, its managers or
	// its sittings. Such changes happen one at a time.
	lockExamToChange examLock = "FOR UPDATE"
	// lockExamToKeep is for work that only needs the exam to stay as it is.
	lockExamToKeep examLock = "FOR SHARE"
)

// lockExam locks the exam and what lets someone act on it, in the order every
// other change to exams, memberships and roles locks the same rows. Everything
// about the exam is read after its lock, so a change that this one waited for is
// seen.
//
// An exam that is still being copied does not exist yet for anyone, and nothing
// about an exam is said to someone who may no longer act on it.
func lockExam(ctx context.Context, tx *sqlxTxWrapper, examID model.ExamID, actor store.ExamAuthority, lock examLock) (*lockedExam, error) {
	authority, err := lockAuthority(ctx, tx, actor.Principal)
	if err != nil {
		return nil, err
	}
	return authority.lockExam(ctx, tx, examID, actor, lock)
}

// lockExam is the rest of lockExam, for a change that must lock other rows
// between the actor's credential and the exam.
func (a *lockedAuthority) lockExam(
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	actor store.ExamAuthority,
	lock examLock,
) (*lockedExam, error) {
	exam, err := lockExamRow(ctx, tx, examID, lock)
	if err != nil {
		return nil, err
	}
	if err = a.lockExamAction(ctx, tx, actor, examID, exam.AcademicUnitID); err != nil {
		return nil, err
	}
	at, err := a.requireNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	return &lockedExam{Exam: exam, at: at, authority: a}, nil
}

// lockExamRow locks an exam that exists. It proves no authority.
func lockExamRow(ctx context.Context, tx *sqlxTxWrapper, examID model.ExamID, lock examLock) (*model.Exam, error) {
	var row examRow
	if err := tx.Get(ctx, &row, `SELECT `+examColumns+` FROM exams e WHERE e.id = ? AND e.copying_until IS NULL `+string(lock), examID.String()); err != nil {
		return nil, translateError("exam", examID.String(), err)
	}
	return row.model()
}

// changeExam makes one change that someone was authorized to make to an exam.
//
// Their authority is judged before change runs and again after it: change may
// wait for locks of its own, and a session, role or membership can run out
// meanwhile. By the second time every lock is held, so only the commit is left.
func changeExam[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	actor store.ExamAuthority,
	lock examLock,
	change func(*lockedExam) (T, error),
) (T, error) {
	authority, err := lockAuthority(ctx, tx, actor.Principal)
	if err != nil {
		var none T
		return none, err
	}
	return changeExamWith(ctx, tx, authority, examID, actor, lock, change)
}

// changeExamWith is the rest of changeExam, for a change that must lock other
// rows between the actor's credential and the exam.
func changeExamWith[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	authority *lockedAuthority,
	examID model.ExamID,
	actor store.ExamAuthority,
	lock examLock,
	change func(*lockedExam) (T, error),
) (T, error) {
	var none T
	exam, err := authority.lockExam(ctx, tx, examID, actor, lock)
	if err != nil {
		return none, err
	}
	value, err := change(exam)
	if err != nil {
		return none, err
	}
	if _, err = authority.requireNow(ctx, tx); err != nil {
		return none, err
	}
	return value, nil
}

// changeActiveExam is changeExam for a change that an archived exam refuses.
func changeActiveExam[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	actor store.ExamAuthority,
	lock examLock,
	change func(*lockedExam) (T, error),
) (T, error) {
	return changeExam(ctx, tx, examID, actor, lock, func(exam *lockedExam) (T, error) {
		if err := exam.requireActive(); err != nil {
			var none T
			return none, err
		}
		return change(exam)
	})
}

// requireActive refuses a change that an archived exam does not allow.
func (e *lockedExam) requireActive() error {
	if e.IsArchived() {
		return store.NewErrConflict("exam", "exam_archived", nil)
	}
	return nil
}

// changeExamDraft changes a part of an active exam's draft that has rows of its
// own, if the draft is still at the revision the author saw. The change is made
// at the instant it is given.
func changeExamDraft[T any](
	ctx context.Context,
	tx *sqlxTxWrapper,
	examID model.ExamID,
	actor store.ExamAuthority,
	expectedRevision int64,
	change func(at time.Time) (T, error),
) (T, error) {
	return changeActiveExam(ctx, tx, examID, actor, lockExamToChange, func(exam *lockedExam) (T, error) {
		var none T
		draft, err := lockExamDraft(ctx, tx, examID, lockExamToChange)
		if err != nil {
			return none, err
		}
		if draft.DraftRevision != expectedRevision {
			return none, store.NewErrConflict("exam_draft", "exam_draft_revision", nil)
		}
		return change(exam.at)
	})
}

// lockExamDraft locks the draft of an exam that the transaction holds.
func lockExamDraft(ctx context.Context, tx *sqlxTxWrapper, examID model.ExamID, lock examLock) (examDraftRow, error) {
	var row examDraftRow
	if err := tx.Get(ctx, &row, `SELECT `+examDraftColumns+` FROM exam_drafts d WHERE d.exam_id = ? `+string(lock), examID.String()); err != nil {
		return row, translateError("exam_draft", examID.String(), err)
	}
	return row, nil
}

// advanceExamDraft records that a part of the draft changed and returns the
// revision that leaves it at. The transaction holds the draft.
func advanceExamDraft(ctx context.Context, tx *sqlxTxWrapper, examID model.ExamID, by model.UserID, at time.Time) (int64, error) {
	var revision int64
	if err := tx.Get(ctx, &revision, `UPDATE exam_drafts
		SET revision = revision + 1, updated_at = GREATEST(updated_at, ?), updated_by_user_id = ?
		WHERE exam_id = ?
		RETURNING revision`, at, by.String(), examID.String()); err != nil {
		return 0, fmt.Errorf("advance exam draft revision: %w", err)
	}
	return revision, nil
}

// saveExam writes what a change may alter of an exam that the transaction holds
// for change.
func saveExam(ctx context.Context, tx *sqlxTxWrapper, exam *model.Exam) error {
	result, err := tx.Exec(ctx, `UPDATE exams
		SET owner_user_id = ?, default_revision_id = ?, updated_at = ?, archived_at = ?, revision = ?
		WHERE id = ?`,
		exam.OwnerUserID.String(), nullableString(exam.DefaultRevisionID.String()), exam.UpdatedAt,
		NullTimeFromOptional(exam.ArchivedAt), exam.Revision, exam.ID.String())
	if err != nil {
		return fmt.Errorf("save exam: %w", translateError("exam", exam.ID.String(), err))
	}
	return requireAffected(result, "exam", exam.ID.String())
}
