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
	"io"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// OpenedContent is an open stream of protected bytes. The caller closes Body.
type OpenedContent struct {
	Body           io.ReadCloser
	MediaType      string
	SizeBytes      int64
	SHA256         string
	ContentVersion model.WorkspaceContentVersion
}

// WorkspaceQuery selects one manifest page at ExpectedCursor, after
// AfterEntryID; ExpectedCursor -1 starts at the current cursor.
type WorkspaceQuery struct {
	Access         attemptaccess.CandidateAccess
	ExpectedCursor int64
	AfterEntryID   model.AttemptWorkspaceEntryID
	Limit          int
}

// WorkspacePage is one manifest page at Cursor. RefreshRequired reports that
// the workspace changed since the expected cursor, and HasMore that a later
// page exists.
type WorkspacePage struct {
	WorkspaceID     model.ExamAttemptWorkspaceID
	Cursor          int64
	Items           []store.CandidateAttemptWorkspaceItem
	HasMore         bool
	RefreshRequired bool
}

// ListCandidateExamWorkspace returns one page of the candidate's workspace
// manifest.
func (s *Service) ListCandidateExamWorkspace(
	ctx context.Context,
	inv invocation.Invocation,
	query WorkspaceQuery,
) (_ WorkspacePage, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	selector, err := attemptaccess.Candidate(inv, query.Access)
	if err != nil {
		return WorkspacePage{}, err
	}

	return s.listWorkspace(ctx, selector, query.ExpectedCursor, query.AfterEntryID, query.Limit)
}

func (s *Service) listWorkspace(
	ctx context.Context,
	readAccess store.ExamAttemptWorkspaceReadAccess,
	expectedCursor int64,
	afterEntryID model.AttemptWorkspaceEntryID,
	limit int,
) (WorkspacePage, error) {
	if limit < 1 ||
		limit > model.AttemptWorkspaceJournalReadMaximum ||
		expectedCursor < -1 ||
		(expectedCursor == -1 && !afterEntryID.IsZero()) {
		return WorkspacePage{}, apperror.Invalid("exam.attempt.invalid", "workspace_list")
	}

	page, err := s.workspaces.List(ctx, store.CandidateWorkspaceListOptions{
		Access:         readAccess,
		ExpectedCursor: expectedCursor,
		AfterEntryID:   afterEntryID,
		Limit:          limit,
	})
	if err != nil {
		return WorkspacePage{}, storeError(err)
	}

	return WorkspacePage{
		WorkspaceID:     page.WorkspaceID,
		Cursor:          page.Cursor,
		Items:           append([]store.CandidateAttemptWorkspaceItem(nil), page.Items...),
		HasMore:         page.HasMore,
		RefreshRequired: page.RefreshRequired,
	}, nil
}

// PrepareCandidateWorkspaceFile resolves a path through the candidate's Desktop connection.
func (s *Service) PrepareCandidateWorkspaceFile(
	ctx context.Context, inv invocation.Invocation, access attemptaccess.CandidateAccess, path string, content model.AttemptWorkspaceContent,
) (WorkspaceBatchMutation, *store.CandidateAttemptWorkspaceItem, error) {
	selector, err := attemptaccess.Candidate(inv, access)
	if err != nil {
		return WorkspaceBatchMutation{}, nil, publicFailures.Conceal(err)
	}
	return s.PrepareWorkspaceFile(ctx, selector, path, content)
}

// PrepareWorkspaceFile selects a create or a version-fenced replacement for
// a file at path using the writer's read selector. A replacement preserves the
// existing media type. The eventual write checks the fence again.
func (s *Service) PrepareWorkspaceFile(
	ctx context.Context, access store.ExamAttemptWorkspaceReadAccess, path string, content model.AttemptWorkspaceContent,
) (_ WorkspaceBatchMutation, _ *store.CandidateAttemptWorkspaceItem, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if _, err := validateWorkspacePath(path); err != nil {
		return WorkspaceBatchMutation{}, nil, apperror.Invalid("exam.attempt.invalid", "workspace_path").Wrap(err)
	}

	entry, found, err := s.workspaces.ResolveWorkspacePath(ctx, access, path)
	if err != nil {
		return WorkspaceBatchMutation{}, nil, storeError(err)
	}
	if !found {
		return WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationCreateFile, DestinationPath: path,
			MediaType: content.MediaType, SHA256: content.SHA256, Size: content.SizeBytes}, nil, nil
	}
	if entry == nil || entry.Path != path {
		return WorkspaceBatchMutation{}, nil, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent Workspace path result"))
	}
	if entry.Kind != model.StarterWorkspaceEntryFile {
		return WorkspaceBatchMutation{}, nil, apperror.Invalid("exam.attempt.invalid", "workspace_path")
	}
	return WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationReplaceFile, EntryID: entry.EntryID,
		ExpectedPath: path, ExpectedContentVersion: entry.ContentVersion, MediaType: entry.MediaType,
		SHA256: content.SHA256, Size: content.SizeBytes}, entry, nil
}

// OpenWorkspaceFileQuery names one workspace file through the candidate's
// access.
type OpenWorkspaceFileQuery struct {
	Access  attemptaccess.CandidateAccess
	EntryID model.AttemptWorkspaceEntryID
}

// OpenCandidateExamWorkspaceFile opens a file's current content, whether it
// is still the starter copy or content the attempt wrote.
func (s *Service) OpenCandidateExamWorkspaceFile(
	ctx context.Context,
	inv invocation.Invocation,
	query OpenWorkspaceFileQuery,
) (_ OpenedContent, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	selector, err := attemptaccess.Candidate(inv, query.Access)
	if err != nil {
		return OpenedContent{}, err
	}

	return s.openWorkspaceFile(ctx, selector, query.EntryID)
}

func (s *Service) openWorkspaceFile(
	ctx context.Context,
	readAccess store.ExamAttemptWorkspaceReadAccess,
	entryID model.AttemptWorkspaceEntryID,
) (OpenedContent, error) {
	if !entryID.IsValid() {
		return OpenedContent{}, apperror.Invalid("exam.attempt.invalid", "attempt_workspace_entry_id")
	}

	resolved, err := s.workspaces.ResolveFile(ctx, readAccess, entryID)
	if err != nil {
		return OpenedContent{}, storeError(err)
	}
	if resolved == nil || resolved.Entry.EntryID != entryID || resolved.ContentVersion.IsZero() {
		return OpenedContent{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("incomplete candidate Workspace selector"))
	}

	var body io.ReadCloser
	switch resolved.StorageOrigin {
	case model.AttemptWorkspaceStorageStarter:
		if !resolved.StarterObjectID.IsValid() || !resolved.AttemptObjectID.IsValid() {
			return OpenedContent{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent starter Workspace selector"))
		}

		body, err = s.content.OpenStarterWorkspaceObject(ctx, resolved.StarterObjectID)
	case model.AttemptWorkspaceStorageAttempt:
		if !resolved.AttemptObjectID.IsValid() || resolved.StarterObjectID.IsValid() {
			return OpenedContent{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent attempt-origin Workspace selector"))
		}

		body, err = s.content.OpenAttemptWorkspaceObject(ctx, resolved.AttemptObjectID)
	default:
		return OpenedContent{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("invalid candidate Workspace storage origin"))
	}

	if err != nil {
		return OpenedContent{}, apperror.New("exam.attempt.unavailable").Wrap(err)
	}

	return OpenedContent{
		Body:           body,
		MediaType:      resolved.Entry.MediaType,
		SizeBytes:      resolved.Entry.SizeBytes,
		SHA256:         resolved.Entry.SHA256,
		ContentVersion: resolved.ContentVersion,
	}, nil
}
