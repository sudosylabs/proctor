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
	"slices"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

var storageMovePaths = []string{"VFS.Backend", "VFS.Local.Root", "VFS.S3.Endpoint", "VFS.S3.Bucket", "VFS.S3.Prefix"}

// Serialize uploads and CSV reservations with the empty-installation check
// so an upload cannot slip past the settings commit.
// Only a save by a user is checked: operator commands run with the nodes
// stopped and are how an operator repoints storage after copying the bytes.
func guardStorageMove(ctx context.Context, tx *sqlxTxWrapper, input *store.SettingsSave) error {
	if input.Category != "VFS" || input.Author.Kind != store.SettingsAuthorUser {
		return nil
	}
	moves := slices.ContainsFunc(input.ChangedPaths, func(path string) bool {
		return slices.Contains(storageMovePaths, path)
	})
	if !moves {
		return nil
	}
	var files bool
	if err := tx.Get(ctx, &files, `SELECT EXISTS (SELECT 1 FROM file_entries)
  OR EXISTS (SELECT 1 FROM exam_starter_workspace_objects)
  OR EXISTS (SELECT 1 FROM exam_attempt_workspace_objects)
  OR EXISTS (SELECT 1 FROM exam_attempt_screen_clip_chunks)
  OR EXISTS (SELECT 1 FROM exam_export_artifacts WHERE observed_absent_at IS NULL)
  OR EXISTS (SELECT 1 FROM audit_export_artifacts WHERE observed_absent_at IS NULL)
  OR EXISTS (SELECT 1 FROM onboarding_import_uploads)
  OR EXISTS (SELECT 1 FROM onboarding_imports
             WHERE mode NOT IN ('student_progression', 'academic_administration_filter')
               AND state IN ('uploading', 'parsing'))`); err != nil {
		return err
	}
	if files {
		return store.NewErrConflict("settings", "storage move", nil)
	}
	return nil
}

// CheckStorageUpload checks the shared serving leases at the start of a blob write.
func (s SQLSettingsStore) CheckStorageUpload(ctx context.Context) error {
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "check storage move", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		return struct{}{}, guardStorageUpload(ctx, tx)
	})
	return err
}

func guardStorageUpload(ctx context.Context, tx *sqlxTxWrapper) error {
	var revision int64
	err := tx.Get(ctx, &revision, "SELECT revision FROM category_settings WHERE category='VFS' FOR SHARE")
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	now, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	var moving bool
	err = tx.Get(ctx, &moving, `SELECT EXISTS (
		SELECT 1 FROM revision_settings r
		WHERE r.category='VFS' AND r.revision <= ? AND r.changed_paths && ?::text[]
		AND EXISTS (SELECT 1 FROM serving_node_leases l LEFT JOIN node_settings n ON n.node_id=l.node_id
			WHERE l.expires_at > ? AND COALESCE((n.applied_revisions->>'VFS')::bigint,0) < r.revision)
	)`, revision, pq.Array(storageMovePaths), now)
	if err == nil && moving {
		return model.ErrStorageMoving
	}
	return err
}
