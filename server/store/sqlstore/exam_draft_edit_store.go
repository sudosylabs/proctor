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

// examDraftEditOutcome is what a replayed draft edit returns. It holds no
// authored content: an outcome is smaller than the longest instructions.
type examDraftEditOutcome struct {
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
	Changed   bool      `json:"changed"`
}

func (examDraftEditOutcome) outcomeDocument() {}

func (s SQLExamAuthoringStore) EditDraft(
	ctx context.Context,
	edit *store.ExamDraftEdit,
	command *store.CommandIdempotency,
) (*store.ExamDraftEditReceipt, error) {
	if edit == nil ||
		!edit.ExamID.IsValid() ||
		!edit.ActorUserID.IsValid() ||
		edit.ExpectedRevision < 1 ||
		edit.Change == nil ||
		!edit.AuditEventID.IsValid() {
		return nil, store.NewErrInvalidInput("exam_draft", "edit", nil)
	}
	if !isPlainCommand(command) {
		return nil, store.NewErrInvalidInput("exam_draft", "idempotency", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "edit exam draft", func(ctx context.Context, tx *sqlxTxWrapper) (*store.ExamDraftEditReceipt, error) {
		return editExamDraft(ctx, tx, edit, command)
	})
}

func editExamDraft(
	ctx context.Context,
	tx *sqlxTxWrapper,
	edit *store.ExamDraftEdit,
	command *store.CommandIdempotency,
) (*store.ExamDraftEditReceipt, error) {
	if err := lockCommandIdempotency(ctx, tx, command); err != nil {
		return nil, err
	}
	earlier, err := findCommandOutcome(ctx, tx, command)
	if err != nil {
		return nil, err
	}
	if earlier != nil {
		return replayExamDraftEdit(ctx, tx, edit, earlier)
	}

	draft, err := lockExamDraftForEdit(ctx, tx, edit)
	if err != nil {
		return nil, err
	}
	if err = requireUsableProfile(ctx, tx, edit.Change); err != nil {
		return nil, err
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	changed, err := draft.Edit(edit.Change, edit.ActorUserID, at)
	if err != nil {
		return nil, store.NewErrInvalidInput("exam_draft", "change", nil).Wrap(err)
	}
	if changed {
		if err = saveExamDraft(ctx, tx, draft); err != nil {
			return nil, err
		}
	}

	result := map[string]any{"exam_id": edit.ExamID.String(), "draft_revision": draft.Revision}
	if !changed {
		result["no_op"] = true
	}
	if err = completeCommandAudit(ctx, tx, edit.AuditEventID, at, commandAudit{result: result, operation: "exam draft edit"}); err != nil {
		return nil, err
	}
	outcome, err := encodeOutcome(examDraftEditOutcome{Revision: draft.Revision, UpdatedAt: draft.UpdatedAt, Changed: changed})
	if err != nil {
		return nil, err
	}
	if err = recordCommandOutcome(ctx, tx, command, edit.AuditEventID, outcome); err != nil {
		return nil, err
	}
	return &store.ExamDraftEditReceipt{Revision: draft.Revision, UpdatedAt: draft.UpdatedAt, Changed: changed}, nil
}

// replayExamDraftEdit returns the receipt of the submission that committed
// first. It reads no exam state: what has happened to the draft since does not
// change what that submission did.
func replayExamDraftEdit(
	ctx context.Context,
	tx *sqlxTxWrapper,
	edit *store.ExamDraftEdit,
	earlier *commandOutcomeRow,
) (*store.ExamDraftEditReceipt, error) {
	var outcome examDraftEditOutcome
	if err := decodeOutcome([]byte(earlier.Outcome), &outcome); err != nil {
		return nil, invalidPersistedState("command_outcome", "outcome", err)
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"exam_id":                 edit.ExamID.String(),
		"draft_revision":          outcome.Revision,
		"idempotency_replayed":    true,
		"original_audit_event_id": earlier.OriginalAuditID.String,
	}
	if !outcome.Changed {
		result["no_op"] = true
	}
	if err = completeCommandAudit(ctx, tx, edit.AuditEventID, at, commandAudit{result: result, operation: "exam draft edit replay"}); err != nil {
		return nil, err
	}
	return &store.ExamDraftEditReceipt{
		Revision:  outcome.Revision,
		UpdatedAt: outcome.UpdatedAt,
		Changed:   outcome.Changed,
		Replayed:  true,
	}, nil
}

// lockExamDraftForEdit locks the exam and its draft until the transaction ends
// and returns the draft if the actor may still edit it at the revision they
// saw. The exam's lock also holds off archiving and manager changes.
//
// The lock has a statement of its own. A statement that waits for a row reads
// that row again afterwards, but still answers its subqueries from before the
// wait, so it would take a manager removed in the meantime for a current one.
func lockExamDraftForEdit(ctx context.Context, tx *sqlxTxWrapper, edit *store.ExamDraftEdit) (*model.ExamDraft, error) {
	var locked string
	if err := tx.Get(ctx, &locked, `SELECT id FROM exams WHERE id = ? FOR UPDATE`, edit.ExamID.String()); err != nil {
		return nil, translateError("exam", edit.ExamID.String(), err)
	}
	var row examAuthoringRow
	query := examAuthoringSelect + ` AND e.id = ? FOR UPDATE OF d`
	if err := tx.Get(ctx, &row, query, edit.ActorUserID.String(), edit.ExamID.String()); err != nil {
		return nil, translateError("exam", edit.ExamID.String(), err)
	}
	snapshot, err := row.model()
	if err != nil {
		return nil, err
	}
	if !snapshot.ActorIsManager && !edit.ManagerOverride {
		return nil, store.NewErrNotFound("exam_manager", edit.ActorUserID.String())
	}
	if snapshot.Exam.IsArchived() {
		return nil, store.NewErrConflict("exam", "exam_archived", nil)
	}
	if snapshot.Draft.Revision != edit.ExpectedRevision {
		return nil, store.NewErrConflict("exam_draft", "exam_draft_revision", nil)
	}
	return snapshot.Draft, nil
}

// saveExamDraft writes a draft whose row the transaction has locked.
func saveExamDraft(ctx context.Context, tx *sqlxTxWrapper, draft *model.ExamDraft) error {
	policy, err := model.EncodeExamPolicySet(draft.Policy)
	if err != nil {
		return err
	}
	browserPolicy, err := model.EncodeBrowserPolicy(draft.BrowserPolicy)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(
		ctx,
		`UPDATE exam_drafts
		SET title = ?, instructions_markdown = ?, policy = ?::jsonb, browser_policy = ?::jsonb,
			updated_at = ?, updated_by_user_id = ?, revision = ?
		WHERE exam_id = ?`,
		draft.Title,
		draft.InstructionsMarkdown,
		string(policy),
		string(browserPolicy),
		draft.UpdatedAt,
		draft.UpdatedByUserID.String(),
		draft.Revision,
		draft.ExamID.String(),
	); err != nil {
		return fmt.Errorf("save exam draft: %w", translateError("exam_draft", draft.ExamID.String(), err))
	}
	return nil
}

// requireUsableProfile refuses a policy that names a profile which is missing,
// retired or too small for it. Every kind of change is listed, so a new one is
// refused until someone decides whether it depends on a stored record.
func requireUsableProfile(ctx context.Context, tx *sqlxTxWrapper, change model.ExamDraftChange) error {
	switch policy := change.(type) {
	case model.ExecutionPolicy:
		return requireUsableEnvironmentProfile(ctx, tx, policy)
	case model.AssistantPolicy:
		_, err := requireUsableAssistantProfile(ctx, tx, policy)
		return err
	case model.ExamDraftText, model.FocusLossPolicy, model.HelpPolicy, model.NativeSecurityPolicy, model.BrowserPolicy:
		return nil
	default:
		return store.NewErrInvalidInput("exam_draft", "change", nil)
	}
}

// requireUsableEnvironmentProfile checks, under a share lock that holds off
// a concurrent retirement, that an enabled execution policy names a profile
// that exists, is not retired and allows its terminals. A disabled policy
// names none.
func requireUsableEnvironmentProfile(ctx context.Context, tx *sqlxTxWrapper, policy model.ExecutionPolicy) error {
	if !policy.Enabled {
		return nil
	}
	var profile struct {
		MaxTerminals int          `db:"max_terminals"`
		RetiredAt    sql.NullTime `db:"retired_at"`
	}
	err := tx.Get(ctx, &profile, `SELECT max_terminals, retired_at FROM environment_profiles WHERE id = ? FOR SHARE`,
		policy.Profile.String())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.NewErrConflict("exam_draft", "environment_profile_unusable", nil)
	case err != nil:
		return fmt.Errorf("read the execution policy's environment profile: %w", err)
	case profile.RetiredAt.Valid || policy.Terminals > profile.MaxTerminals:
		return store.NewErrConflict("exam_draft", "environment_profile_unusable", nil)
	}
	return nil
}

// requireUsableAssistantProfile is the same check for an assistant policy, and
// returns the profile it names.
func requireUsableAssistantProfile(ctx context.Context, tx *sqlxTxWrapper, policy model.AssistantPolicy) (*model.AssistantProfile, error) {
	if !policy.Enabled {
		return nil, nil
	}
	var row assistantProfileRow
	err := tx.Get(ctx, &row, `SELECT `+assistantProfileColumns+` FROM assistant_profiles WHERE id=? FOR SHARE`, policy.ProfileID.String())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.NewErrConflict("exam_draft", "assistant_profile_unusable", nil)
	}
	if err != nil {
		return nil, fmt.Errorf("read assistant policy profile: %w", err)
	}
	profile, err := row.model()
	if err != nil {
		return nil, err
	}
	if !policy.Within(profile) {
		return nil, store.NewErrConflict("exam_draft", "assistant_profile_unusable", nil)
	}
	return profile, nil
}
