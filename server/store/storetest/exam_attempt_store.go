// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type ExamAttemptSQLProbe struct {
	SetParticipationLeaseExpired func(*testing.T, context.Context, model.AttemptParticipationID)
	RefreshParticipationLease    func(*testing.T, context.Context, model.AttemptParticipationID)
	FenceRenewalPastDeadline     func(*testing.T, context.Context, model.AttemptParticipationID, func() error) error
	UnresolvedFocusLossMissing   func(*testing.T, context.Context, model.ExamAttemptID, int64) int64
	AgeFocusLossPending          func(*testing.T, context.Context, model.ExamAttemptID, int64, int64, time.Duration)
	FocusLossPersistence         func(*testing.T, context.Context, model.ExamAttemptID, int64) FocusLossPersistenceProbe
	ConcurrentExamFocusLoss      store.ExamFocusLossStore
	AssertFocusLossSchema        func(*testing.T, context.Context)
	// LeadDatabaseClock moves one session's node-clock instants after the
	// database clock, as a creating node whose clock leads PostgreSQL does.
	LeadDatabaseClock func(*testing.T, context.Context, model.SessionID)
}

type DesktopCompatibilityPolicySerializationProbe func(
	*testing.T,
	context.Context,
	func() error,
) error

// FocusLossPersistenceProbe exposes bounded persistence totals that cannot be
// observed through the candidate seam. It is used only by SQL conformance to
// prove the evidence cap, overflow summary, bucket consumption, and diagnostic
// bound without making those private details part of the production store.
type FocusLossPersistenceProbe struct {
	Flags, Evidence, Pending int
	OverflowCount            int64
	DiagnosticCount          int64
}

func prepareExamAttemptConnect(t *testing.T, ctx context.Context, ss store.Store, input *store.ExamAttemptConnect) {
	t.Helper()
	configureAttemptConnection(t, ctx, ss, input, false)
}

func configureAttemptConnection(t *testing.T, ctx context.Context, ss store.Store, input *store.ExamAttemptConnect, firstAdmission bool) {
	t.Helper()
	require.NotNil(t, input, "Exam Attempt connect input is required")
	session, err := ss.Session().Get(ctx, input.SessionID)
	require.NoError(t, err)
	settings, err := ss.UserSettings().Get(ctx, input.CandidateUserID)
	require.NoError(t, err)
	manifest := model.CurrentAttemptConfigurationManifestFingerprint()
	configuration := model.AttemptConfigurationCandidate{ManifestFingerprint: manifest, RegistryFingerprint: "fnv1a64:" + strings.Repeat("b", 16), UserSettingsRevision: settings.Revision, DesktopBuild: session.DesktopBuildID, DesktopTarget: string(session.DesktopPlatform) + "-" + string(session.DesktopArchitecture), Presentation: model.AttemptConfigurationPresentation{ColorTheme: "dark", ZoomPercent: 100, EditorFontSizePX: 14, EditorLineHeightPX: 22, ScreenReaderMode: "auto", AnnouncementMode: "auto", CursorStyle: "line", CursorBlinking: "blink", UIFontFamily: "ibm-plex-sans", EditorFontFamily: "ibm-plex-mono"}, ApprovedCommands: []string{}, ApprovedKeybindings: []string{}}
	err = configuration.Validate()
	require.NoError(t, err)
	input.ConfigurationManifestFingerprint = manifest
	input.InitialConfiguration = &configuration
	input.DesktopBuild = model.DesktopBuildTuple{DesktopRelease: session.DesktopRelease, DesktopBuildID: session.DesktopBuildID,
		Platform: session.DesktopPlatform, Architecture: session.DesktopArchitecture, RealtimeProtocol: session.DesktopRealtimeProtocol,
		AttemptConfigurationManifestFingerprint: manifest,
		DesktopSettingsRegistryFingerprint:      configuration.RegistryFingerprint,
		DesktopTarget:                           configuration.DesktopTarget, ConfigurationManifest: model.EmptyAttemptConfigurationManifest(),
		CapabilityMatrixIdentity: "storetest-matrix"}
	policy, err := ss.DesktopCompatibilityPolicy().Get(ctx)
	require.NoError(t, err)
	input.DesktopCompatibilityPolicyRevision = policy.Revision
	prepareConnectSecurityFixture(t, ctx, ss, input, firstAdmission)
}

func TestExamAttemptStore(t *testing.T, ss store.Store, probes ...ExamAttemptSQLProbe) {
	t.Run("admission after a long web session", func(t *testing.T) {
		for _, rotations := range []int{0, 10, 30, 300} {
			t.Run(strconv.Itoa(rotations), func(t *testing.T) {
				testAdmissionAfterRotation(t, ss, rotations)
			})
		}
	})
	ctx := context.Background()
	fixture := newExamAttemptFixture(t, ctx, ss)
	alternateSession := saveRegisteredDesktopSession(t, ctx, ss, fixture.candidate.ID, fixture.institutionID)
	if len(probes) > 0 && probes[0].LeadDatabaseClock != nil {
		probes[0].LeadDatabaseClock(t, ctx, alternateSession.ID)
	}
	ineligible := saveUser(t, ctx, ss)
	ineligibleSession := saveRegisteredDesktopSession(t, ctx, ss, ineligible.ID, fixture.institutionID)
	ineligibleFixture := fixture
	ineligibleFixture.candidate, ineligibleFixture.session = ineligible, ineligibleSession
	ineligibleInput := &store.ExamAttemptConnect{SittingID: fixture.sitting.ID, CandidateUserID: ineligible.ID,
		SessionID: ineligibleSession.ID, DesktopRegistrationID: ineligibleSession.DesktopRegistrationID,
		DPoPKeyThumbprint: ineligibleSession.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(), WorkspaceID: model.NewExamAttemptWorkspaceID(),
		ParticipationID: model.NewAttemptParticipationID(), ConnectionID: model.NewAttemptConnectionID(),
		ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID:             saveExamAttemptAudit(t, ctx, ss, ineligibleFixture).ID, AuditAt: DatabaseNow(t, ss)}
	prepareExamAttemptConnect(t, ctx, ss, ineligibleInput)
	_, err := ss.ExamAttemptParticipation().Connect(ctx, ineligibleInput,
		examCommand(ineligible.ID, store.ExamAttemptConnectOperation, "attempt-ineligible", "attempt-ineligible"))
	require.True(t, store.IsNotFound(err), "Connect(without current membership) error")
	_, err = ss.ExamAttemptView().Get(ctx, fixture.examID, ineligibleInput.AttemptID)
	require.True(t, store.IsNotFound(err), "Get(ineligible proposed Attempt) error")
	configurationCandidate, configurationSession, configurationFixture := fixture.candidate, fixture.session, fixture
	configurationInput := &store.ExamAttemptConnect{SittingID: fixture.sitting.ID, CandidateUserID: configurationCandidate.ID,
		SessionID: configurationSession.ID, DesktopRegistrationID: configurationSession.DesktopRegistrationID,
		DPoPKeyThumbprint: configurationSession.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, configurationFixture).ID, AuditAt: DatabaseNow(t, ss)}
	prepareExamAttemptConnect(t, ctx, ss, configurationInput)
	configurationInput.InitialConfiguration = nil
	_, err = ss.ExamAttemptParticipation().Connect(ctx, configurationInput,
		examCommand(configurationCandidate.ID, store.ExamAttemptConnectOperation, "attempt-config-missing", "attempt-config-missing"))
	requireConflictConstraint(t, err, "attempt_configuration_required")
	_, err = ss.ExamAttemptView().Get(ctx, fixture.examID, configurationInput.AttemptID)
	require.True(t, store.IsNotFound(err), "missing configuration created partial Attempt")
	prepareExamAttemptConnect(t, ctx, ss, configurationInput)
	stale := configurationInput.InitialConfiguration.Clone()
	stale.UserSettingsRevision = model.NewUserSettingsRevision()
	require.NoError(t, stale.Validate())
	configurationInput.InitialConfiguration = &stale
	configurationInput.AttemptID = model.NewExamAttemptID()
	configurationInput.AuditEventID = saveExamAttemptAudit(t, ctx, ss, configurationFixture).ID
	_, err = ss.ExamAttemptParticipation().Connect(ctx, configurationInput,
		examCommand(configurationCandidate.ID, store.ExamAttemptConnectOperation, "attempt-config-stale", "attempt-config-stale"))
	requireConflictConstraint(t, err, "attempt_configuration_stale")
	_, err = ss.ExamAttemptView().Get(ctx, fixture.examID, configurationInput.AttemptID)
	require.True(t, store.IsNotFound(err), "stale configuration created partial Attempt")
	credentialHash := model.HashToken(model.NewCredentialToken())
	input := &store.ExamAttemptConnect{SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(), WorkspaceID: model.NewExamAttemptWorkspaceID(),
		ParticipationID: model.NewAttemptParticipationID(), ConnectionID: model.NewAttemptConnectionID(),
		ContinuityCredentialHash: credentialHash}
	input.AuditEventID, input.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	prepareExamAttemptConnect(t, ctx, ss, input)
	stalePolicy := *input
	stalePolicy.DesktopCompatibilityPolicyRevision++
	stalePolicy.AuditEventID = saveExamAttemptAudit(t, ctx, ss, fixture).ID
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &stalePolicy,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-stale-desktop-policy", "attempt-stale-desktop-policy"))
	requireConflictConstraint(t, err, "desktop_compatibility_policy_revision")
	command := examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-connect", "attempt-connect")

	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input, command)
	require.NoError(t, err)
	require.True(t, connected.ConsistentWith(fixture.class.ID, fixture.candidate.ID, fixture.session.ID, fixture.sitting.ID), "Connect returned a result inconsistent with its request")
	require.True(t, connected.RuntimeCapabilities.ConsistentWithBrowserPolicy(connected.BrowserPolicy), "Connect returned a result inconsistent with its request")
	require.True(t, connected.RuntimeCapabilities.ConsistentWithLiveCorrections(connected.LiveCorrections), "Connect returned a result inconsistent with its request")
	require.False(t, connected.Replayed)
	require.Contains(t, connected.RevokedSessionIDs, alternateSession.ID)
	require.NotEmpty(t, connected.RevokedAccessTokenDigests)
	require.Empty(t, connected.RevokedFencedAttempts)
	require.True(t, connected.FirstAdmission)
	require.True(t, connected.ConnectionOpened)
	require.Equal(t, input.AttemptID, connected.Attempt.ID)
	require.Equal(t, input.WorkspaceID, connected.Workspace.ID)
	require.Equal(t, input.ParticipationID, connected.Participation.ID)
	require.Equal(t, input.ConnectionID, connected.Connection.ID)
	require.Equal(t, fixture.class.ID, connected.ClassID)
	require.Equal(t, int64(1), connected.Participation.Generation)
	require.Equal(t, int64(0), connected.Participation.RenewalSequence)
	require.Equal(t, model.AttemptParticipationInitialLease, connected.Participation.LeaseExpiresAt.Sub(connected.Participation.StartedAt))
	requireSuccessfulAudit(t, ctx, ss, input.AuditEventID)
	require.NoError(t, connected.Configuration.Validate(), "first admission did not freeze the complete proposed configuration")
	require.NotEmpty(t, connected.Configuration.Revision, "first admission did not freeze the complete proposed configuration")
	require.Equal(t, input.InitialConfiguration.UserSettingsRevision, connected.Configuration.UserSettingsRevision, "first admission did not freeze the complete proposed configuration")
	require.Equal(t, input.InitialConfiguration.DesktopBuild, connected.Configuration.DesktopBuild, "first admission did not freeze the complete proposed configuration")
	frozenDocument, err := connected.Configuration.CanonicalAdmission()
	require.NoError(t, err)
	settings, err := ss.UserSettings().Get(ctx, fixture.candidate.ID)
	require.NoError(t, err)
	nextSettingsRevision := model.NewUserSettingsRevision()
	changedSource := "{\"workbench.colorTheme\":\"hcLight\"}"
	_, err = ss.UserSettings().Replace(ctx, &store.UserSettingsReplacement{
		UserID: fixture.candidate.ID, Source: changedSource, FormatVersion: 1,
		ExpectedRevision: settings.Revision, NextRevision: nextSettingsRevision, UpdatedAt: settings.UpdatedAt.Add(time.Second),
		AuditEvent: userSettingsAudit(fixture.candidate.ID, fixture.institutionID, settings.Revision, nextSettingsRevision, len(changedSource)),
	}, userSettingsCommand(fixture.candidate.ID, "after-attempt-freeze", changedSource))
	require.NoError(t, err)
	connectedAudit, err := ss.Audit().Get(ctx, input.AuditEventID)
	require.NoError(t, err)
	require.False(t, bytes.Contains(connectedAudit.Result, []byte(credentialHash)), "Connect audit exposed the continuity credential hash")
	replayInput := *input
	replayInput.AuditEventID, replayInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	replayed, err := ss.ExamAttemptParticipation().Connect(ctx, &replayInput, command)
	require.NoError(t, err)
	require.True(t, replayed.ConsistentWith(fixture.class.ID, fixture.candidate.ID, fixture.session.ID, fixture.sitting.ID), "Connect replay returned a result inconsistent with its request")
	require.True(t, replayed.Replayed)
	require.False(t, replayed.ConnectionOpened)
	require.Empty(t, replayed.RevokedSessionIDs)
	require.Empty(t, replayed.RevokedAccessTokenDigests)
	require.Empty(t, replayed.RevokedFencedAttempts)
	require.Equal(t, connected.Attempt.ID, replayed.Attempt.ID)
	require.Equal(t, connected.Connection.ID, replayed.Connection.ID)
	replayDocument, err := replayed.Configuration.CanonicalAdmission()
	require.NoError(t, err)
	require.True(t, bytes.Equal(replayDocument, frozenDocument), "replay regenerated frozen configuration from newer User Settings")
	require.NotEqual(t, nextSettingsRevision, replayed.Configuration.UserSettingsRevision, "replay regenerated frozen configuration from newer User Settings")
	testExamAttemptParticipationRenewal(t, ctx, ss, fixture, connected, credentialHash)

	access := store.CandidateAttemptProof{AttemptID: input.AttemptID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, ConnectionID: input.ConnectionID, ContinuityCredentialHash: credentialHash}
	presentation, err := ss.ExamAttemptView().GetCandidatePresentation(ctx, access)
	require.NoError(t, err)
	require.True(t, presentation.Consistent(), "GetCandidatePresentation returned a result inconsistent with its request")
	require.True(t, presentation.RuntimeCapabilities.ConsistentWithBrowserPolicy(presentation.BrowserPolicy), "GetCandidatePresentation returned a result inconsistent with its request")
	require.True(t, presentation.RuntimeCapabilities.ConsistentWithLiveCorrections(presentation.LiveCorrections), "GetCandidatePresentation returned a result inconsistent with its request")
	require.Equal(t, input.AttemptID, presentation.AttemptID)
	require.Equal(t, fixture.revisionID, presentation.RuntimeCapabilities.ExamRevision.AdmissionRevisionID)
	require.Equal(t, fixture.revisionID, presentation.RuntimeCapabilities.ExamRevision.CurrentRevisionID)
	require.True(t, presentation.RuntimeCapabilities.FocusLossCollectionEnabled)
	require.NotEmpty(t, connected.Configuration.Digest)
	require.Equal(t, connected.Configuration.Digest, presentation.RuntimeCapabilities.AttemptConfiguration.Digest)
	resolved, err := ss.ExamAttemptParticipation().ResolveCandidateAccess(ctx, access)
	require.NoError(t, err)
	require.True(t, resolved.ConsistentWith(access), "ResolveCandidateAccess returned a result inconsistent with its request")
	require.Equal(t, store.CandidateAttemptAccessTarget{
		ExamID:    fixture.examID,
		AttemptID: input.AttemptID, SittingID: fixture.sitting.ID, ClassID: fixture.sitting.ClassID,
		CandidateUserID: fixture.candidate.ID, ParticipationID: connected.Participation.ID,
		Generation: connected.Participation.Generation,
	}, *resolved)
	pausedFocusInput := testExamAttemptFocusLoss(t, ctx, ss, fixture, connected, credentialHash, probes...)
	page, err := ss.ExamAttemptWorkspace().List(ctx, store.CandidateWorkspaceListOptions{Access: access, ExpectedCursor: -1, Limit: 200})
	require.NoError(t, err)
	require.True(t, page.Consistent(), "List returned a result inconsistent with its request")
	require.False(t, page.HasMore)
	require.Len(t, page.Items, 2)
	require.Equal(t, "cmd", page.Items[0].Path)
	require.Equal(t, "cmd/main.go", page.Items[1].Path)
	require.True(t, page.Items[0].ContentVersion.IsZero())
	require.True(t, page.Items[1].ContentVersion.IsValid())
	content, err := ss.ExamAttemptWorkspace().ResolveFile(ctx, access, page.Items[1].EntryID)
	require.NoError(t, err)
	require.False(t, content.StarterObjectID.IsZero())
	require.False(t, content.AttemptObjectID.IsZero())
	require.Equal(t, page.Items[1].ContentVersion, content.ContentVersion)
	paused, err := ss.ExamSitting().Pause(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, ActorUserID: fixture.manager.ID, ExpectedRevision: fixture.sitting.Revision,
		PrivateReason: "verify established candidate read access while paused", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.manager.ID, "exam.sitting.pause", "attempt-pause", "attempt-pause"))
	require.NoError(t, err)
	pausedPresentation, err := ss.ExamAttemptView().GetCandidatePresentation(ctx, access)
	require.NoError(t, err)
	require.True(t, pausedPresentation.Consistent(), "GetCandidatePresentation returned a result inconsistent with its request")
	pausedFocusInput.AuditEventID, pausedFocusInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	pausedFocus, err := ss.ExamFocusLoss().RecordFocusLoss(ctx, pausedFocusInput)
	require.NoError(t, err)
	require.Equal(t, pausedFocusInput.Sequence, pausedFocus.AcceptedSequence)
	require.True(t, pausedFocus.Qualified)
	require.Equal(t, 1, pausedFocus.WindowIncidentCount)
	_, err = ss.ExamAttemptWorkspace().List(ctx, store.CandidateWorkspaceListOptions{Access: access, ExpectedCursor: -1, Limit: 200})
	require.NoError(t, err)
	_, err = ss.ExamAttemptWorkspace().ResolveFile(ctx, access, page.Items[1].EntryID)
	require.NoError(t, err)
	pausedReplayInput := *input
	pausedReplayInput.AuditEventID, pausedReplayInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	pausedReplay, err := ss.ExamAttemptParticipation().Connect(ctx, &pausedReplayInput, command)
	require.NoError(t, err)
	require.True(t, pausedReplay.ConsistentWith(fixture.class.ID, fixture.candidate.ID, fixture.session.ID, fixture.sitting.ID), "Connect replay returned a result inconsistent with its request")
	require.True(t, pausedReplay.Replayed)
	require.False(t, pausedReplay.ConnectionOpened)
	require.Equal(t, connected.Connection.ID, pausedReplay.Connection.ID)
	freshWhilePaused := *input
	freshWhilePaused.AttemptID, freshWhilePaused.WorkspaceID = model.NewExamAttemptID(), model.NewExamAttemptWorkspaceID()
	freshWhilePaused.ParticipationID, freshWhilePaused.ConnectionID = model.NewAttemptParticipationID(), model.NewAttemptConnectionID()
	freshWhilePaused.ContinuityCredentialHash = model.HashToken(model.NewCredentialToken())
	freshWhilePaused.AuditEventID, freshWhilePaused.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &freshWhilePaused,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-connect-paused", "attempt-connect-paused"))
	var pausedConflict *store.ErrConflict
	require.ErrorAs(t, err, &pausedConflict)
	require.Equal(t, "exam_sitting_state", pausedConflict.Constraint)
	resumed, err := ss.ExamSitting().Resume(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, ActorUserID: fixture.manager.ID, ExpectedRevision: paused.Value.Sitting.Revision,
		PrivateReason: "continue Attempt persistence conformance", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.manager.ID, "exam.sitting.resume", "attempt-resume", "attempt-resume"))
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingOpen, resumed.Value.Sitting.State)
	openConnectionInput := *input
	openConnectionInput.Security = model.ConnectSecurity{Kind: "resume", ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, PolicyDigest: connected.Security.Policy.Digest}
	openConnectionInput.AttemptID, openConnectionInput.WorkspaceID = model.NewExamAttemptID(), model.NewExamAttemptWorkspaceID()
	openConnectionInput.ParticipationID, openConnectionInput.ConnectionID = model.NewAttemptParticipationID(), model.NewAttemptConnectionID()
	openConnectionInput.AuditEventID, openConnectionInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	convergedOpen, err := ss.ExamAttemptParticipation().Connect(ctx, &openConnectionInput,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-open-connection", "attempt-open-connection"))
	require.NoError(t, err)
	require.True(t, convergedOpen.ConsistentWith(fixture.class.ID, fixture.candidate.ID, fixture.session.ID, fixture.sitting.ID), "Connect returned a result inconsistent with its request")
	require.False(t, convergedOpen.FirstAdmission)
	require.False(t, convergedOpen.ConnectionOpened)
	require.Equal(t, connected.Connection.ID, convergedOpen.Connection.ID)
	require.Equal(t, connected.Participation.ID, convergedOpen.Participation.ID)
	alternateSessionInput := openConnectionInput
	alternateSessionInput.SessionID = alternateSession.ID
	alternateSessionInput.DesktopRegistrationID = alternateSession.DesktopRegistrationID
	alternateSessionInput.DPoPKeyThumbprint = alternateSession.DPoPKeyThumbprint
	alternateSessionInput.AuditEventID, alternateSessionInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &alternateSessionInput,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-open-other-session", "attempt-open-other-session"))
	require.True(t, store.IsNotFound(err), "Connect(from Session revoked at active-entry) error")
	revokedAlternate, err := ss.Session().Get(ctx, alternateSession.ID)
	require.NoError(t, err)
	require.True(t, revokedAlternate.RevokedAt.Valid)
	require.False(t, revokedAlternate.RevokedAt.Time.Before(revokedAlternate.CreatedAt))
	wrongSession := access
	wrongSession.SessionID = model.NewSessionID()
	_, err = ss.ExamAttemptView().GetCandidatePresentation(ctx, wrongSession)
	require.True(t, store.IsNotFound(err), "candidate access from another Session error")
	_, err = ss.ExamAttemptParticipation().ResolveCandidateAccess(ctx, wrongSession)
	require.True(t, store.IsNotFound(err), "resolved candidate access from another Session error")

	manager, err := ss.ExamAttemptView().Get(ctx, fixture.examID, input.AttemptID)
	require.NoError(t, err)
	require.True(t, manager.ConsistentWith(fixture.examID), "Get returned a result inconsistent with its request")
	require.True(t, manager.ConsistentWithExamAndSitting(fixture.examID, fixture.sitting.ID), "Get returned a result inconsistent with its request")
	require.Equal(t, input.AttemptID, manager.Attempt.ID)
	require.NotNil(t, manager.LatestParticipation)
	require.NotNil(t, manager.CurrentConnection)
	listed, err := ss.ExamAttemptView().List(ctx, store.ExamAttemptManagerListOptions{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
		ExcludeCandidateUserID: fixture.manager.ID, Limit: 201})
	require.NoError(t, err)
	for _, row := range listed {
		require.True(t, row.ConsistentWithExamAndSitting(fixture.examID, fixture.sitting.ID), "List returned a row inconsistent with its request")
	}
	require.Len(t, listed, 1)
	require.Equal(t, input.AttemptID, listed[0].Attempt.ID)
	activity, err := ss.ExamAttemptView().ListCandidateActivity(ctx, store.CandidateExamActivityListOptions{
		CandidateUserID: fixture.candidate.ID, DesktopSessionID: fixture.session.ID,
		DesktopRegistrationID: fixture.session.DesktopRegistrationID, DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint,
		Limit: 50,
	})
	require.NoError(t, err)
	require.NotNil(t, activity)
	require.False(t, activity.ServerTime.IsZero())
	require.Len(t, activity.Items, 1)
	require.Equal(t, fixture.sitting.ID, activity.Items[0].SittingID)
	require.Equal(t, store.CandidateExamActivityInProgress, activity.Items[0].ActivityState)
	require.Equal(t, store.CandidateExamAccessResumable, activity.Items[0].AccessState)
	require.NotNil(t, activity.Items[0].Attempt)
	require.Equal(t, input.AttemptID, activity.Items[0].Attempt.ID)
	require.Len(t, activity.Items[0].AllowedActions, 1)
	require.Equal(t, store.CandidateExamActionResume, activity.Items[0].AllowedActions[0])
	statuses, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		ReallowAuthorized: true, Limit: 50,
	})
	require.NoError(t, err)
	require.True(t, statuses.ConsistentWith(fixture.examID, fixture.sitting.ID), "ListSittingCandidateStatuses returned a result inconsistent with its request")
	require.NotNil(t, statuses)
	require.False(t, statuses.ServerTime.IsZero())
	require.Equal(t, fixture.examID, statuses.ExamID)
	require.Equal(t, fixture.sitting.ID, statuses.SittingID)
	require.Equal(t, model.ExamSittingOpen, statuses.SittingState)
	require.Len(t, statuses.Items, 1)
	require.Equal(t, fixture.candidate.ID, statuses.Items[0].Candidate.UserID)
	require.NotNil(t, statuses.Items[0].Attempt)
	require.Equal(t, input.AttemptID, statuses.Items[0].Attempt.ID)
	require.Equal(t, store.SittingCandidateConnected, statuses.Items[0].Presence.State)
	require.True(t, statuses.Items[0].Presence.LastLeaseRenewedAt.Valid)
	require.True(t, statuses.Items[0].Presence.LeaseExpiresAt.Valid)
	require.Nil(t, statuses.Counts, "counts are read only when asked for")
	testSittingCandidateStatusFilters(t, ctx, ss, fixture)
	testConcurrentExamAttemptAdmission(t, ctx, ss, fixture)

	closeInput := &store.ExamAttemptConnectionClose{ConnectionID: input.ConnectionID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, Reason: model.AttemptConnectionCloseTransport,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)}
	foreignClose := *closeInput
	foreignClose.SessionID = model.NewSessionID()
	foreignClose.AuditEventID = saveExamAttemptAudit(t, ctx, ss, fixture).ID
	_, err = ss.ExamAttemptParticipation().CloseConnection(ctx, &foreignClose)
	require.True(t, store.IsNotFound(err), "CloseConnection(foreign Session) error")
	closed, err := ss.ExamAttemptParticipation().CloseConnection(ctx, closeInput)
	require.NoError(t, err)
	require.True(t, closed.ConsistentWith(input.AttemptID, fixture.sitting.ID, input.ConnectionID), "CloseConnection returned a result inconsistent with its request")
	require.True(t, closed.Changed)
	require.Equal(t, model.AttemptConnectionClosed, closed.Connection.State)
	closeInput.AuditEventID, closeInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	closedAgain, err := ss.ExamAttemptParticipation().CloseConnection(ctx, closeInput)
	require.NoError(t, err)
	require.True(t, closedAgain.ConsistentWith(input.AttemptID, fixture.sitting.ID, input.ConnectionID), "CloseConnection returned a result inconsistent with its request")
	require.False(t, closedAgain.Changed)
	require.Equal(t, model.AttemptConnectionCloseTransport, closedAgain.Connection.CloseReason)
	wrongCredentialInput := *input
	wrongCredentialInput.AttemptID, wrongCredentialInput.WorkspaceID = model.NewExamAttemptID(), model.NewExamAttemptWorkspaceID()
	wrongCredentialInput.ParticipationID, wrongCredentialInput.ConnectionID = model.NewAttemptParticipationID(), model.NewAttemptConnectionID()
	wrongCredentialInput.ContinuityCredentialHash = model.HashToken(model.NewCredentialToken())
	wrongCredentialInput.AuditEventID, wrongCredentialInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &wrongCredentialInput,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-wrong-credential", "attempt-wrong-credential"))
	requireConflictConstraint(t, err, "attempt_participation_credential")

	wrongReconnectSession := *input
	wrongReconnectSession.AttemptID, wrongReconnectSession.WorkspaceID = model.NewExamAttemptID(), model.NewExamAttemptWorkspaceID()
	wrongReconnectSession.ParticipationID, wrongReconnectSession.ConnectionID = model.NewAttemptParticipationID(), model.NewAttemptConnectionID()
	wrongReconnectSession.SessionID = model.NewSessionID()
	wrongReconnectSession.AuditEventID, wrongReconnectSession.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &wrongReconnectSession,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-wrong-session", "attempt-wrong-session"))
	require.True(t, store.IsNotFound(err), "Connect(reconnect with foreign Session) error")

	reconnectInput := *input
	reconnectInput.Security = model.ConnectSecurity{Kind: "resume", ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, PolicyDigest: connected.Security.Policy.Digest}
	reconnectInput.AttemptID, reconnectInput.WorkspaceID = model.NewExamAttemptID(), model.NewExamAttemptWorkspaceID()
	reconnectInput.ParticipationID, reconnectInput.ConnectionID = model.NewAttemptParticipationID(), model.NewAttemptConnectionID()
	reconnectInput.AuditEventID, reconnectInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	reconnected, err := ss.ExamAttemptParticipation().Connect(ctx, &reconnectInput,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-reconnect", "attempt-reconnect"))
	require.NoError(t, err)
	require.True(t, reconnected.ConsistentWith(fixture.class.ID, fixture.candidate.ID, fixture.session.ID, fixture.sitting.ID), "Connect returned a result inconsistent with its request")
	require.False(t, reconnected.FirstAdmission)
	require.True(t, reconnected.ConnectionOpened)
	require.Equal(t, connected.Attempt.ID, reconnected.Attempt.ID)
	require.Equal(t, connected.Workspace.ID, reconnected.Workspace.ID)
	require.Equal(t, connected.Participation.ID, reconnected.Participation.ID)
	require.Equal(t, connected.Participation.Generation, reconnected.Participation.Generation)
	require.Equal(t, reconnectInput.ConnectionID, reconnected.Connection.ID)
	closeInput.ConnectionID = reconnected.Connection.ID
	closeInput.AuditEventID, closeInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	reconnectedClosed, err := ss.ExamAttemptParticipation().CloseConnection(ctx, closeInput)
	require.NoError(t, err)
	require.True(t, reconnectedClosed.ConsistentWith(input.AttemptID, fixture.sitting.ID, reconnected.Connection.ID), "CloseConnection returned a result inconsistent with its request")

	endedAt := DatabaseNow(t, ss)
	endedMembership, err := seeder(ss).SeedClassEnrollmentEnd(ctx, &store.ClassMemberSeedEnd{ID: fixture.membership.ID, ExpectedRevision: fixture.membership.Revision, EndAt: endedAt})
	require.NoError(t, err)
	// Membership timestamps have millisecond precision while PostgreSQL decides
	// current eligibility with a higher-precision clock. Cross the millisecond
	// boundary before asserting that the just-ended relationship is inactive.
	AdvanceClock(t, ss, time.Millisecond)
	revokedReplayInput := *input
	revokedReplayInput.AuditEventID, revokedReplayInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &revokedReplayInput, command)
	require.True(t, store.IsNotFound(err), "Connect(exact replay after membership revoke) error")
	revokedFreshInput := reconnectInput
	revokedFreshInput.ConnectionID = model.NewAttemptConnectionID()
	revokedFreshInput.AuditEventID, revokedFreshInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &revokedFreshInput,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-revoked", "attempt-revoked"))
	require.True(t, store.IsNotFound(err), "Connect(fresh after membership revoke) error")
	restored, err := seeder(ss).SeedClassEnrollment(ctx, &model.ClassMember{ClassID: fixture.class.ID, UserID: fixture.candidate.ID,
		StartsAt: model.TimeUTC(endedAt)})
	require.NoError(t, err)
	fixture.membership = restored.Membership
	restoredInput := reconnectInput
	restoredInput.ConnectionID = model.NewAttemptConnectionID()
	restoredInput.AuditEventID, restoredInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	restoredConnection, err := ss.ExamAttemptParticipation().Connect(ctx, &restoredInput,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "attempt-restored", "attempt-restored"))
	require.NoError(t, err)
	require.True(t, restoredConnection.ConsistentWith(fixture.class.ID, fixture.candidate.ID, fixture.session.ID, fixture.sitting.ID), "Connect returned a result inconsistent with its request")
	require.False(t, restoredConnection.FirstAdmission, "Connect(after membership restore) = %#v; ended membership=%#v", restoredConnection, endedMembership)
	require.True(t, restoredConnection.ConnectionOpened, "Connect(after membership restore) = %#v; ended membership=%#v", restoredConnection, endedMembership)
	require.Equal(t, connected.Participation.Generation, restoredConnection.Participation.Generation, "Connect(after membership restore) = %#v; ended membership=%#v", restoredConnection, endedMembership)
	closeInput.ConnectionID = restoredConnection.Connection.ID
	closeInput.AuditEventID, closeInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().CloseConnection(ctx, closeInput)
	require.NoError(t, err)
	closedReplayInput := *input
	closedReplayInput.AuditEventID, closedReplayInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	closedReplay, err := ss.ExamAttemptParticipation().Connect(ctx, &closedReplayInput, command)
	require.NoError(t, err)
	require.True(t, closedReplay.ConsistentWith(fixture.class.ID, fixture.candidate.ID, fixture.session.ID, fixture.sitting.ID), "Connect replay returned a result inconsistent with its request")
	require.True(t, closedReplay.Replayed)
	require.False(t, closedReplay.ConnectionOpened)
	require.Equal(t, model.AttemptConnectionClosed, closedReplay.Connection.State)
	require.Equal(t, model.AttemptConnectionCloseTransport, closedReplay.Connection.CloseReason)
	_, err = ss.ExamAttemptView().GetCandidatePresentation(ctx, access)
	require.True(t, store.IsNotFound(err), "candidate access after close error")
	_, err = ss.ExamAttemptParticipation().ResolveCandidateAccess(ctx, access)
	require.True(t, store.IsNotFound(err), "resolved candidate access after close error")
	if len(probes) != 0 && probes[0].SetParticipationLeaseExpired != nil {
		probes[0].SetParticipationLeaseExpired(t, ctx, input.ParticipationID)
		expiredReplay := *input
		expiredReplay.AuditEventID, expiredReplay.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
		_, replayErr := ss.ExamAttemptParticipation().Connect(ctx, &expiredReplay, command)
		var conflict *store.ErrConflict
		require.ErrorAs(t, replayErr, &conflict)
		require.Equal(t, "attempt_participation_expired", conflict.Constraint)
		otherExpired := testExamAttemptParticipationExpiry(t, ctx, ss, fixture, probes[0])
		batchAudit := saveExamAttemptSystemAudit(t, ctx, ss, fixture)
		batchInput := &store.ExamAttemptParticipationExpiry{AttemptID: connected.Attempt.ID, ParticipationID: connected.Participation.ID,
			Generation: connected.Participation.Generation, EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(),
			SuspensionID: model.NewAttemptSuspensionID(), AuditEventID: batchAudit.ID, AuditAt: DatabaseNow(t, ss)}
		batchExpired, batchErr := ss.ExamAttemptParticipation().ExpireParticipation(ctx, batchInput)
		require.NoError(t, batchErr)
		require.NotEqual(t, otherExpired.Evidence.ID, batchExpired.Evidence.ID, "installation-wide expiry outcomes = %#v, %#v", batchExpired, otherExpired)
		require.NotEqual(t, otherExpired.Flag.ID, batchExpired.Flag.ID, "installation-wide expiry outcomes = %#v, %#v", batchExpired, otherExpired)
		require.NotEqual(t, otherExpired.Suspension.ID, batchExpired.Suspension.ID, "installation-wide expiry outcomes = %#v, %#v", batchExpired, otherExpired)
		require.Equal(t, connected.Participation.Generation, batchExpired.Participation.Generation, "installation-wide expiry outcomes = %#v, %#v", batchExpired, otherExpired)
		require.False(t, batchExpired.ConnectionClosed, "installation-wide expiry outcomes = %#v, %#v", batchExpired, otherExpired)
		require.Equal(t, model.AttemptConnectionCloseTransport, batchExpired.Connection.CloseReason, "installation-wide expiry outcomes = %#v, %#v", batchExpired, otherExpired)
	}
	currentSitting, err := ss.ExamSitting().Get(ctx, fixture.examID, fixture.sitting.ID)
	require.NoError(t, err)
	require.True(t, currentSitting.ConsistentAndValidWith(fixture.sitting.ID, fixture.examID), "Get returned a result inconsistent with its request")
	closeAt := DatabaseNow(t, ss)
	closing, err := ss.ExamSitting().EarlyClose(ctx, &store.ExamSittingManagerTransition{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, ActorUserID: fixture.manager.ID, ExpectedRevision: currentSitting.Sitting.Revision,
		FinalizeJob:   newExamSittingFinalizeJob(t, fixture.sitting.ID, currentSitting.Sitting.Revision+1, closeAt),
		PrivateReason: "finish Attempt persistence conformance", ChangedAt: closeAt,
		AuditEventID: saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(fixture.manager.ID, "exam.sitting.close", "attempt-close-sitting", "attempt-close-sitting"))
	require.NoError(t, err)
	closingReplayInput := *input
	closingReplayInput.AuditEventID, closingReplayInput.AuditAt = saveExamAttemptAudit(t, ctx, ss, fixture).ID, DatabaseNow(t, ss)
	_, err = ss.ExamAttemptParticipation().Connect(ctx, &closingReplayInput, command)
	requireConflictConstraint(t, err, "exam_sitting_state")
	unfinished, err := ss.ExamSitting().FinishSealing(ctx, &store.ExamSittingFinishSealing{SittingID: fixture.sitting.ID,
		AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, fixture.sitting.ID, fixture.unitID).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.False(t, unfinished.Changed)
	require.Equal(t, model.ExamSittingClosing, unfinished.Value.Sitting.State)
	require.Equal(t, model.ExamSittingClosing, closing.Value.Sitting.State)
	if len(probes) != 0 && probes[0].FocusLossPersistence != nil {
		testExamAttemptFocusLossPolicies(t, ctx, ss, probes[0])
	}
	t.Run("ResolveCandidateResource returns the requested Resource", func(t *testing.T) {
		resourceFixture := newExamAttemptFixtureWithResource(t, ctx, ss)
		resourceConnected, resourceFocus := connectFocusLossFixture(t, ctx, ss, resourceFixture, "attempt-resource-connect")
		resourceAccess := store.CandidateAttemptProof{AttemptID: resourceConnected.Attempt.ID, CandidateUserID: resourceFixture.candidate.ID,
			SessionID: resourceFixture.session.ID, DesktopRegistrationID: resourceFixture.session.DesktopRegistrationID,
			DPoPKeyThumbprint: resourceFixture.session.DPoPKeyThumbprint, ConnectionID: resourceConnected.Connection.ID,
			ContinuityCredentialHash: resourceFocus.ContinuityCredentialHash}
		content, resolveErr := ss.ExamAttemptView().ResolveCandidateResource(ctx, resourceAccess, resourceFixture.resourceID)
		require.NoError(t, resolveErr)
		require.True(t, content.ConsistentWith(resourceFixture.resourceID), "ResolveCandidateResource returned a result inconsistent with its request")
		_, resolveErr = ss.ExamAttemptView().ResolveCandidateResource(ctx, resourceAccess, model.NewExamResourceID())
		require.True(t, store.IsNotFound(resolveErr), "ResolveCandidateResource(unknown Resource) error")
	})
}

func TestExamAttemptCompatibilityPolicySerialization(
	t *testing.T,
	ss store.Store,
	serialize DesktopCompatibilityPolicySerializationProbe,
) {
	t.Helper()
	require.NotNil(t, serialize, "Desktop Compatibility Policy serialization probe is required")
	ctx := context.Background()
	fixture := newExamAttemptFixture(t, ctx, ss)
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	command := examCommand(
		fixture.candidate.ID,
		store.ExamAttemptConnectOperation,
		"attempt-policy-serialization",
		"attempt-policy-serialization",
	)
	var connected *store.ExamAttemptConnectResult
	err := serialize(t, ctx, func() error {
		var connectErr error
		connected, connectErr = ss.ExamAttemptParticipation().Connect(ctx, input, command)
		return connectErr
	})
	require.NoError(t, err)
	require.NotNil(t, connected)
	require.NotNil(t, connected.Attempt)
	require.Equal(t, input.AttemptID, connected.Attempt.ID)
	policy, err := ss.DesktopCompatibilityPolicy().Get(ctx)
	require.NoError(t, err)
	require.Equal(t, input.DesktopCompatibilityPolicyRevision+1, policy.Revision, "serialized policy revision")
}

// TestExamAttemptConnectCandidateLockOrder verifies that Connect takes the
// candidate user before its class-enrollment fence, so it waits behind an
// invitation acceptance for the same candidate instead of deadlocking it.
func TestExamAttemptConnectCandidateLockOrder(t *testing.T, ss store.Store, probe CandidateLockProbe) {
	t.Helper()
	require.NotNil(t, probe, "Attempt candidate lock probe is required")
	ctx := context.Background()
	fixture := newExamAttemptFixture(t, ctx, ss)
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	command := examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation,
		"attempt-candidate-lock-order", "attempt-candidate-lock-order")
	var connected *store.ExamAttemptConnectResult
	err := probe(t, ctx, fixture.candidate.ID, CandidateFence{Kind: CandidateFenceClassEnrollment, AcademicPeriodID: fixture.class.AcademicPeriodID}, func() error {
		var connectErr error
		connected, connectErr = ss.ExamAttemptParticipation().Connect(ctx, input, command)
		return connectErr
	})
	require.NoError(t, err)
	require.NotNil(t, connected)
	require.NotNil(t, connected.Attempt)
	require.Equal(t, input.AttemptID, connected.Attempt.ID)
}

// TestSessionRevocationAttemptFence verifies the atomic security boundary
// shared by Session revocation paths.
func TestSessionRevocationAttemptFence(t *testing.T, ss store.Store,
	probe func(*testing.T, context.Context, *store.ExamAttemptConnectResult, model.SessionFencedAttempt),
) {
	t.Helper()
	t.Run("revoke", func(t *testing.T) { testSessionRevocationAttemptFence(t, ss, probe, false) })
	t.Run("withdraw", func(t *testing.T) { testSessionRevocationAttemptFence(t, ss, probe, true) })
}

func testSessionRevocationAttemptFence(t *testing.T, ss store.Store,
	probe func(*testing.T, context.Context, *store.ExamAttemptConnectResult, model.SessionFencedAttempt), withdraw bool,
) {
	t.Helper()
	ctx := t.Context()
	fixture := newExamAttemptFixtureWithScreenRecording(t, ctx, ss)
	connected := connectAttemptForSessionFence(t, ctx, ss, fixture)
	var fencedAttempts []model.SessionFencedAttempt
	if withdraw {
		withdrawn, err := ss.Session().Withdraw(ctx, &store.SessionWithdrawal{
			ID: fixture.session.ID, UserID: fixture.candidate.ID, RevokedAt: DatabaseNow(t, ss), Reason: model.SessionRevocationInactiveUser,
		})
		require.NoError(t, err)
		fencedAttempts = withdrawn.FencedAttempts
	} else {
		audit := saveSessionAuditAttempt(t, ctx, ss, fixture.candidate.ID.String())
		revoked, err := ss.Session().Revoke(ctx, &store.SessionRevocation{
			SessionID: fixture.session.ID, UserID: fixture.candidate.ID, RevokedAt: DatabaseNow(t, ss),
			Reason: model.SessionRevocationUserLogout, AuditEventID: audit.ID, AuditAt: audit.CreatedAt,
		})
		require.NoError(t, err)
		fencedAttempts = revoked.FencedAttempts
	}
	require.Len(t, fencedAttempts, 1)
	fenced := fencedAttempts[0]
	require.Equal(t, fixture.session.ID, fenced.SessionID)
	require.Equal(t, connected.Attempt.ID, fenced.AttemptID)
	require.Equal(t, connected.Connection.ID, fenced.ConnectionID)
	require.Equal(t, connected.Attempt.Revision+1, fenced.Revision)
	require.True(t, fenced.FlagID.IsValid())
	require.True(t, fenced.SuspensionID.IsValid())
	require.NotEqual(t, fixture.session.ID.String(), fenced.FlagID.String())
	require.NotEqual(t, connected.Participation.ID.String(), fenced.SuspensionID.String())
	clips, err := ss.ExamAttemptScreenClip().ListAttemptScreenClips(ctx, store.ExamAttemptClips{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID,
	})
	require.NoError(t, err)
	require.Len(t, clips, 1)
	require.Equal(t, fenced.FlagID, clips[0].FlagID)
	require.Equal(t, model.ScreenClipRequested, clips[0].State)
	require.Equal(t, model.ScreenClipSourceIncident, clips[0].Source)
	probe(t, ctx, connected, fenced)
	statuses, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		ReallowAuthorized: true, Limit: 50,
	})
	require.NoError(t, err)
	require.True(t, statuses.ConsistentWith(fixture.examID, fixture.sitting.ID), "ListSittingCandidateStatuses returned a result inconsistent with its request")
	require.Len(t, statuses.Items, 1)
	require.NotNil(t, statuses.Items[0].Attempt)
	require.Equal(t, model.ExamAttemptSuspended, statuses.Items[0].Attempt.State)
	require.NotNil(t, statuses.Items[0].Suspension)
	require.Equal(t, model.AttemptSuspensionCandidateReasonSecureContinuityLost, statuses.Items[0].Suspension.CandidateReason)
	require.True(t, statuses.Items[0].Suspension.ReallowAvailable)
	require.Equal(t, store.SittingCandidateSuspended, statuses.Items[0].Presence.State)
	AdvanceClockPast(t, ss, fenced.At)
	reallowAudit := saveExamAttemptReallowAudit(t, ctx, ss, fixture)
	reallowed, err := ss.ExamAttemptSupervision().ReallowAttempt(ctx, &store.ExamAttemptReallow{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID,
		SuspensionID: statuses.Items[0].Suspension.ID, ActorUserID: fixture.manager.ID,
		ExpectedRevision: statuses.Items[0].Attempt.Revision,
		PrivateReason:    "verified Session revocation recovery",
		AuditEventID:     reallowAudit.ID, AuditAt: DatabaseNow(t, ss),
	}, examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "session-fence-reallow", "session-fence-reallow"))
	require.NoError(t, err)
	require.True(t, reallowed.ConsistentWith(fixture.examID, fixture.sitting.ID, fixture.class.ID, connected.Attempt.ID, statuses.Items[0].Attempt.Revision, statuses.Items[0].Suspension.ID, fixture.manager.ID), "ReallowAttempt returned a result inconsistent with its request")
	require.Equal(t, model.ExamAttemptReady, reallowed.Attempt.State)
	require.Equal(t, model.AttemptSuspensionClosed, reallowed.Suspension.State)
	// PostgreSQL time decides the re-allow; the caller supplies no clock.
	require.True(t, reallowed.Suspension.EndedAt.Valid, "re-allow time = suspension %#v attempt %#v", reallowed.Suspension, reallowed.Attempt)
	require.False(t, reallowed.Suspension.EndedAt.Time.Before(reallowed.Suspension.StartedAt), "re-allow time = suspension %#v attempt %#v", reallowed.Suspension, reallowed.Attempt)
	require.True(t, reallowed.Attempt.UpdatedAt.Equal(reallowed.Suspension.EndedAt.Time), "re-allow time = suspension %#v attempt %#v", reallowed.Suspension, reallowed.Attempt)
}

func connectAttemptForSessionFence(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) *store.ExamAttemptConnectResult {
	t.Helper()
	input := prepareAttemptConnection(t, ctx, ss, fixture)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "session-fence-connect", "session-fence-connect"))
	require.NoError(t, err)
	return connected
}

func prepareAttemptConnection(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) *store.ExamAttemptConnect {
	t.Helper()
	credentialHash := model.HashToken(model.NewCredentialToken())
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: credentialHash,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	return input
}

// TestParticipationLeasesCutShortBySitting exercises both initial lease inserts
// including a ready Attempt rejoining from a new Session.
// The Sitting end is set right before each Connect so the window covers one call.
func TestParticipationLeasesCutShortBySitting(t *testing.T, ss store.Store,
	shortenSitting func(*testing.T, context.Context, *model.ExamSitting) (time.Time, func()),
) {
	t.Helper()
	ctx := t.Context()
	fixture := newExamAttemptFixture(t, ctx, ss)
	first := prepareAttemptConnection(t, ctx, ss, fixture)
	firstEnd, restoreSitting := shortenSitting(t, ctx, fixture.sitting)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, first,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "short-lease-connect", "short-lease-connect"))
	require.NoError(t, err)
	restoreSitting()
	require.True(t, connected.FirstAdmission)
	require.Equal(t, int64(1), connected.Participation.Generation)
	requireShortParticipationLease(t, connected.Participation, firstEnd)

	audit := saveExamAttemptReallowAudit(t, ctx, ss, fixture)
	suspended, err := ss.ExamAttemptSupervision().SuspendAttempt(ctx, &store.ExamAttemptManualSuspension{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID,
		SuspensionID: model.NewAttemptSuspensionID(), ActorUserID: fixture.manager.ID,
		ExpectedRevision: connected.Attempt.Revision, PrivateReason: "check candidate setup",
		AuditEventID: audit.ID, AuditAt: audit.CreatedAt,
	}, examCommand(fixture.manager.ID, store.ExamAttemptSuspendOperation, "short-lease-suspend", "short-lease-suspend"))
	require.NoError(t, err)
	audit = saveExamAttemptReallowAudit(t, ctx, ss, fixture)
	_, err = ss.ExamAttemptSupervision().ReallowAttempt(ctx, &store.ExamAttemptReallow{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID,
		SuspensionID: suspended.Suspension.ID, ActorUserID: fixture.manager.ID,
		ExpectedRevision: suspended.Attempt.Revision, PrivateReason: "candidate setup checked",
		AuditEventID: audit.ID, AuditAt: audit.CreatedAt,
	}, examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "short-lease-reallow", "short-lease-reallow"))
	require.NoError(t, err)

	firstSessionID := fixture.session.ID
	fixture.session = saveRegisteredDesktopSession(t, ctx, ss, fixture.candidate.ID, fixture.institutionID)
	require.NotEqual(t, firstSessionID, fixture.session.ID)
	second := prepareAttemptConnection(t, ctx, ss, fixture)
	secondEnd, restoreSitting := shortenSitting(t, ctx, fixture.sitting)
	reconnected, err := ss.ExamAttemptParticipation().Connect(ctx, second,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "short-lease-reconnect", "short-lease-reconnect"))
	require.NoError(t, err)
	restoreSitting()
	require.False(t, reconnected.FirstAdmission)
	require.Equal(t, connected.Attempt.ID, reconnected.Attempt.ID)
	require.Equal(t, fixture.session.ID, reconnected.Connection.SessionID)
	require.Equal(t, int64(2), reconnected.Participation.Generation)
	requireShortParticipationLease(t, reconnected.Participation, secondEnd)
}

func requireShortParticipationLease(t *testing.T, participation *store.ExamAttemptParticipationView, end time.Time) {
	t.Helper()
	require.Zero(t, participation.RenewalSequence)
	require.WithinDuration(t, end, participation.LeaseExpiresAt, 0)
	require.Positive(t, participation.LeaseExpiresAt.Sub(participation.StartedAt))
	require.Less(t, participation.LeaseExpiresAt.Sub(participation.StartedAt), model.AttemptParticipationInitialLease)
}

// TestBulkAccessPolicyAttemptFence proves a single replacement fences both candidates.
func TestBulkAccessPolicyAttemptFence(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := t.Context()
	bootstrap, err := ss.Installation().Bootstrap(ctx, testInstallationBootstrap(315))
	require.NoError(t, err)
	_, err = seeder(ss).SeedExternalIdentity(ctx, &model.ExternalIdentity{
		UserID: bootstrap.Administrator.ID, Provider: "campus", Subject: "session-fence-admin",
		LastSeenAt: model.OptionalTimeFrom(DatabaseNow(t, ss)),
	})
	require.NoError(t, err)
	fixture := newExamAttemptFixture(t, ctx, ss)
	first := connectAttemptForSessionFence(t, ctx, ss, fixture)
	secondFixture := fixture
	secondFixture.candidate = saveUser(t, ctx, ss)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{
		UserID: secondFixture.candidate.ID, Kind: model.AffiliationStudent, StartsAt: DatabaseNow(t, ss).Add(-time.Hour),
	})
	require.NoError(t, err)
	_, err = seeder(ss).SeedClassEnrollment(ctx, &model.ClassMember{
		ClassID: fixture.class.ID, UserID: secondFixture.candidate.ID, StartsAt: DatabaseNow(t, ss).Add(-time.Minute),
	})
	require.NoError(t, err)
	secondFixture.session = saveRegisteredDesktopSession(t, ctx, ss, secondFixture.candidate.ID, fixture.institutionID)
	second := connectAttemptForSessionFence(t, ctx, ss, secondFixture)

	snapshot, err := ss.AccessPolicy().Get(ctx, model.AccessPolicyTransitionHistoryLimit)
	require.NoError(t, err)
	settings := snapshot.Policy.Settings()
	settings.LocalLoginEnabled = false
	settings.InvitationLocalCredentialEnabled = false
	settings.ProviderAdmissions["campus"] = model.ProviderAdmissionLinkedOnly
	input := &store.AccessPolicyReplacement{ActorID: bootstrap.Administrator.ID, Preflight: store.AccessPolicyPreflight{
		ExpectedRevision: snapshot.Policy.Revision, Settings: settings, RevokeExistingSessions: true, CheckedAt: DatabaseNow(t, ss),
		Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{"campus": {AutoProvision: true}}, DurableMail: true},
	}}
	prepareAccessPolicyAttempt(t, ctx, ss, bootstrap, input)
	command := examCommand(bootstrap.Administrator.ID, "access_policy.replace", "bulk-session-fence", "bulk-session-fence")
	result, err := ss.AccessPolicy().Replace(ctx, input, command)
	require.NoError(t, err)
	require.Equal(t, 2, result.SuspendedAttemptCount)
	audit, err := ss.Audit().Get(ctx, input.AuditEventID)
	require.NoError(t, err)
	require.Contains(t, string(audit.Result), `"suspended_attempt_count": 2`)
	require.NotContains(t, string(audit.Result), fixture.candidate.ID.String())
	require.NotContains(t, string(audit.Result), secondFixture.candidate.ID.String())
	replay := *input
	prepareAccessPolicyAttempt(t, ctx, ss, bootstrap, &replay)
	replayed, err := ss.AccessPolicy().Replace(ctx, &replay, command)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, 2, replayed.SuspendedAttemptCount)
	require.Empty(t, replayed.SessionRevocations)

	var attempts []model.ExamAttemptID
	for _, revoked := range result.SessionRevocations {
		for _, fenced := range revoked.FencedAttempts {
			require.Equal(t, revoked.UserID, fenced.CandidateUserID)
			attempts = append(attempts, fenced.AttemptID)
		}
	}
	require.ElementsMatch(t, []model.ExamAttemptID{first.Attempt.ID, second.Attempt.ID}, attempts)
	statuses, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID, Limit: 50,
	})
	require.NoError(t, err)
	require.Len(t, statuses.Items, 2)
	for _, item := range statuses.Items {
		require.Equal(t, model.ExamAttemptSuspended, item.Attempt.State)
		require.Equal(t, model.AttemptSuspensionCandidateReasonSecureContinuityLost, item.Suspension.CandidateReason)
	}
}

// TestSessionExpiryAttemptFence verifies that authoritative idle/absolute
// expiry enforcement takes the same atomic attempt fence as explicit session
// revocation.
func TestSessionExpiryAttemptFence(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()
	fixture := newExamAttemptFixture(t, ctx, ss)
	credentialHash := model.HashToken(model.NewCredentialToken())
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: credentialHash,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "session-expiry-fence-connect", "session-expiry-fence-connect"))
	require.NoError(t, err)
	require.NoError(t, seeder(ss).SeedExpiredSession(ctx, fixture.session.ID))
	expired, err := ss.Session().EnforceExpiry(
		ctx,
		&store.SessionExpiryEnforcement{ID: fixture.session.ID, UserID: fixture.candidate.ID, At: DatabaseNow(t, ss)},
	)
	require.NoError(t, err)
	require.NotNil(t, expired)
	require.True(t, expired.Expired)
	require.NotNil(t, expired.Session)
	require.Equal(t, model.SessionRevocationExpired, expired.Session.RevocationReason)
	statuses, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
		ReallowAuthorized: true, Limit: 50,
	})
	require.NoError(t, err)
	require.True(t, statuses.ConsistentWith(fixture.examID, fixture.sitting.ID), "ListSittingCandidateStatuses returned a result inconsistent with its request")
	require.Len(t, statuses.Items, 1)
	require.NotNil(t, statuses.Items[0].Attempt)
	require.Equal(t, connected.Attempt.ID, statuses.Items[0].Attempt.ID)
	require.Equal(t, model.ExamAttemptSuspended, statuses.Items[0].Attempt.State)
	require.NotNil(t, statuses.Items[0].Suspension)
	require.Equal(t, model.AttemptSuspensionCandidateReasonSecureContinuityLost, statuses.Items[0].Suspension.CandidateReason)
	require.Equal(t, store.SittingCandidateSuspended, statuses.Items[0].Presence.State)
}

func testExamAttemptParticipationExpiry(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture, probe ExamAttemptSQLProbe) *store.ExamAttemptParticipationExpiryResult {
	t.Helper()
	candidate := saveUser(t, ctx, ss)
	_, err := seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent,
		StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
	require.NoError(t, err)
	_, err = seeder(ss).SeedClassEnrollment(ctx, &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID,
		StartsAt: DatabaseNow(t, ss).Add(-time.Minute)})
	require.NoError(t, err)
	session := saveRegisteredDesktopSession(t, ctx, ss, candidate.ID, fixture.institutionID)
	expiryFixture := fixture
	expiryFixture.candidate, expiryFixture.session = candidate, session
	credentialHash := model.HashToken(model.NewCredentialToken())
	connect := &store.ExamAttemptConnect{SittingID: fixture.sitting.ID, CandidateUserID: candidate.ID, SessionID: session.ID,
		DesktopRegistrationID: session.DesktopRegistrationID, DPoPKeyThumbprint: session.DPoPKeyThumbprint,
		AttemptID: model.NewExamAttemptID(), WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: credentialHash,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, expiryFixture).ID, AuditAt: DatabaseNow(t, ss)}
	prepareExamAttemptConnect(t, ctx, ss, connect)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, connect,
		examCommand(candidate.ID, store.ExamAttemptConnectOperation, "attempt-expiry-connect", "attempt-expiry-connect"))
	require.NoError(t, err)
	require.True(t, connected.ConsistentWith(fixture.class.ID, candidate.ID, session.ID, fixture.sitting.ID), "Connect returned a result inconsistent with its request")
	if probe.FenceRenewalPastDeadline != nil {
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
		renewErr := probe.FenceRenewalPastDeadline(t, ctx, connected.Participation.ID, func() error {
			_, contenderErr := ss.ExamAttemptParticipation().RenewParticipation(ctx, renewal)
			return contenderErr
		})
		requireConflictConstraint(t, renewErr, "attempt_participation_expired")
	}
	probe.SetParticipationLeaseExpired(t, ctx, connected.Participation.ID)

	due, err := ss.ExamAttemptParticipation().ListExpiredParticipations(ctx, 200)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(due), 2, "installation-wide expiry batch")
	var selected *store.ExamAttemptParticipationExpiryDue
	for index := range due {
		if due[index].ParticipationID == connected.Participation.ID {
			selected = &due[index]
			break
		}
	}
	require.NotNil(t, selected)
	require.Equal(t, connected.Attempt.ID, selected.AttemptID)
	require.Equal(t, connected.Participation.Generation, selected.Generation)
	require.Equal(t, fixture.examID, selected.ExamID)
	require.Equal(t, fixture.sitting.ID, selected.SittingID)
	require.Equal(t, fixture.class.ID, selected.ClassID)
	require.Equal(t, candidate.ID, selected.CandidateUserID)
	require.False(t, selected.LeaseExpiresAt.IsZero())
	resolved, err := ss.ExamAttemptParticipation().ResolveParticipationExpiry(ctx, connected.Attempt.ID, connected.Participation.ID,
		connected.Participation.Generation)
	require.NoError(t, err)
	require.True(t, resolved.ConsistentWith(connected.Attempt.ID, connected.Participation.ID, connected.Participation.Generation),
		"ResolveParticipationExpiry returned a result inconsistent with its request")
	require.Equal(t, selected.AttemptID, resolved.AttemptID, "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	require.Equal(t, selected.ParticipationID, resolved.ParticipationID, "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	require.Equal(t, selected.Generation, resolved.Generation, "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	require.True(t, resolved.LeaseExpiresAt.Equal(selected.LeaseExpiresAt), "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	require.Equal(t, selected.ExamID, resolved.ExamID, "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	require.Equal(t, selected.SittingID, resolved.SittingID, "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	require.Equal(t, selected.ClassID, resolved.ClassID, "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	require.Equal(t, selected.CandidateUserID, resolved.CandidateUserID, "ResolveParticipationExpiry() = %#v, listed = %#v", resolved, selected)
	failedInput := &store.ExamAttemptParticipationExpiry{AttemptID: connected.Attempt.ID, ParticipationID: connected.Participation.ID,
		Generation: connected.Participation.Generation, EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(),
		SuspensionID: model.NewAttemptSuspensionID(), AuditEventID: model.NewAuditEventID(), AuditAt: DatabaseNow(t, ss)}
	_, err = ss.ExamAttemptParticipation().ExpireParticipation(ctx, failedInput)
	require.Error(t, err, "ExpireParticipation(with missing Audit) succeeded")
	unchanged, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
	require.NoError(t, err)
	require.True(t, unchanged.ConsistentWith(fixture.examID), "Get returned a result inconsistent with its request")
	require.Equal(t, model.ExamAttemptActive, unchanged.Attempt.State)
	require.Equal(t, connected.Attempt.Revision, unchanged.Attempt.Revision)
	require.NotNil(t, unchanged.LatestParticipation)
	require.Equal(t, model.AttemptParticipationActive, unchanged.LatestParticipation.State)
	require.Nil(t, unchanged.ActiveSuspension)

	audit := saveExamAttemptSystemAudit(t, ctx, ss, expiryFixture)
	input := &store.ExamAttemptParticipationExpiry{AttemptID: connected.Attempt.ID, ParticipationID: connected.Participation.ID,
		Generation: connected.Participation.Generation, EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(),
		SuspensionID: model.NewAttemptSuspensionID(), AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss)}
	concurrentAudit := saveExamAttemptSystemAudit(t, ctx, ss, expiryFixture)
	concurrentInput := *input
	concurrentInput.EvidenceID, concurrentInput.FlagID, concurrentInput.SuspensionID = model.NewIntegrityEvidenceID(), model.NewIntegrityFlagID(), model.NewAttemptSuspensionID()
	concurrentInput.AuditEventID, concurrentInput.AuditAt = concurrentAudit.ID, DatabaseNow(t, ss)
	results := make(chan *store.ExamAttemptParticipationExpiryResult, 2)
	errorsFound := make(chan error, 2)
	start := make(chan struct{})
	for _, proposal := range []*store.ExamAttemptParticipationExpiry{input, &concurrentInput} {
		go func(proposal *store.ExamAttemptParticipationExpiry) {
			<-start
			result, expireErr := ss.ExamAttemptParticipation().ExpireParticipation(ctx, proposal)
			results <- result
			errorsFound <- expireErr
		}(proposal)
	}
	close(start)
	first, second := <-results, <-results
	require.NoError(t, <-errorsFound)
	require.NoError(t, <-errorsFound)
	require.NotEqual(t, second.Replayed, first.Replayed, "ExpireParticipation(concurrent) = %#v, %#v", first, second)
	require.Equal(t, second.Evidence.ID, first.Evidence.ID, "ExpireParticipation(concurrent) = %#v, %#v", first, second)
	require.Equal(t, second.Flag.ID, first.Flag.ID, "ExpireParticipation(concurrent) = %#v, %#v", first, second)
	require.Equal(t, second.Suspension.ID, first.Suspension.ID, "ExpireParticipation(concurrent) = %#v, %#v", first, second)
	require.True(t, first.DatabaseTime.Equal(second.DatabaseTime), "ExpireParticipation(concurrent) = %#v, %#v", first, second)
	requireExpiryLinks(t, first, *resolved)
	requireExpiryLinks(t, second, *resolved)
	expired := first
	if expired.Replayed {
		expired = second
	}
	require.NotNil(t, expired)
	require.True(t, expired.Participation.Consistent(), "ExpireParticipation returned a result inconsistent with its request")
	require.True(t, expired.Suspension.ConsistentActiveOrAbsent(connected.Attempt.ID), "ExpireParticipation returned a result inconsistent with its request")
	require.False(t, expired.Replayed)
	require.NotNil(t, expired.Attempt)
	require.NotNil(t, expired.Participation)
	require.NotNil(t, expired.Connection)
	require.NotNil(t, expired.Evidence)
	require.NotNil(t, expired.Flag)
	require.NotNil(t, expired.Suspension)
	require.Equal(t, fixture.examID, expired.ExamID)
	require.Equal(t, fixture.sitting.ID, expired.SittingID)
	require.Equal(t, fixture.class.ID, expired.ClassID)
	require.Equal(t, candidate.ID, expired.CandidateUserID)
	require.Equal(t, model.ExamAttemptSuspended, expired.Attempt.State)
	require.Equal(t, int64(2), expired.Attempt.Revision)
	require.Equal(t, model.AttemptParticipationEnded, expired.Participation.State)
	require.Equal(t, model.AttemptParticipationEndLeaseExpired, expired.Participation.EndReason)
	require.Equal(t, model.AttemptConnectionClosed, expired.Connection.State)
	require.Equal(t, model.AttemptConnectionCloseLeaseExpired, expired.Connection.CloseReason)
	require.True(t, expired.ConnectionClosed)
	require.Equal(t, selected.LeaseExpiresAt, expired.Evidence.ObservedAt)
	require.Equal(t, model.IntegrityFlagOpen, expired.Flag.State)
	require.Equal(t, model.AttemptSuspensionActive, expired.Suspension.State)
	require.Equal(t, model.AttemptSuspensionCandidateReasonSecureContinuityLost, expired.Suspension.CandidateReason)
	require.False(t, expired.DatabaseTime.IsZero())
	firstProposalWon := expired.Evidence.ID == input.EvidenceID && expired.Flag.ID == input.FlagID && expired.Suspension.ID == input.SuspensionID
	secondProposalWon := expired.Evidence.ID == concurrentInput.EvidenceID && expired.Flag.ID == concurrentInput.FlagID && expired.Suspension.ID == concurrentInput.SuspensionID
	require.NotEqual(t, secondProposalWon, firstProposalWon, "ExpireParticipation retained mixed or unknown proposal IDs: %#v", expired)
	requireSuccessfulAudit(t, ctx, ss, audit.ID)
	requireSuccessfulAudit(t, ctx, ss, concurrentAudit.ID)
	managerSnapshot, err := ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
	require.NoError(t, err)
	require.True(t, managerSnapshot.ConsistentWith(fixture.examID), "Get returned a result inconsistent with its request")
	require.True(t, managerSnapshot.ActiveSuspension.ConsistentActiveOrAbsent(connected.Attempt.ID), "Get returned a result inconsistent with its request")
	require.NotNil(t, managerSnapshot.ActiveSuspension)
	require.Equal(t, expired.Suspension.ID, managerSnapshot.ActiveSuspension.ID)
	managerList, err := ss.ExamAttemptView().List(ctx, store.ExamAttemptManagerListOptions{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID, Limit: 201})
	require.NoError(t, err)
	for _, row := range managerList {
		require.True(t, row.ConsistentWithExamAndSitting(fixture.examID, fixture.sitting.ID), "List returned a row inconsistent with its request")
	}
	foundActiveSuspension := false
	for _, snapshot := range managerList {
		if snapshot.Attempt.ID == connected.Attempt.ID && snapshot.ActiveSuspension != nil && snapshot.ActiveSuspension.ID == expired.Suspension.ID {
			foundActiveSuspension = true
		}
	}
	require.True(t, foundActiveSuspension, "List(active Suspension) = %#v", managerList)

	replayAudit := saveExamAttemptSystemAudit(t, ctx, ss, expiryFixture)
	replayInput := *input
	replayInput.EvidenceID, replayInput.FlagID, replayInput.SuspensionID = model.NewIntegrityEvidenceID(), model.NewIntegrityFlagID(), model.NewAttemptSuspensionID()
	replayInput.AuditEventID, replayInput.AuditAt = replayAudit.ID, DatabaseNow(t, ss)
	replayed, err := ss.ExamAttemptParticipation().ExpireParticipation(ctx, &replayInput)
	require.NoError(t, err)
	require.True(t, replayed.Participation.Consistent(), "ExpireParticipation returned a result inconsistent with its request")
	require.NotNil(t, replayed, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.True(t, replayed.Replayed, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.NotNil(t, replayed.Evidence, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.NotNil(t, replayed.Flag, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.NotNil(t, replayed.Suspension, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.Equal(t, expired.Evidence.ID, replayed.Evidence.ID, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.Equal(t, expired.Flag.ID, replayed.Flag.ID, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.Equal(t, expired.Suspension.ID, replayed.Suspension.ID, "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	require.True(t, replayed.DatabaseTime.Equal(expired.DatabaseTime), "ExpireParticipation(replay) = %#v, first = %#v", replayed, expired)
	requireSuccessfulAudit(t, ctx, ss, replayAudit.ID)

	reallowAudit := saveExamAttemptReallowAudit(t, ctx, ss, fixture)
	reallowInput := &store.ExamAttemptReallow{ExamID: fixture.examID, SittingID: fixture.sitting.ID,
		AttemptID: expired.Attempt.ID, SuspensionID: expired.Suspension.ID, ActorUserID: fixture.manager.ID,
		ExpectedRevision: expired.Attempt.Revision, PrivateReason: "verified connectivity recovery",
		AuditEventID: reallowAudit.ID, AuditAt: DatabaseNow(t, ss)}
	selfReallow := *reallowInput
	selfReallow.ActorUserID = expired.CandidateUserID
	selfReallow.ManagerOverride = true
	selfResult, selfErr := ss.ExamAttemptSupervision().ReallowAttempt(ctx, &selfReallow,
		examCommand(expired.CandidateUserID, store.ExamAttemptReallowOperation, "attempt-reallow-self", "attempt-reallow-self"))
	require.Nil(t, selfResult, "ReallowAttempt(self)")
	require.True(t, store.IsNotFound(selfErr), "ReallowAttempt(self)")
	reallowCommand := examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "attempt-reallow", "attempt-reallow")
	competingAudit := saveExamAttemptReallowAudit(t, ctx, ss, fixture)
	competingInput := *reallowInput
	competingInput.PrivateReason = "second manager recovery decision"
	competingInput.AuditEventID, competingInput.AuditAt = competingAudit.ID, DatabaseNow(t, ss)
	competingCommand := examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "attempt-reallow-competing", "attempt-reallow-competing")
	type reallowOutcome struct {
		index  int
		result *store.ExamAttemptReallowResult
		err    error
	}
	reallowOutcomes := make(chan reallowOutcome, 2)
	reallowStart := make(chan struct{})
	for index, proposal := range []*store.ExamAttemptReallow{reallowInput, &competingInput} {
		command := []*store.CommandIdempotency{reallowCommand, competingCommand}[index]
		go func(index int, proposal *store.ExamAttemptReallow, command *store.CommandIdempotency) {
			<-reallowStart
			result, reallowErr := ss.ExamAttemptSupervision().ReallowAttempt(ctx, proposal, command)
			reallowOutcomes <- reallowOutcome{index: index, result: result, err: reallowErr}
		}(index, proposal, command)
	}
	close(reallowStart)
	var reallowed *store.ExamAttemptReallowResult
	winner := -1
	for range 2 {
		outcome := <-reallowOutcomes
		if outcome.err == nil {
			require.Equal(t, -1, winner, "both concurrent ReallowAttempt calls succeeded")
			winner, reallowed = outcome.index, outcome.result
			continue
		}
		var conflict *store.ErrConflict
		require.ErrorAs(t, outcome.err, &conflict)
		require.False(t, conflict.Constraint != "attempt_suspension_active" && conflict.Constraint != "exam_attempt_revision")
	}
	require.GreaterOrEqual(t, winner, 0, "neither concurrent ReallowAttempt call succeeded")
	if winner == 1 {
		reallowAudit, reallowInput, reallowCommand = competingAudit, &competingInput, competingCommand
	}
	require.NotNil(t, reallowed)
	require.True(t, reallowed.ConsistentWith(fixture.examID, fixture.sitting.ID, fixture.class.ID, expired.Attempt.ID, expired.Attempt.Revision, expired.Suspension.ID, fixture.manager.ID), "ReallowAttempt returned a result inconsistent with its request")
	require.True(t, reallowed.Suspension.ConsistentClosedBy(expired.Attempt.ID, fixture.manager.ID), "ReallowAttempt returned a result inconsistent with its request")
	require.False(t, reallowed.Replayed)
	require.NotNil(t, reallowed.Attempt)
	require.NotNil(t, reallowed.Suspension)
	require.Equal(t, model.ExamAttemptReady, reallowed.Attempt.State)
	require.Equal(t, expired.Attempt.Revision+1, reallowed.Attempt.Revision)
	require.Equal(t, model.AttemptSuspensionClosed, reallowed.Suspension.State)
	require.True(t, reallowed.Suspension.EndedAt.Valid)
	require.Equal(t, fixture.manager.ID, reallowed.Suspension.ReallowedByUserID)
	require.Equal(t, candidate.ID, reallowed.CandidateUserID)
	managerSnapshot, err = ss.ExamAttemptView().Get(ctx, fixture.examID, connected.Attempt.ID)
	require.NoError(t, err)
	require.True(t, managerSnapshot.ConsistentWith(fixture.examID), "Get returned a result inconsistent with its request")
	require.Nil(t, managerSnapshot.ActiveSuspension)
	reallowEvent, err := ss.Audit().Get(ctx, reallowAudit.ID)
	require.NoError(t, err)
	require.False(t, bytes.Contains(reallowEvent.Result, []byte(reallowInput.PrivateReason)), "ReallowAttempt audit exposed the private reason")
	reallowReplayAudit := saveExamAttemptReallowAudit(t, ctx, ss, fixture)
	reallowReplay := *reallowInput
	reallowReplay.AuditEventID, reallowReplay.AuditAt = reallowReplayAudit.ID, DatabaseNow(t, ss)
	replayedReallow, err := ss.ExamAttemptSupervision().ReallowAttempt(ctx, &reallowReplay, reallowCommand)
	require.NoError(t, err)
	require.True(t, replayedReallow.ConsistentWith(fixture.examID, fixture.sitting.ID, fixture.class.ID, expired.Attempt.ID, expired.Attempt.Revision, expired.Suspension.ID, fixture.manager.ID), "ReallowAttempt replay returned a result inconsistent with its request")
	require.NotNil(t, replayedReallow)
	require.True(t, replayedReallow.Replayed)
	require.Equal(t, reallowed.Attempt.Revision, replayedReallow.Attempt.Revision)
	require.Equal(t, reallowed.Suspension.ID, replayedReallow.Suspension.ID)
	expiryAfterReallowAudit := saveExamAttemptSystemAudit(t, ctx, ss, fixture)
	expiryAfterReallow := *input
	expiryAfterReallow.EvidenceID, expiryAfterReallow.FlagID, expiryAfterReallow.SuspensionID =
		model.NewIntegrityEvidenceID(), model.NewIntegrityFlagID(), model.NewAttemptSuspensionID()
	expiryAfterReallow.AuditEventID, expiryAfterReallow.AuditAt = expiryAfterReallowAudit.ID, DatabaseNow(t, ss)
	retainedExpiry, err := ss.ExamAttemptParticipation().ExpireParticipation(ctx, &expiryAfterReallow)
	require.NoError(t, err)
	require.True(t, retainedExpiry.Participation.Consistent(), "ExpireParticipation returned a result inconsistent with its request")
	require.NotNil(t, retainedExpiry, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.True(t, retainedExpiry.Replayed, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.Equal(t, model.ExamAttemptSuspended, retainedExpiry.Attempt.State, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.Equal(t, expired.Attempt.Revision, retainedExpiry.Attempt.Revision, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.Equal(t, model.AttemptSuspensionActive, retainedExpiry.Suspension.State, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.False(t, retainedExpiry.Suspension.EndedAt.Valid, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.True(t, retainedExpiry.Suspension.ReallowedByUserID.IsZero(), "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.Equal(t, expired.Evidence.ID, retainedExpiry.Evidence.ID, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.Equal(t, expired.Flag.ID, retainedExpiry.Flag.ID, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.Equal(t, expired.Suspension.ID, retainedExpiry.Suspension.ID, "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	require.True(t, retainedExpiry.DatabaseTime.Equal(expired.DatabaseTime), "ExpireParticipation(replay after re-allow) = %#v, first = %#v", retainedExpiry, expired)
	requireSuccessfulAudit(t, ctx, ss, expiryAfterReallowAudit.ID)
	reallowDifferentAudit := saveExamAttemptReallowAudit(t, ctx, ss, fixture)
	reallowDifferent := reallowReplay
	reallowDifferent.AuditEventID = reallowDifferentAudit.ID
	_, err = ss.ExamAttemptSupervision().ReallowAttempt(ctx, &reallowDifferent,
		examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "attempt-reallow-different", "attempt-reallow-different"))
	requireConflictConstraint(t, err, "attempt_suspension_active")

	nextConnect := &store.ExamAttemptConnect{SittingID: fixture.sitting.ID, CandidateUserID: candidate.ID, SessionID: session.ID,
		DesktopRegistrationID: session.DesktopRegistrationID, DPoPKeyThumbprint: session.DPoPKeyThumbprint,
		AttemptID: model.NewExamAttemptID(), WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: model.HashToken(model.NewCredentialToken()),
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, expiryFixture).ID, AuditAt: DatabaseNow(t, ss)}
	prepareExamAttemptConnect(t, ctx, ss, nextConnect)
	next, err := ss.ExamAttemptParticipation().Connect(ctx, nextConnect,
		examCommand(candidate.ID, store.ExamAttemptConnectOperation, "attempt-next-generation", "attempt-next-generation"))
	require.NoError(t, err)
	require.True(t, next.ConsistentWith(fixture.class.ID, candidate.ID, session.ID, fixture.sitting.ID), "Connect returned a result inconsistent with its request")
	require.Equal(t, expired.Participation.Generation+1, next.Participation.Generation)
	require.Equal(t, expired.Attempt.ID, next.Attempt.ID)
	require.Equal(t, connected.Workspace.ID, next.Workspace.ID)
	require.True(t, next.ConnectionOpened)

	due, err = ss.ExamAttemptParticipation().ListExpiredParticipations(ctx, 200)
	require.NoError(t, err)
	for _, candidate := range due {
		require.NotEqual(t, connected.Participation.ID, candidate.ParticipationID, "expired Participation remained due: %#v", due)
	}
	access := store.CandidateAttemptProof{AttemptID: connected.Attempt.ID, CandidateUserID: candidate.ID, SessionID: session.ID,
		DesktopRegistrationID: session.DesktopRegistrationID, DPoPKeyThumbprint: session.DPoPKeyThumbprint,
		ConnectionID: connected.Connection.ID, ContinuityCredentialHash: credentialHash}
	_, err = ss.ExamAttemptView().GetCandidatePresentation(ctx, access)
	require.True(t, store.IsNotFound(err), "candidate access after expiry error")
	return expired
}

func saveExamAttemptSystemAudit(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) *model.AuditEvent {
	t.Helper()
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{Action: string(model.ActionExamSittingParticipate),
		Resource: model.Resource{Type: model.ResourceExamSitting, ID: fixture.sitting.ID.String()}, ScopeType: model.RoleScopeClass,
		ScopeID: fixture.class.ID.String(), Status: model.AuditStatusAttempt, NodeID: "test-node"})
	require.NoError(t, err)
	return audit
}

func saveExamAttemptReallowAudit(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) *model.AuditEvent {
	t.Helper()
	audit, err := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: fixture.manager.ID, Action: string(model.ActionExamSittingManage),
		Resource: model.Resource{Type: model.ResourceExamSitting, ID: fixture.sitting.ID.String()}, ScopeType: model.RoleScopeClass,
		ScopeID: fixture.class.ID.String(), Status: model.AuditStatusAttempt, NodeID: "test-node"})
	require.NoError(t, err)
	return audit
}

func testExamAttemptParticipationRenewal(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture,
	connected *store.ExamAttemptConnectResult, credentialHash string,
) {
	t.Helper()
	input := &store.ExamAttemptParticipationRenewal{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                connected.Attempt.ID,
			ParticipationID:          connected.Participation.ID,
			ConnectionID:             connected.Connection.ID,
			CandidateUserID:          fixture.candidate.ID,
			SessionID:                fixture.session.ID,
			Generation:               connected.Participation.Generation,
			DesktopRegistrationID:    fixture.session.DesktopRegistrationID,
			DPoPKeyThumbprint:        fixture.session.DPoPKeyThumbprint,
			ContinuityCredentialHash: credentialHash,
		},
		DesktopCompatibilityPolicyRevision: 1,
		Sequence:                           1,
	}
	prepareParticipationSecurityControl(t, ctx, ss, input)
	renewed, err := ss.ExamAttemptParticipation().RenewParticipation(ctx, input)
	require.NoError(t, err)
	require.True(t, renewed.ConsistentWith(input.AttemptID, input.ParticipationID, fixture.candidate.ID, input.Generation, input.Sequence), "RenewParticipation returned a result inconsistent with its request")
	require.NotNil(t, renewed)
	require.Equal(t, input.AttemptID, renewed.AttemptID)
	require.Equal(t, input.ParticipationID, renewed.ParticipationID)
	require.Equal(t, input.Generation, renewed.Generation)
	require.Equal(t, input.Sequence, renewed.AcceptedSequence)
	require.False(t, renewed.Duplicate)
	require.False(t, renewed.DatabaseTime.IsZero())
	require.Equal(t, model.AttemptParticipationInitialLease, renewed.LeaseExpiresAt.Sub(renewed.DatabaseTime))

	duplicate, err := ss.ExamAttemptParticipation().RenewParticipation(ctx, input)
	require.NoError(t, err)
	require.True(t, duplicate.ConsistentWith(input.AttemptID, input.ParticipationID, fixture.candidate.ID, input.Generation, input.Sequence), "RenewParticipation returned a result inconsistent with its request")
	require.NotNil(t, duplicate, "RenewParticipation(duplicate) = %#v, first = %#v", duplicate, renewed)
	require.True(t, duplicate.Duplicate, "RenewParticipation(duplicate) = %#v, first = %#v", duplicate, renewed)
	require.Equal(t, renewed.AcceptedSequence, duplicate.AcceptedSequence, "RenewParticipation(duplicate) = %#v, first = %#v", duplicate, renewed)
	require.True(t, duplicate.DatabaseTime.Equal(renewed.DatabaseTime), "RenewParticipation(duplicate) = %#v, first = %#v", duplicate, renewed)
	require.True(t, duplicate.LeaseExpiresAt.Equal(renewed.LeaseExpiresAt), "RenewParticipation(duplicate) = %#v, first = %#v", duplicate, renewed)

	input.Sequence = 2
	advanced, err := ss.ExamAttemptParticipation().RenewParticipation(ctx, input)
	require.NoError(t, err)
	require.True(t, advanced.ConsistentWith(input.AttemptID, input.ParticipationID, fixture.candidate.ID, input.Generation, input.Sequence), "RenewParticipation returned a result inconsistent with its request")
	require.False(t, advanced.Duplicate, "RenewParticipation(advanced) = %#v, first = %#v", advanced, renewed)
	require.Equal(t, int64(2), advanced.AcceptedSequence, "RenewParticipation(advanced) = %#v, first = %#v", advanced, renewed)
	require.False(t, advanced.DatabaseTime.Before(renewed.DatabaseTime), "RenewParticipation(advanced) = %#v, first = %#v", advanced, renewed)
	require.Equal(t, model.AttemptParticipationInitialLease, advanced.LeaseExpiresAt.Sub(advanced.DatabaseTime), "RenewParticipation(advanced) = %#v, first = %#v", advanced, renewed)
	input.Sequence = 1
	_, err = ss.ExamAttemptParticipation().RenewParticipation(ctx, input)
	requireConflictConstraint(t, err, "attempt_participation_sequence")
	input.Sequence = 3
	input.Generation++
	_, err = ss.ExamAttemptParticipation().RenewParticipation(ctx, input)
	requireConflictConstraint(t, err, "attempt_participation_generation")
	input.Generation--
	input.ContinuityCredentialHash = model.HashToken(model.NewCredentialToken())
	_, err = ss.ExamAttemptParticipation().RenewParticipation(ctx, input)
	requireConflictConstraint(t, err, "attempt_participation_credential")
}

type examAttemptFixture struct {
	candidate     *model.User
	manager       *model.User
	session       *model.Session
	sitting       *model.ExamSitting
	class         *model.Class
	examID        model.ExamID
	revisionID    model.ExamRevisionID
	unitID        model.AcademicUnitID
	institutionID model.InstitutionID
	membership    *model.ClassMember
	// resourceID is the published exam resource of a fixture built with one.
	resourceID model.ExamResourceID
}

func newExamAttemptFixture(t *testing.T, ctx context.Context, ss store.Store) examAttemptFixture {
	return newExamAttemptFixtureWithPolicies(t, ctx, ss, nil, nil)
}

func newExamAttemptFixtureWithFocusLoss(t *testing.T, ctx context.Context, ss store.Store, focus *model.FocusLossPolicy) examAttemptFixture {
	return newExamAttemptFixtureWithPolicies(t, ctx, ss, focus, nil)
}

func newExamAttemptFixtureWithBrowserPolicy(t *testing.T, ctx context.Context, ss store.Store,
	browser *model.BrowserPolicy,
) examAttemptFixture {
	return newExamAttemptFixtureWithPolicies(t, ctx, ss, nil, browser)
}

func newExamAttemptFixtureWithPolicies(t *testing.T, ctx context.Context, ss store.Store, focus *model.FocusLossPolicy,
	browser *model.BrowserPolicy,
) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithCapacity(t, ctx, ss, focus, browser, model.ExamCapacityPolicy{})
}

func newExamAttemptFixtureWithCapacity(t *testing.T, ctx context.Context, ss store.Store, focus *model.FocusLossPolicy,
	browser *model.BrowserPolicy, capacity model.ExamCapacityPolicy,
) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithOptions(t, ctx, ss, focus, browser, capacity, false)
}

// newExamAttemptFixtureWithResource publishes the fixture revision with one
// exam resource, whose identifier the fixture records.
func newExamAttemptFixtureWithResource(t *testing.T, ctx context.Context, ss store.Store) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithOptions(t, ctx, ss, nil, nil, model.ExamCapacityPolicy{}, true)
}

// examAttemptFixtureNative sets the native policy the fixture revision
// freezes, for tests that need the screen recorder or a native family on.
type examAttemptFixtureNative func(*model.NativeSecurityPolicy)

// newExamAttemptFixtureWithScreenRecording publishes the fixture revision with
// the screen evidence recorder on.
func newExamAttemptFixtureWithScreenRecording(t *testing.T, ctx context.Context, ss store.Store) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithOptions(t, ctx, ss, nil, nil, model.ExamCapacityPolicy{}, false,
		func(native *model.NativeSecurityPolicy) { native.ScreenRecording.Enabled = true })
}

func newExamAttemptFixtureWithOptions(t *testing.T, ctx context.Context, ss store.Store, focus *model.FocusLossPolicy,
	browser *model.BrowserPolicy, capacity model.ExamCapacityPolicy, withResource bool, natives ...examAttemptFixtureNative,
) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithExecutionOptions(t, ctx, ss, focus, browser, capacity, withResource, nil, natives...)
}

// newExamAttemptFixtureWithExecution publishes the fixture revision with an
// execution policy naming profileID, with execution enabled.
func newExamAttemptFixtureWithExecution(t *testing.T, ctx context.Context, ss store.Store, execution model.ExecutionPolicy) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithExecutionOptions(t, ctx, ss, nil, nil, model.ExamCapacityPolicy{}, false, &execution)
}

func newExamAttemptFixtureWithExecutionOptions(t *testing.T, ctx context.Context, ss store.Store, focus *model.FocusLossPolicy,
	browser *model.BrowserPolicy, capacity model.ExamCapacityPolicy, withResource bool, execution *model.ExecutionPolicy,
	natives ...examAttemptFixtureNative,
) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithAssistantOptions(t, ctx, ss, focus, browser, capacity, withResource, execution, nil, nil, natives...)
}

// newExamAttemptFixtureWithHelp publishes the fixture revision with the help
// policy given.
func newExamAttemptFixtureWithHelp(t *testing.T, ctx context.Context, ss store.Store, help model.HelpPolicy) examAttemptFixture {
	t.Helper()
	return newExamAttemptFixtureWithAssistantOptions(t, ctx, ss, nil, nil, model.ExamCapacityPolicy{}, false, nil, nil, &help)
}

func newExamAttemptFixtureWithAssistantOptions(t *testing.T, ctx context.Context, ss store.Store, focus *model.FocusLossPolicy,
	browser *model.BrowserPolicy, capacity model.ExamCapacityPolicy, withResource bool, execution *model.ExecutionPolicy,
	assistant *model.AssistantPolicy, help *model.HelpPolicy, natives ...examAttemptFixtureNative,
) examAttemptFixture {
	t.Helper()
	unit, programme := saveProgrammeParents(t, ctx, ss, "attempt-unit")
	if !capacity.IsZero() {
		institution, err := ss.Institution().GetSingleton(ctx)
		require.NoError(t, err)
		institution.ExamCapacity = capacity
		_, err = UpdateInstitution(ctx, ss, institution)
		require.NoError(t, err)
	}
	level := saveProgrammeLevel(t, ctx, ss, programme.ID.String(), "attempt-level")
	now := DatabaseNow(t, ss)
	period := saveAcademicPeriod(t, ctx, ss, unit.InstitutionID.String(), "attempt-period", model.MillisFromTime(now.Add(-time.Hour)))
	class := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "attempt-class")
	manager := saveUser(t, ctx, ss)
	created := createCatalogExam(t, ctx, ss, programme.AcademicUnitID, manager.ID, now, "attempt-exam")
	draftRevision := int64(1)
	if focus != nil {
		updated, updateErr := ss.ExamAuthoring().UpdateDraftFocusLoss(ctx,
			newExamDraftFocusLossUpdate(t, ctx, ss, created.Value.Exam.ID, manager.ID, draftRevision, *focus, now.Add(time.Millisecond)),
			examCommand(manager.ID, "exam.draft.focus_loss.configure", "attempt-focus-policy", "attempt-focus-policy"))
		require.NoError(t, updateErr)
		draftRevision = updated.Value.Draft.Revision
	}
	if browser != nil {
		audit, auditErr := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: manager.ID, Action: string(model.ActionExamManage),
			Resource:  model.Resource{Type: model.ResourceExam, ID: created.Value.Exam.ID.String()},
			ScopeType: model.RoleScopeAcademicUnit, ScopeID: programme.AcademicUnitID.String(),
			Status: model.AuditStatusAttempt, NodeID: "test-node"})
		require.NoError(t, auditErr)
		updated, updateErr := ss.ExamAuthoring().UpdateDraftBrowserPolicy(ctx, &store.ExamDraftBrowserPolicyUpdate{
			ExamID: created.Value.Exam.ID, ActorUserID: manager.ID, ExpectedRevision: draftRevision,
			Policy: browser.Clone(), UpdatedAt: now.Add(time.Millisecond),
			AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss),
		}, examCommand(manager.ID, "exam.draft.browser_policy.configure", "attempt-browser-policy", "attempt-browser-policy"))
		require.NoError(t, updateErr)
		draftRevision = updated.Value.Draft.Revision
	}
	if len(natives) > 0 {
		native := model.DefaultNativeSecurityPolicy()
		for _, change := range natives {
			change(&native)
		}
		updated, updateErr := ss.ExamAuthoring().UpdateDraftNativePolicy(ctx,
			newExamDraftNativePolicyUpdate(t, ctx, ss, created.Value.Exam.ID, manager.ID, draftRevision, native, now.Add(time.Millisecond)),
			examCommand(manager.ID, "exam.draft.native_policy.configure", "attempt-native-policy", "attempt-native-policy"))
		require.NoError(t, updateErr)
		draftRevision = updated.Value.Draft.Revision
	}
	if execution != nil {
		if execution.Profile == "" {
			execution.Profile = saveFixtureEnvironmentProfile(t, ctx, ss, unit.InstitutionID, manager.ID)
		}
		focusAudit := newExamDraftFocusLossUpdate(t, ctx, ss, created.Value.Exam.ID, manager.ID, draftRevision, model.FocusLossPolicy{}, now)
		updated, updateErr := ss.ExamAuthoring().UpdateDraftExecution(ctx, &store.ExamDraftExecutionUpdate{
			ExamID: created.Value.Exam.ID, ActorUserID: manager.ID, ExpectedRevision: draftRevision, Execution: *execution,
			UpdatedAt: now.Add(time.Millisecond), AuditEventID: focusAudit.AuditEventID, AuditAt: focusAudit.AuditAt,
		}, examCommand(manager.ID, "exam.draft.execution.configure", "attempt-execution", "attempt-execution"))
		require.NoError(t, updateErr)
		draftRevision = updated.Value.Draft.Revision
	}
	if assistant != nil {
		audit := saveExamSittingAudit(t, ctx, ss, manager.ID, created.Value.Exam.ID, unit.ID)
		updated, updateErr := ss.ExamAuthoring().UpdateDraftAssistant(ctx, &store.ExamDraftAssistantUpdate{
			ExamID: created.Value.Exam.ID, ActorUserID: manager.ID, ExpectedRevision: draftRevision, Assistant: *assistant, UpdatedAt: now.Add(time.Millisecond), AuditEventID: audit.ID, AuditAt: audit.CreatedAt,
		}, examCommand(manager.ID, "exam.draft.assistant.configure", "attempt-assistant", "attempt-assistant"))
		require.NoError(t, updateErr)
		draftRevision = updated.Value.Draft.Revision
	}
	if help != nil {
		updated, updateErr := ss.ExamAuthoring().UpdateDraftHelp(ctx,
			newExamDraftHelpUpdate(t, ctx, ss, created.Value.Exam.ID, manager.ID, draftRevision, *help, now.Add(time.Millisecond)),
			examCommand(manager.ID, "exam.draft.help.configure", "attempt-help", "attempt-help"))
		require.NoError(t, updateErr)
		draftRevision = updated.Value.Draft.Revision
	}
	var resourceID model.ExamResourceID
	if withResource {
		resourceID = model.NewExamResourceID()
		reserved := reserveExamResource(t, ctx, ss, created.Value.Exam.ID, manager.ID, resourceID, "Reference", 0, draftRevision,
			now.Add(time.Millisecond), model.ExamResourceMediaText, nil)
		finalized, finalizeErr := ss.ExamResource().FinalizeUpload(ctx, reserved.finalization,
			examCommand(manager.ID, "exam.resource.add", "attempt-resource", "attempt-resource"))
		require.NoError(t, finalizeErr)
		draftRevision = finalized.Value.DraftRevision
	}
	directory := starterWorkspaceMutation(t, ctx, ss, created.Value.Exam.ID, manager.ID, programme.AcademicUnitID, draftRevision,
		model.NewStarterWorkspaceEntryID(), "cmd", now.Add(time.Millisecond))
	_, err := ss.ExamStarterWorkspace().CreateDirectory(ctx, directory,
		examCommand(manager.ID, "exam.starter_workspace.directory.create", "attempt-dir", "attempt-dir"))
	require.NoError(t, err)
	draftRevision++
	file := reserveStarterWorkspaceObject(t, ctx, ss, created.Value.Exam.ID, manager.ID, programme.AcademicUnitID, draftRevision,
		model.NewStarterWorkspaceEntryID(), "cmd/main.go", now.Add(2*time.Millisecond), 13)
	_, err = ss.ExamStarterWorkspace().CreateFile(ctx, file,
		examCommand(manager.ID, "exam.starter_workspace.file.create", "attempt-file", "attempt-file"))
	require.NoError(t, err)
	draftRevision++
	publication := examRevisionPublication(t, ctx, ss, created.Value.Exam.ID, manager.ID, programme.AcademicUnitID, draftRevision, now.Add(3*time.Millisecond))
	publication.ExecutionEnabled = execution != nil
	if assistant != nil {
		publication.AssistantEnabled = true
		publication.AssistantProviders = []string{"campus"}
	}
	published, err := ss.ExamRevision().Publish(ctx, publication, examCommand(manager.ID, "exam.revision.publish", "attempt-revision", "attempt-revision"))
	require.NoError(t, err)
	scheduleAt := DatabaseNow(t, ss)
	start, end := scheduleAt.Add(time.Minute), scheduleAt.Add(time.Hour)
	sitting, err := model.NewExamSitting(model.NewExamSittingID(), created.Value.Exam.ID, published.Revision.ID, class.ID, start, end, model.ExamSittingJoinWindow{}, now)
	require.NoError(t, err)
	openJob, deadlineJob := newExamSittingLifecycleJobs(t, sitting.ID, 1, start, end)
	_, err = ss.ExamSitting().Schedule(ctx, &store.ExamSittingSchedule{Sitting: sitting, OpenJob: openJob, DeadlineJob: deadlineJob, ActorUserID: manager.ID,
		AuditEventID: saveExamSittingAudit(t, ctx, ss, manager.ID, created.Value.Exam.ID, programme.AcademicUnitID).ID, AuditAt: DatabaseNow(t, ss),
		Mail: newExamSittingMailFanout(t, manager.ID, store.ExamSittingMailScheduled, model.MailTemplateExamSittingScheduled)},
		examCommand(manager.ID, "exam.sitting.schedule", "attempt-sitting", "attempt-sitting"))
	require.NoError(t, err)
	AdvanceClockPast(t, ss, start)
	opened, err := ss.ExamSitting().AdvanceDue(ctx, &store.ExamSittingDueAdvance{SittingID: sitting.ID, AuditEventID: saveExamSittingSystemAudit(t, ctx, ss, sitting.ID, programme.AcademicUnitID).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.Equal(t, model.ExamSittingOpen, opened.Value.Sitting.State)
	candidate := saveUser(t, ctx, ss)
	_, err = seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent, StartsAt: now.Add(-time.Hour)})
	require.NoError(t, err)
	enrollment, err := seeder(ss).SeedClassEnrollment(ctx, &model.ClassMember{ClassID: class.ID, UserID: candidate.ID, StartsAt: now.Add(-time.Minute)})
	require.NoError(t, err)
	session := saveRegisteredDesktopSession(t, ctx, ss, candidate.ID, unit.InstitutionID)
	return examAttemptFixture{candidate: candidate, manager: manager, session: session, sitting: opened.Value.Sitting, class: class,
		examID: created.Value.Exam.ID, revisionID: published.Revision.ID, unitID: programme.AcademicUnitID,
		institutionID: unit.InstitutionID, membership: enrollment.Membership, resourceID: resourceID}
}

func saveRegisteredDesktopSession(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID, institutionID model.InstitutionID) *model.Session {
	t.Helper()
	publicJWK, _ := storetestDesktopAuthorizationKey()
	return saveDesktopSessionWithKey(t, ctx, ss, userID, institutionID, publicJWK)
}

func saveDesktopSessionWithKey(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID,
	institutionID model.InstitutionID, publicJWK model.DesktopPublicJWK,
) *model.Session {
	t.Helper()
	now := DatabaseNow(t, ss)
	transaction, handle, proof, state, verifier := newDesktopAuthorizationTransaction(institutionID)
	thumbprint, err := publicJWK.Thumbprint()
	require.NoError(t, err)
	transaction.ProposedPublicJWK, transaction.ProposedKeyThumbprint = publicJWK, thumbprint
	_, err = ss.BrowserAuthentication().CreateDesktopAuthorization(ctx, transaction)
	require.NoError(t, err)
	binding := bindAndAuthenticateDesktopAuthorization(t, ctx, ss, handle, proof, state, userID)
	code := model.NewCredentialToken()
	issueAudit := saveDesktopAuthorizationAudit(t, ctx, ss, institutionID, userID, "exam-attempt-session-issue")
	_, err = ss.BrowserAuthentication().IssueCode(ctx, &store.DesktopAuthorizationCodeIssue{
		BindingHash: model.HashToken(binding), StateHash: model.HashToken(state), CodeHash: model.HashToken(code),
		ExpectedUserID: userID, CodeLifetime: 45 * time.Second, Capabilities: store.AccessDeploymentCapabilities{Providers: map[string]store.AccessProviderCapability{}},
		AuditEventID: issueAudit.ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)
	exchangeAudit := saveDesktopAuthorizationAudit(t, ctx, ss, institutionID, userID, "exam-attempt-session-exchange")
	exchange := desktopAuthorizationExchange(now, code, state, verifier, exchangeAudit)
	exchange.ExpectedPublicJWK, exchange.ExpectedKeyThumbprint = publicJWK, thumbprint
	result, err := ss.BrowserAuthentication().Exchange(ctx, exchange)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Session)
	require.NotNil(t, result.Registration)
	require.Equal(t, result.Registration.ID, result.Session.DesktopRegistrationID)
	require.NotEmpty(t, result.Session.DPoPKeyThumbprint)
	return result.Session
}

func testConcurrentExamAttemptAdmission(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) {
	t.Helper()
	candidate := saveUser(t, ctx, ss)
	_, err := seeder(ss).SeedAffiliation(ctx, &model.Affiliation{UserID: candidate.ID, Kind: model.AffiliationStudent, StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
	require.NoError(t, err)
	_, err = seeder(ss).SeedClassEnrollment(ctx, &model.ClassMember{ClassID: fixture.class.ID, UserID: candidate.ID, StartsAt: DatabaseNow(t, ss).Add(-time.Minute)})
	require.NoError(t, err)
	session := saveRegisteredDesktopSession(t, ctx, ss, candidate.ID, fixture.institutionID)
	concurrentFixture := fixture
	concurrentFixture.candidate, concurrentFixture.session = candidate, session
	credentialHash := model.HashToken(model.NewCredentialToken())
	inputs := [2]*store.ExamAttemptConnect{}
	commands := [2]*store.CommandIdempotency{}
	for index := range inputs {
		inputs[index] = &store.ExamAttemptConnect{SittingID: fixture.sitting.ID, CandidateUserID: candidate.ID, SessionID: session.ID,
			DesktopRegistrationID: session.DesktopRegistrationID, DPoPKeyThumbprint: session.DPoPKeyThumbprint,
			AttemptID: model.NewExamAttemptID(), WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
			ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: credentialHash,
			AuditEventID: saveExamAttemptAudit(t, ctx, ss, concurrentFixture).ID, AuditAt: DatabaseNow(t, ss)}
		prepareExamAttemptConnect(t, ctx, ss, inputs[index])
		commands[index] = examCommand(candidate.ID, store.ExamAttemptConnectOperation,
			"attempt-concurrent-retry", "attempt-concurrent-retry")
		// The duplicate must wait out the winner's whole transaction to
		// replay it; a loaded host can exceed the fixture's one-second wait.
		commands[index].Wait = 30 * time.Second
	}
	start := make(chan struct{})
	results := make(chan *store.ExamAttemptConnectResult, 2)
	errorsFound := make(chan error, 2)
	var wait sync.WaitGroup
	for index := range inputs {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			result, connectErr := ss.ExamAttemptParticipation().Connect(ctx, inputs[index], commands[index])
			results <- result
			errorsFound <- connectErr
		}(index)
	}
	close(start)
	wait.Wait()
	close(results)
	close(errorsFound)
	for connectErr := range errorsFound {
		require.NoError(t, connectErr)
	}
	connected := make([]*store.ExamAttemptConnectResult, 0, 2)
	for result := range results {
		connected = append(connected, result)
	}
	require.Len(t, connected, 2)
	require.NotNil(t, connected[0])
	require.NotNil(t, connected[1])
	require.Equal(t, connected[1].Attempt.ID, connected[0].Attempt.ID)
	require.Equal(t, connected[1].Workspace.ID, connected[0].Workspace.ID)
	require.Equal(t, connected[1].Participation.ID, connected[0].Participation.ID)
	require.Equal(t, connected[1].Connection.ID, connected[0].Connection.ID)
	require.NotEqual(t, connected[1].Replayed, connected[0].Replayed)
	require.NotEqual(t, connected[1].ConnectionOpened, connected[0].ConnectionOpened)
	closeResult, err := ss.ExamAttemptParticipation().CloseConnection(ctx, &store.ExamAttemptConnectionClose{ConnectionID: connected[0].Connection.ID,
		CandidateUserID: candidate.ID, SessionID: session.ID, Reason: model.AttemptConnectionCloseTransport,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, concurrentFixture).ID, AuditAt: DatabaseNow(t, ss)})
	require.NoError(t, err)
	require.True(t, closeResult.Changed)
}

// requireConflictConstraint asserts that err is a store conflict on the named
// constraint.
func requireConflictConstraint(t *testing.T, err error, constraint string) {
	t.Helper()
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, constraint, conflict.Constraint)
}

func saveExamAttemptAudit(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) *model.AuditEvent {
	t.Helper()
	audit, err := ss.Audit().Save(ctx, newExamAttemptAudit(fixture))
	require.NoError(t, err)
	return audit
}

func newExamAttemptAudit(fixture examAttemptFixture) *model.AuditEvent {
	return &model.AuditEvent{ActorID: fixture.candidate.ID, Action: string(model.ActionExamSittingParticipate),
		Resource: model.Resource{Type: model.ResourceExamSitting, ID: fixture.sitting.ID.String()}, ScopeType: model.RoleScopeClass,
		ScopeID: fixture.class.ID.String(), Status: model.AuditStatusAttempt, NodeID: "test-node"}
}

// requireExpiryLinks asserts the scope and link facts of an expiry outcome
// that the application does not re-check, against the due target it expired:
// every part is present, names the target's scope, attempt, participation and
// generation, is valid, and the evidence and suspension link the outcome's
// flag.
func requireExpiryLinks(t *testing.T, result *store.ExamAttemptParticipationExpiryResult, due store.ExamAttemptParticipationExpiryDue) {
	t.Helper()
	require.NotNil(t, result)
	require.NotNil(t, result.Attempt)
	require.NotNil(t, result.Participation)
	require.NotNil(t, result.Connection)
	require.NotNil(t, result.Evidence)
	require.NotNil(t, result.Flag)
	require.NotNil(t, result.Suspension)
	require.Equal(t, due.ExamID, result.ExamID)
	require.Equal(t, due.SittingID, result.SittingID)
	require.Equal(t, due.ClassID, result.ClassID)
	require.Equal(t, due.CandidateUserID, result.CandidateUserID)
	require.NoError(t, result.Attempt.Validate())
	require.Equal(t, due.AttemptID, result.Attempt.ID)
	require.Equal(t, due.ExamID, result.Attempt.ExamID)
	require.Equal(t, due.SittingID, result.Attempt.SittingID)
	require.Equal(t, due.CandidateUserID, result.Attempt.CandidateUserID)
	require.Equal(t, due.ParticipationID, result.Participation.ID)
	require.Equal(t, due.AttemptID, result.Participation.AttemptID)
	require.Equal(t, due.Generation, result.Participation.Generation)
	require.True(t, result.Connection.ID.IsValid())
	require.False(t, result.Connection.OpenedAt.IsZero())
	require.True(t, result.Connection.CloseReason.IsValid())
	require.NoError(t, result.Evidence.Validate())
	require.NoError(t, result.Flag.Validate())
	require.Equal(t, due.AttemptID, result.Evidence.AttemptID)
	require.Equal(t, due.ParticipationID, result.Evidence.ParticipationID)
	require.Equal(t, due.Generation, result.Evidence.Generation)
	require.Equal(t, result.Flag.ID, result.Evidence.FlagID)
	require.Equal(t, due.AttemptID, result.Flag.AttemptID)
	require.Equal(t, due.Generation, result.Flag.Generation)
	require.True(t, result.Suspension.ID.IsValid())
	require.Equal(t, due.AttemptID, result.Suspension.AttemptID)
	require.Equal(t, due.ParticipationID, result.Suspension.ParticipationID)
	require.Equal(t, due.Generation, result.Suspension.Generation)
	require.Equal(t, result.Flag.ID, result.Suspension.FlagID)
	require.False(t, result.Suspension.StartedAt.IsZero())
	require.False(t, result.DatabaseTime.IsZero())
}

// testSittingCandidateStatusFilters runs against a sitting whose one
// candidate is connected.
func testSittingCandidateStatusFilters(t *testing.T, ctx context.Context, ss store.Store, fixture examAttemptFixture) {
	t.Helper()
	var counts *store.SittingCandidateStatusCounts
	list := func(filter store.SittingCandidateStatusFilter) *store.SittingCandidateStatusPage {
		t.Helper()
		page, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{
			ExamID: fixture.examID, SittingID: fixture.sitting.ID, ExcludeCandidateUserID: fixture.manager.ID,
			Filter: filter, IncludeCounts: true, Limit: 50,
		})
		require.NoError(t, err)
		require.True(t, page.ConsistentWith(fixture.examID, fixture.sitting.ID))
		require.NotNil(t, page.Counts)
		if counts == nil {
			counts = page.Counts
		}
		require.Equal(t, *counts, *page.Counts, "counts describe the whole board, whatever the filter")
		return page
	}

	all := list(store.SittingCandidateStatusFilter{})
	require.Len(t, all.Items, 1)
	require.Equal(t, int64(1), counts.Total)
	require.Equal(t, map[store.SittingCandidatePresenceState]int64{store.SittingCandidateConnected: 1}, counts.ByPresenceState)
	require.Zero(t, counts.WithFailedChecks)
	attention := int64(0)
	if all.Items[0].IntegrityAttentionCount > 0 {
		attention = 1
	}
	require.Equal(t, attention, counts.WithAttention)
	require.Equal(t, attention, counts.NeedsAttention, "an unsuspended candidate passing every check needs attention only for integrity")
	require.Len(t, list(store.SittingCandidateStatusFilter{Attention: true}).Items, int(attention))

	require.Len(t, list(store.SittingCandidateStatusFilter{
		PresenceStates: []store.SittingCandidatePresenceState{store.SittingCandidateReady, store.SittingCandidateConnected},
	}).Items, 1)
	require.Empty(t, list(store.SittingCandidateStatusFilter{
		PresenceStates: []store.SittingCandidatePresenceState{store.SittingCandidateSuspended},
	}).Items)
	require.Empty(t, list(store.SittingCandidateStatusFilter{FailingChecks: true}).Items)
	require.Len(t, list(store.SittingCandidateStatusFilter{Query: strings.ToUpper(fixture.candidate.DisplayName)}).Items, 1,
		"the name search ignores case")
	require.Empty(t, list(store.SittingCandidateStatusFilter{Query: fixture.candidate.Username}).Items, "hidden usernames do not match")
	require.Empty(t, list(store.SittingCandidateStatusFilter{Query: "%"}).Items, "the name search is literal")

	across := func(visibility store.ExamListVisibility) *store.ExamSittingAcrossItem {
		t.Helper()
		page, err := ss.ExamSitting().ListAcrossExams(ctx, store.ExamSittingAcrossListOptions{
			Visibility: visibility, ReaderUserID: fixture.manager.ID, States: []model.ExamSittingState{model.ExamSittingOpen},
			AcademicUnitID: fixture.unitID, Limit: 201,
		})
		require.NoError(t, err)
		require.False(t, page.ServerTime.IsZero())
		for i := range page.Items {
			if page.Items[i].SittingID == fixture.sitting.ID {
				return &page.Items[i]
			}
		}
		return nil
	}
	everyone := across(store.ExamListVisibility{ActorUserID: fixture.manager.ID, OverrideInstitutionWide: true})
	require.NotNil(t, everyone)
	require.Equal(t, fixture.examID, everyone.ExamID)
	require.NotEmpty(t, everyone.ExamTitle)
	require.NotEmpty(t, everyone.ClassDisplayName)
	require.NotNil(t, everyone.Counts, "an open sitting is counted")
	require.Equal(t, *counts, *everyone.Counts, "the list across exams counts a sitting exactly as its board does")
	require.Nil(t, across(store.ExamListVisibility{ActorUserID: fixture.manager.ID}), "a viewer with no scope sees no sitting")
}

func testAdmissionAfterRotation(t *testing.T, ss store.Store, rotations int) {
	t.Helper()
	ctx := t.Context()
	fixture := newExamAttemptFixture(t, ctx, ss)
	web, _, raw := saveSession(t, ctx, ss, fixture.candidate.ID.String(), 10)
	accessHash := model.HashToken(raw.access)
	for range rotations {
		next := model.NewCredentialToken()
		accessHash = model.HashToken(model.NewCredentialToken())
		rotation, err := ss.SessionCredential().RotateRefresh(ctx, &store.SessionRefreshRotation{
			TokenHash: model.HashToken(raw.refresh),
			Access:    &model.SessionCredential{TokenHash: accessHash},
			Refresh:   &model.SessionCredential{TokenHash: model.HashToken(next)},
			AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, IdleTTL: time.Hour,
		})
		require.NoError(t, err)
		require.False(t, rotation.ReplayDetected)
		raw.refresh = next
	}
	input := prepareAttemptConnection(t, ctx, ss, fixture)
	command := examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "rotated", "rotated")
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input, command)
	require.NoError(t, err)
	require.Equal(t, []model.SessionID{web.ID}, connected.RevokedSessionIDs)
	require.Equal(t, []string{accessHash}, connected.RevokedAccessTokenDigests)
	revoked, err := ss.Session().Get(ctx, web.ID)
	require.NoError(t, err)
	require.True(t, revoked.RevokedAt.Valid)
	access, _, err := ss.SessionCredential().GetSessionByTokenHash(ctx, accessHash, model.SessionCredentialAccess)
	require.NoError(t, err)
	require.True(t, access.IsExpiredAt(DatabaseNow(t, ss)))
	refresh, _, err := ss.SessionCredential().GetSessionByTokenHash(ctx, model.HashToken(raw.refresh), model.SessionCredentialRefresh)
	require.NoError(t, err)
	require.True(t, refresh.IsExpiredAt(DatabaseNow(t, ss)))
	desktop, err := ss.Session().Get(ctx, fixture.session.ID)
	require.NoError(t, err)
	require.False(t, desktop.IsExpiredAt(DatabaseNow(t, ss)))
	requireSuccessfulAudit(t, ctx, ss, input.AuditEventID)

	input.AuditEventID = saveExamAttemptAudit(t, ctx, ss, fixture).ID
	replayed, err := ss.ExamAttemptParticipation().Connect(ctx, input, command)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, connected.Attempt.ID, replayed.Attempt.ID)
	require.Empty(t, replayed.RevokedSessionIDs)
	require.Empty(t, replayed.RevokedAccessTokenDigests)
}
