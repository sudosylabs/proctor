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
	fixtures, byUser := capacityCandidates(t, peer, count)
	f := fixtures[0]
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
	finishCapacitySitting(t, peer, f)
	t.Logf("capacity automatic_seals=%d finalization=%s", sealed, time.Since(start))
}

func capacityCandidates(t *testing.T, peer store.Store, count int) ([]examAttemptFixture, map[model.UserID]int) {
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
	return fixtures, byUser
}

func finishCapacitySitting(t *testing.T, peer store.Store, f examAttemptFixture) {
	t.Helper()
	ctx := t.Context()
	done, err := peer.ExamSitting().FinishSealing(ctx, &store.ExamSittingFinishSealing{
		SittingID: f.sitting.ID, AuditEventID: saveExamSittingSystemAudit(t, ctx, peer, f.sitting.ID, f.unitID).ID, AuditAt: DatabaseNow(t, peer),
	})
	require.NoError(t, err)
	require.True(t, done.Changed)
}

func exerciseCapacityAdmission(t *testing.T, ss store.Store, f examAttemptFixture, sample *candidateTimes) store.ExamSubmissionSealAccess {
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
	return submissionAccess(proof, f.sitting.ExamRevisionID, written.Changes[0].Cursor, 0)
}

func exerciseCandidate(t *testing.T, ss store.Store, f examAttemptFixture, submit bool, sample *candidateTimes) {
	t.Helper()
	ctx := t.Context()
	access := exerciseCapacityAdmission(t, ss, f, sample)
	if !submit {
		return
	}
	input := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		Access:       access,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: DatabaseNow(t, ss)}
	attachSubmissionReceipt(t, ctx, ss, f.candidate, input)
	start := time.Now()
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

func prepareCapacityTarget(t *testing.T, ss store.Store, target store.ExamSubmissionAutomaticSealTarget, candidate *model.User) *store.ExamSubmissionAutomaticSeal {
	t.Helper()
	ctx := t.Context()
	audit := saveExamSittingSystemAudit(t, ctx, ss, target.SittingID, target.AcademicUnitID)
	prep, err := ss.ExamSubmission().PrepareAutomaticSeal(ctx, target)
	require.NoError(t, err)
	input := &store.ExamSubmissionAutomaticSeal{
		Target: target, SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), AuditEventID: audit.ID, AuditAt: prep.SealAt,
	}
	attachAutomaticSubmissionReceipt(t, candidate, input)
	return input
}

func sealCapacityTarget(t *testing.T, ss store.Store, target store.ExamSubmissionAutomaticSealTarget, candidate *model.User) {
	t.Helper()
	input := prepareCapacityTarget(t, ss, target, candidate)
	result, err := ss.ExamSubmission().SealForSittingClose(t.Context(), input)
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

// RunExamCapacitySealRace reserves every voluntary command before early
// close. The peer then competes for each Attempt with an automatic seal.
// interrupt runs one extra automatic transaction that must roll back.
func RunExamCapacitySealRace(t *testing.T, first, peer store.Store, count int, interrupt func(*store.ExamSubmissionAutomaticSeal)) {
	t.Helper()
	fixtures, byUser := capacityCandidates(t, peer, count)
	samples := make([]candidateTimes, count)
	defer reportExamCapacity(t, samples)
	attempts := make([]capacitySealRace, count)
	start := time.Now()
	if !t.Run("admit", func(t *testing.T) {
		for i, f := range fixtures {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				defer func() { samples[i].failed = t.Failed() }()
				access := exerciseCapacityAdmission(t, first, f, &samples[i])
				attempts[i] = admitCapacitySeal(t, first, f, access)
			})
		}
	}) {
		return
	}
	t.Logf("capacity race_candidates=%d preclose_phase=%s", count, time.Since(start))
	closeCapacitySitting(t, peer, fixtures[0])
	options := store.ExamSubmissionAutomaticSealListOptions{SittingID: fixtures[0].sitting.ID, Limit: 200}
	targetCount := 0
	for {
		targets, err := peer.ExamSubmission().ListAutomaticSealTargets(t.Context(), options)
		require.NoError(t, err)
		if len(targets) == 0 {
			break
		}
		for _, target := range targets {
			i, ok := byUser[target.CandidateUserID]
			require.True(t, ok)
			require.Zero(t, attempts[i].target)
			require.Equal(t, attempts[i].voluntary.Access.AttemptID, target.AttemptID)
			attempts[i].target = target
			targetCount++
		}
		options.AfterAttemptID = targets[len(targets)-1].AttemptID
	}
	require.Equal(t, count, targetCount)
	interrupted := prepareCapacityTarget(t, peer, attempts[0].target, fixtures[0].candidate)
	interrupt(interrupted)
	start = time.Now()
	// Recover this specific Attempt first so the recovery interval excludes
	// scheduling thousands of subtests.
	attempts[0].race(t, first, peer, fixtures[0], &samples[0])
	t.Logf("capacity recovered_and_verified_after_rollback=%s", time.Since(start))
	requireNoDomainEvent(t, t.Context(), peer, interrupted.DomainEventID, interrupted.DomainEventJobID)
	if !t.Run("contenders", func(t *testing.T) {
		for i := 1; i < count; i++ {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				defer func() { samples[i].failed = t.Failed() }()
				attempts[i].race(t, first, peer, fixtures[i], &samples[i])
			})
		}
	}) {
		return
	}
	finishCapacitySitting(t, peer, fixtures[0])
	voluntary := 0
	for _, attempt := range attempts {
		if attempt.voluntaryWon {
			voluntary++
		}
	}
	t.Logf("capacity paired_seals=%d voluntary_wins=%d automatic_wins=%d automatic_replays=%d voluntary_conflicts=%d acknowledged_answers_verified=%d race_and_verification=%s",
		count, voluntary, count-voluntary, voluntary, count-voluntary, count, time.Since(start))
}

type capacitySealRace struct {
	voluntary    *store.ExamSubmissionSeal
	command      *store.CommandIdempotency
	target       store.ExamSubmissionAutomaticSealTarget
	voluntaryWon bool
}

func admitCapacitySeal(t *testing.T, first store.Store, f examAttemptFixture, access store.ExamSubmissionSealAccess) capacitySealRace {
	t.Helper()
	ctx := t.Context()
	command := examCommand(f.candidate.ID, store.ExamSubmissionSealOperation, "capacity-race", "capacity-race")
	access.KeyDigest = command.KeyDigest
	target, err := first.ExamSubmission().ResolveSealTarget(ctx, access)
	require.NoError(t, err)
	require.False(t, target.Replayed)
	require.False(t, target.SealAt.IsZero())
	input := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(),
		Access: access, AuditEventID: saveExamAttemptAudit(t, ctx, first, f).ID, AuditAt: target.SealAt, Recipient: new(*f.candidate),
		DomainEventID: model.NewDomainEventID(), DomainEventJobID: model.NewJobID()}
	input.Notice = submissionReceiptNotice(t, f.candidate, input.SubmissionID, input.AuditAt, model.MailTemplateExamSubmissionReceived)
	return capacitySealRace{voluntary: input, command: command}
}

func (r *capacitySealRace) race(t *testing.T, first, peer store.Store, f examAttemptFixture, sample *candidateTimes) {
	t.Helper()
	ctx := t.Context()
	// Neither a late unkeyed command nor a replay would exercise a real
	// contest. Check the original admission remains eligible after cutoff.
	target, err := first.ExamSubmission().ResolveSealTarget(ctx, r.voluntary.Access)
	require.NoError(t, err)
	require.False(t, target.Replayed)
	require.True(t, target.SealAt.Equal(r.voluntary.AuditAt))
	auto := prepareCapacityTarget(t, peer, r.target, f.candidate)
	var voluntary *store.ExamSubmissionSealResult
	var voluntaryErr error
	ready, start, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		close(ready)
		<-start
		began := time.Now()
		voluntary, voluntaryErr = first.ExamSubmission().Seal(ctx, r.voluntary, r.command)
		sample.voluntary = time.Since(began)
	}()
	<-ready
	close(start)
	began := time.Now()
	automatic, autoErr := peer.ExamSubmission().SealForSittingClose(ctx, auto)
	sample.automatic = time.Since(began)
	<-done
	require.NoError(t, autoErr)
	require.True(t, automatic.ConsistentWith(r.target, auto.SubmissionID, auto.ReceiptCode))
	r.voluntaryWon = automatic.Replayed
	if r.voluntaryWon {
		require.NoError(t, voluntaryErr)
		require.False(t, voluntary.Replayed)
		require.Equal(t, r.voluntary.SubmissionID, voluntary.Receipt.SubmissionID)
		require.Equal(t, voluntary.Receipt, automatic.Receipt)
		requireNoDomainEvent(t, ctx, peer, auto.DomainEventID, auto.DomainEventJobID)
	} else {
		var conflict *store.ErrConflict
		require.ErrorAs(t, voluntaryErr, &conflict)
		require.Equal(t, "exam_attempt_state", conflict.Constraint)
		require.Nil(t, voluntary)
		requireNoDomainEvent(t, ctx, first, r.voluntary.DomainEventID, r.voluntary.DomainEventJobID)
	}
	require.Equal(t, r.voluntary.Access.ExpectedWorkspaceCursor, automatic.Receipt.WorkspaceCursor)
	manifest, err := peer.ExamSubmission().ListManifest(ctx, store.ExamSubmissionManifestListOptions{SubmissionID: automatic.Receipt.SubmissionID, Limit: 10})
	require.NoError(t, err)
	require.Equal(t, automatic.Receipt.ManifestDigest, manifest.ManifestDigest)
	require.True(t, slices.ContainsFunc(manifest.Items, func(item store.ExamSubmissionManifestItem) bool {
		return item.Path == "answer.txt" && item.SizeBytes == 7 && item.SHA256 == strings.Repeat("b", 64)
	}))
}
