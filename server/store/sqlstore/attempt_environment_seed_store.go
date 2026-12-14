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

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type executionSeedFileRow struct {
	Path     string `db:"path"`
	Kind     string `db:"kind"`
	ObjectID string `db:"object_id"`
	Size     int64  `db:"size_bytes"`
	SHA256   string `db:"sha256"`
}

// seedFilesQuery lists one revision's starter entries; byte order puts a
// directory before what it holds.
const seedFilesQuery = `SELECT path, kind, COALESCE(object_id, '') AS object_id,
		COALESCE(size_bytes, 0) AS size_bytes, COALESCE(sha256, '') AS sha256
	FROM exam_revision_starter_workspace_entries
	WHERE exam_revision_id = `

// AttemptSeedFiles lists the starter entries of the attempt's admission revision.
func (s SQLAttemptEnvironmentStore) AttemptSeedFiles(ctx context.Context, attemptID model.ExamAttemptID) ([]store.ExecutionSeedFile, error) {
	if !attemptID.IsValid() {
		return nil, store.NewErrInvalidInput("attempt_environment", "attempt_id", nil)
	}
	return s.seedFiles(ctx, `(SELECT admission_revision_id FROM exam_attempts WHERE id = ?)`, attemptID.String())
}

// RevisionSeedFiles lists one revision's starter entries.
func (s SQLAttemptEnvironmentStore) RevisionSeedFiles(ctx context.Context, revisionID model.ExamRevisionID) ([]store.ExecutionSeedFile, error) {
	if !revisionID.IsValid() {
		return nil, store.NewErrInvalidInput("attempt_environment", "exam_revision_id", nil)
	}
	return s.seedFiles(ctx, `?`, revisionID.String())
}

func (s SQLAttemptEnvironmentStore) seedFiles(ctx context.Context, revision string, argument string) ([]store.ExecutionSeedFile, error) {
	var rows []executionSeedFileRow
	if err := s.GetMaster().Select(ctx, &rows, seedFilesQuery+revision+` ORDER BY path COLLATE "C"`, argument); err != nil {
		return nil, fmt.Errorf("list execution seed files: %w", err)
	}
	files := make([]store.ExecutionSeedFile, len(rows))
	for index, row := range rows {
		files[index] = store.ExecutionSeedFile{Path: row.Path, Kind: model.StarterWorkspaceEntryKind(row.Kind),
			ObjectID: model.StarterWorkspaceObjectID(row.ObjectID), Size: row.Size, SHA256: row.SHA256}
	}
	return files, nil
}

// ListSeedRevisions lists the revisions whose seeds hosts keep. A closed or
// canceled sitting admits no one, and an ended environment places no
// machine, so neither keeps a seed.
func (s SQLAttemptEnvironmentStore) ListSeedRevisions(ctx context.Context) ([]model.ExamRevisionID, error) {
	var ids []string
	if err := s.GetMaster().Select(ctx, &ids, `SELECT exam_revision_id FROM exam_sittings
			WHERE state IN ('scheduled', 'open', 'paused', 'closing')
		UNION
		SELECT attempt.admission_revision_id FROM exam_attempt_environments environment
			JOIN exam_attempts attempt ON attempt.id = environment.exam_attempt_id
			WHERE environment.state <> 'ended'
		ORDER BY 1`); err != nil {
		return nil, fmt.Errorf("list execution seed revisions: %w", err)
	}
	revisions := make([]model.ExamRevisionID, len(ids))
	for index, id := range ids {
		revisions[index] = model.ExamRevisionID(id)
	}
	return revisions, nil
}
