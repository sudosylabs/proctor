// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AuditExportSQLProbe reaches what the AuditExportStore contract keeps
// private.
type AuditExportSQLProbe struct {
	PrepareEvent  func(*testing.T, context.Context, *model.AuditEvent, time.Time) func()
	SetPolicy     func(t *testing.T, ctx context.Context, days int)
	Expire        func(t *testing.T, ctx context.Context, id model.AuditExportID)
	ArtifactCount func(t *testing.T, ctx context.Context, id model.AuditExportID) int
}

func TestAuditExportStore(t *testing.T, ss store.Store, probe AuditExportSQLProbe) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	requester := saveUser(t, ctx, ss)
	exports := ss.AuditExport()
	root := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "audit-root").ID
	otherRoot := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "audit-other").ID
	child := saveAcademicUnit(t, ctx, ss, institution.ID.String(), root.String(), "audit-child")
	until := model.TimeUTC(time.Now().Add(-time.Minute))
	query := store.AuditListOptions{
		Actions: []string{model.AcademicAuditActions()[0]}, Status: model.AuditStatusSuccess, Ascending: true,
		Resource: &model.Resource{Type: model.ResourceUser, ID: requester.ID.String()},
		Since:    until.Add(-time.Hour), Until: until,
		Visibility: store.AuditVisibilityScope{AcademicUnitRootIDs: []model.AcademicUnitID{root}, AllowedActions: model.AcademicAuditActions()},
	}
	newCreation := func(t *testing.T, format model.AuditExportFormat) *store.AuditExportCreation {
		t.Helper()
		topologyRevision, err := exports.TopologyRevision(ctx)
		require.NoError(t, err)
		audit, err := ss.Audit().Save(ctx, &model.AuditEvent{
			ActorID: requester.ID, Action: string(model.ActionAcademicAuditView),
			Resource:  model.Resource{Type: model.ResourceAcademicUnit, ID: root.String()},
			ScopeType: model.RoleScopeAcademicUnit, ScopeID: root.String(),
			Status: model.AuditStatusAttempt, NodeID: "test-node",
		})
		require.NoError(t, err)
		return &store.AuditExportCreation{
			Export: &model.AuditExport{
				ID: model.NewAuditExportID(), RequesterUserID: requester.ID, Format: format, Redacted: true,
				JobID: model.NewJobID(), EventCount: 3,
			},
			Query: query, AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss), TopologyRevision: topologyRevision,
		}
	}
	claim := func(t *testing.T, export *model.AuditExport) store.AuditExportBuild {
		t.Helper()
		token, err := model.NewJobClaimToken()
		require.NoError(t, err)
		claimed, err := ss.Job().ClaimNext(ctx, &store.JobClaimRequest{
			Types: []model.JobType{model.JobTypeAuditExportBuild}, NodeID: "audit-export-test", ClaimToken: token, LeaseDuration: time.Minute,
		})
		require.NoError(t, err)
		require.NotNil(t, claimed)
		require.Equal(t, export.JobID, claimed.Job.ID)
		return store.AuditExportBuild{
			AuditExportArtifact: store.AuditExportArtifact{ExportID: export.ID, AttemptID: claimed.Attempt.ID},
			JobID:               claimed.Job.ID, ClaimToken: token,
		}
	}

	input := newCreation(t, model.AuditExportCSV)
	command := examCommand(requester.ID, store.AuditExportCreateOperation, "audit-export", "audit-export")
	_, err := exports.Create(ctx, input, command)
	require.Truef(t, store.IsConflict(err), "unconfigured expiry accepted: %v", err)
	probe.SetPolicy(t, ctx, 1)

	prepared := &model.AuditEvent{
		ActorID: requester.ID, Action: query.Actions[0], Resource: *query.Resource,
		ScopeType: model.RoleScopeAcademicUnit, ScopeID: root.String(), Status: model.AuditStatusSuccess, NodeID: "test-node",
	}
	probe.PrepareEvent(t, ctx, prepared, until.Add(-time.Minute))()
	probe.PrepareEvent(t, ctx, prepared, until.Add(-time.Second))()
	commitLate := probe.PrepareEvent(t, ctx, prepared, until.Add(-30*time.Second))
	created, err := exports.Create(ctx, input, command)
	require.NoError(t, err)
	require.Equal(t, model.ExamExportQueued, created.State)
	require.Equal(t, 24*time.Hour, created.ExpiresAt.Sub(created.CreatedAt))
	require.True(t, created.Redacted)
	buildJob, err := ss.Job().Get(ctx, input.Export.JobID)
	require.NoError(t, err)
	require.Equal(t, model.JobTypeAuditExportBuild, buildJob.Type)
	require.Equal(t, requester.ID, buildJob.CreatedByUserID)
	completed, err := ss.Audit().Get(ctx, input.AuditEventID)
	require.NoError(t, err)
	require.Equal(t, model.AuditStatusSuccess, completed.Status, "the request was not audited with the export")

	replayed, err := exports.Create(ctx, newCreation(t, model.AuditExportCSV), command)
	require.NoError(t, err)
	require.Equal(t, created.ID, replayed.ID, "a retry created a second export")
	require.Equal(t, created.ExpiresAt, replayed.ExpiresAt, "a retry extended the expiry")

	read, err := exports.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, query.Visibility, read.Visibility, "the frozen visibility changed")
	require.Zero(t, read.Artifact)

	build := claim(t, created)
	snapshot, err := exports.BeginBuild(ctx, &build)
	require.NoError(t, err)
	expected := query
	expected.FrozenExportID = created.ID
	require.Equal(t, expected, snapshot.Query, "the build read other filters than were frozen")
	require.Equal(t, 2, created.EventCount)
	page := snapshot.Query
	page.Limit = 1
	first, err := ss.Audit().List(ctx, page)
	require.NoError(t, err)
	require.Len(t, first, 1)
	commitLate()
	page.BeforeCreatedAt, page.BeforeID, page.Limit = first[0].CreatedAt, first[0].ID, 10
	second, err := ss.Audit().List(ctx, page)
	require.NoError(t, err)
	require.Len(t, second, 1)
	require.Equal(t, until.Add(-time.Second), second[0].CreatedAt)
	bounded := page
	bounded.Until = second[0].CreatedAt
	outside, err := ss.Audit().List(ctx, bounded)
	require.NoError(t, err)
	require.Empty(t, outside, "the frozen page must respect the exclusive end even with a cursor")
	bounded = page
	bounded.Since = second[0].CreatedAt.Add(time.Microsecond)
	outside, err = ss.Audit().List(ctx, bounded)
	require.NoError(t, err)
	require.Empty(t, outside, "the frozen page must respect the lower bound")
	bounded.Since = second[0].CreatedAt
	edge, err := ss.Audit().List(ctx, bounded)
	require.NoError(t, err)
	require.Equal(t, second, edge, "the lower bound is inclusive")
	page.FrozenExportID = ""
	live, err := ss.Audit().List(ctx, page)
	require.NoError(t, err)
	require.Len(t, live, 2, "control listing must see the backdated commit")
	_, err = exports.BeginBuild(ctx, &build)
	require.True(t, store.IsConflict(err), "one attempt began two builds")
	purge, err := exports.BeginPurgeBatch(ctx, 100)
	require.NoError(t, err)
	require.Empty(t, purge, "a running writer's artifact was offered for removal")

	stale := build
	stale.ClaimToken, _ = model.NewJobClaimToken()
	err = exports.Publish(ctx, &store.AuditExportPublication{AuditExportBuild: stale, SizeBytes: 42, SHA256: strings.Repeat("a", 64), EventCount: 2})
	require.True(t, store.IsConflict(err), "a stale claim published")
	publication := &store.AuditExportPublication{AuditExportBuild: build, SizeBytes: 42, SHA256: strings.Repeat("a", 64), EventCount: 2}
	require.NoError(t, exports.Publish(ctx, publication))
	require.NoError(t, exports.Publish(ctx, publication), "an exact republication was refused")

	read, err = exports.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, model.ExamExportReady, read.Export.State)
	require.Equal(t, build.AuditExportArtifact, read.Artifact)
	require.Equal(t, 2, read.Export.EventCount, "the published count is the file's")
	require.Equal(t, query.Visibility, read.Visibility, "publication dropped the frozen visibility")
	purge, err = exports.BeginPurgeBatch(ctx, 100)
	require.NoError(t, err)
	require.Empty(t, purge, "the published file was offered for removal")

	beforeMove, err := exports.TopologyRevision(ctx)
	require.NoError(t, err)
	child, err = UpdateAcademicUnit(ctx, ss, child)
	require.NoError(t, err)
	unchanged, err := exports.TopologyRevision(ctx)
	require.NoError(t, err)
	require.Equal(t, beforeMove, unchanged, "a no-op ownership update must preserve the audit export")
	child.ParentID = otherRoot
	child, err = UpdateAcademicUnit(ctx, ss, child)
	require.NoError(t, err)
	changed, err := exports.TopologyRevision(ctx)
	require.NoError(t, err)
	require.Equal(t, beforeMove+1, changed)
	read, err = exports.Get(ctx, created.ID)
	require.NoError(t, err)
	require.True(t, read.TopologyChanged)
	require.Zero(t, read.Artifact, "a ready file with an obsolete subtree must not be exposed")

	// Expiry hides the file at once and the sweep then removes it.
	probe.Expire(t, ctx, created.ID)
	read, err = exports.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, model.ExamExportExpired, read.Export.State)
	require.Zero(t, read.Artifact, "an expired export still names its file")
	reconciled, err := exports.Reconcile(ctx, 100)
	require.NoError(t, err)
	require.Equal(t, 1, reconciled)
	purge, err = exports.BeginPurgeBatch(ctx, 100)
	require.NoError(t, err)
	require.Equal(t, []store.AuditExportArtifact{build.AuditExportArtifact}, purge)
	require.NoError(t, exports.CompletePurge(ctx, purge[0]))
	require.Equal(t, 0, probe.ArtifactCount(t, ctx, created.ID), "a removed file kept its reference")

	// A build that fails leaves its writer's key for cleanup until the writer
	// is known to have returned.
	failed := newCreation(t, model.AuditExportJSONL)
	failedExport, err := exports.Create(ctx, failed, examCommand(requester.ID, store.AuditExportCreateOperation, "audit-export-failed", "audit-export-failed"))
	require.NoError(t, err)
	failedBuild := claim(t, failedExport)
	_, err = exports.BeginBuild(ctx, &failedBuild)
	require.NoError(t, err)
	_, err = ss.Job().Complete(ctx, &store.JobCompletion{
		AttemptID: failedBuild.AttemptID, ClaimToken: failedBuild.ClaimToken,
		Kind: store.JobCompletionPermanentFailure, PublicErrorCode: "audit.export.unavailable",
	})
	require.NoError(t, err)
	read, err = exports.Get(ctx, failedExport.ID)
	require.NoError(t, err)
	require.Equal(t, model.ExamExportFailed, read.Export.State, "the terminal Job is visible before reconciliation")
	reconciled, err = exports.Reconcile(ctx, 100)
	require.NoError(t, err)
	require.Equal(t, 1, reconciled)
	read, err = exports.Get(ctx, failedExport.ID)
	require.NoError(t, err)
	require.Equal(t, model.ExamExportFailed, read.Export.State)
	purge, err = exports.BeginPurgeBatch(ctx, 100)
	require.NoError(t, err)
	require.Equal(t, []store.AuditExportArtifact{failedBuild.AuditExportArtifact}, purge)
	require.NoError(t, exports.CompletePurge(ctx, purge[0]))
	require.Equal(t, 1, probe.ArtifactCount(t, ctx, failedExport.ID), "an unfinished writer lost its cleanup reference")
	require.NoError(t, exports.FinishWriter(ctx, failedBuild.AuditExportArtifact))
	require.NoError(t, exports.CompletePurge(ctx, failedBuild.AuditExportArtifact))
	require.Equal(t, 0, probe.ArtifactCount(t, ctx, failedExport.ID), "a finished writer kept its cleanup reference")

	t.Run("completion does not remove a selected attempt", func(t *testing.T) {
		attempt, saveErr := ss.Audit().Save(ctx, &model.AuditEvent{
			ActorID: requester.ID, Action: query.Actions[0], Resource: *query.Resource,
			ScopeType: model.RoleScopeAcademicUnit, ScopeID: root.String(), Status: model.AuditStatusAttempt, NodeID: "test-node",
		})
		require.NoError(t, saveErr)
		pending := newCreation(t, model.AuditExportCSV)
		pending.Query.Status = model.AuditStatusAttempt
		pending.Query.Until = DatabaseNow(t, ss).Add(time.Second)
		file, createErr := exports.Create(ctx, pending, examCommand(requester.ID, store.AuditExportCreateOperation, "pending-export", "pending-export"))
		require.NoError(t, createErr)
		require.Equal(t, 1, file.EventCount)
		_, completeErr := ss.Audit().Complete(ctx, &store.AuditCompletion{ID: attempt.ID, Status: model.AuditStatusSuccess, UpdateAt: DatabaseNow(t, ss)})
		require.NoError(t, completeErr)
		claimed := claim(t, file)
		selected, beginErr := exports.BeginBuild(ctx, &claimed)
		require.NoError(t, beginErr)
		selection := selected.Query
		selection.Limit = 10
		rows, listErr := ss.Audit().List(ctx, selection)
		require.NoError(t, listErr)
		require.Len(t, rows, 1)
		require.Equal(t, attempt.ID, rows[0].ID)
		require.Equal(t, model.AuditStatusSuccess, rows[0].Status)
		selection.Visibility.AcademicUnitRootIDs = []model.AcademicUnitID{otherRoot}
		hidden, listErr := ss.Audit().List(ctx, selection)
		require.NoError(t, listErr)
		require.Empty(t, hidden, "membership must never bypass visibility")
	})

	scoped, err := exports.Create(ctx, newCreation(t, model.AuditExportCSV),
		examCommand(requester.ID, store.AuditExportCreateOperation, "audit-move-build", "audit-move-build"))
	require.NoError(t, err)
	scopedBuild := claim(t, scoped)
	_, err = exports.BeginBuild(ctx, &scopedBuild)
	require.NoError(t, err)
	staleCreation := newCreation(t, model.AuditExportCSV)
	child.ParentID = root
	_, err = UpdateAcademicUnit(ctx, ss, child)
	require.NoError(t, err)
	_, err = exports.Create(ctx, staleCreation,
		examCommand(requester.ID, store.AuditExportCreateOperation, "audit-move-create", "audit-move-create"))
	var topologyConflict *store.ErrConflict
	require.ErrorAs(t, err, &topologyConflict)
	require.Equal(t, "topology_changed", topologyConflict.Constraint, "creation fenced a count made under obsolete ownership")
	_, err = exports.BeginBuild(ctx, &scopedBuild)
	require.ErrorAs(t, err, &topologyConflict)
	require.Equal(t, "topology_changed", topologyConflict.Constraint)
	err = exports.Publish(ctx, &store.AuditExportPublication{
		AuditExportBuild: scopedBuild, SizeBytes: 42, SHA256: strings.Repeat("a", 64), EventCount: 1,
	})
	require.ErrorAs(t, err, &topologyConflict)
	require.Equal(t, "topology_changed", topologyConflict.Constraint, "publication fenced a topology change during file construction")
}
