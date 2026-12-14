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
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// OpenedFile is an open file stream with its stored metadata. The caller
// closes Body.
type OpenedFile struct {
	Body           io.ReadCloser
	MediaType      string
	SizeBytes      int64
	SHA256         string
	ContentVersion model.WorkspaceContentVersion
}

// ListExamStarterWorkspace requires permission to view the exam, not manage
// it.
func (s *Service) ListExamStarterWorkspace(
	ctx context.Context,
	inv invocation.Invocation,
	examID model.ExamID,
) (_ []store.ExamStarterWorkspaceItem, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if _, err := s.authorizeExam(ctx, inv, examID, false); err != nil {
		return nil, err
	}

	items, err := s.workspaces.List(ctx, examID)
	if err != nil {
		return nil, storeErrors.Translate(err)
	}

	return items, nil
}

// OpenExamStarterWorkspaceFile requires permission to view the exam. The
// caller closes OpenedFile.Body.
func (s *Service) OpenExamStarterWorkspaceFile(
	ctx context.Context,
	inv invocation.Invocation,
	examID model.ExamID,
	entryID model.StarterWorkspaceEntryID,
) (_ OpenedFile, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !entryID.IsValid() {
		return OpenedFile{}, apperror.Invalid("exam.starter_workspace.invalid", "entry_id")
	}
	if _, err := s.authorizeExam(ctx, inv, examID, false); err != nil {
		return OpenedFile{}, err
	}

	item, err := s.workspaces.GetFile(ctx, examID, entryID)
	if err != nil {
		return OpenedFile{}, storeErrors.Translate(err)
	}

	if item == nil || item.Object == nil {
		return OpenedFile{}, apperror.New("exam.starter_workspace.unavailable").Wrap(
			errors.New("Starter Workspace Store returned incomplete file metadata"),
		)
	}

	body, err := s.content.OpenStarterWorkspaceObject(ctx, item.Object.ID)
	if err != nil {
		return OpenedFile{}, apperror.New("exam.starter_workspace.unavailable").Wrap(err)
	}

	return OpenedFile{
		Body:           body,
		MediaType:      item.Object.MediaType,
		SizeBytes:      item.Object.SizeBytes,
		SHA256:         item.Object.SHA256,
		ContentVersion: item.Object.ContentVersion,
	}, nil
}

// StarterArchive is the draft's starter tree, or one directory of it, read
// once to send as a single download. Items are in path order.
type StarterArchive struct {
	Items   []store.ExamStarterWorkspaceItem
	content Content
}

// Open opens a listed file's content. The archive was authorized when it was
// read, so Open checks nothing again; reclaimed objects outlive the safety
// window, so a file the draft has since replaced still opens.
func (a StarterArchive) Open(ctx context.Context, item store.ExamStarterWorkspaceItem) (io.ReadCloser, error) {
	if item.Object == nil {
		return nil, errors.New("Starter Workspace archive item has no content")
	}
	return a.content.OpenStarterWorkspaceObject(ctx, item.Object.ID)
}

// ArchiveExamStarterWorkspace reads the draft's starter tree for one
// download, with the permission that reading each file needs. A path limits
// it to that directory and everything inside it.
func (s *Service) ArchiveExamStarterWorkspace(
	ctx context.Context,
	inv invocation.Invocation,
	examID model.ExamID,
	path string,
) (_ StarterArchive, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if path != "" {
		if err := (store.ExamStarterWorkspaceMutation{Path: path}).Validate(); err != nil {
			return StarterArchive{}, apperror.Invalid("exam.starter_workspace.invalid", "path").Wrap(err)
		}
	}
	if _, err := s.authorizeExam(ctx, inv, examID, false); err != nil {
		return StarterArchive{}, err
	}

	items, err := s.workspaces.List(ctx, examID)
	if err != nil {
		return StarterArchive{}, storeErrors.Translate(err)
	}

	archive := StarterArchive{content: s.content}
	rooted := path == ""
	for _, item := range items {
		if !model.StarterWorkspacePathUnder(item.Entry.Path, path) {
			continue
		}
		if item.Entry.Path == path {
			if item.Entry.Kind != model.StarterWorkspaceEntryDirectory {
				return StarterArchive{}, apperror.Invalid("exam.starter_workspace.invalid", "path")
			}
			rooted = true
		}
		if item.Entry.Kind == model.StarterWorkspaceEntryFile && item.Object == nil {
			return StarterArchive{}, apperror.New("exam.starter_workspace.unavailable").Wrap(
				errors.New("Starter Workspace Store listed a file without content"),
			)
		}
		archive.Items = append(archive.Items, item)
	}
	if !rooted {
		return StarterArchive{}, apperror.New("exam.starter_workspace.not_found")
	}
	return archive, nil
}
