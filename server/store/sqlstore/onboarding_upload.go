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

func validateOnboardingUpload(upload store.OnboardingUpload) error {
	if !upload.ID.IsValid() || !upload.ParseJobID.IsValid() {
		return store.NewErrInvalidInput("onboarding_import", "upload", nil)
	}
	return nil
}

// ReserveOnboardingUpload protects the staged bytes before the first VFS write.
func (s SQLInvitationStore) ReserveOnboardingUpload(ctx context.Context, upload store.OnboardingUpload) error {
	if err := validateOnboardingUpload(upload); err != nil {
		return err
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "reserve onboarding upload", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if err := guardStorageUpload(ctx, tx); err != nil {
			return struct{}{}, err
		}
		result, err := tx.Exec(ctx, `INSERT INTO onboarding_import_uploads (import_id, parse_job_id, cleanup_at)
            SELECT ?, ?, `+sqlClockNow+` + interval '1 hour'
            WHERE NOT EXISTS (SELECT 1 FROM onboarding_imports WHERE id = ?)
            ON CONFLICT DO NOTHING`, upload.ID.String(), upload.ParseJobID.String(), tx.clock().offsetMicroseconds(), upload.ID.String())
		if err != nil {
			return struct{}{}, fmt.Errorf("reserve onboarding upload: %w", err)
		}
		count, err := result.RowsAffected()
		if err == nil && count != 1 {
			return struct{}{}, store.NewErrConflict("onboarding_import", "upload", nil)
		}
		return struct{}{}, err
	})
	return err
}

// Either creation consumes the reservation with its parse Job, or cleanup
// fences it first. No staged file can acquire a parser after that fence.
func consumeOnboardingUpload(ctx context.Context, tx *sqlxTxWrapper, upload store.OnboardingUpload) error {
	result, err := tx.Exec(ctx, `DELETE FROM onboarding_import_uploads WHERE import_id = ? AND parse_job_id = ?
        AND NOT cleanup_pending AND cleanup_at > `+sqlClockNow, upload.ID.String(), upload.ParseJobID.String(), tx.clock().offsetMicroseconds())
	if err != nil {
		return fmt.Errorf("consume onboarding upload: %w", err)
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return store.NewErrConflict("onboarding_import", "upload", nil)
	}
	return err
}

// ResolveOnboardingUpload waits behind a still-committing creator. A failed
// UPDATE or an inconclusive lookup confers no right to remove the file.
func (s SQLInvitationStore) ResolveOnboardingUpload(ctx context.Context, upload store.OnboardingUpload) (store.OnboardingUploadResolution, error) {
	var resolution store.OnboardingUploadResolution
	if err := validateOnboardingUpload(upload); err != nil {
		return resolution, err
	}
	result, err := s.GetMaster().Exec(ctx, `UPDATE onboarding_import_uploads
        SET cleanup_pending = true, cleanup_at = `+sqlClockNow+` + interval '1 minute'
        WHERE import_id = ? AND parse_job_id = ? AND NOT cleanup_pending`,
		s.GetMaster().clock().offsetMicroseconds(), upload.ID.String(), upload.ParseJobID.String())
	if err != nil {
		return resolution, fmt.Errorf("resolve onboarding upload: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return resolution, err
	}
	if count == 1 {
		resolution.CleanupPending = true
		return resolution, nil
	}
	value, err := s.GetOnboardingImport(ctx, upload.ID)
	if err != nil {
		return resolution, err
	}
	if value.ParseJobID != upload.ParseJobID {
		return resolution, store.NewErrConflict("onboarding_import", "upload", nil)
	}
	resolution.Committed = value
	return resolution, nil
}

// ClaimOnboardingUploadCleanup keeps a durable retry record until VFS
// confirms absence. The retry time never makes a fenced reservation live.
func (s SQLInvitationStore) ClaimOnboardingUploadCleanup(ctx context.Context, limit int) ([]store.OnboardingUpload, error) {
	if limit < 1 || limit > 500 {
		return nil, store.NewErrInvalidInput("onboarding_import", "limit", nil)
	}
	var rows []struct {
		ID         model.OnboardingImportID `db:"import_id"`
		ParseJobID model.JobID              `db:"parse_job_id"`
	}
	offset := s.GetMaster().clock().offsetMicroseconds()
	err := s.GetMaster().Select(ctx, &rows, `WITH due AS (
        SELECT import_id FROM onboarding_import_uploads WHERE cleanup_at <= `+sqlClockNow+`
        ORDER BY cleanup_at, import_id LIMIT ? FOR UPDATE SKIP LOCKED
    )
    UPDATE onboarding_import_uploads u SET cleanup_pending = true, cleanup_at = `+sqlClockNow+` + interval '1 minute'
    FROM due WHERE u.import_id = due.import_id
    RETURNING u.import_id, u.parse_job_id`, offset, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("claim onboarding upload cleanup: %w", err)
	}
	uploads := make([]store.OnboardingUpload, len(rows))
	for i, row := range rows {
		uploads[i] = store.OnboardingUpload(row)
	}
	return uploads, nil
}

// ConfirmOnboardingUploadCleanup cannot release a live reservation.
func (s SQLInvitationStore) ConfirmOnboardingUploadCleanup(ctx context.Context, upload store.OnboardingUpload) error {
	if err := validateOnboardingUpload(upload); err != nil {
		return err
	}
	_, err := s.GetMaster().Exec(ctx, `DELETE FROM onboarding_import_uploads
        WHERE import_id = ? AND parse_job_id = ? AND cleanup_pending`, upload.ID.String(), upload.ParseJobID.String())
	if err != nil {
		return fmt.Errorf("confirm onboarding upload cleanup: %w", err)
	}
	return nil
}

// OnboardingFileInUse needs one snapshot so a concurrent commit cannot
// hide both the old reservation and the new parser from the orphan sweep.
func (s SQLInvitationStore) OnboardingFileInUse(ctx context.Context, id model.OnboardingImportID) (bool, error) {
	if !id.IsValid() {
		return false, store.NewErrInvalidInput("onboarding_import", "id", nil)
	}
	var used bool
	err := s.GetMaster().Get(ctx, &used, `SELECT EXISTS (SELECT 1 FROM onboarding_import_uploads WHERE import_id = ?)
        OR EXISTS (SELECT 1 FROM onboarding_imports WHERE id = ? AND state IN ('uploading', 'parsing'))`, id.String(), id.String())
	return used, err
}
