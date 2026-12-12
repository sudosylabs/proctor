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
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSettingsStorageMoveRequiresEmptyInstallation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	persistence := db.Settings()
	seed := newSettingsSeed(t)
	_, err := persistence.Seed(ctx, seed)
	require.NoError(t, err)
	institution, err := db.SeedInstitution(ctx, &model.Institution{Name: "school", DisplayName: "School"})
	require.NoError(t, err)
	actor := saveIntegrationUser(t, ctx, db, &model.User{Username: "admin", Email: "admin@example.edu"})
	cfg := config.Default()
	keys, err := persistence.ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(keys, seed.WrappingKey)
	require.NoError(t, err)
	save := func(path string) error {
		t.Helper()
		doc, saveErr := ring.SealCategory("VFS", cfg)
		require.NoError(t, saveErr)
		audit, saveErr := db.Audit().Save(ctx, &model.AuditEvent{ActorID: actor.ID, Action: string(model.ActionConfigurationChange),
			Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
			ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
			Status: model.AuditStatusAttempt, NodeID: "settings-test"})
		require.NoError(t, saveErr)
		revisions := readSettingsRevisions(t, persistence)
		_, saveErr = persistence.Save(ctx, &store.SettingsSave{Category: "VFS", ExpectedRevision: revisions["VFS"], ExpectedRevisions: revisions, AuditID: audit.ID,
			Value: doc, Author: store.SettingsAuthor{Kind: store.SettingsAuthorUser, UserID: actor.ID}, ChangedPaths: []string{path}})
		return saveErr
	}
	csv := store.OnboardingUpload{ID: model.NewOnboardingImportID(), ParseJobID: model.NewJobID()}
	require.NoError(t, db.OnboardingImport().ReserveOnboardingUpload(ctx, csv))
	cfg.VFS.S3.Bucket = "new-bucket"
	require.True(t, store.IsConflict(save("VFS.S3.Bucket")))
	resolution, err := db.OnboardingImport().ResolveOnboardingUpload(ctx, csv)
	require.NoError(t, err)
	require.True(t, resolution.CleanupPending)
	require.True(t, store.IsConflict(save("VFS.S3.Bucket")))
	require.NoError(t, db.OnboardingImport().ConfirmOnboardingUploadCleanup(ctx, csv))
	require.NoError(t, save("VFS.S3.Bucket"))
	node := store.SettingsNode{NodeID: model.NewID(), Hostname: "storage-first", SettingsKeyID: seed.WrappingKey.ID(), DataKeyID: keys[0].DataKeyID, AppliedRevisions: map[string]int64{"VFS": 1}}
	lease := store.ServingNodeLeaseClaim{NodeID: node.NodeID, LeaseID: model.NewID(), Lifetime: time.Minute}
	_, err = db.ServingNodeLease().Upsert(ctx, &lease)
	require.NoError(t, err)
	require.NoError(t, persistence.UpsertNode(ctx, &node))
	second := node
	second.NodeID, second.Hostname = model.NewID(), "storage-second"
	lease.NodeID, lease.LeaseID = second.NodeID, model.NewID()
	_, err = db.ServingNodeLease().Upsert(ctx, &lease)
	require.NoError(t, err)
	require.NoError(t, persistence.UpsertNode(ctx, &second))
	upload := func() error {
		t.Helper()
		at := model.NowUTC()
		entry, err := model.NewFileEntry(model.NewFileEntryID(), model.FileIndexingNone, at)
		require.NoError(t, err)
		revision, err := model.NewFileRevision(model.NewFileRevisionID(), entry.ID, model.FileAvailabilityPending, model.FileIndexingNotRequired, at)
		require.NoError(t, err)
		reservation, err := model.NewUploadLease(model.NewUploadLeaseID(), revision.ID, actor.ID, at, at.Add(model.UploadLeaseMaximumLifetime))
		require.NoError(t, err)
		_, err = db.File().CreateUpload(ctx, &store.FileUploadCreation{Entry: entry, Revision: revision, Lease: reservation})
		return err
	}
	require.ErrorIs(t, persistence.CheckStorageUpload(ctx), model.ErrStorageMoving)
	checkFencedReservations(t, db, actor.ID)
	require.ErrorIs(t, db.OnboardingImport().ReserveOnboardingUpload(ctx, store.OnboardingUpload{ID: model.NewOnboardingImportID(), ParseJobID: model.NewJobID()}), model.ErrStorageMoving)
	require.ErrorIs(t, upload(), model.ErrStorageMoving)
	node.AppliedRevisions = map[string]int64{"VFS": 2}
	require.NoError(t, persistence.UpsertNode(ctx, &node))
	require.ErrorIs(t, upload(), model.ErrStorageMoving)
	second.AppliedRevisions = node.AppliedRevisions
	require.NoError(t, persistence.UpsertNode(ctx, &second))
	require.NoError(t, persistence.CheckStorageUpload(ctx))
	require.NoError(t, upload())
	second.AppliedRevisions = map[string]int64{"VFS": 1}
	require.NoError(t, persistence.UpsertNode(ctx, &second))
	require.NoError(t, db.AdvanceClock(2*time.Minute))
	require.NoError(t, upload())
	var conflict *store.ErrConflict
	cfg.VFS.Local.Root = t.TempDir()
	require.ErrorAs(t, save("VFS.Local.Root"), &conflict)
	require.Equal(t, "storage move", conflict.Constraint)
	require.Equal(t, int64(2), readSettingsRevisions(t, persistence)["VFS"])
	cfg.VFS.S3.SecretKey = "rotated-test-key"
	require.NoError(t, save("VFS.S3.SecretKey"))
	require.NoError(t, persistence.CheckStorageUpload(ctx))
	require.NoError(t, upload())
}

func checkFencedReservations(t *testing.T, db *SQLStore, actor model.UserID) {
	t.Helper()
	ctx, at := t.Context(), model.NowUTC()
	exam, err := model.NewExam(model.NewExamID(), model.NewAcademicUnitID(), actor, at)
	require.NoError(t, err)
	draft, err := model.NewExamDraft(exam.ID, "copy", "Instructions", model.DefaultExamPolicySet(), actor, at)
	require.NoError(t, err)
	manager, err := model.NewExamManager(exam.ID, actor, actor, at)
	require.NoError(t, err)
	object, err := model.NewStagedStarterWorkspaceObject(model.NewStarterWorkspaceObjectID(), exam.ID, actor, at, at.Add(time.Hour))
	require.NoError(t, err)
	_, err = db.ExamStarterWorkspace().ReserveObject(ctx, &store.ExamStarterWorkspaceReservation{Object: object})
	require.ErrorIs(t, err, model.ErrStorageMoving)
	err = db.ExamAuthoring().ReserveCopy(ctx, &store.ExamCopyReservation{Exam: exam, Draft: draft, Manager: manager, CopyingUntil: at.Add(time.Hour), StarterObjects: []*model.StarterWorkspaceObject{object}})
	require.ErrorIs(t, err, model.ErrStorageMoving)
	entry, err := model.NewFileEntryForPurpose(model.NewFileEntryID(), model.FilePurposeExamResource, model.FileIndexingNone, at)
	require.NoError(t, err)
	revision, err := model.NewFileRevision(model.NewFileRevisionID(), entry.ID, model.FileAvailabilityPending, model.FileIndexingNotRequired, at)
	require.NoError(t, err)
	lease, err := model.NewUploadLease(model.NewUploadLeaseID(), revision.ID, actor, at, at.Add(model.UploadLeaseMaximumLifetime))
	require.NoError(t, err)
	_, err = db.File().CreateRevisionUpload(ctx, &store.FileRevisionUploadCreation{EntryID: entry.ID, Revision: revision, Lease: lease})
	require.ErrorIs(t, err, model.ErrStorageMoving)
	_, err = db.ExamResource().ReserveUpload(ctx, &store.ExamResourceUploadReservation{ExamID: exam.ID, ActorUserID: actor, ExpectedDraftRevision: 1,
		ResourceID: model.NewExamResourceID(), Entry: entry, Revision: revision, Lease: lease})
	require.ErrorIs(t, err, model.ErrStorageMoving)
	err = db.ExamAttemptScreenClip().RecordScreenClipChunk(ctx, &store.ExamAttemptScreenClipChunk{})
	require.ErrorIs(t, err, model.ErrStorageMoving)
	for name, reserve := range map[string]func(*sqlxTxWrapper) error{
		"correction": func(tx *sqlxTxWrapper) error {
			return reserveExamCorrectionResourceStage(ctx, tx, &store.ExamCorrectionResourceStageReservation{ExamID: exam.ID, ActorUserID: actor})
		},
		"attempt object": func(tx *sqlxTxWrapper) error {
			return reserveAttemptWorkspaceObject(ctx, tx, model.NewExamAttemptWorkspaceID(), model.NewAttemptWorkspaceObjectID(), at)
		},
		"admitted starter file": func(tx *sqlxTxWrapper) error {
			return insertAttemptWorkspaceFromStarter(ctx, tx, &store.ExamAttemptConnect{}, examAttemptAdmissionGuard{}, []examAttemptStarterRow{{Kind: string(model.StarterWorkspaceEntryFile)}})
		},
		"exam export": func(tx *sqlxTxWrapper) error {
			return registerExportArtifact(ctx, tx, examExportKind, exportArtifactRef{}, at)
		},
		"audit export": func(tx *sqlxTxWrapper) error {
			return registerExportArtifact(ctx, tx, auditExportKind, exportArtifactRef{}, at)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, reserveErr := runSQLTransaction(ctx, db.GetMaster().Begin, "reserve", func(_ context.Context, tx *sqlxTxWrapper) (struct{}, error) { return struct{}{}, reserve(tx) })
			require.ErrorIs(t, reserveErr, model.ErrStorageMoving)
		})
	}
	id := model.NewOnboardingImportID()
	job, err := model.NewJob(model.NewJobID(), model.JobTypeOnboardingImportParse, json.RawMessage(`{}`), "parse:"+id.String(), at, at, 3)
	require.NoError(t, err)
	principal := model.Principal{UserID: actor, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()), CredentialType: model.CredentialSessionAccess,
		AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationMultiFactor, AuthenticatedAt: at, ClientType: model.SessionClientWeb}
	_, err = db.OnboardingImport().CreateOnboardingImport(ctx, &store.OnboardingImportCreation{Import: &store.OnboardingImport{ID: id, Mode: model.OnboardingImportStudentClass,
		State: model.OnboardingImportParsing, ScopeType: model.RoleScopeClass, ScopeID: model.NewClassID().String(), ActorUserID: actor, Principal: principal,
		ParseJobID: job.ID, CreatedAt: at, UpdatedAt: at, ExpiresAt: at.Add(7 * 24 * time.Hour), Revision: 1, FileName: "roster.csv"}, ParseJob: job, AuditEventID: model.NewAuditEventID(), AuditAt: at})
	require.ErrorIs(t, err, model.ErrStorageMoving)
}
