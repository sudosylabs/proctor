// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"slices"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// A reserved upload already has a file entry. Serialize its creation with the
// empty-installation check so an upload cannot slip past the settings commit.
func guardStorageMove(ctx context.Context, tx *sqlxTxWrapper, input *store.SettingsSave) error {
	if input.Category != "VFS" || input.Author.Kind != store.SettingsAuthorUser {
		return nil
	}
	moves := slices.ContainsFunc(input.ChangedPaths, func(path string) bool {
		switch path {
		case "VFS.Backend", "VFS.Local.Root", "VFS.S3.Endpoint", "VFS.S3.Bucket", "VFS.S3.Prefix":
			return true
		}
		return false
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
	var moving bool
	err := s.GetMaster().Get(ctx, &moving, `SELECT EXISTS (
   SELECT 1 FROM category_settings WHERE category='VFS' AND storage_upload_fenced(revision, `+sqlClockNow+`)
 )`, s.GetMaster().clock().offsetMicroseconds())
	if err != nil {
		return err
	}
	if moving {
		return model.ErrStorageMoving
	}
	return nil
}
