//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestFilePurgeCandidatesRespectPurposeReferencesAndLegalHolds(t *testing.T) {
	t.Parallel()
	ss := openTestStore(t)
	resetTestStore(t, ss)
	ctx := context.Background()
	now := storetest.DatabaseNow(t, ss)
	old := now.Add(-60 * 24 * time.Hour)

	eligible := insertArchivedPurgeFixture(t, ss, model.FilePurposeProfilePictureCustom, old)
	held := insertArchivedPurgeFixture(t, ss, model.FilePurposeProfilePictureCustom, old)
	_, err := ss.GetMaster().Exec(ctx, `INSERT INTO file_legal_holds (file_entry_id, created_at, reason_code) VALUES (?, ?, 'litigation')`, held.entryID.String(), now)
	require.NoError(t, err)
	defaultPicture := insertArchivedPurgeFixture(t, ss, model.FilePurposeProfilePictureDefault, old)
	submission := insertArchivedPurgeFixture(t, ss, model.FilePurposeSubmission, old)

	page, err := ss.File().ListPurgeCandidates(ctx, &store.FilePurgeCandidateRequest{Limit: 100})
	require.NoError(t, err)
	seen := map[model.FileRevisionID]bool{}
	var candidate *store.FilePurgeCandidate
	for index := range page.Candidates {
		seen[page.Candidates[index].RevisionID] = true
		if page.Candidates[index].RevisionID == eligible.revisionID {
			candidate = &page.Candidates[index]
		}
	}
	require.NotNil(t, candidate, "eligible archived custom content was not selected")
	for _, excluded := range []model.FileRevisionID{held.revisionID, defaultPicture.revisionID, submission.revisionID} {
		require.False(t, seen[excluded], "retained revision %s became purge eligible", excluded)
	}
	claim, err := ss.File().ClaimPurgeCandidate(ctx, candidate)
	require.NoError(t, err)
	require.True(t, model.IsValidOpaqueID(claim.ID))
	require.Equal(t, candidate.RevisionID, claim.Candidate.RevisionID)
	_, holdErr := ss.GetMaster().Exec(ctx, `INSERT INTO file_legal_holds (file_entry_id, created_at, reason_code) VALUES (?, ?, 'too_late')`, eligible.entryID.String(), storetest.DatabaseNow(t, ss))
	require.Error(t, holdErr, "legal hold was added after the durable purge tombstone")
	relisted, err := ss.File().ListPurgeCandidates(ctx, &store.FilePurgeCandidateRequest{Limit: 100})
	require.NoError(t, err)
	claimedStillVisible := false
	for _, item := range relisted.Candidates {
		claimedStillVisible = claimedStillVisible || item.RevisionID == candidate.RevisionID
	}
	require.True(t, claimedStillVisible, "durably claimed purge disappeared before physical deletion")
	err = ss.File().CompletePurge(ctx, claim)
	require.NoError(t, err)
	var count int
	err = ss.GetMaster().Get(ctx, &count, `SELECT COUNT(*) FROM file_revisions WHERE id = ?`, eligible.revisionID.String())
	require.NoError(t, err, "purged revision count")
	require.Equal(t, 0, count, "purged revision count")
}

func TestFilePurgeClaimRevalidatesLegalHoldBeforeBytesCanBeRemoved(t *testing.T) {
	t.Parallel()
	ss := openTestStore(t)
	resetTestStore(t, ss)
	ctx := context.Background()
	old := storetest.DatabaseNow(t, ss).Add(-60 * 24 * time.Hour)
	fixture := insertArchivedPurgeFixture(t, ss, model.FilePurposeProfilePictureCustom, old)
	page, err := ss.File().ListPurgeCandidates(ctx, &store.FilePurgeCandidateRequest{Limit: 100})
	require.NoError(t, err)
	var candidate *store.FilePurgeCandidate
	for index := range page.Candidates {
		if page.Candidates[index].RevisionID == fixture.revisionID {
			candidate = &page.Candidates[index]
		}
	}
	require.NotNil(t, candidate, "eligible fixture was not listed")
	_, err = ss.GetMaster().Exec(ctx, `INSERT INTO file_legal_holds (file_entry_id, created_at, reason_code) VALUES (?, ?, 'review')`, fixture.entryID.String(), storetest.DatabaseNow(t, ss))
	require.NoError(t, err)
	_, err = ss.File().ClaimPurgeCandidate(ctx, candidate)
	require.True(t, store.IsConflict(err), "ClaimPurgeCandidate(held after listing) error")
	var claimID *string
	err = ss.GetMaster().Get(ctx, &claimID, `SELECT purge_claim_id FROM file_revisions WHERE id = ?`, fixture.revisionID.String())
	require.NoError(t, err, "purge claim persisted despite hold")
	require.Nil(t, claimID, "purge claim persisted despite hold")
}

type archivedPurgeFixture struct {
	entryID    model.FileEntryID
	revisionID model.FileRevisionID
}

func insertArchivedPurgeFixture(t *testing.T, ss *SQLStore, purpose model.FilePurpose, at time.Time) archivedPurgeFixture {
	t.Helper()
	ctx := context.Background()
	entryID, revisionID := model.NewFileEntryID(), model.NewFileRevisionID()
	_, err := ss.GetMaster().Exec(ctx, `INSERT INTO file_entries (id, created_at, updated_at, archived_at, revision, current_revision_id, indexing_policy, purpose) VALUES (?, ?, ?, ?, 1, NULL, 'none', ?)`, entryID.String(), at.Add(-time.Hour), at, at, string(purpose))
	require.NoError(t, err)
	_, err = ss.GetMaster().Exec(ctx, `INSERT INTO file_revisions (id, file_entry_id, created_at, availability, indexing_state) VALUES (?, ?, ?, 'available', 'not_required')`, revisionID.String(), entryID.String(), at.Add(-time.Hour))
	require.NoError(t, err)
	_, err = ss.GetMaster().Exec(ctx, `UPDATE file_entries SET current_revision_id = ? WHERE id = ?`, revisionID.String(), entryID.String())
	require.NoError(t, err)
	return archivedPurgeFixture{entryID: entryID, revisionID: revisionID}
}
