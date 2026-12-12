// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package jobs

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type invitationMaintenanceStoreFake struct {
	store.OnboardingImportStore
	store.InvitationStore
	results            []*store.InvitationMaintenanceResult
	calls              int
	used               bool
	cleanup, confirmed []store.OnboardingUpload
}

func (*invitationMaintenanceStoreFake) ReconcileFailedOnboardingImports(context.Context, int) (int, error) {
	return 1, nil
}

func (f *invitationMaintenanceStoreFake) ListExpiredOnboardingImports(context.Context, int, time.Time) ([]model.OnboardingImportID, error) {
	return nil, nil
}

func (f *invitationMaintenanceStoreFake) ClaimOnboardingUploadCleanup(context.Context, int) ([]store.OnboardingUpload, error) {
	return f.cleanup, nil
}

func (f *invitationMaintenanceStoreFake) ConfirmOnboardingUploadCleanup(_ context.Context, upload store.OnboardingUpload) error {
	f.confirmed = append(f.confirmed, upload)
	return nil
}

func (f *invitationMaintenanceStoreFake) OnboardingFileInUse(context.Context, model.OnboardingImportID) (bool, error) {
	return f.used, nil
}

func (f *invitationMaintenanceStoreFake) PurgeOnboardingImport(ctx context.Context, input *store.OnboardingImportPurge) (bool, error) {
	return true, nil
}

type onboardingImportFilesMaintenanceFake struct {
	staged  []model.OnboardingImportID
	removed []model.OnboardingImportID
}

func (*onboardingImportFilesMaintenanceFake) StageOnboardingImport(context.Context, model.OnboardingImportID, io.Reader, int64) (string, int64, error) {
	return "", 0, nil
}
func (*onboardingImportFilesMaintenanceFake) IsOnboardingImportTooLarge(error) bool { return false }
func (*onboardingImportFilesMaintenanceFake) OpenOnboardingImport(context.Context, model.OnboardingImportID) (io.ReadCloser, error) {
	return nil, nil
}
func (f *onboardingImportFilesMaintenanceFake) RemoveOnboardingImport(_ context.Context, id model.OnboardingImportID) error {
	f.removed = append(f.removed, id)
	return nil
}
func (f *onboardingImportFilesMaintenanceFake) ListOnboardingImportFiles(context.Context, string, int, time.Time) ([]model.OnboardingImportID, string, error) {
	return f.staged, "", nil
}

func (f *invitationMaintenanceStoreFake) Maintain(context.Context, int) (*store.InvitationMaintenanceResult, error) {
	result := f.results[f.calls]
	f.calls++
	return result, nil
}

func TestInvitationMaintenanceJobConsumesBoundedPages(t *testing.T) {
	at := model.TimeFromMillis(1_800_000_000_000)
	command, _ := json.Marshal(InvitationMaintenanceCommand{PageSize: 25, MaxPages: 3})
	record, _ := model.NewJob(model.NewJobID(), model.JobTypeInvitationMaintenance, command, "maintenance", at, at, 5)
	persistence := &invitationMaintenanceStoreFake{results: []*store.InvitationMaintenanceResult{{Expired: 25, More: true}, {Expired: 2, Purged: 3}}}
	handler := invitationMaintenanceHandler{invitations: persistence, imports: persistence, content: &onboardingImportFilesMaintenanceFake{}, now: func() time.Time { return at }}
	outcome := handler.Run(context.Background(), job.NewExecution(record, nil, nil, nil))
	require.Equal(t, job.OutcomeSucceeded, outcome.Kind, "outcome/calls = %#v", outcome)
	require.Equal(t, 2, persistence.calls, "outcome/calls = %#v", outcome)
	require.True(t, json.Valid(outcome.Result), "outcome/calls = %#v", outcome)
	var result InvitationMaintenanceResult
	require.NoError(t, json.Unmarshal(outcome.Result, &result), "result = %#v", result)
	require.Equal(t, 27, result.Expired, "result = %#v", result)
	require.Equal(t, 3, result.Purged, "result = %#v", result)
	require.Equal(t, 2, result.OnboardingFailed)
	descriptor := invitationMaintenanceDescriptor(handler)
	require.Equal(t, 1, descriptor.Concurrency)
	require.LessOrEqual(t, descriptor.Timeout, 5*time.Minute)
	require.Equal(t, model.JobTypeInvitationMaintenance, descriptor.Type)
}

func TestInvitationMaintenanceRemovesSourceForTerminalImport(t *testing.T) {
	t.Parallel()
	at := model.TimeFromMillis(1_800_000_000_000)
	id := model.NewOnboardingImportID()
	command, _ := json.Marshal(InvitationMaintenanceCommand{PageSize: 25, MaxPages: 1})
	record, _ := model.NewJob(model.NewJobID(), model.JobTypeInvitationMaintenance, command, "maintenance", at, at, 5)
	persistence := &invitationMaintenanceStoreFake{results: []*store.InvitationMaintenanceResult{{}}}
	files := &onboardingImportFilesMaintenanceFake{staged: []model.OnboardingImportID{id}}
	outcome := (invitationMaintenanceHandler{invitations: persistence, imports: persistence, content: files, now: func() time.Time { return at }}).
		Run(context.Background(), job.NewExecution(record, nil, nil, nil))
	require.Equal(t, job.OutcomeSucceeded, outcome.Kind, "terminal source cleanup = %#v", outcome)
	require.Len(t, files.removed, 1, "terminal source cleanup = %#v", outcome)
	require.Equal(t, id, files.removed[0], "terminal source cleanup = %#v", outcome)
}

func TestInvitationMaintenanceConfirmsAbandonedUploadAndPreservesLiveFile(t *testing.T) {
	t.Parallel()
	at := model.TimeFromMillis(1_800_000_000_000)
	command, _ := json.Marshal(InvitationMaintenanceCommand{PageSize: 25, MaxPages: 1})
	record, _ := model.NewJob(model.NewJobID(), model.JobTypeInvitationMaintenance, command, "maintenance", at, at, 5)
	abandoned := store.OnboardingUpload{ID: model.NewOnboardingImportID(), ParseJobID: model.NewJobID()}
	persistence := &invitationMaintenanceStoreFake{results: []*store.InvitationMaintenanceResult{{}}, used: true, cleanup: []store.OnboardingUpload{abandoned}}
	files := &onboardingImportFilesMaintenanceFake{staged: []model.OnboardingImportID{model.NewOnboardingImportID()}}
	outcome := (invitationMaintenanceHandler{invitations: persistence, imports: persistence, content: files, now: func() time.Time { return at }}).
		Run(t.Context(), job.NewExecution(record, nil, nil, nil))
	require.Equal(t, job.OutcomeSucceeded, outcome.Kind)
	require.Equal(t, []model.OnboardingImportID{abandoned.ID}, files.removed)
	require.Equal(t, []store.OnboardingUpload{abandoned}, persistence.confirmed)
}

func TestInvitationMaintenanceProposalIsDurablyDeduplicatedAcrossNodes(t *testing.T) {
	t.Parallel()

	occurrence := time.Date(2026, time.August, 18, 0, 0, 0, 0, time.UTC)
	jobs := &deduplicatingJobEnqueuerFake{jobs: map[string]*model.Job{}}
	first := invitationMaintenanceProposer{jobs: jobs, now: func() time.Time { return occurrence }}
	second := invitationMaintenanceProposer{jobs: jobs, now: func() time.Time { return occurrence.Add(time.Minute) }}
	require.NoError(t, first.Propose(context.Background(), occurrence))
	require.NoError(t, second.Propose(context.Background(), occurrence))
	require.Len(t, jobs.jobs, 1, "logical maintenance jobs")
	for _, job := range jobs.jobs {
		require.Equal(t, model.JobTypeInvitationMaintenance, job.Type)
		require.Equal(t, model.JobDedupePermanent, job.DedupePolicy)
		require.Equal(t, "invitation-maintenance:2026-08-18", job.DedupeKey)
	}
}
