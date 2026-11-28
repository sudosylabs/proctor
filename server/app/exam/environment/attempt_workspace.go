// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/workspace"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// environmentTask names the runtime task the owners' Workspace calls run as.
const environmentTask = "execution"

// attemptWorkspace is the owners' Workspace over the workspace service, which
// fences every call by the owner's lease.
type attemptWorkspace struct {
	workspaces *workspace.Service
}

func newAttemptWorkspace(workspaces *workspace.Service) (Workspace, error) {
	if workspaces == nil {
		return nil, errors.New("the environment Workspace needs the attempt workspace service")
	}
	return attemptWorkspace{workspaces: workspaces}, nil
}

// WorkspaceObserver wakes the owner for writes it did not make.
func WorkspaceObserver(waker Waker) func(context.Context, workspace.WorkspaceChanged) {
	return func(_ context.Context, changed workspace.WorkspaceChanged) {
		if changed.Author.Kind != model.AttemptWorkspaceAuthorEnvironment {
			waker.Wake(changed.AttemptID)
		}
	}
}

func environmentOwner(access WorkspaceAccess) workspace.EnvironmentOwner {
	return workspace.EnvironmentOwner{AttemptID: access.AttemptID, Incarnation: access.Incarnation, Fence: access.Fence,
		Tag: access.Tag}
}

func (w attemptWorkspace) List(
	ctx context.Context,
	access WorkspaceAccess,
	expectedCursor int64,
	after model.AttemptWorkspaceEntryID,
	limit int,
) (WorkspacePage, error) {
	page, err := w.workspaces.ListEnvironmentWorkspace(ctx, invocation.Task(environmentTask), workspace.EnvironmentWorkspaceQuery{
		Owner: environmentOwner(access), ExpectedCursor: expectedCursor, AfterEntryID: after, Limit: limit,
	})
	if err != nil {
		return WorkspacePage{}, environmentReadError(err)
	}
	result := WorkspacePage{Cursor: page.Cursor, HasMore: page.HasMore, RefreshRequired: page.RefreshRequired,
		Items: make([]WorkspaceItem, len(page.Items))}
	for index, item := range page.Items {
		result.Items[index] = WorkspaceItem{EntryID: item.EntryID, Kind: item.Kind, Path: item.Path,
			ContentVersion: item.ContentVersion, SHA256: item.SHA256, Size: item.SizeBytes}
	}
	return result, nil
}

func (w attemptWorkspace) Journal(
	ctx context.Context,
	access WorkspaceAccess,
	afterCursor int64,
	limit int,
) (WorkspaceJournal, error) {
	page, err := w.workspaces.ListEnvironmentWorkspaceJournal(ctx, invocation.Task(environmentTask),
		workspace.EnvironmentWorkspaceJournalQuery{Owner: environmentOwner(access), AfterCursor: afterCursor, Limit: limit})
	if err != nil {
		return WorkspaceJournal{}, environmentReadError(err)
	}
	return WorkspaceJournal{CurrentCursor: page.CurrentCursor, Entries: page.Entries, HasMore: page.HasMore,
		RefreshRequired: page.RefreshRequired}, nil
}

func (w attemptWorkspace) Open(
	ctx context.Context,
	access WorkspaceAccess,
	entryID model.AttemptWorkspaceEntryID,
) (WorkspaceFile, error) {
	opened, err := w.workspaces.OpenEnvironmentWorkspaceFile(ctx, invocation.Task(environmentTask),
		workspace.EnvironmentWorkspaceFileQuery{Owner: environmentOwner(access), EntryID: entryID})
	if err != nil {
		return WorkspaceFile{}, environmentReadError(err)
	}
	return WorkspaceFile{Body: opened.Body, SHA256: opened.SHA256, Size: opened.SizeBytes,
		ContentVersion: opened.ContentVersion}, nil
}

func (w attemptWorkspace) Apply(
	ctx context.Context,
	access WorkspaceAccess,
	batch WorkspaceBatch,
) ([]model.AttemptWorkspaceJournalEntry, error) {
	mutations := make([]workspace.WorkspaceBatchMutation, len(batch.Mutations))
	for index, mutation := range batch.Mutations {
		mutations[index] = workspace.WorkspaceBatchMutation{
			Operation: mutation.Operation, EntryID: mutation.EntryID, ExpectedPath: mutation.ExpectedPath,
			DestinationPath: mutation.DestinationPath, ExpectedContentVersion: mutation.ExpectedContentVersion,
			Recursive: mutation.Recursive, MediaType: mutation.MediaType, SHA256: mutation.SHA256, Size: mutation.Size,
		}
	}
	var content workspace.WorkspaceBatchContent
	if batch.Content != nil {
		content = batchContent(batch.Content)
	}
	result, err := w.workspaces.ApplyEnvironmentWorkspaceBatch(ctx, invocation.Task(environmentTask),
		workspace.EnvironmentWorkspaceBatchCommand{
			Owner: environmentOwner(access), Mutations: mutations, ExpectedWorkspaceCursor: batch.ExpectedCursor,
			Content: content, IdempotencyKey: batch.IdempotencyKey, Resources: batch.Resources,
		})
	if err != nil {
		return nil, environmentWriteError(err)
	}
	return result.Changes, nil
}

// batchContent hands a batch the owner's bodies, one per file mutation.
type batchContent func(ctx context.Context) (io.Reader, error)

func (c batchContent) Next(ctx context.Context) (io.Reader, error) { return c(ctx) }

// environmentAccessError recognizes refusals of the owner itself: a stale
// lease or incarnation, or a sealed attempt.
func environmentAccessError(err error) error {
	var conflict *store.ErrConflict
	if errors.As(err, &conflict) {
		switch conflict.Constraint {
		case "attempt_environment_owner":
			return fmt.Errorf("%w: %w", ErrWorkspaceOwnerStale, err)
		case "exam_attempt_state":
			return fmt.Errorf("%w: %w", ErrWorkspaceSealed, err)
		}
	}
	return nil
}

func environmentReadError(err error) error {
	if refused := environmentAccessError(err); refused != nil {
		return refused
	}
	if apperror.Is(err, "resource.not_found") || apperror.Is(err, "exam.attempt.not_found") {
		return fmt.Errorf("%w: %w", ErrWorkspaceEntryNotFound, err)
	}
	return err
}

// environmentWriteError reports a refused batch with its public code and the
// index of the mutation that refused it, or -1.
func environmentWriteError(err error) error {
	if refused := environmentAccessError(err); refused != nil {
		return refused
	}
	failure, ok := apperror.As(err)
	if !ok {
		return err
	}
	item := -1
	if named, present := failure.Fields()["item"]; present {
		if index, parseErr := strconv.Atoi(named); parseErr == nil {
			item = index
		}
	}
	return &WorkspaceRefusal{Code: failure.Code(), Item: item}
}
