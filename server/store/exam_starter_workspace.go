// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"strconv"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// ExamStarterWorkspaceItem is one visible draft entry; Object is set only for
// a file.
type ExamStarterWorkspaceItem struct {
	Entry  model.StarterWorkspaceEntry
	Object *model.StarterWorkspaceObject
}

type ExamStarterWorkspaceReservation struct {
	Object *model.StarterWorkspaceObject
}

// ExamStarterWorkspaceMutation is the input of every hierarchy mutation.
type ExamStarterWorkspaceMutation struct {
	ExamDraftContentChange
	EntryID                model.StarterWorkspaceEntryID
	Recursive              bool
	Path                   string
	ObjectID               model.StarterWorkspaceObjectID
	ExpectedContentVersion model.WorkspaceContentVersion
	ContentVersion         model.WorkspaceContentVersion
	MediaType              string
	SizeBytes              int64
	SHA256                 string
	// FromRevisionID names the published revision a restore copies the
	// file's content from.
	FromRevisionID model.ExamRevisionID
}

// ExamStarterWorkspaceMutationResult is the entry as the command left it.
// Changed is false when the workspace already was as submitted, and then the
// draft has not moved. Content the command stopped using is marked
// reclaimable inside the command; the result does not name it.
type ExamStarterWorkspaceMutationResult struct {
	Entry         *model.StarterWorkspaceEntry
	Object        *model.StarterWorkspaceObject
	DraftRevision int64
	Changed       bool
	Replayed      bool
}

// ExamStarterWorkspaceStore persists a draft's starter workspace tree.
// ReserveObject creates only invisible, expiring state and checks neither
// authorization nor the draft. Mutations lock and recheck the active exam, the
// caller's authority and the draft revision, and commit the change, revision,
// audit and outcome atomically; a file write also consumes one unexpired
// staged object. A replaced object becomes reclaimable only after the safety
// window, and a replay changes no cleanup state.
//
// RemoveEntry rejects a non-empty directory unless Recursive is set; a
// recursive removal archives the whole subtree and advances the revision once.
// MoveEntries applies its moves in order under MoveEntry's rules and advances
// the revision once; a refused move refuses them all and is reported as
// ErrExamStarterWorkspaceMove. RestoreFile points an active file back at the
// object a published revision froze for it, so that object is current again and
// the replaced one becomes reclaimable; it refuses an entry the revision lacks
// or holds as a directory. Retained outcomes and published or admitted content
// keep objects from cleanup.
//
// Committed reports whether an outcome is recorded under a command's key, so
// that a file upload can answer a retry before it reserves or stages anything.
// Replay returns that outcome under the same lock and audit as the command
// itself, and refuses with a conflict when none is recorded.
type ExamStarterWorkspaceStore interface {
	List(context.Context, model.ExamID) ([]ExamStarterWorkspaceItem, error)
	Committed(context.Context, *CommandIdempotency) (bool, error)
	Replay(context.Context, ExamDraftContentChange, *CommandIdempotency) (*ExamStarterWorkspaceMutationResult, error)
	GetFile(context.Context, model.ExamID, model.StarterWorkspaceEntryID) (*ExamStarterWorkspaceItem, error)
	ReserveObject(context.Context, *ExamStarterWorkspaceReservation) (*model.StarterWorkspaceObject, error)
	CreateDirectory(context.Context, *ExamStarterWorkspaceMutation, *CommandIdempotency) (*ExamStarterWorkspaceMutationResult, error)
	CreateFile(context.Context, *ExamStarterWorkspaceMutation, *CommandIdempotency) (*ExamStarterWorkspaceMutationResult, error)
	MoveEntry(context.Context, *ExamStarterWorkspaceMutation, *CommandIdempotency) (*ExamStarterWorkspaceMutationResult, error)
	MoveEntries(context.Context, *ExamStarterWorkspaceMoves, *CommandIdempotency) (*ExamStarterWorkspaceMovesResult, error)
	ReplaceFile(context.Context, *ExamStarterWorkspaceMutation, *CommandIdempotency) (*ExamStarterWorkspaceMutationResult, error)
	RestoreFile(context.Context, *ExamStarterWorkspaceMutation, *CommandIdempotency) (*ExamStarterWorkspaceMutationResult, error)
	RemoveEntry(context.Context, *ExamStarterWorkspaceMutation, *CommandIdempotency) (*ExamStarterWorkspaceMutationResult, error)
	MarkObjectReclaimable(context.Context, *StarterWorkspaceObjectReclaim) error
	ClaimObjectsForCleanup(context.Context, *StarterWorkspaceCleanupClaim) ([]model.StarterWorkspaceObject, error)
	CompleteObjectCleanup(context.Context, *StarterWorkspaceCleanupCompletion) error
	ReleaseObjectCleanup(context.Context, *StarterWorkspaceCleanupRelease) error
	// DeleteLapsedExamCopies deletes up to limit exam copies whose
	// reservation lapsed and whose staged objects are already gone, and
	// reports how many it deleted.
	DeleteLapsedExamCopies(context.Context, int) (int, error)
}

// StarterWorkspaceMove names one entry and the path it moves to.
type StarterWorkspaceMove struct {
	EntryID model.StarterWorkspaceEntryID
	Path    string
}

// ExamStarterWorkspaceMoves is the input to ExamStarterWorkspaceStore.MoveEntries.
type ExamStarterWorkspaceMoves struct {
	ExamDraftContentChange
	Moves []StarterWorkspaceMove
}

// ExamStarterWorkspaceMovesResult has Changed false when every entry already
// was where the moves put it.
type ExamStarterWorkspaceMovesResult struct {
	DraftRevision int64
	Changed       bool
	Replayed      bool
}

// ErrExamStarterWorkspaceMove reports which move of a batch refused the whole
// batch. Err is the store failure for that move.
type ErrExamStarterWorkspaceMove struct {
	Index int
	Err   error
}

func (e *ErrExamStarterWorkspaceMove) Error() string {
	return "Starter Workspace move " + strconv.Itoa(e.Index) + ": " + e.Err.Error()
}

func (e *ErrExamStarterWorkspaceMove) Unwrap() error { return e.Err }

// StarterWorkspaceCleanupClaim is the input to ExamStarterWorkspaceStore.ClaimObjectsForCleanup.
type StarterWorkspaceCleanupClaim struct {
	Limit      int
	ClaimToken string
}

// StarterWorkspaceCleanupCompletion is the input to ExamStarterWorkspaceStore.CompleteObjectCleanup.
type StarterWorkspaceCleanupCompletion struct {
	ObjectID   model.StarterWorkspaceObjectID
	ClaimToken string
}

// StarterWorkspaceObjectReclaim is the input to ExamStarterWorkspaceStore.MarkObjectReclaimable.
type StarterWorkspaceObjectReclaim struct {
	ObjectID model.StarterWorkspaceObjectID
	At       time.Time
}

// StarterWorkspaceCleanupRelease is the input to ExamStarterWorkspaceStore.ReleaseObjectCleanup.
type StarterWorkspaceCleanupRelease struct {
	ObjectID   model.StarterWorkspaceObjectID
	ClaimToken string
}

// Validate checks the canonical path for a mutation that names a destination.
func (in ExamStarterWorkspaceMutation) Validate() error {
	normalized, err := model.NormalizeStarterWorkspacePath(in.Path)
	if err != nil || normalized != in.Path {
		return NewErrInvalidInput("exam_starter_workspace_entry", "path", in.Path).Wrap(err)
	}
	return nil
}
