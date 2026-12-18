// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestExamAttemptManualSuspensionStore verifies an exam manager's kick: one
// revision-fenced manual episode without an integrity flag that ends the live
// generation and connection as kicked, replays exactly, conceals self-access,
// and is closed by the ordinary re-allow decision.
func TestExamAttemptManualSuspensionStore(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()
	fixture := newExamAttemptFixture(t, ctx, ss)
	supervising := supervisingCandidate(t, ctx, ss, fixture)
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC(),
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "kick-connect", "kick-connect"))
	require.NoError(t, err)
	privateReason := "candidate left the examination room"
	manage := examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage)
	kick := func(authority store.ExamAuthority, revision int64) *store.ExamAttemptManualSuspension {
		return &store.ExamAttemptManualSuspension{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
			AttemptID: connected.Attempt.ID, SuspensionID: model.NewAttemptSuspensionID(),
			Authority:        authority,
			ExpectedRevision: revision, PrivateReason: privateReason,
			AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC()}
	}

	self := kick(supervising, connected.Attempt.Revision)
	result, selfErr := ss.ExamAttemptSupervision().SuspendAttempt(ctx, self,
		examCommand(fixture.candidate.ID, store.ExamAttemptSuspendOperation, "kick-self", "kick-self"))
	require.Nil(t, result, "SuspendAttempt(self)")
	require.True(t, store.IsNotFound(selfErr), "SuspendAttempt(self)")
	stale := kick(manage, connected.Attempt.Revision+1)
	_, err = ss.ExamAttemptSupervision().SuspendAttempt(ctx, stale,
		examCommand(fixture.manager.ID, store.ExamAttemptSuspendOperation, "kick-stale", "kick-stale"))
	requireConflictConstraint(t, err, "exam_attempt_revision")

	first := kick(manage, connected.Attempt.Revision)
	command := examCommand(fixture.manager.ID, store.ExamAttemptSuspendOperation, "kick", "kick")
	kicked, err := ss.ExamAttemptSupervision().SuspendAttempt(ctx, first, command)
	require.NoError(t, err)
	require.True(t, kicked.ConsistentWith(fixture.examID, fixture.sitting.ID, connected.Attempt.ID, connected.Attempt.Revision, fixture.class.ID, fixture.manager.ID),
		"SuspendAttempt returned a result inconsistent with its request")
	require.False(t, kicked.Replayed)
	require.NotNil(t, kicked.Attempt)
	require.Equal(t, model.ExamAttemptSuspended, kicked.Attempt.State)
	require.Equal(t, connected.Attempt.Revision+1, kicked.Attempt.Revision)
	require.Equal(t, fixture.candidate.ID, kicked.CandidateUserID)
	require.NotNil(t, kicked.Participation)
	require.Equal(t, connected.Participation.ID, kicked.Participation.ID)
	require.Equal(t, model.AttemptParticipationEndKicked, kicked.Participation.EndReason)
	require.True(t, kicked.ConnectionClosed)
	require.NotNil(t, kicked.Connection)
	require.Equal(t, connected.Connection.ID, kicked.Connection.ID)
	require.Equal(t, model.AttemptConnectionCloseKicked, kicked.Connection.CloseReason)
	require.NotNil(t, kicked.Suspension)
	require.Equal(t, first.SuspensionID, kicked.Suspension.ID)
	require.Equal(t, model.AttemptSuspensionSourceManual, kicked.Suspension.Source)
	require.Equal(t, model.AttemptSuspensionCandidateReasonManagerSuspended, kicked.Suspension.CandidateReason)
	require.True(t, kicked.Suspension.FlagID.IsZero())
	require.Equal(t, fixture.manager.ID, kicked.Suspension.SuspendedByUserID)
	require.True(t, kicked.Attempt.UpdatedAt.Equal(kicked.Suspension.StartedAt))
	requireSuccessfulAudit(t, ctx, ss, first.AuditEventID)
	assertReviewAuditPrivate(t, ctx, ss, first.AuditEventID, privateReason)

	snapshot, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
	require.NoError(t, err)
	require.True(t, snapshot.ConsistentWith(fixture.examID), "Get returned a result inconsistent with its request")
	require.NotNil(t, snapshot.ActiveSuspension)
	require.Equal(t, first.SuspensionID, snapshot.ActiveSuspension.ID)
	require.Equal(t, model.AttemptSuspensionSourceManual, snapshot.ActiveSuspension.Source)
	require.Equal(t, fixture.manager.ID, snapshot.ActiveSuspension.SuspendedByUserID)
	require.Nil(t, snapshot.CurrentConnection)
	statuses, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		ReallowAuthorized: true, Limit: 50})
	require.NoError(t, err)
	require.True(t, statuses.ConsistentWith(fixture.examID, fixture.sitting.ID), "ListSittingCandidateStatuses returned a result inconsistent with its request")
	require.Len(t, statuses.Items, 1)
	require.NotNil(t, statuses.Items[0].Suspension)
	require.Equal(t, model.AttemptSuspensionCandidateReasonManagerSuspended, statuses.Items[0].Suspension.CandidateReason)
	require.True(t, statuses.Items[0].Suspension.ReallowAvailable)
	require.Equal(t, store.SittingCandidateSuspended, statuses.Items[0].Presence.State)
	// Revoking the kicked generation's session refreshes the same projections
	// as revoking a policy-suspended one.
	targets, err := ss.ExamSitting().ListInvalidationTargets(ctx, store.SessionRevocationInvalidationScope{
		UserID: fixture.candidate.ID, SessionIDs: []model.SessionID{fixture.session.ID},
	})
	require.NoError(t, err)
	require.Equal(t, []store.ExamSittingInvalidationTarget{{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
		CandidateUserID: fixture.candidate.ID}}, targets)

	suspendedActivity := candidateActivityAttempt(t, ctx, ss, fixture, connected.Attempt.ID)
	require.Equal(t, model.OptionalTimeFrom(kicked.Suspension.StartedAt), suspendedActivity.SuspendedAt, "the candidate sees when they were stopped")
	require.False(t, suspendedActivity.ReallowedAt.Valid, "nobody let the candidate back in yet")

	again := kick(manage, kicked.Attempt.Revision)
	_, err = ss.ExamAttemptSupervision().SuspendAttempt(ctx, again,
		examCommand(fixture.manager.ID, store.ExamAttemptSuspendOperation, "kick-again", "kick-again"))
	requireConflictConstraint(t, err, "exam_attempt_state")

	reallowed, err := ss.ExamAttemptSupervision().ReallowAttempt(ctx, &store.ExamAttemptReallow{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID, SuspensionID: first.SuspensionID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedRevision: kicked.Attempt.Revision, PrivateReason: "candidate returned",
		AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC()},
		examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "kick-reallow", "kick-reallow"))
	require.NoError(t, err)
	require.True(t, reallowed.ConsistentWith(fixture.examID, fixture.sitting.ID, fixture.class.ID, connected.Attempt.ID, kicked.Attempt.Revision, first.SuspensionID, fixture.manager.ID),
		"ReallowAttempt returned a result inconsistent with its request")
	require.Equal(t, model.ExamAttemptReady, reallowed.Attempt.State)
	require.Equal(t, model.AttemptSuspensionClosed, reallowed.Suspension.State)
	require.Equal(t, model.AttemptSuspensionSourceManual, reallowed.Suspension.Source)
	require.False(t, reallowed.FocusLossWindowReset)
	require.Equal(t, fixture.manager.ID, reallowed.Suspension.SuspendedByUserID)
	reallowedActivity := candidateActivityAttempt(t, ctx, ss, fixture, connected.Attempt.ID)
	require.Equal(t, model.OptionalTimeFrom(kicked.Suspension.StartedAt), reallowedActivity.SuspendedAt, "the latest suspension stays")
	require.Equal(t, reallowed.Suspension.EndedAt, reallowedActivity.ReallowedAt, "the candidate sees when they were let back in")
	require.Empty(t, reallowedActivity.SuspensionReasonCode, "a reallowed Attempt carries no current reason")

	// Exact replay returns the original kick even after the episode closed.
	replay := *first
	replay.SuspensionID = model.NewAttemptSuspensionID()
	replay.AuditEventID, replay.AuditAt = saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, model.NowUTC()
	replayed, err := ss.ExamAttemptSupervision().SuspendAttempt(ctx, &replay, command)
	require.NoError(t, err)
	require.True(t, replayed.ConsistentWith(fixture.examID, fixture.sitting.ID, connected.Attempt.ID, connected.Attempt.Revision, fixture.class.ID, fixture.manager.ID),
		"SuspendAttempt replay returned a result inconsistent with its request")
	require.True(t, replayed.Replayed)
	require.Equal(t, first.SuspensionID, replayed.Suspension.ID)
	require.Equal(t, model.ExamAttemptSuspended, replayed.Attempt.State)
	require.Equal(t, kicked.Attempt.Revision, replayed.Attempt.Revision)
	require.True(t, replayed.ConnectionClosed)
	requireSuccessfulAudit(t, ctx, ss, replay.AuditEventID)
	var conflict *store.ErrConflict
	_, err = ss.ExamAttemptSupervision().SuspendAttempt(ctx, kick(manage, reallowed.Attempt.Revision),
		examCommand(fixture.manager.ID, store.ExamAttemptSuspendOperation, "kick-ready", "kick-ready"))
	require.ErrorAs(t, err, &conflict, "SuspendAttempt(ready) error")
	require.Equal(t, "exam_attempt_state", conflict.Constraint, "SuspendAttempt(ready) error")
}

// candidateActivityAttempt reads the candidate's own activity for the fixture's
// sitting, as their Desktop does.
func candidateActivityAttempt(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture,
	attemptID model.ExamAttemptID,
) *store.CandidateExamActivityAttempt {
	t.Helper()
	activity, err := ss.ExamAttemptView().ListCandidateActivity(ctx, store.CandidateExamActivityListOptions{
		CandidateUserID: fixture.candidate.ID, DesktopSessionID: fixture.session.ID,
		DesktopRegistrationID: fixture.session.DesktopRegistrationID, DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint,
		Limit: 50,
	})
	require.NoError(t, err)
	for _, item := range activity.Items {
		if item.SittingID == fixture.sitting.ID {
			require.NotNil(t, item.Attempt, "the activity lists no Attempt")
			require.Equal(t, attemptID, item.Attempt.ID)
			return item.Attempt
		}
	}
	require.FailNow(t, "the activity does not list the sitting")
	return nil
}

// ExamAttemptManualSuspensionSQLProbe moves PostgreSQL-owned instants that
// the shared contract cannot reach: one generation's lease and one sitting's
// scheduled end.
type ExamAttemptManualSuspensionSQLProbe struct {
	SetParticipationLeaseExpired func(*testing.T, context.Context, model.AttemptParticipationID)
	PassSittingScheduledEnd      func(*testing.T, context.Context, model.ExamSittingID)
}

// TestExamAttemptManualSuspensionBounds verifies that PostgreSQL time bounds a
// kick: a lapsed lease is refused without ending the generation, so the
// expiry transition still records connection loss for it, and a sitting past
// its scheduled end refuses the kick.
func TestExamAttemptManualSuspensionBounds(t *testing.T, ss store.Store, probe ExamAttemptManualSuspensionSQLProbe) {
	t.Helper()
	ctx := context.Background()
	connect := func(fixture examAttemptFixture, key string) *store.ExamAttemptConnectResult {
		input := &store.ExamAttemptConnect{
			SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
			SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
			DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
			WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
			ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
			AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC(),
		}
		prepareExamAttemptConnect(t, ctx, ss, input)
		connected, err := ss.ExamAttemptParticipation().Connect(ctx, input,
			examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, key, key))
		require.NoError(t, err)
		return connected
	}
	kick := func(fixture examAttemptFixture, connected *store.ExamAttemptConnectResult, key string) error {
		_, err := ss.ExamAttemptSupervision().SuspendAttempt(ctx, &store.ExamAttemptManualSuspension{ExamID: fixture.examID,
			SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID, SuspensionID: model.NewAttemptSuspensionID(),
			Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedRevision: connected.Attempt.Revision,
			PrivateReason: "candidate left the examination room",
			AuditEventID:  saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC()},
			examCommand(fixture.manager.ID, store.ExamAttemptSuspendOperation, key, key))
		return err
	}
	requireUnkicked := func(fixture examAttemptFixture, connected *store.ExamAttemptConnectResult) {
		t.Helper()
		snapshot, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
		require.NoError(t, err)
		require.Equal(t, model.ExamAttemptActive, snapshot.Attempt.State)
		require.Equal(t, connected.Attempt.Revision, snapshot.Attempt.Revision)
		require.Nil(t, snapshot.ActiveSuspension)
		require.NotNil(t, snapshot.LatestParticipation)
		require.Equal(t, model.AttemptParticipationActive, snapshot.LatestParticipation.State)
	}

	lapsed := newExamAttemptFixture(t, ctx, ss)
	connected := connect(lapsed, "kick-lapsed-connect")
	probe.SetParticipationLeaseExpired(t, ctx, connected.Participation.ID)
	requireConflictConstraint(t, kick(lapsed, connected, "kick-lapsed"), "attempt_participation_expired")
	requireUnkicked(lapsed, connected)
	due, err := ss.ExamAttemptParticipation().ResolveParticipationExpiry(ctx, connected.Attempt.ID, connected.Participation.ID,
		connected.Participation.Generation)
	require.NoError(t, err)
	require.True(t, due.ConsistentWith(connected.Attempt.ID, connected.Participation.ID, connected.Participation.Generation),
		"ResolveParticipationExpiry returned a result inconsistent with its request")
	expired, err := ss.ExamAttemptParticipation().ExpireParticipation(ctx, &store.ExamAttemptParticipationExpiry{
		AttemptID: due.AttemptID, ParticipationID: due.ParticipationID, Generation: due.Generation,
		EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(), SuspensionID: model.NewAttemptSuspensionID(),
		AuditEventID: saveExamAttemptSystemAudit(t, ctx, ss, lapsed).ID, AuditAt: model.NowUTC(),
	})
	require.NoError(t, err)
	require.False(t, expired.Replayed)
	require.Equal(t, model.AttemptParticipationEndLeaseExpired, expired.Participation.EndReason)
	require.Equal(t, model.IntegrityPolicyConnectionLoss, expired.Flag.Kind)
	require.Equal(t, model.AttemptSuspensionSourcePolicy, expired.Suspension.Source)

	late := newExamAttemptFixture(t, ctx, ss)
	connected = connect(late, "kick-late-connect")
	probe.PassSittingScheduledEnd(t, ctx, late.sitting.ID)
	requireConflictConstraint(t, kick(late, connected, "kick-late"), "exam_sitting_deadline_reached")
	requireUnkicked(late, connected)
}

// ExamAttemptManagementLockSQLProbe holds the attempt and sitting locks that a
// kick or re-allow takes while contender runs, and returns contender's result.
type ExamAttemptManagementLockSQLProbe func(t *testing.T, ctx context.Context, input *store.ExamAttemptReallow,
	contender func(context.Context) error) error

// TestExamAttemptManagementLockAdmitsSittingRenewals verifies that a kick or
// re-allow of one attempt does not queue renewals of other attempts in the
// same sitting: it locks the sitting row only against state changes.
func TestExamAttemptManagementLockAdmitsSittingRenewals(t *testing.T, ss store.Store, hold ExamAttemptManagementLockSQLProbe) {
	t.Helper()
	ctx := context.Background()
	fixture := newExamAttemptFixture(t, ctx, ss)
	kicked := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: model.NowUTC(),
	}
	prepareExamAttemptConnect(t, ctx, ss, kicked)
	_, err := ss.ExamAttemptParticipation().Connect(ctx, kicked,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "lock-kicked", "lock-kicked"))
	require.NoError(t, err)

	candidate := saveUser(t, ctx, ss)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: model.NowUTC().Add(-time.Hour)})
	require.NoError(t, err)
	_, err = seeder(ss).SeedClassEnrollment(ctx, &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		StartsAt: model.NowUTC().Add(-time.Minute)})
	require.NoError(t, err)
	session := saveRegisteredDesktopSession(t, ctx, ss, candidate.ID, fixture.institutionID)
	peer := fixture
	peer.candidate, peer.session = candidate, session
	credentialHash := model.HashToken(model.NewCredentialToken())
	renewing := &store.ExamAttemptConnect{SittingID: fixture.sitting.ID, CandidateUserID: candidate.ID, SessionID: session.ID,
		DesktopRegistrationID: session.DesktopRegistrationID, DPoPKeyThumbprint: session.DPoPKeyThumbprint,
		AttemptID: model.NewExamAttemptID(), WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: credentialHash,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, peer).ID, AuditAt: model.NowUTC()}
	prepareExamAttemptConnect(t, ctx, ss, renewing)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, renewing,
		examCommand(candidate.ID, store.ExamAttemptConnectOperation, "lock-renewing", "lock-renewing"))
	require.NoError(t, err)
	renewal := &store.ExamAttemptParticipationRenewal{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                connected.Attempt.ID,
			ParticipationID:          connected.Participation.ID,
			ConnectionID:             connected.Connection.ID,
			CandidateUserID:          candidate.ID,
			SessionID:                session.ID,
			DesktopRegistrationID:    session.DesktopRegistrationID,
			DPoPKeyThumbprint:        session.DPoPKeyThumbprint,
			Generation:               connected.Participation.Generation,
			ContinuityCredentialHash: credentialHash,
		},
		DesktopCompatibilityPolicyRevision: 1,
		Sequence:                           1,
	}
	prepareParticipationSecurityControl(t, ctx, ss, renewal)

	err = hold(t, ctx, &store.ExamAttemptReallow{ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: kicked.AttemptID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage)}, func(ctx context.Context) error {
		_, renewErr := ss.ExamAttemptParticipation().RenewParticipation(ctx, renewal)
		return renewErr
	})
	require.NoError(t, err, "a renewal in the Sitting queued behind another Attempt's management lock")
}
