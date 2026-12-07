// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attemptws

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/internal/asyncapitest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/websocket"
)

// requireExamAttemptControlFrames checks the renewal and security update
// commands as the decoder accepts them, and their replies as the handlers
// encode them.
func TestExamAttemptControlFramesMatchAsyncAPI(t *testing.T) {
	t.Parallel()
	contract := asyncapitest.Load(t)
	control := model.SecurityControl{
		ControlSequence: 3, PolicyDigest: model.SHA256Fingerprint([]byte("policy")),
		SecuritySessionID: "security-session-1", StreamID: "native-stream-1",
		DeliveryWatermarks: []model.DeliveryWatermark{
			{Family: "native", SourceID: "native-stream-1", AllocatedThroughSequence: 9, AcknowledgedThroughSequence: 7},
			{Family: "browser", SourceID: "00000000-0000-4000-8000-000000000001", AllocatedThroughSequence: 2},
		},
	}
	renew := requestWithData(t, 20, examAttemptRenewAction, examAttemptRenewRequest{
		SecurityControl: control, Generation: 1, Sequence: 4, ContinuityCredential: model.NewCredentialToken(),
	})
	_, err := decodeExamAttemptRenewRequest(renew.Data)
	require.NoError(t, err, "the documented renewal is one the server accepts")
	contract.RequireFrame(t, "exam_attempt.renew", renew)

	update := requestWithData(t, 21, examAttemptSecurityUpdateAction, examAttemptSecurityUpdateRequest{
		Generation: 1, ContinuityCredential: model.NewCredentialToken(), SecurityControl: control,
	})
	_, err = decodeExamAttemptSecurityUpdateRequest(update.Data)
	require.NoError(t, err, "the documented security update is one the server accepts")
	contract.RequireFrame(t, "exam_attempt.security.update", update)

	digest := model.SHA256Fingerprint([]byte("control"))
	result := securityControlFrom(model.SecurityControlResult{
		ProcessedControlSequence: 3, ProcessedControlDigest: &digest, SecurityInteractionAllowed: true,
		DeliveryWatermarkRejections: []model.DeliveryWatermarkRejection{{Family: "browser", SourceID: "00000000-0000-4000-8000-000000000001", Reason: "closed_source"}},
	})
	now := time.Now()
	renewed, err := json.Marshal(examAttemptRenewResponse{
		SecurityControl: result, Generation: 1, AcceptedSequence: 4,
		DatabaseTime: model.FormatRFC3339(now), LeaseExpiresAt: model.FormatRFC3339(now.Add(15 * time.Second)),
	})
	require.NoError(t, err)
	contract.RequireFrame(t, "exam_attempt_renew_reply", &websocket.Response{Status: "ok", Sequence: 20, Data: renewed})
	processed, err := json.Marshal(result)
	require.NoError(t, err)
	contract.RequireFrame(t, "security_control_reply", &websocket.Response{Status: "ok", Sequence: 21, Data: processed})
	empty, err := json.Marshal(securityControlFrom(model.SecurityControlResult{DeliveryWatermarkRejections: []model.DeliveryWatermarkRejection{}}))
	require.NoError(t, err)
	contract.RequireFrame(t, "security_control_reply", &websocket.Response{Status: "ok", Sequence: 22, Data: empty})
}

// TestExamAttemptConnectAndFocusLossFramesMatchAsyncAPI runs a connect and a
// Focus Loss through the runtime and checks every frame against the AsyncAPI
// messages. The reply's nested objects are documented as OpenAPI components,
// so each is also checked against its component in the OpenAPI document.
func TestExamAttemptConnectAndFocusLossFramesMatchAsyncAPI(t *testing.T) {
	t.Parallel()

	contract := asyncapitest.Load(t)
	f := newAttemptFixture(t)
	capabilities := conformanceRuntimeCapabilities(t, f.sitting.ExamRevisionID, f.at)
	f.store.runtimeCapabilities = &capabilities
	f.store.focusOutcome = model.IntegrityOutcomeFlagAndWarn
	f.store.databaseTime = f.at.Add(time.Minute)
	sittingID := f.sitting.ID
	runtime := newTestClient(t, f)
	credential := model.NewCredentialToken()

	connect := requestWithData(t, 1, examAttemptConnectAction, validExamAttemptConnectRequest(t, sittingID, "connect", credential))
	contract.RequireFrame(t, "exam_attempt.connect", connect)
	runtime.handleRequest(context.Background(), connect)
	reply := nextInboundResponse(t, runtime)
	require.Equal(t, "ok", reply.Status, "connect error %#v", reply.Error)
	contract.RequireFrame(t, "exam_attempt_connect_reply", reply)

	components := loadOpenAPIComponents(t)
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(reply.Data, &body))
	components.require(t, "AdmittedSecurity", body["security"])
	components.require(t, "CandidateRuntimeCapabilities", body["candidate_runtime_capabilities"])
	var connectData map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(connect.Data, &connectData))
	components.require(t, "AttemptConfigurationCandidate", connectData["initial_configuration"])

	resume := requestWithData(t, 2, examAttemptConnectAction, examAttemptConnectRequest{
		Security: model.ConnectSecurity{Kind: "resume", ParticipationID: f.store.log().connects[0].ParticipationID, Generation: 1,
			PolicyDigest: model.SHA256Fingerprint([]byte("policy"))},
		ExamSittingID: sittingID.String(), IdempotencyKey: "resume", ContinuityCredential: credential,
		ConfigurationManifestFingerprint: model.CurrentAttemptConfigurationManifestFingerprint(),
	})
	_, err := decodeExamAttemptConnectRequest(resume.Data)
	require.NoError(t, err, "the documented resume is one the server accepts")
	contract.RequireFrame(t, "exam_attempt.connect", resume)

	focus := requestWithData(t, 3, examAttemptFocusLossAction, examAttemptFocusLossRequest{
		SchemaVersion: model.FocusLossSignalSchemaVersion, Generation: 1, Sequence: 1,
		DurationMilliseconds: 2500, Source: string(model.FocusLossSourceDocumentHidden), ContinuityCredential: credential,
	})
	contract.RequireFrame(t, "exam_attempt.focus_loss", focus)
	runtime.handleRequest(context.Background(), focus)
	acknowledged := nextInboundResponse(t, runtime)
	require.Equal(t, "ok", acknowledged.Status, "focus loss error %#v", acknowledged.Error)
	contract.RequireFrame(t, "exam_attempt_focus_loss_reply", acknowledged)
}

// openAPIComponents validates values against the OpenAPI document's
// component schemas.
type openAPIComponents struct{ compiler *jsonschema.Compiler }

func loadOpenAPIComponents(t *testing.T) openAPIComponents {
	t.Helper()
	_, currentFile, _, ok := goruntime.Caller(0)
	require.True(t, ok)
	encoded, err := os.ReadFile(filepath.Join(filepath.Dir(currentFile), "..", "..", "openapi.json"))
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	require.NoError(t, err)
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	require.NoError(t, compiler.AddResource("https://proctor.invalid/openapi.json", document))
	return openAPIComponents{compiler: compiler}
}

func (c openAPIComponents) require(t *testing.T, component string, raw json.RawMessage) {
	t.Helper()
	schema, err := c.compiler.Compile("https://proctor.invalid/openapi.json#/components/schemas/" + component)
	require.NoError(t, err, component)
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	require.NoError(t, err, component)
	require.NoError(t, schema.Validate(value), "%s %s", component, raw)
}

// conformanceRuntimeCapabilities is what the runtime reports for an
// interactive Attempt with Focus Loss on and no Browser.
func conformanceRuntimeCapabilities(t *testing.T, admission model.ExamRevisionID, at time.Time) store.CandidateRuntimeCapabilities {
	t.Helper()
	configuration, err := (model.AttemptConfigurationCandidate{ManifestFingerprint: model.CurrentAttemptConfigurationManifestFingerprint(),
		RegistryFingerprint: "fnv1a64:" + strings.Repeat("b", 16), UserSettingsRevision: model.NewUserSettingsRevision(),
		DesktopBuild: "test-build", DesktopTarget: "darwin-arm64", Presentation: model.AttemptConfigurationPresentation{ColorTheme: "dark",
			ZoomPercent: 100, EditorFontSizePX: 14, EditorLineHeightPX: 22, ScreenReaderMode: "auto", AnnouncementMode: "auto",
			CursorStyle: "line", CursorBlinking: "blink", UIFontFamily: "ibm-plex-sans", EditorFontFamily: "ibm-plex-mono"}, ApprovedCommands: []string{}, ApprovedKeybindings: []string{}}).Freeze(model.NewID())
	require.NoError(t, err)
	capabilities := store.CandidateRuntimeCapabilities{SchemaVersion: 1, ServerTime: at,
		InteractionState: store.CandidateInteractionInteractive,
		AttemptConfiguration: store.CandidateAttemptConfiguration{Revision: configuration.Revision, Presentation: configuration.Presentation,
			ApprovedCommands: []string{}, ApprovedKeybindings: []string{}, Digest: configuration.Digest},
		FocusLossCollectionEnabled: true, PendingCorrectionCapabilities: []model.CandidateCapability{},
		WorkspaceMutationAllowed: true, SubmissionAllowed: true,
		Browser:      store.CandidateBrowserCapability{State: store.CandidateBrowserDisabled},
		ExamRevision: store.CandidateExamRevisionCapability{AdmissionRevisionID: admission, CurrentRevisionID: admission},
		Departure:    store.CandidateDepartureCapability{Allowed: false, Reason: "attempt_in_progress"}}
	require.NoError(t, capabilities.Validate())
	return capabilities
}
