// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package workspace owns a candidate's live attempt workspace.
package workspace

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Content opens and stages workspace bytes after the store has resolved access.
type Content interface {
	OpenStarterWorkspaceObject(context.Context, model.StarterWorkspaceObjectID) (io.ReadCloser, error)
	StageAttemptWorkspaceObject(
		context.Context,
		model.AttemptWorkspaceObjectID,
		io.Reader,
		int64,
		string,
	) (*model.AttemptWorkspaceContent, error)
	OpenAttemptWorkspaceObject(context.Context, model.AttemptWorkspaceObjectID) (io.ReadCloser, error)
}

// StarterStore selects admitted starter files for an authorized candidate.
type StarterStore interface {
	ListCandidateStarterWorkspace(context.Context, store.CandidateAttemptAccess, int) ([]store.CandidateStarterWorkspaceFile, error)
}

// Dependencies are the required adapters and ID sources. Observers are optional.
type Dependencies struct {
	Persistence store.ExamAttemptWorkspaceStore
	Starter     StarterStore
	Auditor     *access.Auditor
	Publisher   realtime.Publisher
	Content     Content
	Now         func() time.Time
	NewEntry    func() model.AttemptWorkspaceEntryID
	NewObject   func() model.AttemptWorkspaceObjectID
	NewVersion  func() model.WorkspaceContentVersion
	Observers   []func(context.Context, WorkspaceChanged)
}

// Service reads and writes the live workspace through the writer's access proof.
type Service struct {
	workspaces           store.ExamAttemptWorkspaceStore
	starter              StarterStore
	auditor              access.MutationAuditAdapter
	systemAuditor        access.SystemAuditAdapter
	publisher            realtime.Publisher
	content              Content
	now                  func() time.Time
	newWorkspaceEntryID  func() model.AttemptWorkspaceEntryID
	newWorkspaceObjectID func() model.AttemptWorkspaceObjectID
	newWorkspaceVersion  func() model.WorkspaceContentVersion
	workspaceObservers   []func(context.Context, WorkspaceChanged)
	workspaceBudget      *workspaceWriteBudget
}

// New constructs the workspace service.
func New(deps Dependencies) (*Service, error) {
	if deps.Persistence == nil || deps.Starter == nil || deps.Auditor == nil || deps.Publisher == nil || deps.Content == nil ||
		deps.Now == nil || deps.NewEntry == nil || deps.NewObject == nil || deps.NewVersion == nil {
		return nil, errors.New("Attempt Workspace dependencies are required")
	}
	return &Service{
		workspaces:           deps.Persistence,
		starter:              deps.Starter,
		auditor:              deps.Auditor.MutationAudit(),
		systemAuditor:        deps.Auditor.SystemAudit(),
		publisher:            deps.Publisher,
		content:              deps.Content,
		now:                  deps.Now,
		newWorkspaceEntryID:  deps.NewEntry,
		newWorkspaceObjectID: deps.NewObject,
		newWorkspaceVersion:  deps.NewVersion,
		workspaceObservers:   slices.Clone(deps.Observers),
		workspaceBudget:      newWorkspaceWriteBudget(),
	}, nil
}

func validateSystemCaller(system invocation.System) error {
	if !system.Valid() {
		return apperror.Invalid("exam.attempt.invalid", "system")
	}
	return nil
}
