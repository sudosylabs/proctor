// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package workspace

import (
	"context"
	"errors"
	"strconv"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const idempotencyOperationMoveEntries = "exam.starter_workspace.entries.move"

// EntryMove names one entry and the path it moves to.
type EntryMove struct {
	EntryID model.StarterWorkspaceEntryID
	Path    string
}

type MoveEntriesCommand struct {
	ExamID                model.ExamID
	ExpectedDraftRevision int64
	Moves                 []EntryMove
	IdempotencyKey        string
}

// MovesResult is the draft revision after a batch of moves.
type MovesResult struct {
	DraftRevision int64
	Replayed      bool
}

// MoveExamStarterWorkspaceEntries applies the moves in order, each under the
// single move's rules against the tree the earlier ones left, and advances the
// draft once. A refused move refuses the batch; its error carries the move's
// zero-based index as the "item" field.
func (s *Service) MoveExamStarterWorkspaceEntries(
	ctx context.Context,
	inv invocation.Invocation,
	command MoveEntriesCommand,
) (_ MovesResult, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !command.ExamID.IsValid() || command.ExpectedDraftRevision < 1 ||
		len(command.Moves) == 0 || len(command.Moves) > model.StarterWorkspaceMaximumEntries {
		return MovesResult{}, apperror.Invalid("exam.starter_workspace.invalid", "moves")
	}

	type keyedMove struct {
		EntryID string `json:"entry_id"`
		Path    string `json:"path"`
	}
	keyed := make([]keyedMove, len(command.Moves))
	moves := make([]store.StarterWorkspaceMove, len(command.Moves))
	for i, move := range command.Moves {
		if !move.EntryID.IsValid() {
			return MovesResult{}, apperror.Invalid("exam.starter_workspace.invalid", "moves").WithField("item", strconv.Itoa(i))
		}
		if err := (store.ExamStarterWorkspaceMutation{Path: move.Path}).Validate(); err != nil {
			return MovesResult{}, apperror.Invalid("exam.starter_workspace.invalid", "path").WithField("item", strconv.Itoa(i)).Wrap(err)
		}
		keyed[i] = keyedMove{EntryID: move.EntryID.String(), Path: move.Path}
		moves[i] = store.StarterWorkspaceMove{EntryID: move.EntryID, Path: move.Path}
	}

	commandIdempotency, err := idempotency.Require(inv, idempotencyOperationMoveEntries, command.IdempotencyKey, struct {
		ExamID                string      `json:"exam_id"`
		ExpectedDraftRevision int64       `json:"expected_draft_revision"`
		Moves                 []keyedMove `json:"moves"`
	}{command.ExamID.String(), command.ExpectedDraftRevision, keyed})
	if err != nil {
		return MovesResult{}, err
	}

	authorization, err := s.authorizeExam(ctx, inv, command.ExamID, true)
	if err != nil {
		return MovesResult{}, err
	}

	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     authorization.action,
		Resource:   model.Resource{Type: model.ResourceExam, ID: command.ExamID.String()},
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    authorization.unitID.String(),
		Operation:  "entries_move",
		Value: map[string]any{
			"exam_id":                 command.ExamID.String(),
			"moves":                   len(moves),
			"expected_draft_revision": command.ExpectedDraftRevision,
		},
	})
	if err != nil {
		return MovesResult{}, err
	}

	at := model.TimeUTC(s.now())
	result, err := s.workspaces.MoveEntries(ctx, &store.ExamStarterWorkspaceMoves{
		ExamID:                command.ExamID,
		ActorUserID:           inv.Principal().UserID,
		ManagerOverride:       authorization.override,
		ExpectedDraftRevision: command.ExpectedDraftRevision,
		Moves:                 moves,
		ChangedAt:             at,
		AuditEventID:          auditID,
		AuditAt:               at,
	}, commandIdempotency)
	if err != nil {
		mapped := storeErrors.Translate(err)
		var refused *store.ErrExamStarterWorkspaceMove
		var fault *apperror.Error
		if errors.As(err, &refused) && errors.As(mapped, &fault) {
			mapped = fault.WithField("item", strconv.Itoa(refused.Index))
		}
		if failErr := s.auditor.Fail(ctx, auditID, apperror.CodeOf(mapped, "exam.starter_workspace.unavailable")); failErr != nil {
			return MovesResult{}, errors.Join(mapped, failErr)
		}
		return MovesResult{}, mapped
	}
	if result == nil || result.DraftRevision < 1 {
		return MovesResult{}, apperror.New("exam.starter_workspace.unavailable").Wrap(errors.New("missing moves outcome"))
	}

	if !result.Replayed {
		// One draft event stands for the batch: a client refetches the
		// tree rather than replaying thousands of entry events.
		event, eventErr := realtime.NewExamDraftUpdatedEvent(command.ExamID, result.DraftRevision)
		if eventErr == nil {
			eventErr = s.publisher.Publish(ctx, event)
		}
		if eventErr != nil {
			s.publisher.Report(ctx, "exam_starter_workspace_entries_moved", eventErr)
		}
	}
	return MovesResult{DraftRevision: result.DraftRevision, Replayed: result.Replayed}, nil
}
