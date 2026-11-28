// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package workspace

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func assertPreparedIdempotency(t *testing.T, got *store.CommandIdempotency, userID model.UserID, operation, key, document string) {
	t.Helper()
	wantKey := sha256.Sum256([]byte(key))
	wantFingerprint := sha256.Sum256([]byte(operation + "\x00" + document))
	require.NotNil(t, got, "prepared idempotency")
	require.Equal(t, userID, got.UserID, "prepared idempotency")
	require.Equal(t, operation, got.Operation, "prepared idempotency")
	require.Equal(t, wantKey, got.KeyDigest, "prepared idempotency")
	require.Equal(t, wantFingerprint, got.Fingerprint, "prepared idempotency")
	require.Equal(t, 24*time.Hour, got.Retention, "prepared idempotency")
	require.Equal(t, 2*time.Second, got.Wait, "prepared idempotency")
}

func TestWorkspaceBatchFingerprintCompatibility(t *testing.T) {
	t.Parallel()
	userID, attemptID := model.NewUserID(), model.NewExamAttemptID()
	entryID := model.NewAttemptWorkspaceEntryID()
	version := model.WorkspaceContentVersion("aaaaaaaaaaaaaaaaaaaaaaaaaa")
	digest := strings.Repeat("a", 64)
	cursor := int64(7)
	tests := []struct {
		name     string
		mutation WorkspaceBatchMutation
		cursor   *int64
		document string
	}{
		{
			name:     "create directory",
			mutation: WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationCreateDirectory, DestinationPath: "src"},
			document: `{"operation":"create_directory","destination_path":"src"}`,
		},
		{
			name: "create file",
			mutation: WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationCreateFile, DestinationPath: "main.go",
				MediaType: "application/octet-stream", SHA256: digest, Size: 12},
			document: fmt.Sprintf(`{"operation":"create_file","destination_path":"main.go","media_type":"application/octet-stream","sha256":%q,"size":12}`, digest),
		},
		{
			name: "replace file",
			mutation: WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationReplaceFile, EntryID: entryID, ExpectedPath: "main.go",
				ExpectedContentVersion: version, MediaType: "application/octet-stream", SHA256: digest, Size: 12},
			document: fmt.Sprintf(`{"operation":"replace_file","entry_id":%q,"expected_path":"main.go","expected_content_version":%q,"media_type":"application/octet-stream","sha256":%q,"size":12}`,
				entryID, version, digest),
		},
		{
			name:     "move",
			mutation: WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationMoveEntry, EntryID: entryID, ExpectedPath: "old", DestinationPath: "new"},
			document: fmt.Sprintf(`{"operation":"move_entry","entry_id":%q,"expected_path":"old","destination_path":"new"}`, entryID),
		},
		{
			name:     "delete",
			mutation: WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationDeleteEntry, EntryID: entryID, ExpectedPath: "old", ExpectedContentVersion: version},
			document: fmt.Sprintf(`{"operation":"delete_entry","entry_id":%q,"expected_path":"old","expected_content_version":%q}`, entryID, version),
		},
		{
			name:     "recursive delete",
			mutation: WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationDeleteEntry, EntryID: entryID, ExpectedPath: "old", Recursive: true},
			cursor:   &cursor,
			document: fmt.Sprintf(`{"operation":"delete_entry","entry_id":%q,"expected_path":"old","recursive":true}`, entryID),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			prepared, err := prepareWorkspaceBatchIdempotency(userID, model.AttemptWorkspaceAuthorCandidate, "execution-key", attemptID,
				[]WorkspaceBatchMutation{test.mutation}, test.cursor)
			require.NoError(t, err)
			outer := fmt.Sprintf(`{"exam_attempt_id":%q,"mutations":[%s],"author_kind":"candidate"}`, attemptID, test.document)
			if test.cursor != nil {
				outer = fmt.Sprintf(`{"exam_attempt_id":%q,"mutations":[%s],"expected_workspace_cursor":%d,"author_kind":"candidate"}`,
					attemptID, test.document, *test.cursor)
			}
			assertPreparedIdempotency(t, prepared, userID, store.ExamAttemptWorkspaceBatchOperation,
				"execution-key", outer)
		})
	}
}

func TestWorkspaceBatchFingerprintFollowsOrderAndPaths(t *testing.T) {
	t.Parallel()
	userID := model.NewUserID()
	attemptID := model.NewExamAttemptID()
	directory := WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationCreateDirectory, DestinationPath: "src"}
	file := WorkspaceBatchMutation{Operation: model.AttemptWorkspaceMutationCreateFile, DestinationPath: "src/main.go",
		MediaType: "text/plain", SHA256: strings.Repeat("a", 64), Size: 4}
	fingerprintFrom := func(kind model.AttemptWorkspaceAuthorKind, mutations ...WorkspaceBatchMutation) [32]byte {
		t.Helper()
		prepared, err := prepareWorkspaceBatchIdempotency(userID, kind, "batch-key", attemptID, mutations, nil)
		require.NoError(t, err)
		require.Equal(t, userID, prepared.UserID, "the outcome is keyed under the candidate for every writer")
		return prepared.Fingerprint
	}
	fingerprint := func(mutations ...WorkspaceBatchMutation) [32]byte {
		t.Helper()
		return fingerprintFrom(model.AttemptWorkspaceAuthorCandidate, mutations...)
	}

	original := fingerprint(directory, file)
	require.Equal(t, original, fingerprint(directory, file), "an exact retry must match")
	require.NotEqual(t, original, fingerprint(file, directory), "order is part of the batch")
	renamed := file
	renamed.DestinationPath = "src/other.go"
	require.NotEqual(t, original, fingerprint(directory, renamed), "paths are part of the batch")
	require.NotEqual(t, original, fingerprint(directory), "every mutation is part of the batch")
	require.NotEqual(t, original, fingerprintFrom(model.AttemptWorkspaceAuthorEnvironment, directory, file),
		"an environment batch never replays as the editor's")
	assistant := fingerprintFrom(model.AttemptWorkspaceAuthorAssistant, directory, file)
	require.NotEqual(t, original, assistant, "an assistant batch never replays as the editor's")
	require.NotEqual(t, fingerprintFrom(model.AttemptWorkspaceAuthorEnvironment, directory, file), assistant)
	require.Equal(t, assistant, fingerprintFrom(model.AttemptWorkspaceAuthorAssistant, directory, file))
}
