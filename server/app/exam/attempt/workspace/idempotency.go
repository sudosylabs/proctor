// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package workspace

import (
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// prepareWorkspaceBatchIdempotency fingerprints a batch by what the writer
// asked for, in order. Server-chosen identities and the author's reference are
// left out, so an exact retry matches even through a new connection. The
// author kind is fingerprinted so one kind's batch never replays as another's
// under the same candidate-scoped key.
func prepareWorkspaceBatchIdempotency(
	candidateID model.UserID,
	authorKind model.AttemptWorkspaceAuthorKind,
	key string,
	attemptID model.ExamAttemptID,
	mutations []WorkspaceBatchMutation,
	expectedWorkspaceCursor *int64,
) (*store.CommandIdempotency, error) {
	type semanticMutation struct {
		Operation              string `json:"operation"`
		EntryID                string `json:"entry_id,omitempty"`
		ExpectedPath           string `json:"expected_path,omitempty"`
		DestinationPath        string `json:"destination_path,omitempty"`
		ExpectedContentVersion string `json:"expected_content_version,omitempty"`
		Recursive              bool   `json:"recursive,omitempty"`
		MediaType              string `json:"media_type,omitempty"`
		SHA256                 string `json:"sha256,omitempty"`
		Size                   int64  `json:"size,omitempty"`
	}
	semantic := make([]semanticMutation, len(mutations))
	for index, mutation := range mutations {
		semantic[index] = semanticMutation{
			Operation:              string(mutation.Operation),
			EntryID:                mutation.EntryID.String(),
			ExpectedPath:           mutation.ExpectedPath,
			DestinationPath:        mutation.DestinationPath,
			ExpectedContentVersion: mutation.ExpectedContentVersion.String(),
			Recursive:              mutation.Recursive,
			MediaType:              mutation.MediaType,
			SHA256:                 mutation.SHA256,
			Size:                   mutation.Size,
		}
	}

	return idempotency.RequireFor(candidateID, store.ExamAttemptWorkspaceBatchOperation, key, struct {
		AttemptID               string             `json:"exam_attempt_id"`
		Mutations               []semanticMutation `json:"mutations"`
		ExpectedWorkspaceCursor *int64             `json:"expected_workspace_cursor,omitempty"`
		AuthorKind              string             `json:"author_kind"`
	}{attemptID.String(), semantic, expectedWorkspaceCursor, string(authorKind)})
}
