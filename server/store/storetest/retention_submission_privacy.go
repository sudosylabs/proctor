// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// RetentionSubmissionPrivacyProbe observes physical redaction and advances only
// fixture lifecycle dates. Production eligibility keeps its database clock.
type RetentionSubmissionPrivacyProbe struct {
	AgeCompletion      func(*testing.T, context.Context, model.ExamSittingID)
	ExpireGrace        func(*testing.T, context.Context, model.SubmissionID)
	Inspect            func(*testing.T, context.Context, model.SubmissionID, bool)
	InspectDelivery    func(*testing.T, context.Context, model.SubmissionID, bool)
	InspectOperational func(*testing.T, context.Context, model.SubmissionID)
	InspectBrowser     func(*testing.T, context.Context, model.SubmissionID)
}

// TestRetentionSubmissionPrivacy verifies that integrity can expire separately
// from work without replaying private review text or recreating attention.
func TestRetentionSubmissionPrivacy(t *testing.T, ss store.Store, probe RetentionSubmissionPrivacyProbe) {
	testRetentionSubmissionPrivacy(t, ss, probe, false, false)
}

func TestRetentionNativeOperationalIndependence(t *testing.T, ss store.Store, probe RetentionSubmissionPrivacyProbe) {
	testRetentionSubmissionPrivacy(t, ss, probe, true, false)
}

func TestRetentionBrowserEvidenceIndependence(t *testing.T, ss store.Store, probe RetentionSubmissionPrivacyProbe) {
	testRetentionSubmissionPrivacy(t, ss, probe, false, true)
}

func testRetentionSubmissionPrivacy(t *testing.T, ss store.Store, probe RetentionSubmissionPrivacyProbe, operationalFirst, browserFirst bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var f examAttemptFixture
	var connected *store.ExamAttemptConnectResult
	var access store.CandidateAttemptProof
	if browserFirst {
		policy, err := model.NewBrowserPolicy(true, strings.Repeat("r", 64), []model.BrowserPolicyRule{{RuleID: strings.Repeat("r", 64), Origin: "https://example.edu", PathPrefix: "/", HostMatch: model.BrowserPolicyHostExact, AllowRedirects: false, BlockedNavigationOutcome: model.BrowserPolicyBlockedNavigationIntegrityEvidence}})
		require.NoError(t, err)
		f = newExamAttemptFixtureWithBrowserPolicy(t, ctx, ss, &policy)
		admitted, focus := connectFocusLossFixture(t, ctx, ss, f, "browser-retirement")
		connected = admitted
		access = store.CandidateAttemptProof{AttemptID: connected.Attempt.ID, CandidateUserID: f.candidate.ID, SessionID: f.session.ID, DesktopRegistrationID: f.session.DesktopRegistrationID, DPoPKeyThumbprint: f.session.DPoPKeyThumbprint, ConnectionID: connected.Connection.ID, ContinuityCredentialHash: focus.ContinuityCredentialHash}
	} else {
		f, connected, access = newBrowserActivityFixture(t, ctx, ss, "retirement-privacy")
	}
	first, current := browserSourceID(900), browserSourceID(901)
	_, err := startBrowserSourceFixture(t, ctx, ss, &store.BrowserActivitySourceStart{
		Access: access, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, SourceSessionID: first})
	require.NoError(t, err)
	_, err = appendBrowserActivityFixture(t, ctx, ss, &store.BrowserActivityAppend{
		Access: access, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation,
		SourceSessionID: first, Events: []model.BrowserActivityEvent{browserActivityEvent(2, model.BrowserActivityOpened, f.revisionID)}})
	require.NoError(t, err)
	_, err = startBrowserSourceFixture(t, ctx, ss, &store.BrowserActivitySourceStart{
		Access: access, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation,
		SourceSessionID: current, Transition: model.BrowserStartTransition{Kind: "runtime_reset", PredecessorSourceSessionID: first, Reason: model.BrowserSourceResetSourceCorrupt}})
	require.NoError(t, err)
	appendInput := &store.BrowserActivityAppend{Access: access, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation,
		SourceSessionID: current, Events: []model.BrowserActivityEvent{browserActivityEvent(1, model.BrowserActivityOpened, f.revisionID), browserActivityEvent(2, model.BrowserActivityClosed, f.revisionID)}}
	if browserFirst {
		rule, reason, prior := strings.Repeat("r", 64), model.BrowserBlockRedirectNotAllowed, int64(1)
		nav := browserActivityEvent(1, model.BrowserActivityTopNavigation, f.revisionID)
		nav.MatchedRuleID = &rule
		nav.Location = &model.BrowserLocation{Scheme: "https", Host: "example.edu", Path: "/"}
		blocked := browserActivityEvent(2, model.BrowserActivityBlockedNavigation, f.revisionID)
		blocked.MatchedRuleID = &rule
		blocked.BlockReason = &reason
		blocked.RedirectFromSequence = &prior
		blocked.Location = &model.BrowserLocation{Scheme: "https", Host: "outside.example", Path: "/"}
		_, appendErr := appendBrowserActivityFixture(t, ctx, ss, &store.BrowserActivityAppend{Access: access, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, SourceSessionID: current, Events: []model.BrowserActivityEvent{nav}})
		require.NoError(t, appendErr)
		sourceStatus, appendErr := ss.BrowserDelivery().BrowserSourceStatus(ctx, store.BrowserDeliveryAccess{Access: access, SourceSessionID: current})
		require.NoError(t, appendErr)
		blocked = maximumBrowserEvidenceEvent(t, blocked, current, connected.Participation.ID, connected.Participation.Generation, sourceStatus.PolicyDigest)
		appendInput.Events = []model.BrowserActivityEvent{blocked}
	}
	firstAck, err := appendBrowserActivityFixture(t, ctx, ss, appendInput)
	require.NoError(t, err)
	if browserFirst {
		replay, appendErr := appendBrowserActivityFixture(t, ctx, ss, appendInput)
		require.NoError(t, appendErr)
		require.Len(t, firstAck.Receipts, 1, "maximum Browser event retry changed receipt")
		require.Len(t, replay.Receipts, 1, "maximum Browser event retry changed receipt")
		require.Equal(t, firstAck.Receipts[0], replay.Receipts[0], "maximum Browser event retry changed receipt")
	}
	nativeInput := appendRetirementNativeCondition(t, ctx, ss, f, connected, access)
	seal := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), Access: store.ExamSubmissionSealAccess{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                connected.Attempt.ID,
			ParticipationID:          connected.Participation.ID,
			Generation:               connected.Participation.Generation,
			ConnectionID:             connected.Connection.ID,
			CandidateUserID:          f.candidate.ID,
			SessionID:                f.session.ID,
			ContinuityCredentialHash: access.ContinuityCredentialHash,
		},
		ExpectedCurrentRevisionID: f.revisionID,
		ExpectedWorkspaceCursor:   connected.Workspace.Cursor,
		FinalFocusLossSequence:    2,
	},
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: DatabaseNow(t, ss)}
	usageStore := ss.AttemptEnvironment()
	firstUse := DatabaseNow(t, ss).Add(-2 * time.Second)
	lastUse := firstUse.Add(time.Second)
	previewUse := func(port int, bytesIn, bytesOut int64, at time.Time) *store.PreviewUsage {
		return &store.PreviewUsage{AttemptID: connected.Attempt.ID, Port: port, Opened: true,
			BytesIn: bytesIn, BytesOut: bytesOut, From: at, To: at}
	}
	require.NoError(t, usageStore.AddPreviewUsage(ctx, previewUse(5173, 8, 20, lastUse)))
	require.NoError(t, usageStore.AddPreviewUsage(ctx, previewUse(5173, 1, 3, firstUse)))
	require.NoError(t, usageStore.AddPreviewUsage(ctx, previewUse(3000, 0, 0, lastUse)))
	_, err = usageStore.ListPreviewUsage(ctx, seal.SubmissionID)
	require.True(t, store.IsNotFound(err), "usage is unavailable before the seal: %v", err)
	attachSubmissionReceipt(t, ctx, ss, f.candidate, seal)
	sealed, err := ss.ExamSubmission().Seal(ctx, seal, examCommand(f.candidate.ID, store.ExamSubmissionSealOperation, "privacy-seal", "privacy-seal"))
	require.NoError(t, err)
	subID := sealed.Receipt.SubmissionID
	usage, err := usageStore.ListPreviewUsage(ctx, subID)
	require.NoError(t, err)
	require.Equal(t, []model.PreviewUsage{
		{Port: 3000, Connections: 1, FirstUsedAt: lastUse, LastUsedAt: lastUse},
		{Port: 5173, Connections: 2, BytesIn: 9, BytesOut: 23, FirstUsedAt: firstUse, LastUsedAt: lastUse},
	}, usage)
	afterSeal := sealed.Receipt.SubmittedAt.Add(time.Millisecond)
	err = usageStore.AddPreviewUsage(ctx, previewUse(5173, 1, 1, afterSeal))
	require.True(t, store.IsConflict(err), "usage that began after the seal is refused: %v", err)
	err = usageStore.AddPreviewUsage(ctx, previewUse(8080, 1, 1, afterSeal))
	require.True(t, store.IsConflict(err), "a new port cannot appear after the seal: %v", err)
	before, err := ss.ExamSubmission().Get(ctx, subID)
	require.NoError(t, err)
	require.Equal(t, model.SubmissionIntegrityGapped, before.IntegrityState)
	require.NotEqual(t, int64(0), before.UnresolvedIntegrityCount)
	require.Equal(t, int64(2), before.BrowserActivity.SourceCount)
	historical := access
	historical.ConnectionID = ""
	historical.ContinuityCredentialHash = ""
	for _, source := range []model.BrowserSourceSessionID{first, current} {
		owner := store.BrowserDeliveryAccess{Access: historical, ParticipationID: connected.Participation.ID, SourceSessionID: source}
		revision := int64(0)
		if source == first {
			_, err = ss.BrowserDelivery().DeclareBrowserDeliveryGaps(ctx, &store.BrowserDeliveryGapDeclaration{Access: owner, Declaration: model.DeclareDeliveryGaps{DeclarationID: "privacy-loss", AllocatedThroughSequence: 2, Ranges: []model.SequenceRange{{First: 1, Last: 1}}, Reason: "spool_lost"}, AuditEventID: browserDeliveryAuditFixture(t, ctx, ss, owner), AuditAt: DatabaseNow(t, ss)}, examCommand(f.candidate.ID, store.BrowserDeliveryGapsOperation, "privacy-loss", "privacy-loss"))
			require.NoError(t, err)
			revision = 1
		}
		key := "privacy-final-" + string(source)
		_, err = ss.BrowserDelivery().SealBrowserDelivery(ctx, &store.BrowserDeliveryFinalDeclaration{Access: owner, Declaration: model.FinalDeliveryDeclaration{DeclarationID: key, ExpectedDeclarationRevision: revision, FinalSequence: 2}, AuditEventID: browserDeliveryAuditFixture(t, ctx, ss, owner), AuditAt: DatabaseNow(t, ss)}, examCommand(f.candidate.ID, store.BrowserDeliveryFinalOperation, key, key))
		require.NoError(t, err)
	}
	draft := &store.ExamIntegrityReviewDraftMutation{SubmissionID: subID, ReviewID: model.NewSubmissionReviewID(),
		Authority: examAuthority(t, ctx, ss, f.examID, f.manager.ID, model.ActionSubmissionReview), ManagerNotes: "private-retirement-review-note", ChangedAt: DatabaseNow(t, ss),
		AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, f, subID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}
	draftKey := examCommand(f.manager.ID, store.ExamIntegrityReviewDraftOperation, "privacy-draft", "privacy-draft")
	settleReviewUploads(t, ctx, ss, f, connected.Attempt.ID)
	drafted, err := ss.ExamIntegrityReview().UpdateDraft(ctx, draft, draftKey)
	require.NoError(t, err)
	var browserFlag model.IntegrityFlagID
	var browserDigest string
	if browserFirst {
		flags, examErr := ss.ExamIntegrityReview().ListFlags(ctx, store.ExamIntegrityFlagListOptions{Scope: store.EvidenceScope{SubmissionID: subID}, Limit: 100})
		require.NoError(t, examErr)
		require.Len(t, flags.Items, 1, "fixture lacks independent Browser evidence")
		require.Equal(t, 1, flags.Items[0].EvidenceCount, "fixture lacks independent Browser evidence")
		browserFlag = flags.Items[0].Flag.ID
		initialEvidence, examErr := ss.ExamIntegrityReview().ListEvidence(ctx, store.ExamIntegrityEvidenceListOptions{Scope: store.EvidenceScope{SubmissionID: subID}, FlagID: browserFlag, Limit: 100})
		require.NoError(t, examErr)
		require.Len(t, initialEvidence.Items, 1, "missing evidence fixture")
		require.NotNil(t, initialEvidence.Items[0].Browser, "missing evidence fixture")
		browserDigest = initialEvidence.Items[0].Browser.PolicyDigest
		evidenceRaw, examErr := json.Marshal(initialEvidence.Items[0].Browser)
		require.NoError(t, examErr)
		require.Greater(t, len(evidenceRaw), model.BrowserActivityAppendMaximumBytes, "maximum evidence fixture did not exceed request bound")
		decided, examErr := ss.ExamIntegrityReview().SaveDecision(ctx, &store.ExamIntegrityReviewDecisionMutation{SubmissionID: subID, ReviewID: drafted.Review.ID, DecisionID: model.NewIntegrityReviewDecisionID(), FlagID: browserFlag, Authority: examAuthority(t, ctx, ss, f.examID, f.manager.ID, model.ActionSubmissionReview), ExpectedReviewRevision: drafted.Review.Revision, Outcome: model.IntegrityReviewInconclusive, PrivateRationale: "Retain the minimized Review copy independently", ChangedAt: DatabaseNow(t, ss), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, f, subID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)}, examCommand(f.manager.ID, store.ExamIntegrityReviewDecisionOperation, "retirement-browser-decision", "retirement-browser-decision"))
		require.NoError(t, examErr)
		drafted.Review = decided.Review
	}
	_, err = ss.ExamIntegrityReview().Finalize(ctx, &store.ExamIntegrityReviewFinalize{SubmissionID: subID,
		ReviewID: drafted.Review.ID, Authority: examAuthority(t, ctx, ss, f.examID, f.manager.ID, model.ActionSubmissionReview), ExpectedRevision: drafted.Review.Revision,
		ChangedAt: DatabaseNow(t, ss), AuditEventID: saveIntegrityReviewAudit(t, ctx, ss, f, subID, model.ActionSubmissionReview).ID, AuditAt: DatabaseNow(t, ss)},
		examCommand(f.manager.ID, store.ExamIntegrityReviewFinalizeOperation, "privacy-finalize", "privacy-finalize"))
	require.NoError(t, err)
	probe.Inspect(t, ctx, subID, false)
	closeRecordsSitting(t, ctx, ss, &f)
	role, err := SaveRole(ctx, ss, &model.Role{Name: model.SystemAdministratorRoleName, DisplayName: "System Administrator", Permissions: model.AllActions(), BuiltIn: true})
	require.NoError(t, err)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: f.manager.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution, ScopeID: f.institutionID.String(), StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
	require.NoError(t, err)
	currentUnitMember(t, ctx, ss, f.manager.ID, f.unitID)
	principal := saveRecordsPrincipal(t, ctx, ss, f.manager.ID, true)
	scope := model.RetentionHoldScope{ExamID: f.examID, SittingID: f.sitting.ID}
	completion, err := ss.ExamRecords().GetCompletion(ctx, f.examID, f.sitting.ID)
	require.NoError(t, err)
	_, err = ss.ExamRecords().CompleteRecords(ctx, &store.ExamRecordsCompletion{
		ExamRecordsMutation: recordsMutation(t, ctx, ss, f.unitID, scope, principal, model.ActionExamRecordsComplete), ExpectedRevision: completion.Completion.Revision, AcknowledgedEvidenceRevision: completion.Completion.EvidenceRevision},
		examCommand(f.manager.ID, store.ExamRecordsCompleteOperation, "privacy-complete", "privacy-complete"))
	require.NoError(t, err)
	probe.AgeCompletion(t, ctx, f.sitting.ID)
	policy, err := ss.RetentionPolicy().Get(ctx)
	require.NoError(t, err)
	replace := &store.RetentionPolicyReplacement{RetentionMutation: store.RetentionMutation{Principal: principal, RecentAuthenticationTTL: time.Hour}, ExpectedRevision: policy.Revision,
		Settings: model.RetentionPolicySettings{IntegrityRetentionDays: 1, ExportRetentionDays: 1, DeletionGraceDays: 1}}
	if browserFirst {
		replace.Settings.IntegrityRetentionDays = 0
		replace.Settings.BrowserActivityRetentionDays = 1
	}
	if operationalFirst {
		replace.Settings.IntegrityRetentionDays = 0
		replace.Settings.SecurityOperationalRetentionDays = 1
	}
	prepareRetentionPolicyAttempt(t, ctx, ss, f.institutionID, replace)
	changed, err := ss.RetentionPolicy().Replace(ctx, replace, retentionPolicyCommand(f.manager.ID, "privacy-policy"))
	require.NoError(t, err)
	mutation := func(action model.Action) store.RetentionMutation {
		audit, auditErr := ss.Audit().Save(ctx, &model.AuditEvent{ActorID: principal.UserID, SessionID: principal.SessionID, Action: string(action),
			Resource: model.Resource{Type: model.ResourceInstitution, ID: f.institutionID.String()}, ScopeType: model.RoleScopeInstitution,
			ScopeID: f.institutionID.String(), Status: model.AuditStatusAttempt, NodeID: "retirement-privacy"})
		require.NoError(t, auditErr)
		return store.RetentionMutation{Principal: principal, AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss), RecentAuthenticationTTL: 10 * time.Minute}
	}
	preview, err := ss.Retention().CreatePreview(ctx, &store.RetentionPreviewCreation{RetentionMutation: mutation(model.ActionRetentionPolicyView),
		PreviewID: model.NewRetentionPreviewID(), ExpectedPolicyRevision: changed.Policy.Revision},
		examCommand(f.manager.ID, store.RetentionPreviewOperation, "privacy-preview", "privacy-preview"))
	require.NoError(t, err)
	expectedIntegrity, expectedOperational, expectedBrowser := int64(1), int64(0), int64(0)
	if browserFirst {
		expectedIntegrity, expectedBrowser = 0, 1
	}
	if operationalFirst {
		expectedIntegrity, expectedOperational = 0, 1
	}
	require.Equal(t, int64(0), preview.Work.Eligible)
	require.Equal(t, expectedIntegrity, preview.Integrity.Eligible)
	require.Equal(t, expectedOperational, preview.SecurityOperational.Eligible)
	require.Equal(t, expectedBrowser, preview.BrowserActivity.Eligible)
	control, err := ss.Retention().GetControl(ctx)
	require.NoError(t, err)
	_, err = ss.Retention().ChangeControl(ctx, &store.RetentionControlChange{RetentionMutation: mutation(model.ActionRetentionCleanupManage),
		ExpectedRevision: control.Revision, ExpectedPolicyRevision: changed.Policy.Revision, PreviewID: preview.ID, State: model.RetentionControlEnabled},
		examCommand(f.manager.ID, store.RetentionControlOperation, "privacy-enable", "privacy-enable"))
	require.NoError(t, err)
	reconcile := func(want store.RetentionReconciliationResult) {
		audit, auditErr := ss.Audit().Save(ctx, &model.AuditEvent{Action: string(model.ActionRetentionCleanupManage),
			Resource: model.Resource{Type: model.ResourceSubmission, ID: subID.String()}, ScopeType: model.RoleScopeInstitution,
			ScopeID: f.institutionID.String(), Status: model.AuditStatusAttempt, NodeID: "retirement-privacy"})
		require.NoError(t, auditErr)
		got, auditErr := ss.Retention().ReconcileSubmission(ctx, &store.RetentionReconciliation{SubmissionID: subID, AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss)})
		require.NoError(t, auditErr)
		require.NotNil(t, got, "retirement result")
		require.Equal(t, want, *got, "retirement result")
	}
	reconcile(store.RetentionReconciliationResult{Scheduled: 1})
	probe.ExpireGrace(t, ctx, subID)
	reconcile(store.RetentionReconciliationResult{Retired: 1})
	if operationalFirst || browserFirst {
		if operationalFirst {
			probe.InspectOperational(t, ctx, subID)
		}
		if browserFirst {
			probe.InspectBrowser(t, ctx, subID)
			evidence, examErr := ss.ExamIntegrityReview().ListEvidence(ctx, store.ExamIntegrityEvidenceListOptions{Scope: store.EvidenceScope{SubmissionID: subID}, FlagID: browserFlag, Limit: 100})
			require.NoError(t, examErr)
			require.Len(t, evidence.Items, 1, "Browser retirement erased the Review copy")
			require.NotNil(t, evidence.Items[0].Browser, "Browser retirement erased the Review copy")
			require.NoError(t, evidence.Items[0].Validate(), "Browser retirement erased the Review copy")
			require.Equal(t, browserDigest, evidence.Items[0].Browser.PolicyDigest, "Browser retirement erased the Review copy")
		}
		page, examErr := ss.ExamIntegrityReview().ListNativeConditions(ctx, store.NativeConditionListOptions{Scope: store.EvidenceScope{SubmissionID: subID}, Limit: 100})
		require.NoError(t, examErr)
		require.Len(t, page.Items, 2, "operational retirement erased independent native review evidence")
		require.NoError(t, page.Items[0].Validate(), "operational retirement erased independent native review evidence")
		snapshot, examErr := ss.ExamIntegrityReview().Get(ctx, subID)
		require.NoError(t, examErr)
		require.NotNil(t, snapshot.Review, "operational retirement invalidated retained integrity inventory")
		require.Equal(t, model.SubmissionReviewFinalized, snapshot.Review.State, "operational retirement invalidated retained integrity inventory")
		require.Equal(t, int64(2), snapshot.NativeConditions.Records, "operational retirement invalidated retained integrity inventory")
		return
	}
	probe.Inspect(t, ctx, subID, true)
	_, err = usageStore.ListPreviewUsage(ctx, subID)
	require.True(t, store.IsNotFound(err), "retired usage is no longer visible: %v", err)
	nativePage, err := ss.ExamIntegrityReview().ListNativeConditions(ctx, store.NativeConditionListOptions{Scope: store.EvidenceScope{SubmissionID: subID}, Limit: 100})
	require.NoError(t, err)
	require.Empty(t, nativePage.Items, "retired native conditions remained readable")
	nativeInput.Access.Access.ConnectionID = ""
	nativeInput.Access.Access.ContinuityCredentialHash = ""
	nativeInput.Batch.BatchSequence = 2
	later := *nativeInput.Batch.Records[0].RuleStatus
	later.ObservedAt = later.ObservedAt.Add(time.Second)
	nativeInput.Batch.Records = []model.NativeRecord{{RuleStatus: &later}}
	nativeInput.AuditEventID = saveExamAttemptAudit(t, ctx, ss, f).ID
	nativeInput.AuditAt = DatabaseNow(t, ss)
	_, err = ss.NativeDelivery().AppendNativeDelivery(ctx, nativeInput, examCommand(f.candidate.ID, store.NativeDeliveryAppendOperation, "retired-native-new", "retired-native-new"))
	require.ErrorIs(t, err, model.ErrDeliveryExpired)

	after, err := ss.ExamSubmission().Get(ctx, subID)
	require.NoError(t, err)
	require.Equal(t, model.SubmissionIntegrityRetired, after.IntegrityState)
	require.True(t, after.IntegrityRetiredAt.Valid)
	require.NoError(t, after.BrowserActivity.Validate())
	require.Equal(t, int64(2), after.BrowserActivity.SourceCount)
	require.Equal(t, int64(0), after.FinalFocusLossSequence)
	require.Equal(t, int64(0), after.UnresolvedIntegrityCount)
	require.Equal(t, before.ManifestDigest, after.ManifestDigest)
	require.Equal(t, before.WorkspaceCursor, after.WorkspaceCursor)
	require.Equal(t, before.ManifestEntryCount, after.ManifestEntryCount)
	require.Equal(t, before.ManifestTotalFileBytes, after.ManifestTotalFileBytes)
	manifest, err := ss.ExamSubmission().ListManifest(ctx, store.ExamSubmissionManifestListOptions{SubmissionID: subID, Limit: model.ExamSubmissionManifestReadMaximum})
	require.NoError(t, err)
	require.Len(t, manifest.Items, before.ManifestEntryCount, "integrity retirement removed work entries")
	_, err = ss.ExamIntegrityReview().Get(ctx, subID)
	require.True(t, store.IsNotFound(err), "retired Review remained readable")
	for _, freshAudit := range []bool{false, true} {
		replay := *draft
		if freshAudit {
			replay.AuditEventID = saveIntegrityReviewAudit(t, ctx, ss, f, subID, model.ActionSubmissionReview).ID
			replay.AuditAt = DatabaseNow(t, ss)
		}
		result, replayErr := ss.ExamIntegrityReview().UpdateDraft(ctx, &replay, draftKey)
		require.Error(t, replayErr, "retired private Review replayed")
		require.Nil(t, result, "retired private Review replayed")
	}
	_, err = appendBrowserActivityFixture(t, ctx, ss, appendInput)
	require.Error(t, err, "old Browser Activity source regained authority")
	statuses, err := ss.ExamAttemptView().ListSittingCandidateStatuses(ctx, store.SittingCandidateStatusListOptions{ExamID: f.examID, SittingID: f.sitting.ID, ExcludeCandidateUserID: f.manager.ID, Limit: 100})
	require.NoError(t, err)
	for _, item := range statuses.Items {
		if item.Candidate.UserID == f.candidate.ID {
			require.Equal(t, int64(0), item.IntegrityAttentionCount, "removing finalized Review resurrected retired integrity attention")
		}
	}
	// Independent history remains recoverable after integrity retirement. Then
	// explicitly approve its own period; retirement must preserve lifetime quotas.
	historicalAccess := access
	historicalAccess.ConnectionID = ""
	historicalAccess.ContinuityCredentialHash = ""
	browserAccess := store.BrowserDeliveryAccess{Access: historicalAccess, SourceSessionID: current, ParticipationID: connected.Participation.ID}
	_, err = ss.BrowserDelivery().BrowserSourceStatus(ctx, browserAccess)
	require.NoError(t, err)
	probe.InspectDelivery(t, ctx, subID, false)
	policy, err = ss.RetentionPolicy().Get(ctx)
	require.NoError(t, err)
	replace.ExpectedRevision = policy.Revision
	replace.Settings.BrowserActivityRetentionDays = 1
	replace.Settings.SecurityOperationalRetentionDays = 1
	prepareRetentionPolicyAttempt(t, ctx, ss, f.institutionID, replace)
	changed, err = ss.RetentionPolicy().Replace(ctx, replace, retentionPolicyCommand(f.manager.ID, "privacy-delivery-policy"))
	require.NoError(t, err)
	preview, err = ss.Retention().CreatePreview(ctx, &store.RetentionPreviewCreation{RetentionMutation: mutation(model.ActionRetentionPolicyView), PreviewID: model.NewRetentionPreviewID(), ExpectedPolicyRevision: changed.Policy.Revision}, examCommand(f.manager.ID, store.RetentionPreviewOperation, "privacy-delivery-preview", "privacy-delivery-preview"))
	require.NoError(t, err)
	require.Equal(t, int64(1), preview.BrowserActivity.Eligible)
	require.Equal(t, int64(1), preview.SecurityOperational.Eligible)
	require.Equal(t, int64(0), preview.Work.Eligible)
	control, err = ss.Retention().GetControl(ctx)
	require.NoError(t, err)
	_, err = ss.Retention().ChangeControl(ctx, &store.RetentionControlChange{RetentionMutation: mutation(model.ActionRetentionCleanupManage), ExpectedRevision: control.Revision, ExpectedPolicyRevision: changed.Policy.Revision, PreviewID: preview.ID, State: model.RetentionControlEnabled}, examCommand(f.manager.ID, store.RetentionControlOperation, "privacy-delivery-enable", "privacy-delivery-enable"))
	require.NoError(t, err)
	reconcile(store.RetentionReconciliationResult{Scheduled: 2})
	probe.ExpireGrace(t, ctx, subID)
	reconcile(store.RetentionReconciliationResult{Retired: 2})
	probe.InspectDelivery(t, ctx, subID, true)
	_, err = ss.BrowserDelivery().BrowserSourceStatus(ctx, browserAccess)
	require.ErrorIs(t, err, model.ErrDeliveryExpired)
	nativeAccess := store.NativeDeliveryAccess{Access: historicalAccess, StreamID: connected.Security.DeliveryStreamID, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation}
	_, err = ss.NativeDelivery().NativeDeliveryStatus(ctx, nativeAccess)
	require.ErrorIs(t, err, model.ErrDeliveryExpired)
	after, err = ss.ExamSubmission().Get(ctx, subID)
	require.NoError(t, err)
	require.Equal(t, before.ManifestDigest, after.ManifestDigest)
	require.Equal(t, int64(2), after.BrowserActivity.SourceCount)
	require.Equal(t, int64(0), after.BrowserActivity.PendingSourceCount)
	require.Equal(t, "incomplete", after.BrowserActivity.State)
	reconcile(store.RetentionReconciliationResult{})

}

func appendRetirementNativeCondition(t *testing.T, ctx context.Context, ss store.Store, f examAttemptFixture, connected *store.ExamAttemptConnectResult, access store.CandidateAttemptProof) *store.NativeDeliveryAppend {
	t.Helper()
	renewal := &store.ExamAttemptParticipationRenewal{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                access.AttemptID,
			ParticipationID:          connected.Participation.ID,
			ConnectionID:             access.ConnectionID,
			CandidateUserID:          access.CandidateUserID,
			SessionID:                access.SessionID,
			DesktopRegistrationID:    access.DesktopRegistrationID,
			DPoPKeyThumbprint:        access.DPoPKeyThumbprint,
			ContinuityCredentialHash: access.ContinuityCredentialHash,
			Generation:               connected.Participation.Generation,
		},
		DesktopCompatibilityPolicyRevision: 1,
	}
	prepareParticipationSecurityControl(t, ctx, ss, renewal)
	at := DatabaseNow(t, ss).Truncate(time.Millisecond)
	// Desktop agrees the window rule is met: no rule changes, so the attempt's
	// native evidence is the two readiness rule statuses kept at Start.
	status := model.NativeRuleStatusReport{Kind: "rule_status", RuleID: "baseline.window", Status: model.NativeRuleMet, ObservedAt: at}
	b := model.NativeSecurityBatch{StreamID: connected.Security.DeliveryStreamID, BatchSequence: 1, ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation, SecuritySessionID: connected.Security.SecuritySessionID, PolicyDigest: connected.Security.Policy.Digest, ApplicationReleaseID: connected.Security.Policy.ApplicationReleaseID, MatrixID: connected.Security.Policy.MatrixID, Records: []model.NativeRecord{{RuleStatus: &status}}}
	input := &store.NativeDeliveryAppend{Access: store.NativeDeliveryAccess{Access: access, StreamID: b.StreamID, ParticipationID: b.ParticipationID, Generation: b.Generation}, Batch: b, DesktopBuild: renewal.DesktopBuild, AuditEventID: saveExamAttemptAudit(t, ctx, ss, f).ID, AuditAt: DatabaseNow(t, ss)}
	_, err := ss.NativeDelivery().AppendNativeDelivery(ctx, input, examCommand(f.candidate.ID, store.NativeDeliveryAppendOperation, "retirement-native", "retirement-native"))
	require.NoError(t, err)
	return input
}
