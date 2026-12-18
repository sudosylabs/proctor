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

func TestAttemptEnvironmentStore(t *testing.T) {
	t.Parallel()
	StoreTest(t, storetest.TestAttemptEnvironmentStore)
}

func TestAutomaticSealRecordsGapBeforeClosingFact(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	id := storetest.SealBeforeClosingFact(t, db)
	var canonical []byte
	require.NoError(t, db.GetMaster().Get(t.Context(), &canonical,
		`SELECT canonical FROM exam_attempt_evidence WHERE exam_attempt_id = ? AND kind = 'execution.gap'`, id.String()))
	gap, err := model.DecodeAttemptEvidence(canonical)
	require.NoError(t, err)
	require.JSONEq(t, `{"gap":"settle_incomplete","settle":1}`, string(gap.Detail))
}

func TestWorkspaceOwnerRechecksTimeAfterEnvironmentLock(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	lease, access := storetest.NewAttemptEnvironmentOwnerFixture(t, t.Context(), persistence)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()

	blocker, err := persistence.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.Get(ctx, &pid, `SELECT pg_backend_pid() FROM exam_attempt_environments WHERE exam_attempt_id=? FOR UPDATE`, access.AttemptID.String()))
	result := make(chan error, 1)
	go func() {
		_, err := persistence.ExamAttemptWorkspace().List(ctx, store.CandidateWorkspaceListOptions{
			Access: access, ExpectedCursor: -1, Limit: 10,
		})
		result <- err
	}()
	waitForBlockedQuery(t, ctx, persistence, pid, "JOIN exam_attempt_environments")
	storetest.AdvanceClockPast(t, persistence, lease.ExpiresAt)
	require.NoError(t, blocker.Commit())
	var conflict *store.ErrConflict
	require.ErrorAs(t, <-result, &conflict)
	require.Equal(t, "attempt_environment_owner", conflict.Constraint)
}

func TestDisabledExecutionAdmission(t *testing.T) {
	db := openTestStore(t)
	resetTestStore(t, db)
	_, err := db.Settings().Seed(t.Context(), newSettingsSeed(t))
	require.NoError(t, err)
	storetest.TestDisabledExecutionAdmission(t, db)
}

func TestRetiredExecutionGrantSurvivesOwnerAndCleanupFailure(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	ctx := t.Context()
	lease, access := storetest.NewAttemptEnvironmentOwnerFixture(t, ctx, db)
	environments := db.AttemptEnvironment()
	current, err := environments.Get(ctx, access.AttemptID)
	require.NoError(t, err)
	current.Host, current.HostRevision, current.Epoch = "lab", 17, "epoch"
	current.GrantID = model.AttemptEnvironmentGrantID(access.AttemptID, current.Incarnation)
	current, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{
		Lease: lease, ExpectedRevision: current.Revision, Progress: current.AttemptEnvironmentProgress,
	})
	require.NoError(t, err)
	old := store.RetiredExecutionGrant{AttemptID: access.AttemptID, Incarnation: current.Incarnation,
		Host: current.Host, HostRevision: current.HostRevision, GrantID: current.GrantID}
	observed := store.ObservedExecutionGrants{Host: old.Host, HostRevision: 18, GrantIDs: []string{
		old.GrantID, model.AttemptEnvironmentGrantID(access.AttemptID, current.Incarnation+1),
		model.AttemptEnvironmentGrantID(access.AttemptID, current.Incarnation+2),
		model.AttemptEnvironmentGrantID(model.NewExamAttemptID(), 0),
		access.AttemptID.String() + ".00", access.AttemptID.String() + ".-1", "another-workload",
	}}
	require.NoError(t, environments.QueueSupersededGrants(ctx, &observed))
	empty, err := environments.ClaimRetiredGrants(ctx)
	require.NoError(t, err)
	require.Empty(t, empty, "current and future grants cannot be reclaimed")
	replacement := *current
	replacement.Incarnation++
	replacement.Host, replacement.HostRevision, replacement.GrantID, replacement.Epoch = "", 0, "", ""
	replacement.State = model.AttemptEnvironmentLost
	input := &store.AttemptEnvironmentOwnerSave{Lease: lease, ExpectedRevision: current.Revision, Progress: replacement.AttemptEnvironmentProgress}
	_, err = environments.SaveOwner(ctx, input)
	require.Error(t, err, "cannot forget the prior grant")
	input.Retiring = &old
	input.Lease.Fence++
	_, err = environments.SaveOwner(ctx, input)
	require.ErrorIs(t, err, store.ErrAttemptRuntimeLeaseLost)
	input.Lease = lease
	advanced, err := environments.SaveOwner(ctx, input)
	require.NoError(t, err)
	advanced.Host, advanced.HostRevision, advanced.GrantID, advanced.Epoch = "lab", 18, "new", "successor"
	advanced.State = model.AttemptEnvironmentRunning
	advanced, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{
		Lease: lease, ExpectedRevision: advanced.Revision, Progress: advanced.AttemptEnvironmentProgress,
	})
	require.NoError(t, err)
	require.NoError(t, db.AttemptRuntimeLease().Release(ctx, &store.AttemptRuntimeLeaseRelease{Lease: lease}))

	claim := func(wait time.Duration) []store.RetiredExecutionGrant {
		t.Helper()
		storetest.AdvanceClock(t, db, wait)
		grants, claimErr := environments.ClaimRetiredGrants(ctx)
		require.NoError(t, claimErr)
		return grants
	}
	require.NoError(t, environments.QueueSupersededGrants(ctx, &observed))
	require.Equal(t, []store.RetiredExecutionGrant{old}, claim(11*time.Second), "keep the original host revision on a racing observation")
	require.Empty(t, claim(time.Second), "a peer already claimed this batch")
	wrong := old
	wrong.HostRevision = 18
	require.NoError(t, environments.ConfirmGrantRevoked(ctx, wrong))
	require.Equal(t, []store.RetiredExecutionGrant{old}, claim(time.Minute))
	require.NoError(t, environments.ConfirmGrantRevoked(ctx, old))
	require.NoError(t, environments.ConfirmGrantRevoked(ctx, old))
	require.Empty(t, claim(2*time.Minute))
	// Inventory can rediscover a copy after its cleanup was confirmed.
	require.NoError(t, environments.QueueSupersededGrants(ctx, &observed))
	require.NoError(t, environments.QueueSupersededGrants(ctx, &observed))
	require.Equal(t, []store.RetiredExecutionGrant{wrong}, claim(time.Second))
	require.NoError(t, environments.ConfirmGrantRevoked(ctx, wrong))
	require.Empty(t, claim(2*time.Minute))
	winner, err := environments.Get(ctx, access.AttemptID)
	require.NoError(t, err)
	require.Equal(t, advanced.GrantID, winner.GrantID)
	require.Equal(t, advanced.Revision, winner.Revision)
}

// An ended environment whose host did not confirm the revoke keeps its grant
// queued in the owner's place.
func TestEndedEnvironmentQueuesItsUnconfirmedGrant(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	ctx := t.Context()
	lease, access := storetest.NewAttemptEnvironmentOwnerFixture(t, ctx, db)
	environments := db.AttemptEnvironment()
	current, err := environments.Get(ctx, access.AttemptID)
	require.NoError(t, err)
	current.Host, current.HostRevision, current.Epoch, current.GrantID = "lab", 17, "epoch", "running-grant"
	current.State = model.AttemptEnvironmentRunning
	current, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{
		Lease: lease, ExpectedRevision: current.Revision, Progress: current.AttemptEnvironmentProgress,
	})
	require.NoError(t, err)
	grant := store.RetiredExecutionGrant{AttemptID: access.AttemptID, Incarnation: current.Incarnation,
		Host: current.Host, HostRevision: current.HostRevision, GrantID: current.GrantID}
	// The attempt's seal asks for the end; only the request matters here.
	_, err = db.GetMaster().Exec(ctx, `UPDATE exam_attempt_environments SET desired = 'ended' WHERE exam_attempt_id = ?`,
		access.AttemptID.String())
	require.NoError(t, err)

	ended := current.AttemptEnvironmentProgress
	ended.State, ended.Host, ended.HostRevision, ended.GrantID, ended.Epoch = model.AttemptEnvironmentEnded, "", 0, "", ""
	wrong := grant
	wrong.GrantID = "another-grant"
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{
		Lease: lease, ExpectedRevision: current.Revision, Progress: ended, Retiring: &wrong,
	})
	require.Error(t, err, "only the environment's own grant can be queued")
	saved, err := environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{
		Lease: lease, ExpectedRevision: current.Revision, Progress: ended, Retiring: &grant,
	})
	require.NoError(t, err)
	require.Equal(t, model.AttemptEnvironmentEnded, saved.State)
	require.Empty(t, saved.GrantID)

	storetest.AdvanceClock(t, db, 11*time.Second)
	claimed, err := environments.ClaimRetiredGrants(ctx)
	require.NoError(t, err)
	require.Equal(t, []store.RetiredExecutionGrant{grant}, claimed)
}

func TestInventoryQueuesOnlyNonOwnerCopiesOfCurrentGrant(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	resetTestStore(t, db)
	ctx := t.Context()
	lease, access := storetest.NewAttemptEnvironmentOwnerFixture(t, ctx, db)
	environments := db.AttemptEnvironment()
	current, err := environments.Get(ctx, access.AttemptID)
	require.NoError(t, err)
	id := model.AttemptEnvironmentGrantID(access.AttemptID, current.Incarnation)
	observe := func(host string) store.RetiredExecutionGrant {
		t.Helper()
		require.NoError(t, environments.QueueSupersededGrants(ctx, &store.ObservedExecutionGrants{
			Host: host, HostRevision: 17, GrantIDs: []string{id},
		}))
		return store.RetiredExecutionGrant{AttemptID: access.AttemptID, Incarnation: current.Incarnation,
			Host: host, HostRevision: 17, GrantID: id}
	}
	claim := func() []store.RetiredExecutionGrant {
		t.Helper()
		grants, claimErr := environments.ClaimRetiredGrants(ctx)
		require.NoError(t, claimErr)
		return grants
	}
	observe("a")
	require.Empty(t, claim(), "placement is still undecided")
	current.Host, current.HostRevision, current.Epoch, current.GrantID = "b", 17, "epoch", id
	_, err = environments.SaveOwner(ctx, &store.AttemptEnvironmentOwnerSave{
		Lease: lease, ExpectedRevision: current.Revision, Progress: current.AttemptEnvironmentProgress,
	})
	require.NoError(t, err)
	observe("b")
	require.Empty(t, claim(), "the recorded owner keeps the grant")
	a := observe("a")
	observe("a")
	c := observe("c")
	require.ElementsMatch(t, []store.RetiredExecutionGrant{a, c}, claim())
	require.NoError(t, environments.ConfirmGrantRevoked(ctx, a))
	storetest.AdvanceClock(t, db, time.Minute)
	require.Equal(t, []store.RetiredExecutionGrant{c}, claim())
	require.NoError(t, environments.ConfirmGrantRevoked(ctx, c))
	storetest.AdvanceClock(t, db, time.Minute)
	require.Empty(t, claim())
}
