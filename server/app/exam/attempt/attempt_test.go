// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/delivery"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/effects"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/internal/nativetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestManagerAttemptOperationsAuthorizeBeforeReadingAttempts(t *testing.T) {
	t.Parallel()
	// Each operation records only its authorization decision before refusing.
	viewDenied := []string{"grants", "decision:" + string(model.ActionExamSittingViewOverride) + ":fail"}
	manageDenied := []string{"grants", "decision:" + string(model.ActionExamSittingManageOverride) + ":fail"}
	browserDenied := []string{"decision:" + string(model.ActionExamAttemptBrowserActivityView) + ":fail"}
	// A caller outside the Exam is refused with the same code whether or
	// not the Attempt exists. The Sitting area refuses browser activity
	// before any decision is asked, so it records only the denial.
	operations := map[string]struct {
		authorization []string
		code          string
		run           func(*fixture, model.ExamAttemptID) error
	}{
		"get": {authorization: viewDenied, code: "resource.not_found", run: func(f *fixture, attemptID model.ExamAttemptID) error {
			_, err := f.service.GetExamAttempt(context.Background(), f.inv, f.sitting.ExamID, f.sitting.ID, attemptID)
			return err
		}},
		"reallow": {authorization: manageDenied, code: "resource.not_found", run: func(f *fixture, attemptID model.ExamAttemptID) error {
			_, err := f.participation.ReallowExamAttempt(context.Background(), f.inv, participation.ReallowCommand{
				ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: attemptID, SuspensionID: model.NewAttemptSuspensionID(),
				ExpectedAttemptRevision: 2, PrivateReason: "probe", IdempotencyKey: "probe-key"})
			return err
		}},
		"end": {authorization: manageDenied, code: "resource.not_found", run: func(f *fixture, attemptID model.ExamAttemptID) error {
			_, err := f.submission.EndExamAttemptByManager(context.Background(), f.inv, submission.ManagerEndCommand{
				ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: attemptID,
				ExpectedAttemptRevision: 2, PrivateReason: "probe", IdempotencyKey: "probe-key"})
			return err
		}},
		"suspend": {authorization: manageDenied, code: "resource.not_found", run: func(f *fixture, attemptID model.ExamAttemptID) error {
			_, err := f.participation.SuspendExamAttempt(context.Background(), f.inv, participation.ManualSuspensionCommand{
				ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: attemptID,
				ExpectedAttemptRevision: 2, PrivateReason: "probe", IdempotencyKey: "probe-key"})
			return err
		}},
		"browser_activity": {authorization: browserDenied, code: "resource.not_found", run: func(f *fixture, attemptID model.ExamAttemptID) error {
			_, err := f.integrity.ListExamAttemptBrowserActivity(context.Background(), f.inv, integrity.BrowserActivityPageQuery{
				ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: attemptID, Limit: 10})
			return err
		}},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var codes []string
			for _, existing := range []bool{true, false} {
				f := newFixture(t)
				useOutsiderCall(f)
				f.persistence.attempt, f.persistence.managerSuspension = managerAttemptFixture(t, f, model.ExamAttemptSuspended, 2,
					model.NewAttemptSuspensionID())
				attemptID := f.attemptID
				if !existing {
					attemptID = model.NewExamAttemptID()
				}
				err := operation.run(f, attemptID)
				var fault *apperror.Error
				require.ErrorAs(t, err, &fault, "existing=%t error", existing)
				codes = append(codes, fault.Code())
				require.Equal(t, operation.authorization, f.order, "existing=%t denied caller reached Attempt state", existing)
				require.Nil(t, f.audit().values, "existing=%t denied caller reached Attempt state: order=%v audit", existing, f.order)
			}
			require.Equal(t, codes[1], codes[0])
			require.Equal(t, operation.code, codes[0])
		})
	}
}

func TestResourceSelectorPreservesCandidateAccessErrors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	invalidCall := invocation.New(model.Principal{}, model.RequestMetadata{})
	candidateAccess := participation.CandidateAccess{AttemptID: f.attemptID, ConnectionID: f.connectionID, ContinuityCredential: model.NewCredentialToken()}
	for _, open := range []func() error{
		func() error {
			_, err := f.service.OpenCandidateExamResource(context.Background(), invalidCall, OpenResourceQuery{Access: candidateAccess, ResourceID: model.NewExamResourceID()})
			return err
		},
	} {
		var fault *apperror.Error
		require.ErrorAs(t, open(), &fault)
		require.Equal(t, "authentication.token_invalid", fault.Code())
	}
}

type fixture struct {
	t       testing.TB
	settler *settlerFake

	service       *Service
	participation *participation.Service
	integrity     *integrity.Service
	delivery      *delivery.Service
	submission    *submission.Service

	inv          invocation.Invocation
	userID       model.UserID
	attemptID    model.ExamAttemptID
	connectionID model.AttemptConnectionID
	at           time.Time
	sitting      *model.ExamSitting
	revision     *model.ExamRevision
	order        []string
	persistence  *attemptStoreFake
	submissions  *submissionStoreFake
	mail         *receiptMail
	// control is the real auditor. What it records joins order as
	// "audit-begin:<action>", "audit-<status>" and
	// "decision:<action>:<status>".
	control   *accesstest.Fixture
	publisher *realtimetest.Publisher
	content   *contentFake
	// managers is the Sitting area's real Exam Manager decision for the
	// fixture's Exam. managerID manages it from its Academic Unit, unitID;
	// reviewerID may only review its Submissions. otherUnitID is a second
	// unit a Submission may be recorded at.
	managers      *sittingManagers
	managerID     model.UserID
	reviewerID    model.UserID
	unitID        model.AcademicUnitID
	otherUnitID   model.AcademicUnitID
	focusSignalID model.FocusLossSignalID
	focusFlagID   model.IntegrityFlagID
	discrepancyID model.IntegrityDiscrepancyID
	submissionID  model.SubmissionID
	receiptCode   model.SubmissionReceiptCode
	configuration model.AttemptConfiguration
	desktopBuild  model.DesktopBuildTuple
}

func newFixture(t *testing.T, configure ...func(*fixture, *delivery.Dependencies)) *fixture {
	t.Helper()
	f := &fixture{t: t, userID: model.NewUserID(), attemptID: model.NewExamAttemptID(), connectionID: model.NewAttemptConnectionID(),
		at: time.Date(2026, time.August, 17, 9, 0, 0, 0, time.UTC), settler: &settlerFake{}}
	f.sitting = &model.ExamSitting{ID: model.NewExamSittingID(), ExamID: model.NewExamID(), ExamRevisionID: model.NewExamRevisionID(),
		ClassID: model.NewClassID(), State: model.ExamSittingOpen, ScheduledStartAt: f.at.Add(-time.Hour), ScheduledEndAt: f.at.Add(time.Hour),
		CreatedAt: f.at.Add(-2 * time.Hour), UpdatedAt: f.at, Revision: 2}
	f.revision = &model.ExamRevision{ID: f.sitting.ExamRevisionID, ExamID: f.sitting.ExamID, StarterWorkspace: []model.ExamRevisionStarterWorkspaceEntry{
		{EntryID: model.NewStarterWorkspaceEntryID(), Kind: model.StarterWorkspaceEntryDirectory, Path: "cmd"},
		{EntryID: model.NewStarterWorkspaceEntryID(), Kind: model.StarterWorkspaceEntryFile, Path: "cmd/main.go", ObjectID: model.NewStarterWorkspaceObjectID(),
			ContentVersion: model.NewWorkspaceContentVersion(), MediaType: "text/x-go", SizeBytes: 4, SHA256: strings.Repeat("a", 64)},
	}}
	f.persistence = &attemptStoreFake{f: f, firstAdmission: true, connectionOpened: true}
	f.submissions = &submissionStoreFake{f: f}
	f.mail = newReceiptMail(t, f)
	f.managerID, f.reviewerID = model.NewUserID(), model.NewUserID()
	f.unitID, f.otherUnitID = model.NewAcademicUnitID(), model.NewAcademicUnitID()
	f.managers = &sittingManagers{
		exam:     func() *model.Exam { return &model.Exam{ID: f.sitting.ExamID, AcademicUnitID: f.unitID} },
		sitting:  func() *model.ExamSitting { return f.sitting },
		managers: map[model.UserID]bool{f.managerID: true, f.reviewerID: true},
		members:  map[model.UserID]bool{f.managerID: true, f.reviewerID: true},
	}
	f.control = accesstest.New(t, accesstest.Options{Now: func() time.Time { return f.at },
		Observe: func(event string) { f.order = append(f.order, event) },
		Units:   []*model.AcademicUnit{{ID: f.otherUnitID, Name: "Other unit"}},
		Grants: []accesstest.Grant{
			managerGrant(f.managerID, f.unitID),
			{UserID: f.reviewerID, Actions: []model.Action{model.ActionSubmissionReview}},
		},
		Exams: f.managers.exams(), Sittings: f.managers.sittings(), Submissions: quietSubmissions{submissions: f.submissions},
	})
	f.publisher = publisherIn(&f.order)
	f.content = &contentFake{f: f}
	f.desktopBuild = model.DesktopBuildTuple{DesktopRelease: "1.0.0", DesktopBuildID: "attempt-test",
		Platform: model.DesktopPlatformDarwin, Architecture: model.DesktopArchitectureARM64, RealtimeProtocol: 1,
		AttemptConfigurationManifestFingerprint: model.CurrentAttemptConfigurationManifestFingerprint(),
		DesktopSettingsRegistryFingerprint:      "fnv1a64:" + strings.Repeat("b", 16), DesktopTarget: "darwin-arm64", ConfigurationManifest: model.EmptyAttemptConfigurationManifest(),
		CapabilityMatrixIdentity: "attempt-test-matrix"}
	f.desktopBuild.NativeAgreement = syntheticNativeAgreement(t, f.desktopBuild)
	var configurationErr error
	f.configuration, configurationErr = (model.AttemptConfigurationCandidate{ManifestFingerprint: f.desktopBuild.AttemptConfigurationManifestFingerprint, RegistryFingerprint: f.desktopBuild.DesktopSettingsRegistryFingerprint, UserSettingsRevision: model.NewUserSettingsRevision(), DesktopBuild: f.desktopBuild.DesktopBuildID, DesktopTarget: f.desktopBuild.TargetTuple(), Presentation: model.AttemptConfigurationPresentation{ColorTheme: "dark", ZoomPercent: 100, EditorFontSizePX: 14, EditorLineHeightPX: 22, ScreenReaderMode: "auto", AnnouncementMode: "auto", CursorStyle: "line", CursorBlinking: "blink", UIFontFamily: "ibm-plex-sans", EditorFontFamily: "ibm-plex-mono"}, ApprovedCommands: []string{}, ApprovedKeybindings: []string{}}).Freeze(model.NewID())
	require.NoError(t, configurationErr)
	now := func() time.Time { return f.at }
	sittings := &sittingFake{f: f}
	managers := f.managers.service(t, f.control, now)
	desktopBuilds := &desktopBuildResolverFake{f: f}
	service, err := New(Dependencies{
		Persistence: f.persistence, Sittings: sittings, Managers: managers,
		Auditor: f.control.Auditor, Content: f.content, DesktopBuilds: desktopBuilds, Now: now,
	})
	require.NoError(t, err)
	f.service = service

	hints := newEvidenceHints(t, f.publisher)
	notifications := effects.Integrity{Publisher: f.publisher, Bindings: f.publisher, Hints: hints}
	newFlag := func() model.IntegrityFlagID {
		if f.focusFlagID.IsValid() {
			return f.focusFlagID
		}
		return model.NewIntegrityFlagID()
	}
	f.participation, err = participation.New(participation.Dependencies{
		Attempts: f.persistence, Supervision: f.persistence, AttemptViews: f.persistence, Sittings: sittings, SittingAccess: managers, Auditor: f.control.Auditor,
		Publisher: f.publisher, Security: f.publisher, Bindings: f.publisher, EvidenceHints: hints,
		DesktopBuilds: desktopBuilds, Now: now, EnterLiveControl: f.service.EnterLiveControl,
		CandidatePresentation: f.service.GetCandidateCorrectionPresentation,
		NewAttempt:            model.NewExamAttemptID, NewWorkspace: model.NewExamAttemptWorkspaceID,
		NewParticipation: model.NewAttemptParticipationID, NewConnection: model.NewAttemptConnectionID,
		NewEvidence: model.NewIntegrityEvidenceID, NewFlag: newFlag, NewSuspension: model.NewAttemptSuspensionID,
	})
	require.NoError(t, err)

	deliveryDeps := delivery.Dependencies{
		Native: f.persistence, Browser: f.persistence, Budget: f.persistence,
		Auditor: f.control.Auditor, Publisher: f.publisher, Effects: notifications,
		DesktopBuilds: desktopBuilds, Now: now, EnterControl: f.service.EnterDeliveryControl,
	}
	for _, option := range configure {
		option(f, &deliveryDeps)
	}
	f.delivery = delivery.New(deliveryDeps)
	f.integrity = integrity.New(integrity.Dependencies{
		Effects: notifications, AttemptViews: f.persistence, Participation: f.persistence, ScreenClips: f.persistence, Sittings: sittings, FocusLoss: f.persistence,
		SecurityPreflight: f.persistence, BrowserDelivery: deliveryDeps.Browser, DeliveryBudget: deliveryDeps.Budget,
		Managers:     integrity.SittingManagerAuthorizer{Sittings: managers, Submissions: f.submissions},
		ManagerAudit: f.control.Auditor, Auditor: f.control.Auditor.MutationAudit(),
		Content: f.content, Publisher: f.publisher, Now: now,
		NewEvidence: model.NewIntegrityEvidenceID, NewFlag: newFlag, NewSuspension: model.NewAttemptSuspensionID,
		NewFocusLossSignal: func() model.FocusLossSignalID {
			if f.focusSignalID.IsValid() {
				return f.focusSignalID
			}
			return model.NewFocusLossSignalID()
		},
		NewDiscrepancy: func() model.IntegrityDiscrepancyID {
			if f.discrepancyID.IsValid() {
				return f.discrepancyID
			}
			return model.NewIntegrityDiscrepancyID()
		},
		EnterLiveControl: f.service.EnterLiveControl, EnterDeliveryControl: f.service.EnterDeliveryControl,
		ResolveDesktopBuild: func(ctx context.Context, principal model.Principal) (model.DesktopBuildTuple, int64, error) {
			build, buildErr := desktopBuilds.ResolveAttemptDesktopBuild(ctx, principal)
			return build.Build, build.CompatibilityPolicyRevision, buildErr
		},
		CandidateCapabilities: func(ctx context.Context, inv invocation.Invocation, proof participation.CandidateAccess) (store.CandidateRuntimeCapabilities, error) {
			presentation, presentationErr := f.service.GetCandidateExamPresentation(ctx, inv, proof)
			return presentation.RuntimeCapabilities, presentationErr
		},
		BrowserDeliveryFailure: f.delivery.BrowserDeliveryFailure,
	})
	f.submission, err = submission.New(submission.Dependencies{
		Persistence: f.submissions, Attempts: f.persistence, Sittings: sittings, Managers: managers,
		Auditor: f.control.Auditor, Publisher: f.publisher, Bindings: f.publisher,
		Content: f.content, Mail: f.mail.preparer, Settler: f.settler,
		NewSubmission: func() model.SubmissionID {
			if f.submissionID.IsValid() {
				return f.submissionID
			}
			return model.NewSubmissionID()
		},
		NewReceiptCode: func() model.SubmissionReceiptCode {
			if f.receiptCode.IsValid() {
				return f.receiptCode
			}
			return model.NewSubmissionReceiptCode()
		},
		NewDomainEvent: model.NewDomainEventID, NewJob: model.NewJobID,
	})
	require.NoError(t, err)
	f.inv = invocation.New(model.Principal{UserID: f.userID, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
		ClientType: model.SessionClientDesktop, DesktopRegistrationID: model.NewDesktopRegistrationID(),
		DPoPKeyThumbprint: strings.Repeat("A", 43), RegisteredDesktopKey: true,
		DesktopRelease: "1.0.0", DesktopBuildID: "attempt-test", DesktopPlatform: model.DesktopPlatformDarwin,
		DesktopArchitecture: model.DesktopArchitectureARM64, DesktopRealtimeProtocol: 1,
		AuthenticatedAt: f.at}, model.RequestMetadata{RequestID: "attempt-test"})
	return f
}

func validConnectCommand(f *fixture, credential, key string) participation.ConnectCommand {
	configuration := f.configuration.Clone()
	return participation.ConnectCommand{Security: model.ConnectSecurity{Kind: "preflight", PreflightID: "fixture-preflight", ReportDigest: model.SHA256Fingerprint([]byte("fixture-report"))}, SittingID: f.sitting.ID, ContinuityCredential: credential,
		ConfigurationManifestFingerprint: model.CurrentAttemptConfigurationManifestFingerprint(),
		InitialConfiguration:             &configuration.AttemptConfigurationCandidate, IdempotencyKey: key}
}

// useManagerCall makes the fixture's calls as the Exam Manager, who holds the
// Sitting and Submission permissions and their overrides in the Exam's unit.
func useManagerCall(f *fixture) model.UserID { return useCall(f, f.managerID) }

// useReviewerCall makes the fixture's calls as a User who may review the
// Exam's Submissions but not manage its Sitting.
func useReviewerCall(f *fixture) model.UserID { return useCall(f, f.reviewerID) }

// useOutsiderCall makes the fixture's calls as a User with no relationship
// to the Exam and no grant.
func useOutsiderCall(f *fixture) model.UserID { return useCall(f, model.NewUserID()) }

func useCall(f *fixture, userID model.UserID) model.UserID {
	principal := f.inv.Principal()
	principal.UserID = userID
	f.inv = invocation.New(principal, f.inv.RequestMetadata())
	return userID
}

// useManagerOverride leaves the Exam Manager without current membership of
// the Exam's unit, so the Sitting area decides on the override Actions.
func useManagerOverride(f *fixture) { delete(f.managers.members, f.managerID) }

func managerAttemptFixture(t *testing.T, f *fixture, state model.ExamAttemptState, revision int64,
	suspensionID model.AttemptSuspensionID,
) (*model.ExamAttempt, *store.ExamAttemptSuspensionView) {
	t.Helper()
	attempt, err := model.NewExamAttempt(f.attemptID, f.sitting.ExamID, f.sitting.ID, f.userID, f.revision.ID,
		f.at.Add(-time.Hour))
	require.NoError(t, err)
	attempt.State, attempt.UpdatedAt, attempt.Revision = state, f.at, revision
	err = attempt.Validate()
	require.NoError(t, err)
	if state != model.ExamAttemptSuspended {
		return attempt, nil
	}
	suspension := &store.ExamAttemptSuspensionView{ID: suspensionID, AttemptID: attempt.ID,
		ParticipationID: model.NewAttemptParticipationID(), FlagID: model.NewIntegrityFlagID(), Generation: 1,
		State: model.AttemptSuspensionActive, Source: model.AttemptSuspensionSourcePolicy,
		CandidateReason: model.AttemptSuspensionCandidateReasonSecureContinuityLost, StartedAt: f.at.Add(-time.Minute)}
	return attempt, suspension
}

func runtimeCapabilitiesFixture(f *fixture, currentRevisionID model.ExamRevisionID) store.CandidateRuntimeCapabilities {
	configuration := f.configuration.Clone()
	return store.CandidateRuntimeCapabilities{SchemaVersion: 1, ServerTime: f.at,
		InteractionState: store.CandidateInteractionInteractive,
		AttemptConfiguration: store.CandidateAttemptConfiguration{Revision: configuration.Revision, Presentation: configuration.Presentation,
			ApprovedCommands: append([]string{}, configuration.ApprovedCommands...), ApprovedKeybindings: append([]string{}, configuration.ApprovedKeybindings...), Digest: configuration.Digest},
		FocusLossCollectionEnabled: true, WorkspaceMutationAllowed: true, SubmissionAllowed: true,
		Browser: store.CandidateBrowserCapability{State: store.CandidateBrowserDisabled},
		ExamRevision: store.CandidateExamRevisionCapability{AdmissionRevisionID: f.revision.ID,
			CurrentRevisionID: currentRevisionID},
		Departure: store.CandidateDepartureCapability{Allowed: false, Reason: "attempt_in_progress"}}
}

type desktopBuildResolverFake struct{ f *fixture }

func (f *desktopBuildResolverFake) ResolveAttemptDesktopBuild(context.Context, model.Principal) (participation.DesktopBuildResolution, error) {
	return participation.DesktopBuildResolution{Build: f.f.desktopBuild, CompatibilityPolicyRevision: 1}, nil
}

func (f *desktopBuildResolverFake) AssessDesktopBuilds(_ context.Context, builds []model.DesktopBuildTuple) ([]bool, error) {
	admitted := make([]bool, len(builds))
	for index, build := range builds {
		admitted[index] = build.DesktopBuildID == f.f.desktopBuild.DesktopBuildID
	}
	return admitted, nil
}

type sittingFake struct {
	store.ExamSittingStore

	f *fixture
}

func (f *sittingFake) Resolve(context.Context, model.ExamSittingID) (*store.ExamSittingSnapshot, error) {
	f.f.order = append(f.f.order, "sitting")
	return &store.ExamSittingSnapshot{Sitting: f.f.sitting}, nil
}

// auditRecord is a mutation attempt as the real auditor stored it.
type auditRecord struct {
	values     map[string]any
	failedCode string
	actor      model.UserID
	action     model.Action
	resource   model.Resource
	scopeType  model.RoleScopeType
	scopeID    string
	operation  string
}

// audit is the last attempt a Principal began, or the zero record when none
// was begun.
func (f *fixture) audit() auditRecord {
	return f.lastAttempt(func(event *model.AuditEvent) bool { return event.SessionID != "" })
}

// systemAudit is the last attempt trusted core work began without a
// Principal, or the zero record when none was begun.
func (f *fixture) systemAudit() auditRecord {
	return f.lastAttempt(func(event *model.AuditEvent) bool { return event.SessionID == "" })
}

func (f *fixture) lastAttempt(match func(*model.AuditEvent) bool) auditRecord {
	attempts := f.control.Audits.Attempts()
	for index := len(attempts) - 1; index >= 0; index-- {
		event := attempts[index]
		if !match(event) {
			continue
		}
		return decodeAuditRecord(f.t, event)
	}
	return auditRecord{}
}

// decodeAuditRecord reads an event's stored parameters back, so assertions
// see the value exactly as it was persisted.
func decodeAuditRecord(t testing.TB, event *model.AuditEvent) auditRecord {
	t.Helper()
	var parameters struct {
		Operation string         `json:"operation"`
		Value     map[string]any `json:"value"`
	}
	require.NoError(t, json.Unmarshal(event.Parameters, &parameters))
	record := auditRecord{values: parameters.Value, actor: event.ActorID, action: model.Action(event.Action),
		resource: event.Resource, scopeType: event.ScopeType, scopeID: event.ScopeID, operation: parameters.Operation}
	if event.Status == model.AuditStatusFail {
		record.failedCode = event.ErrorCode
	}
	return record
}

type contentFake struct {
	f               *fixture
	starterID       model.StarterWorkspaceObjectID
	openAttemptID   model.AttemptWorkspaceObjectID
	openAttemptBody string
	clipChunkSHA256 string
	clipChunkErr    error
}

func (f *contentFake) OpenScreenClipChunk(context.Context, model.ScreenClipID, int, int64, int64) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (f *contentFake) StageScreenClipChunk(_ context.Context, _ model.ScreenClipID, _ int, body io.Reader, _ int64, expected string) error {
	f.f.order = append(f.f.order, "content.stage_clip_chunk")
	f.clipChunkSHA256 = expected
	_, _ = io.Copy(io.Discard, body)
	return f.clipChunkErr
}

func (f *contentFake) OpenAttemptWorkspaceObject(_ context.Context, id model.AttemptWorkspaceObjectID) (io.ReadCloser, error) {
	f.openAttemptID = id
	return io.NopCloser(strings.NewReader(f.openAttemptBody)), nil
}

func (*contentFake) OpenExamResource(context.Context, model.FileRevisionID, model.FileRenditionID) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("resource")), nil
}
func (f *contentFake) OpenStarterWorkspaceObject(_ context.Context, id model.StarterWorkspaceObjectID) (io.ReadCloser, error) {
	f.starterID = id
	return io.NopCloser(strings.NewReader("workspace")), nil
}

func validWorkspaceMutationAccess(f *fixture) participation.WorkspaceMutationAccess {
	return participation.WorkspaceMutationAccess{CandidateAccess: participation.CandidateAccess{AttemptID: f.attemptID, ConnectionID: f.connectionID,
		ContinuityCredential: model.NewCredentialToken()}, ParticipationID: model.NewAttemptParticipationID(), Generation: 1}
}

// workspaceTargetFixture points the fake Store at a fresh Attempt Workspace of
// the fixture's Sitting and candidate.
func syntheticNativeAgreement(t *testing.T, build model.DesktopBuildTuple) *model.DesktopNativeAgreement {
	t.Helper()
	return nativetest.NativeAgreement(t, build)
}

func securityControlFixture() model.SecurityControl {
	return model.SecurityControl{ControlSequence: 1, PolicyDigest: model.SHA256Fingerprint([]byte("renewal-policy")), SecuritySessionID: model.NewID(), StreamID: model.NewID(), DeliveryWatermarks: []model.DeliveryWatermark{}}
}
func securityControlResultFixture() model.SecurityControlResult {
	digest := model.SHA256Fingerprint([]byte("renewal-control"))
	return model.SecurityControlResult{ProcessedControlSequence: 1, ProcessedControlDigest: &digest, SecurityInteractionAllowed: true, DeliveryWatermarkRejections: []model.DeliveryWatermarkRejection{}}
}

func (f *desktopBuildResolverFake) ResolveNativeDeliveryBuild(context.Context, delivery.NativeDeliveryBuildIdentity) (model.DesktopBuildTuple, error) {
	return f.f.desktopBuild, nil
}

func disabledCandidateBrowserPolicyFixture(revisionID model.ExamRevisionID) *store.CandidateBrowserPolicy {
	policy := model.DisabledBrowserPolicy()
	digest, _ := model.BrowserPolicyDigest(policy)
	return &store.CandidateBrowserPolicy{Policy: policy, PolicyRevisionID: revisionID, PolicyRevisionNumber: 1, PolicyDigest: digest,
		BrowserActivityDisclosure: model.BrowserActivityDisclosure{NoticeID: "integrated_browser_activity", Audience: "exam_managers_with_browser_activity_permission", RetentionPolicyRevision: 1, RetentionAnchor: "eligible_closed_sitting_records_completion"}}
}

// chainHasCode reports whether any application error in err's chain carries
// code, so an assertion can see the cause a public concealment wraps.
func chainHasCode(err error, code string) bool {
	for err != nil {
		var failure *apperror.Error
		if !errors.As(err, &failure) {
			return false
		}
		if failure.Code() == code {
			return true
		}
		err = failure.Unwrap()
	}
	return false
}

// settlerFake records the Attempts it was asked to settle, and those whose
// pending settle it was asked to wait for.
type settlerFake struct {
	settled  []model.ExamAttemptID
	awaited  []model.ExamAttemptID
	onSettle func()
}

func (s *settlerFake) Settle(_ context.Context, attemptID model.ExamAttemptID) {
	s.settled = append(s.settled, attemptID)
	if s.onSettle != nil {
		s.onSettle()
	}
}

func (s *settlerFake) AwaitPendingSettle(_ context.Context, attemptID model.ExamAttemptID) {
	s.awaited = append(s.awaited, attemptID)
}
