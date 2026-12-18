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

// saveFixtureEnvironmentProfile makes actorID a system administrator and
// creates a live environment profile, returning its ID.
func saveFixtureEnvironmentProfile(t *testing.T, ctx context.Context, ss store.Store, institutionID model.InstitutionID,
	actorID model.UserID,
) model.EnvironmentProfileID {
	t.Helper()
	role, err := ss.Role().GetByName(ctx, model.SystemAdministratorRoleName)
	if store.IsNotFound(err) {
		role, err = SaveRole(ctx, ss, &model.Role{Name: model.SystemAdministratorRoleName, DisplayName: "System Administrator",
			Permissions: model.AllActions(), BuiltIn: true})
	}
	require.NoError(t, err)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: actorID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institutionID.String(), StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
	require.NoError(t, err)
	return createFixtureEnvironmentProfile(t, ctx, ss, institutionID, actorID)
}

func createFixtureEnvironmentProfile(t *testing.T, ctx context.Context, ss store.Store, institutionID model.InstitutionID,
	administratorID model.UserID,
) model.EnvironmentProfileID {
	t.Helper()
	profile, err := model.NewEnvironmentProfile(model.NewEnvironmentProfileID(), model.EnvironmentProfileSpecification{
		Name: "fixture-" + strings.ToLower(model.NewID()[:10]), Image: "python-3.12",
		Resources: model.EnvironmentResources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 2 << 30},
		Network:   model.EnvironmentNetworkNone, IdleWindow: 10 * time.Minute, MaxTerminals: 4,
	}, administratorID, DatabaseNow(t, ss))
	require.NoError(t, err)
	input := &store.EnvironmentProfileCreation{Profile: profile}
	input.AuditEventID, input.AuditAt = saveEnvironmentProfileAudit(t, ctx, ss, institutionID, administratorID)
	created, err := ss.EnvironmentProfile().Create(ctx, input,
		environmentProfileCommand(administratorID, store.EnvironmentProfileCreateOperation, "fixture-"+profile.ID.String()))
	require.NoError(t, err)
	return created.Profile.ID
}

// TestAttemptEnvironmentStore checks that facts create and steer an attempt's
// environment, that runtime leases fence their owners, and that an owner
// writes only under its current lease and the revision it read.
func TestAttemptEnvironmentStore(t *testing.T, ss store.Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	environments, leases := ss.AttemptEnvironment(), ss.AttemptRuntimeLease()
	t.Run("committed lifecycle", func(t *testing.T) { testEnvironmentFactsAgainstCommittedLifecycle(t, ctx, ss) })

	preview := model.PreviewPolicy{Enabled: true, Ports: []model.PortRange{{From: 3000, To: 3999}, {From: 5173, To: 5173}}}
	fixture := newExamAttemptFixtureWithExecution(t, ctx, ss, model.ExecutionPolicy{Enabled: true, RecordInput: true, Terminals: 2, Preview: preview})
	supervising := supervisingCandidate(t, ctx, ss, fixture)
	connected, _ := connectEnvironmentFixture(t, ctx, ss, fixture, "attempt-environment-connect")
	attemptID, sittingID := connected.Attempt.ID, fixture.sitting.ID
	fact := func(kind model.AttemptEnvironmentFactKind, generation int64, reason model.AttemptParticipationEndReason) model.AttemptEnvironmentFact {
		return model.AttemptEnvironmentFact{Kind: kind, AttemptID: attemptID, SittingID: sittingID, Generation: generation,
			Reason: reason, OccurredAt: DatabaseNow(t, ss)}
	}

	started, err := environments.ApplyFact(ctx, fact(model.AttemptEnvironmentFactParticipationStarted, 1, ""))
	require.NoError(t, err)
	require.Equal(t, []model.ExamAttemptID{attemptID}, started.Changed)
	environment, err := environments.Get(ctx, attemptID)
	require.NoError(t, err)
	require.Equal(t, model.AttemptEnvironmentDesiredRunning, environment.Desired)
	require.Equal(t, model.AttemptEnvironmentPending, environment.State)
	require.Equal(t, 2, environment.Terminals)
	require.True(t, environment.RecordInput)
	require.Equal(t, preview, environment.Preview)
	require.Equal(t, "python-3.12", environment.Image, "the profile is copied")
	repeated, err := environments.ApplyFact(ctx, fact(model.AttemptEnvironmentFactParticipationStarted, 1, ""))
	require.NoError(t, err)
	require.Empty(t, repeated.Changed)

	t.Run("execution seed", func(t *testing.T) {
		files, seedErr := environments.AttemptSeedFiles(ctx, attemptID)
		require.NoError(t, seedErr)
		require.Len(t, files, 2, "the admission revision's starter directory and file")
		require.Equal(t, store.ExecutionSeedFile{Path: "cmd", Kind: model.StarterWorkspaceEntryDirectory}, files[0])
		require.Equal(t, "cmd/main.go", files[1].Path)
		require.Equal(t, model.StarterWorkspaceEntryFile, files[1].Kind)
		require.False(t, files[1].ObjectID.IsZero())
		require.Equal(t, int64(13), files[1].Size)
		require.Len(t, files[1].SHA256, 64)
		revisionFiles, seedErr := environments.RevisionSeedFiles(ctx, fixture.revisionID)
		require.NoError(t, seedErr)
		require.Equal(t, files, revisionFiles)
		revisions, seedErr := environments.ListSeedRevisions(ctx)
		require.NoError(t, seedErr)
		require.Contains(t, revisions, fixture.revisionID, "an open sitting keeps its revision's seed")
	})

	// The sitting's managers see the environment on the board.
	board, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
		ExamID: fixture.examID, SittingID: sittingID, ExcludeCandidateUserID: fixture.manager.ID, Limit: 10})
	require.NoError(t, err)
	require.Zero(t, board.EnvironmentsWaitingCapacity)
	var listed *store.SittingCandidateEnvironment
	for _, item := range board.Items {
		if item.Attempt != nil && item.Attempt.ID == attemptID {
			listed = item.Environment
		}
	}
	require.NotNil(t, listed, "the board shows the candidate's environment")
	require.Equal(t, model.AttemptEnvironmentPending, listed.State)
	require.Equal(t, model.AttemptEnvironmentDesiredRunning, listed.Desired)

	// A manager asks for a new machine of the incarnation they saw; asking
	// again repeats, and another incarnation conflicts.
	replace := func(t *testing.T, expected int64, key string) (*store.AttemptEnvironmentReplacementResult, error) {
		t.Helper()
		return environments.Replace(ctx, &store.AttemptEnvironmentReplacement{ExamID: fixture.examID, SittingID: sittingID,
			AttemptID: attemptID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedIncarnation: expected,
			AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)},
			examCommand(fixture.manager.ID, store.AttemptEnvironmentReplaceOperation, key, key))
	}
	replaced, err := replace(t, 0, "replace-first")
	require.NoError(t, err)
	require.Equal(t, int64(1), replaced.ReplaceBefore)
	require.True(t, replaced.Environment.ReplacePending())
	replayed, err := replace(t, 0, "replace-first")
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	again, err := replace(t, 0, "replace-again")
	require.NoError(t, err)
	require.Equal(t, replaced.Environment.Revision, again.Environment.Revision, "the same incarnation again changes nothing")
	_, err = replace(t, 1, "replace-newer")
	requireConflictConstraint(t, err, "attempt_environment_incarnation")
	_, err = environments.Replace(ctx, &store.AttemptEnvironmentReplacement{ExamID: fixture.examID, SittingID: sittingID,
		AttemptID: attemptID, Authority: supervising, ExpectedIncarnation: 0,
		AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.candidate.ID, store.AttemptEnvironmentReplaceOperation, "replace-self", "replace-self"))
	require.True(t, store.IsNotFound(err), "a candidate replaced their own environment: %v", err)

	// A sitting fact reaches every environment in the sitting.
	transition := func() *store.ExamSittingManagerTransition {
		return &store.ExamSittingManagerTransition{ExamID: fixture.examID, SittingID: sittingID,
			Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedRevision: fixture.sitting.Revision,
			PrivateReason: "environment lifecycle", ChangedAt: DatabaseNow(t, ss),
			AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID,
			AuditAt:      DatabaseNow(t, ss)}
	}
	pause, err := ss.ExamSitting().Pause(ctx, transition(),
		examCommand(fixture.manager.ID, "exam.sitting.pause", "environment-pause", "environment-pause"))
	require.NoError(t, err)
	fixture.sitting = pause.Value.Sitting
	pauseAt := fixture.sitting.UpdatedAt
	paused, err := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: model.AttemptEnvironmentFactSittingPaused,
		SittingID: sittingID, OccurredAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, []model.ExamAttemptID{attemptID}, paused.Changed)
	resume, err := ss.ExamSitting().Resume(ctx, transition(),
		examCommand(fixture.manager.ID, "exam.sitting.resume", "environment-resume", "environment-resume"))
	require.NoError(t, err)
	fixture.sitting = resume.Value.Sitting
	delayedPause, err := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: model.AttemptEnvironmentFactSittingPaused,
		SittingID: sittingID, OccurredAt: pauseAt})
	require.NoError(t, err)
	require.Empty(t, delayedPause.Changed)
	resumed, err := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: model.AttemptEnvironmentFactSittingResumed,
		SittingID: sittingID, OccurredAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, []model.ExamAttemptID{attemptID}, resumed.Changed, "the Participation is active, so it thaws")
	environment, err = environments.Get(ctx, attemptID)
	require.NoError(t, err)
	require.Equal(t, model.AttemptEnvironmentDesiredRunning, environment.Desired)

	// One node holds the lease at a time, and each claim takes a new fence.
	AdvanceClock(t, ss, time.Millisecond)
	lease, err := leases.Claim(ctx, &store.AttemptRuntimeLeaseClaim{AttemptID: attemptID, NodeID: "node-a", Lifetime: time.Minute})
	require.NoError(t, err)
	require.NotNil(t, lease)
	other, err := leases.Claim(ctx, &store.AttemptRuntimeLeaseClaim{AttemptID: attemptID, NodeID: "node-b", Lifetime: time.Minute})
	require.NoError(t, err)
	require.Nil(t, other, "a live lease is not taken over")
	available, err := leases.ClaimAvailable(ctx, &store.AttemptRuntimeLeaseAvailableClaim{NodeID: "node-b", Lifetime: time.Minute, Limit: 1000})
	require.NoError(t, err)
	for _, claimed := range available {
		require.NotEqual(t, attemptID, claimed.AttemptID, "a held environment is not available")
		require.NoError(t, leases.Release(ctx, &store.AttemptRuntimeLeaseRelease{Lease: claimed}))
	}
	renewed, err := leases.Renew(ctx, &store.AttemptRuntimeLeaseRenewal{Lease: *lease, Lifetime: 2 * time.Minute})
	require.NoError(t, err)
	require.Equal(t, lease.Fence, renewed.Fence)
	require.True(t, renewed.ExpiresAt.After(lease.ExpiresAt))

	// The owner writes under its lease and the revision it read.
	owned := *environment
	owned.State, owned.Incarnation, owned.Host, owned.Epoch = model.AttemptEnvironmentRunning, 1, "exec-1", "epoch-1"
	owned.GrantID = model.AttemptEnvironmentGrantID(attemptID, owned.Incarnation)
	owned.HostRevision = 7
	owned.Seed = strings.Repeat("ab", 32)
	owned.ProjectionCursor, owned.EvidenceSequence = 3, 2
	projectedFile := model.NewAttemptWorkspaceEntryID()
	owned.ProjectedVersions = map[model.AttemptWorkspaceEntryID]model.WorkspaceContentVersion{
		projectedFile: model.NewWorkspaceContentVersion(),
	}
	owned.SyncPaths = []model.AttemptEnvironmentSyncPath{
		{Path: "node_modules", Status: model.AttemptEnvironmentPathIgnored, Reason: model.AttemptEnvironmentIgnoredByDefault},
		{Path: "big.bin", Status: model.AttemptEnvironmentPathRefused, Reason: "exam.attempt.workspace.size_limit"},
	}
	saved, err := environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *renewed,
		ExpectedRevision: environment.Revision, Progress: owned.AttemptEnvironmentProgress})
	require.NoError(t, err)
	require.Equal(t, environment.Revision+1, saved.Revision)
	require.Equal(t, owned.GrantID, saved.GrantID)
	t.Run("inventory protects the live owner", func(t *testing.T) {
		require.NoError(t, environments.QueueSupersededGrants(ctx, &store.ObservedExecutionGrants{
			Host: saved.Host, HostRevision: saved.HostRevision, GrantIDs: []string{saved.GrantID},
		}))
		grants, claimErr := environments.ClaimRetiredGrants(ctx)
		require.NoError(t, claimErr)
		require.Empty(t, grants)
	})
	reread, err := environments.Get(ctx, attemptID)
	require.NoError(t, err)
	require.Equal(t, owned.ProjectedVersions, reread.ProjectedVersions, "the projected versions round-trip")
	require.Equal(t, owned.HostRevision, reread.HostRevision, "adopting owners must use the grant’s original host settings")
	require.Equal(t, owned.SyncPaths, reread.SyncPaths, "the sync statuses round-trip in order")
	require.Equal(t, owned.Seed, reread.Seed, "every later Ensure names the machine's seed")
	invalid := owned
	invalid.SyncPaths = []model.AttemptEnvironmentSyncPath{{Path: "x", Status: "synced", Reason: "default"}}
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *renewed,
		ExpectedRevision: saved.Revision, Progress: invalid.AttemptEnvironmentProgress})
	requireInvalidInput(t, err, "SaveOwner(an unknown sync status)")
	require.Equal(t, int64(2), reread.EvidenceSequence)
	require.Equal(t, model.AttemptEnvironmentDesiredRunning, saved.Desired, "the owner does not set what is desired")
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *renewed,
		ExpectedRevision: environment.Revision, Progress: owned.AttemptEnvironmentProgress})
	requireConflictConstraint(t, err, "attempt_environment_revision")

	// A released lease fences its old owner out, and the next claim moves on.
	require.NoError(t, leases.Release(ctx, &store.AttemptRuntimeLeaseRelease{Lease: *renewed}))
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *renewed,
		ExpectedRevision: saved.Revision, Progress: owned.AttemptEnvironmentProgress})
	require.ErrorIs(t, err, store.ErrAttemptRuntimeLeaseLost, "a released lease still writes")
	_, err = leases.Renew(ctx, &store.AttemptRuntimeLeaseRenewal{Lease: *renewed, Lifetime: time.Minute})
	require.ErrorIs(t, err, store.ErrAttemptRuntimeLeaseLost, "a released lease renews")
	next, err := leases.Claim(ctx, &store.AttemptRuntimeLeaseClaim{AttemptID: attemptID, NodeID: "node-b", Lifetime: time.Minute})
	require.NoError(t, err)
	require.NotNil(t, next)
	require.Greater(t, next.Fence, lease.Fence)

	// A seal asks for a settle; the owner completes it, or the seal records
	// it as a gap and goes ahead.
	first, err := environments.RequestSettle(ctx, attemptID)
	require.NoError(t, err)
	require.Equal(t, int64(1), first)
	pending, err := environments.Get(ctx, attemptID)
	require.NoError(t, err)
	require.True(t, pending.SettlePending())
	require.False(t, pending.SettleRequestedAt.IsZero(), "the settle's budget counts from when it was asked")
	settled := *pending
	settled.SettleCompleted = 2
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *next,
		ExpectedRevision: pending.Revision, Progress: settled.AttemptEnvironmentProgress})
	requireInvalidInput(t, err, "SaveOwner(a settle nobody asked)")
	settled.SettleCompleted = 1
	completed, err := environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *next,
		ExpectedRevision: pending.Revision, Progress: settled.AttemptEnvironmentProgress})
	require.NoError(t, err)
	require.False(t, completed.SettlePending())
	closeSitting := transition()
	closeSitting.FinalizeJob = newExamSittingFinalizeJob(t, sittingID, closeSitting.ExpectedRevision+1, closeSitting.ChangedAt)
	_, err = ss.ExamSitting().EarlyClose(ctx, closeSitting,
		examCommand(fixture.manager.ID, "exam.sitting.close", "environment-close", "environment-close"))
	require.NoError(t, err)
	closing, err := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: model.AttemptEnvironmentFactSittingClosing,
		SittingID: sittingID, OccurredAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, []model.ExamAttemptID{attemptID}, closing.PendingSettles, "a closing Sitting wakes pending owners")
	duplicateClosing, err := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: model.AttemptEnvironmentFactSittingClosing,
		SittingID: sittingID, OccurredAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Empty(t, duplicateClosing.Changed)
	gap := &store.AttemptEnvironmentSettleGap{AttemptID: attemptID, Settle: 2, EvidenceID: model.NewIntegrityEvidenceID(),
		ObservedAt: DatabaseNow(t, ss)}
	require.NoError(t, environments.RecordSettleIncomplete(ctx, gap))
	require.NoError(t, environments.RecordSettleIncomplete(ctx, gap), "a recorded settle gap repeats as nothing")
	given, err := environments.Get(ctx, attemptID)
	require.NoError(t, err)
	require.Equal(t, int64(2), given.SettleCompleted)
	err = environments.RecordSettleIncomplete(ctx, &store.AttemptEnvironmentSettleGap{AttemptID: attemptID, Settle: 3,
		EvidenceID: model.NewIntegrityEvidenceID(), ObservedAt: DatabaseNow(t, ss)})
	requireInvalidInput(t, err, "RecordSettleIncomplete(a settle nobody asked)")

	// Seal after settling the held guest, then deliver the submission fact.
	sealEnvironmentAttemptAtClosing(t, ctx, ss, fixture)
	submission := fact(model.AttemptEnvironmentFactSubmitted, 0, "")
	submitted, err := environments.ApplyFact(ctx, submission)
	require.NoError(t, err)
	require.Equal(t, []model.ExamAttemptID{attemptID}, submitted.Changed)
	repeatedSubmission, err := environments.ApplyFact(ctx, submission)
	require.NoError(t, err)
	require.Empty(t, repeatedSubmission.Changed)
	after, err := environments.ApplyFact(ctx, fact(model.AttemptEnvironmentFactParticipationStarted, 2, ""))
	require.NoError(t, err)
	require.Empty(t, after.Changed)
	environment, err = environments.Get(ctx, attemptID)
	require.NoError(t, err)
	require.Equal(t, model.AttemptEnvironmentDesiredEnded, environment.Desired)
	require.False(t, environment.Done(), "it is done once its owner ends it")

	// An attempt whose revision does not enable execution has none.
	plain := newExamAttemptFixture(t, ctx, ss)
	plainConnected, _ := connectEnvironmentFixture(t, ctx, ss, plain, "attempt-environment-plain")
	none, err := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: model.AttemptEnvironmentFactParticipationStarted,
		AttemptID: plainConnected.Attempt.ID, SittingID: plain.sitting.ID, Generation: 1, OccurredAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Empty(t, none.Changed)

	AdvanceClockPast(t, ss, next.ExpiresAt)
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *next,
		ExpectedRevision: environment.Revision, Progress: environment.AttemptEnvironmentProgress})
	require.ErrorIs(t, err, store.ErrAttemptRuntimeLeaseLost, "an expired lease still writes")
	next, err = leases.Claim(ctx, &store.AttemptRuntimeLeaseClaim{AttemptID: attemptID, NodeID: "node-b", Lifetime: time.Minute})
	require.NoError(t, err)
	require.NotNil(t, next)

	finished := *environment
	finished.State = model.AttemptEnvironmentEnded
	finished.Host, finished.HostRevision, finished.GrantID, finished.Epoch, finished.Seed = "", 0, "", "", ""
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{Lease: *next,
		ExpectedRevision: environment.Revision, Progress: finished.AttemptEnvironmentProgress})
	require.NoError(t, err)
	require.NoError(t, leases.Release(ctx, &store.AttemptRuntimeLeaseRelease{Lease: *next}))
	t.Run("inventory discovers a copy after teardown", func(t *testing.T) {
		require.NoError(t, environments.QueueSupersededGrants(ctx, &store.ObservedExecutionGrants{
			Host: "exec-2", HostRevision: 8, GrantIDs: []string{owned.GrantID},
		}))
		grants, claimErr := environments.ClaimRetiredGrants(ctx)
		require.NoError(t, claimErr)
		require.Equal(t, []store.RetiredExecutionGrant{{
			AttemptID: attemptID, Incarnation: owned.Incarnation, Host: "exec-2", HostRevision: 8, GrantID: owned.GrantID,
		}}, grants)
		require.NoError(t, environments.ConfirmGrantRevoked(ctx, grants[0]))
	})
	available, err = leases.ClaimAvailable(ctx, &store.AttemptRuntimeLeaseAvailableClaim{NodeID: "node-c", Lifetime: time.Minute, Limit: 1000})
	require.NoError(t, err)
	for _, claimed := range available {
		require.NotEqual(t, attemptID, claimed.AttemptID, "a done environment is never claimed again")
		require.NoError(t, leases.Release(ctx, &store.AttemptRuntimeLeaseRelease{Lease: claimed}))
	}
}

func closeEnvironmentSitting(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) {
	t.Helper()
	at := DatabaseNow(t, ss)
	_, err := ss.ExamSitting().EarlyClose(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedRevision: fixture.sitting.Revision,
		FinalizeJob:   newExamSittingFinalizeJob(t, fixture.sitting.ID, fixture.sitting.Revision+1, at),
		PrivateReason: "test final submission", ChangedAt: at,
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID,
		AuditAt:      DatabaseNow(t, ss),
	}, examCommand(fixture.manager.ID, "exam.sitting.close", "environment-late-close", "environment-late-close"))
	require.NoError(t, err)
}

// SealBeforeClosingFact delays event delivery past automatic submission.
func SealBeforeClosingFact(t *testing.T, ss store.Store) model.ExamAttemptID {
	t.Helper()
	ctx := t.Context()
	fixture := newExecutionAttemptFixture(t, ctx, ss)
	connected, _ := connectEnvironmentFixture(t, ctx, ss, fixture, "environment-before-fact")
	id := connected.Attempt.ID
	owner, _ := ownTestEnvironment(t, ctx, ss, id, fixture.sitting.ID, connected.Participation.Generation)
	env, err := ss.AttemptEnvironment().Get(ctx, id)
	require.NoError(t, err)
	env.State, env.Host, env.HostRevision, env.GrantID, env.Epoch = model.AttemptEnvironmentRunning, "lab", 17, "guest", "epoch"
	_, err = ss.AttemptEnvironment().SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{
		Lease: owner.lease, ExpectedRevision: env.Revision, Progress: env.AttemptEnvironmentProgress,
	})
	require.NoError(t, err)
	closeEnvironmentSitting(t, ctx, ss, fixture)
	pending, err := ss.AttemptEnvironment().Get(ctx, id)
	require.NoError(t, err)
	require.True(t, pending.ClosingSettleRequested && pending.SettlePending())
	require.Equal(t, model.AttemptEnvironmentDesiredFrozen, pending.Desired)
	sealEnvironmentAttemptAtClosing(t, ctx, ss, fixture)
	after, err := ss.AttemptEnvironment().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, pending.SettleRequested, after.SettleCompleted)
	return id
}

func sealEnvironmentAttemptAtClosing(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) {
	t.Helper()
	submissions := ss.ExamSubmission()
	targets, err := submissions.ListAutomaticSealTargets(ctx, store.ExamSubmissionAutomaticSealListOptions{
		SittingID: fixture.sitting.ID, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, targets, 1)
	prepared, err := submissions.PrepareAutomaticSeal(ctx, targets[0])
	require.NoError(t, err)
	input := &store.ExamSubmissionAutomaticSeal{Target: targets[0],
		SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, fixture.sitting.ID, fixture.unitID).ID, AuditAt: prepared.SealAt}
	attachAutomaticSubmissionReceipt(t, fixture.candidate, input)
	result, err := submissions.SealForSittingClose(ctx, input)
	require.NoError(t, err)
	require.True(t, result.Sealed())
}

func testEnvironmentFactsAgainstCommittedLifecycle(t *testing.T, ctx context.Context, ss store.Store) {
	t.Helper()
	environments := ss.AttemptEnvironment()
	fixture := newExecutionAttemptFixture(t, ctx, ss)
	first, _ := connectEnvironmentFixture(t, ctx, ss, fixture, "environment-first")
	fact := func(kind model.AttemptEnvironmentFactKind, generation int64) *store.AttemptEnvironmentFactResult {
		t.Helper()
		result, err := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: kind, SittingID: fixture.sitting.ID,
			AttemptID: first.Attempt.ID, Generation: generation, OccurredAt: DatabaseNow(t, ss)})
		require.NoError(t, err)
		return result
	}
	gen := first.Participation.Generation
	AdvanceClockPast(t, ss, first.Participation.LeaseExpiresAt)
	expired, err := ss.ExamAttemptParticipation().ExpireParticipation(ctx, &store.ExamAttemptParticipationExpiry{
		AttemptID: first.Attempt.ID, ParticipationID: first.Participation.ID, Generation: gen,
		EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(), SuspensionID: model.NewAttemptSuspensionID(),
		AuditEventID: saveExamAttemptSystemAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)
	ended := fact(model.AttemptEnvironmentFactParticipationEnded, gen)
	require.Equal(t, model.AttemptEnvironmentDesiredFrozen, ended.Environment.Desired)
	delayed := fact(model.AttemptEnvironmentFactParticipationStarted, gen)
	require.Equal(t, ended.Environment.Desired, delayed.Environment.Desired)
	require.Equal(t, ended.Environment.Revision, delayed.Environment.Revision)
	require.Empty(t, delayed.Changed)

	_, err = ss.ExamAttemptSupervision().ReallowAttempt(ctx, &store.ExamAttemptReallow{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: first.Attempt.ID, SuspensionID: expired.Suspension.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedRevision: expired.Attempt.Revision, PrivateReason: "connection restored",
		AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}, examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "environment-reallow", "environment-reallow"))
	require.NoError(t, err)
	second, _ := connectEnvironmentFixture(t, ctx, ss, fixture, "environment-second")
	require.Equal(t, first.Attempt.ID, second.Attempt.ID)
	require.Greater(t, second.Participation.Generation, gen)
	continued := fact(model.AttemptEnvironmentFactParticipationStarted, second.Participation.Generation)
	require.Equal(t, model.AttemptEnvironmentDesiredRunning, continued.Environment.Desired)
	require.Empty(t, fact(model.AttemptEnvironmentFactParticipationEnded, gen).Changed)

	neverStarted := newExecutionAttemptFixture(t, ctx, ss)
	admitted, _ := connectEnvironmentFixture(t, ctx, ss, neverStarted, "environment-submitted-before-start")
	closeEnvironmentSitting(t, ctx, ss, neverStarted)
	sealEnvironmentAttemptAtClosing(t, ctx, ss, neverStarted)
	for _, kind := range []model.AttemptEnvironmentFactKind{model.AttemptEnvironmentFactSubmitted, model.AttemptEnvironmentFactParticipationStarted} {
		result, applyErr := environments.ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: kind, SittingID: neverStarted.sitting.ID,
			AttemptID: admitted.Attempt.ID, Generation: admitted.Participation.Generation, OccurredAt: DatabaseNow(t, ss)})
		require.NoError(t, applyErr)
		require.Empty(t, result.Changed)
	}
	_, err = environments.Get(ctx, admitted.Attempt.ID)
	require.True(t, store.IsNotFound(err))
	lease, err := ss.AttemptRuntimeLease().Claim(ctx, &store.AttemptRuntimeLeaseClaim{
		AttemptID: admitted.Attempt.ID, NodeID: "node-a", Lifetime: time.Minute,
	})
	require.NoError(t, err)
	require.Nil(t, lease, "a submitted Attempt never offers a fresh guest")
}

func TestDisabledExecutionAdmission(t *testing.T, ss store.Store) {
	ctx := t.Context()
	fixture := newExamAttemptFixtureWithExecution(t, ctx, ss, model.ExecutionPolicy{Enabled: true, Terminals: 1})
	connected, _ := connectEnvironmentFixture(t, ctx, ss, fixture, "execution-off")
	result, err := ss.AttemptEnvironment().ApplyFact(ctx, model.AttemptEnvironmentFact{Kind: model.AttemptEnvironmentFactParticipationStarted,
		AttemptID: connected.Attempt.ID, SittingID: fixture.sitting.ID, Generation: 1, OccurredAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Nil(t, result.Environment)
	_, err = ss.AttemptEnvironment().Get(ctx, connected.Attempt.ID)
	require.True(t, store.IsNotFound(err))
}
