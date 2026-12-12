//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type candidateTimes struct {
	admission, leaseSpent, renewal, write, voluntary, automatic time.Duration
	duplicate, missed, failed                                   bool
}

// RunExamCapacity exercises one shared Sitting. The test runner's -parallel
// value controls the number of concurrent clients. All identities and proof
// material come from the same fixtures as the Store conformance suite.
func RunExamCapacity(t *testing.T, first, peer store.Store, count int, cutOver func()) {
	t.Helper()
	fixtures := make([]examAttemptFixture, count)
	fixtures[0] = newExamAttemptFixture(t, t.Context(), peer)
	f := fixtures[0]
	for i := 1; i < count; i++ {
		fixtures[i] = addExamAttemptCandidate(t, t.Context(), peer, f, f.sitting.OpenedAt.Time.Add(-time.Minute))
	}
	byUser := make(map[model.UserID]int, count)
	for i, item := range fixtures {
		byUser[item.candidate.ID] = i
	}
	samples := make([]candidateTimes, count)
	defer reportExamCapacity(t, samples)
	start := time.Now()
	if !t.Run("candidates", func(t *testing.T) {
		for i, item := range fixtures {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				defer func() { samples[i].failed = t.Failed() }()
				exerciseCandidate(t, first, item, i%2 == 0, &samples[i])
			})
		}
	}) {
		return
	}
	t.Logf("capacity candidates=%d active_phase=%s", count, time.Since(start))
	// Lose the first store after acknowledgements and require another pool
	// to see and seal exactly the remaining candidates.
	start = time.Now()
	cutOver()
	closeCapacitySitting(t, peer, f)
	t.Logf("capacity peer_takeover_and_close=%s", time.Since(start))
	ctx := t.Context()
	sealed := 0
	start = time.Now()
	for {
		targets, err := peer.ExamSubmission().ListAutomaticSealTargets(ctx, store.ExamSubmissionAutomaticSealListOptions{
			SittingID: f.sitting.ID, Limit: 200,
		})
		require.NoError(t, err)
		if len(targets) == 0 {
			break
		}
		for _, target := range targets {
			i, ok := byUser[target.CandidateUserID]
			require.True(t, ok)
			require.Equal(t, 1, i%2)
			require.Zero(t, samples[i].automatic)
			began := time.Now()
			sealCapacityTarget(t, peer, target, fixtures[i].candidate)
			samples[i].automatic = time.Since(began)
			sealed++
		}
	}
	require.Equal(t, count/2, sealed)
	done, err := peer.ExamSitting().FinishSealing(ctx, &store.ExamSittingFinishSealing{
		SittingID: f.sitting.ID, AuditEventID: saveExamSittingSystemAudit(t, ctx, peer, f.sitting.ID, f.unitID).ID, AuditAt: DatabaseNow(t, peer),
	})
	require.NoError(t, err)
	require.True(t, done.Changed)
	t.Logf("capacity automatic_seals=%d finalization=%s", sealed, time.Since(start))
}

func exerciseCandidate(t *testing.T, ss store.Store, f examAttemptFixture, submit bool, sample *candidateTimes) {
	t.Helper()
	ctx := t.Context()
	start := time.Now()
	connected, proof := connectAttemptFixture(t, ctx, ss, f, "capacity-connect", true)
	sample.admission = time.Since(start)
	sample.leaseSpent = DatabaseNow(t, ss).Sub(connected.Participation.StartedAt)
	proof.DesktopRegistrationID = f.session.DesktopRegistrationID
	proof.DPoPKeyThumbprint = f.session.DPoPKeyThumbprint
	renewal := &store.ExamAttemptParticipationRenewal{CandidateAttemptProof: proof, DesktopCompatibilityPolicyRevision: 1, Sequence: 1}
	// Count a missed first renewal even if the security challenge
	// already expired and the fixture aborts before calling Renew.
	defer func() {
		if sample.renewal == 0 {
			sample.missed = !DatabaseNow(t, ss).Before(connected.Participation.LeaseExpiresAt)
		}
	}()
	prepareParticipationSecurityControl(t, ctx, ss, renewal)
	start = time.Now()
	renewed, err := ss.ExamAttemptParticipation().RenewParticipation(ctx, renewal)
	sample.renewal = time.Since(start)
	sample.missed = !DatabaseNow(t, ss).Before(connected.Participation.LeaseExpiresAt)
	require.NoError(t, err)
	retry, err := ss.ExamAttemptParticipation().RenewParticipation(ctx, renewal)
	require.NoError(t, err)
	sample.duplicate = retry.Duplicate && retry.LeaseExpiresAt.Equal(renewed.LeaseExpiresAt)
	require.True(t, sample.duplicate)
	start = time.Now()
	_, written := createAttemptWorkspaceTestFile(t, ctx, ss, f, store.ExamAttemptWorkspaceEditorAccess(proof), "answer.txt",
		model.AttemptWorkspaceContent{MediaType: "text/plain", SizeBytes: 7, SHA256: strings.Repeat("b", 64)}, "capacity-save")
	sample.write = time.Since(start)
	if !submit {
		return
	}
	input := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		Access:       submissionAccess(proof, f.sitting.ExamRevisionID, written.Changes[0].Cursor, 0),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: DatabaseNow(t, ss)}
	attachSubmissionReceipt(t, ctx, ss, f.candidate, input)
	start = time.Now()
	result, err := ss.ExamSubmission().Seal(ctx, input, examCommand(f.candidate.ID, store.ExamSubmissionSealOperation, "capacity-seal", "capacity-seal"))
	sample.voluntary = time.Since(start)
	require.NoError(t, err)
	require.Equal(t, input.SubmissionID, result.Receipt.SubmissionID)
}

func closeCapacitySitting(t *testing.T, ss store.Store, f examAttemptFixture) {
	t.Helper()
	ctx := t.Context()
	now := DatabaseNow(t, ss)
	result, err := ss.ExamSitting().EarlyClose(ctx, &store.ExamSittingManagerTransition{
		ExamID: f.examID, SittingID: f.sitting.ID, ActorUserID: f.manager.ID, ExpectedRevision: f.sitting.Revision,
		FinalizeJob:   newExamSittingFinalizeJob(t, f.sitting.ID, f.sitting.Revision+1, now),
		PrivateReason: "Capacity fixture", ChangedAt: now,
		AuditEventID: saveExamSittingAudit(t, ctx, ss, f.manager.ID, f.examID, f.unitID).ID, AuditAt: DatabaseNow(t, ss),
	}, examCommand(f.manager.ID, "exam.sitting.close", "capacity-close", "capacity-close"))
	require.NoError(t, err)
	require.True(t, result.Changed)
}

func sealCapacityTarget(t *testing.T, ss store.Store, target store.ExamSubmissionAutomaticSealTarget, candidate *model.User) {
	t.Helper()
	ctx := t.Context()
	audit := saveExamSittingSystemAudit(t, ctx, ss, target.SittingID, target.AcademicUnitID)
	prep, err := ss.ExamSubmission().PrepareAutomaticSeal(ctx, target)
	require.NoError(t, err)
	input := &store.ExamSubmissionAutomaticSeal{
		Target: target, SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), AuditEventID: audit.ID, AuditAt: prep.SealAt,
	}
	attachAutomaticSubmissionReceipt(t, candidate, input)
	result, err := ss.ExamSubmission().SealForSittingClose(ctx, input)
	require.NoError(t, err)
	require.Equal(t, input.SubmissionID, result.Receipt.SubmissionID)
}

func reportExamCapacity(t *testing.T, samples []candidateTimes) {
	t.Helper()
	var missed, duplicates, failed int
	values := make(map[string][]time.Duration)
	for _, s := range samples {
		if s.failed {
			failed++
		}
		if s.missed {
			missed++
		}
		if s.duplicate {
			duplicates++
		}
		for label, value := range map[string]time.Duration{
			"admission": s.admission, "lease_spent": s.leaseSpent, "renewal": s.renewal, "ack": s.write, "voluntary": s.voluntary, "automatic": s.automatic,
		} {
			if value > 0 {
				values[label] = append(values[label], value)
			}
		}
	}
	t.Logf("capacity failed_candidates=%d renewal_deadline_misses=%d confirmed_duplicates=%d", failed, missed, duplicates)
	for _, label := range []string{"admission", "lease_spent", "renewal", "ack", "voluntary", "automatic"} {
		d := values[label]
		if len(d) == 0 {
			continue
		}
		slices.Sort(d)
		percentile := func(n int) time.Duration { return d[(n*len(d)-1)/100] }
		t.Logf("capacity %s n=%d p50=%s p95=%s p99=%s", label, len(d), percentile(50), percentile(95), percentile(99))
	}
}
