// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

//go:build integration

package integration_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	gwebsocket "github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/internal/nativetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
	"github.com/sudosylabs/proctor/server/testlib"
	"github.com/sudosylabs/proctor/server/websocket"
)

// TestExamJourney takes one exam from authoring to the candidate's released
// result, using only what clients use: HTTP, the WebSocket, and the jobs a
// running server does by itself. The candidate loses the connection halfway.
func TestExamJourney(t *testing.T) {
	dataSource := os.Getenv("PROCTOR_TEST_DATABASE_URL")
	require.NotEmpty(t, dataSource, "PROCTOR_TEST_DATABASE_URL is not set")
	persistence := openAuthenticationStore(t, dataSource)
	const origin = "https://proctor.example.edu"
	build := model.DesktopBuildTuple{
		DesktopRelease: "0.1.0", DesktopBuildID: "journey-build",
		Platform: model.DesktopPlatformDarwin, Architecture: model.DesktopArchitectureARM64, RealtimeProtocol: 1,
		AttemptConfigurationManifestFingerprint: model.CurrentAttemptConfigurationManifestFingerprint(),
		DesktopSettingsRegistryFingerprint:      "fnv1a64:" + strings.Repeat("b", 16),
		DesktopTarget:                           "darwin-arm64", ConfigurationManifest: model.EmptyAttemptConfigurationManifest(),
		CapabilityMatrixIdentity: "journey-matrix",
	}
	build.NativeAgreement = nativetest.NativeAgreement(t, build)
	helper := testlib.Setup(t, testlib.WithStore(persistence), testlib.WithDesktopBuildCatalog(build),
		testlib.WithConfig(func(cfg *config.Config) { cfg.Server.PublicURL = origin }))
	startIntegrationServer(t, helper)
	server := httptest.NewServer(helper.Handler())
	t.Cleanup(server.Close)

	day := newExamDay(t, helper, persistence)
	manager := journeyClient{url: server.URL, bearer: day.managerToken}

	// Author, publish and schedule.
	created := manager.send(t, http.MethodPost, "/exams", "create", map[string]any{
		"academic_unit_id": day.unit.ID, "title": "Systems Programming", "instructions_markdown": "Answer every question.",
	}, http.StatusCreated)
	examPath := "/exams/" + created.text("exam.id")
	edited := manager.send(t, http.MethodPatch, examPath+"/draft", "edit", map[string]any{
		"expected_revision": created.number("draft.revision"), "title": "Systems Programming", "instructions_markdown": "Answer **every** question.",
	}, http.StatusOK)
	published := manager.send(t, http.MethodPost, examPath+"/revisions", "publish", map[string]any{
		"expected_revision": edited.number("revision"),
	}, http.StatusCreated)
	startAt := storetest.DatabaseNow(t, persistence).Add(2 * time.Second).Truncate(time.Millisecond)
	scheduled := manager.send(t, http.MethodPost, examPath+"/sittings", "schedule", map[string]any{
		"exam_revision_id": published.text("id"), "class_id": day.class.ID,
		"scheduled_start_at": model.FormatRFC3339(startAt), "scheduled_end_at": model.FormatRFC3339(startAt.Add(time.Hour)),
	}, http.StatusCreated)
	sittingID := scheduled.text("id")
	sittingPath := examPath + "/sittings/" + sittingID
	require.Eventually(t, func() bool {
		return manager.send(t, http.MethodGet, sittingPath, "", nil, http.StatusOK).text("state") == string(model.ExamSittingOpen)
	}, 20*time.Second, 100*time.Millisecond, "the running server opens the sitting at its start")

	// The candidate signs in on Desktop, proves the machine is ready and starts.
	desktop := signInDesktop(t, t.Context(), helper, origin, build, day.candidate.Username, examDayPassword)
	candidate := journeyClient{url: server.URL, desktop: &desktop, origin: origin, nonce: new(string)}
	prepared := candidate.send(t, http.MethodPost, "/exam-sittings/"+sittingID+"/security-preflights", "prepare", map[string]any{
		"native_registry_digest": build.NativeAgreement.RegistryDigest(), "configuration_manifest_fingerprint": build.ConfigurationManifest.Fingerprint(),
	}, http.StatusOK)
	var activations []model.NativeActivation
	prepared.decode("policy.activations", &activations)
	admitted := candidate.send(t, http.MethodPost, "/security-preflights/"+prepared.text("preflight_challenge.preflight_id")+"/report", "report",
		model.SecurityPreflightReport{
			Challenge: prepared.text("preflight_challenge.challenge"), PolicyDigest: prepared.text("policy.digest"),
			PolicyContentDigest: prepared.text("policy_content_digest"), SecuritySessionID: "journey-security",
			Capabilities: startFacts(t, activations, 8192), Rules: []model.NativeRuleReport{},
			ReportedAt: storetest.DatabaseNow(t, persistence).Truncate(time.Millisecond),
		}, http.StatusOK)
	require.Equal(t, "eligible", admitted.text("admission"), "%v", &admitted)

	settings, err := persistence.UserSettings().Get(t.Context(), day.candidate.ID)
	require.NoError(t, err)
	credential := model.NewCredentialToken()
	socket := candidate.dial(t)
	connected := socket.request(t, "exam_attempt.connect", map[string]any{
		"security":        model.ConnectSecurity{Kind: "preflight", PreflightID: prepared.text("preflight_challenge.preflight_id"), ReportDigest: admitted.text("report_digest")},
		"exam_sitting_id": sittingID, "idempotency_key": "connect", "continuity_credential": credential,
		"configuration_manifest_fingerprint": build.ConfigurationManifest.Fingerprint(),
		"initial_configuration": model.AttemptConfigurationCandidate{ManifestFingerprint: build.AttemptConfigurationManifestFingerprint,
			RegistryFingerprint: build.DesktopSettingsRegistryFingerprint, UserSettingsRevision: settings.Revision,
			DesktopBuild: build.DesktopBuildID, DesktopTarget: build.DesktopTarget,
			Presentation: model.AttemptConfigurationPresentation{ColorTheme: "dark", ZoomPercent: 100, EditorFontSizePX: 14,
				EditorLineHeightPX: 22, ScreenReaderMode: "auto", AnnouncementMode: "auto", CursorStyle: "line", CursorBlinking: "blink",
				UIFontFamily: "ibm-plex-sans", EditorFontFamily: "ibm-plex-mono"},
			ApprovedCommands: []string{}, ApprovedKeybindings: []string{}},
	})
	require.Equal(t, true, connected.value("first_admission"))
	attemptPath := "/exam-attempts/" + connected.text("attempt_id")
	candidate.attempt = &journeyAttempt{credential: credential, connectionID: connected.text("attempt_connection_id")}
	participation := map[string]any{"participation_id": connected.text("participation_id"), "generation": connected.number("generation")}
	require.Contains(t, candidate.send(t, http.MethodGet, attemptPath+"/presentation", "", nil, http.StatusOK).encoded, "Answer **every** question.")

	// Work is saved before the connection is lost, and again after it returns.
	first := candidate.save(t, attemptPath, "save-1", participation, "answer.go", "package answer\n")
	_ = socket.Close()
	socket = candidate.dial(t)
	resumed := socket.request(t, "exam_attempt.connect", map[string]any{
		"security": map[string]any{"kind": "resume", "participation_id": connected.text("participation_id"),
			"generation": connected.number("generation"), "policy_digest": connected.text("security.policy.digest")},
		"exam_sitting_id": sittingID, "idempotency_key": "reconnect", "continuity_credential": credential,
		"configuration_manifest_fingerprint": build.ConfigurationManifest.Fingerprint(),
	})
	require.Equal(t, connected.text("attempt_id"), resumed.text("attempt_id"))
	require.Equal(t, connected.text("participation_id"), resumed.text("participation_id"), "a lost connection keeps the candidate's participation")
	candidate.attempt.connectionID = resumed.text("attempt_connection_id")
	participation["generation"] = resumed.number("generation")
	second := candidate.save(t, attemptPath, "save-2", participation, "notes.md", "Checked.\n")
	require.Greater(t, second.number("workspace_cursor"), first.number("workspace_cursor"))

	// Submitting twice, as after a lost reply, gives the one submission.
	submit := map[string]any{"participation_id": participation["participation_id"], "generation": participation["generation"],
		"expected_current_revision_id": published.text("id"), "expected_workspace_cursor": second.number("workspace_cursor"), "final_focus_loss_sequence": 0}
	receipt := candidate.send(t, http.MethodPost, attemptPath+"/submissions", "submit", submit, http.StatusCreated)
	require.Equal(t, receipt.encoded, candidate.send(t, http.MethodPost, attemptPath+"/submissions", "submit", submit, http.StatusCreated).encoded)

	// The manager reads exactly what was saved.
	submissionPath := sittingPath + "/attempts/" + connected.text("attempt_id") + "/submissions/" + receipt.text("submission_id")
	var sealed []struct {
		Path, SHA256, Kind string
	}
	manager.send(t, http.MethodGet, submissionPath+"/manifest", "", nil, http.StatusOK).decode("items", &sealed)
	files := map[string]string{}
	for _, entry := range sealed {
		if entry.Kind == "file" {
			files[entry.Path] = entry.SHA256
		}
	}
	require.Equal(t, map[string]string{"answer.go": journeyDigest("package answer\n"), "notes.md": journeyDigest("Checked.\n")}, files)

	// The candidate sees a result only once the manager releases it.
	candidate.attempt = nil
	resultPath := attemptPath + "/result"
	candidate.send(t, http.MethodGet, resultPath, "", nil, http.StatusNotFound)
	reviewPath := "/submissions/" + receipt.text("submission_id") + "/review"
	require.Equal(t, "0", fmt.Sprint(manager.send(t, http.MethodGet, reviewPath, "", nil, http.StatusOK).value("unresolved_integrity_count")), "nothing was flagged")
	reviewed := manager.send(t, http.MethodPut, reviewPath, "remarks", map[string]any{
		"expected_revision": 0, "manager_notes": "Nothing to note.", "student_remarks_markdown": "Well done.",
	}, http.StatusOK)
	finalize := map[string]any{"submission_review_id": reviewed.text("review.id"), "expected_revision": reviewed.number("review.revision")}
	manager.send(t, http.MethodPost, reviewPath+"/finalize", "finalize-early", finalize, http.StatusConflict)
	// Evidence may still arrive for a while after the attempt ends. Shorten
	// those windows rather than move the clock past them, which would also
	// expire this node's serving lease; the running server's expiry sweep
	// then closes the upload window as it would.
	window := storetest.DatabaseNow(t, persistence).Add(time.Second).Truncate(time.Millisecond)
	attemptID := model.ExamAttemptID(connected.text("attempt_id"))
	require.NoError(t, persistence.SeedDeliveryUploadDeadline(t.Context(), attemptID, window))
	require.NoError(t, persistence.SeedLateEvidenceDeadline(t.Context(), attemptID, window))
	var finalized journeyReply
	require.Eventually(t, func() bool {
		finalized = manager.sendAny(t, http.MethodPost, reviewPath+"/finalize", "finalize-"+model.NewID(), finalize)
		return finalized.status == http.StatusOK
	}, 20*time.Second, 200*time.Millisecond, "the expiry sweep closes the window: %v", &finalized)
	candidate.send(t, http.MethodGet, resultPath, "", nil, http.StatusNotFound)
	manager.send(t, http.MethodPost, reviewPath+"/release", "release", map[string]any{
		"submission_review_id": finalized.text("review.id"), "expected_revision": finalized.number("review.revision"),
	}, http.StatusOK)
	result := candidate.send(t, http.MethodGet, resultPath, "", nil, http.StatusOK)
	require.Equal(t, "Well done.", result.text("student_remarks_markdown"))
	require.Equal(t, receipt.text("receipt_code"), result.text("receipt_code"))
	require.NotContains(t, result.encoded, "Nothing to note.", "the manager's notes stay private")
}

// journeyClient calls the API as one person's client does: with a bearer
// token, or as a Desktop that signs each request with its registered key.
type journeyClient struct {
	url     string
	bearer  string
	desktop *signedInDesktop
	origin  string
	nonce   *string
	attempt *journeyAttempt
}

type journeyAttempt struct{ credential, connectionID string }

func (c journeyClient) headers(t *testing.T, method, path string) http.Header {
	t.Helper()
	headers := http.Header{}
	if c.desktop == nil {
		headers.Set("Authorization", "Bearer "+c.bearer)
		return headers
	}
	token := sha256.Sum256([]byte(c.desktop.token))
	headers.Set("Authorization", "DPoP "+c.desktop.token)
	// Desktop names the installation's origin; only bearer clients may leave it out.
	headers.Set("Origin", c.origin)
	headers.Set("DPoP", integrationDesktopDPoPProof(t, c.desktop.key, c.desktop.jwk, map[string]any{
		"jti": model.NewCredentialToken(), "htm": method, "htu": c.origin + path, "iat": time.Now().Unix(),
		"nonce": *c.nonce, "ath": base64.RawURLEncoding.EncodeToString(token[:]),
	}))
	if c.attempt != nil {
		headers.Set("X-Proctor-Attempt-Credential", c.attempt.credential)
		headers.Set("X-Proctor-Attempt-Connection-ID", c.attempt.connectionID)
	}
	return headers
}

func (c journeyClient) send(t *testing.T, method, path, key string, body any, want int) journeyReply {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	if body == nil {
		encoded = nil
	}
	return c.sendBytes(t, method, path, key, "application/json", encoded, want)
}

// sendAny returns the reply whatever its status.
func (c journeyClient) sendAny(t *testing.T, method, path, key string, body any) journeyReply {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	return c.sendBytes(t, method, path, key, "application/json", encoded, 0)
}

func (c journeyClient) sendBytes(t *testing.T, method, path, key, contentType string, body []byte, want int) journeyReply {
	t.Helper()
	path = "/api/v1" + path
	for attempt := 0; ; attempt++ {
		request, err := http.NewRequestWithContext(t.Context(), method, c.url+path, bytes.NewReader(body))
		require.NoError(t, err)
		request.Header = c.headers(t, method, path)
		if body != nil {
			request.Header.Set("Content-Type", contentType)
		}
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		received, err := io.ReadAll(response.Body)
		require.NoError(t, response.Body.Close())
		require.NoError(t, err)
		if c.renewNonce(response) && response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if want != 0 {
			require.Equal(t, want, response.StatusCode, "%s %s: %.700s", method, path, received)
		}
		reply := newJourneyReply(t, received)
		reply.status = response.StatusCode
		return reply
	}
}

// renewNonce keeps the nonce the server wants in the next proof.
func (c journeyClient) renewNonce(response *http.Response) bool {
	nonce := response.Header.Get("DPoP-Nonce")
	if nonce == "" || c.nonce == nil {
		return false
	}
	*c.nonce = nonce
	return true
}

func (c journeyClient) save(t *testing.T, attemptPath, key string, participation map[string]any, path, content string) journeyReply {
	t.Helper()
	var body bytes.Buffer
	parts := multipart.NewWriter(&body)
	write := func(name, contentType string, value []byte) {
		part, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {fmt.Sprintf(`form-data; name=%q`, name)}, "Content-Type": {contentType}})
		require.NoError(t, err)
		_, err = part.Write(value)
		require.NoError(t, err)
	}
	manifest, err := json.Marshal(map[string]any{"participation_id": participation["participation_id"], "generation": participation["generation"],
		"mutations": []map[string]any{{"operation": "create_file", "path": path, "media_type": "text/plain",
			"size": len(content), "sha256": journeyDigest(content)}}})
	require.NoError(t, err)
	write("manifest", "application/json", manifest)
	write("content", "text/plain", []byte(content))
	require.NoError(t, parts.Close())
	return c.sendBytes(t, http.MethodPost, attemptPath+"/workspace/batches", key, parts.FormDataContentType(), body.Bytes(), http.StatusOK)
}

func journeyDigest(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

type journeySocket struct {
	*gwebsocket.Conn
	sequence int64
}

func (c journeyClient) dial(t *testing.T) *journeySocket {
	t.Helper()
	const path = "/api/v1/websocket"
	for attempt := 0; ; attempt++ {
		connection, response, err := gwebsocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(c.url, "http")+path, c.headers(t, http.MethodGet, path))
		if err != nil && response != nil && c.renewNonce(response) && attempt == 0 {
			require.NoError(t, response.Body.Close())
			continue
		}
		require.NoError(t, err, "%v", response)
		t.Cleanup(func() { _ = connection.Close() })
		return &journeySocket{Conn: connection}
	}
}

// request sends one command and returns its reply, passing over the events
// that arrive in between.
func (s *journeySocket) request(t *testing.T, action string, data any) journeyReply {
	t.Helper()
	s.sequence++
	writeWebSocketRequest(t, s.Conn, s.sequence, action, data)
	require.NoError(t, s.SetReadDeadline(time.Now().Add(10*time.Second)))
	for {
		_, payload, err := s.ReadMessage()
		require.NoError(t, err)
		var response websocket.Response
		require.NoError(t, json.Unmarshal(payload, &response))
		if response.Status == "" {
			continue
		}
		require.Equal(t, s.sequence, response.Sequence)
		require.Equal(t, "ok", response.Status, "%s: %s", action, payload)
		return newJourneyReply(t, response.Data)
	}
}

// journeyReply reads members of a JSON reply by their dotted path.
type journeyReply struct {
	t       *testing.T
	status  int
	encoded string
}

func newJourneyReply(t *testing.T, encoded []byte) journeyReply {
	return journeyReply{t: t, encoded: string(encoded)}
}

func (r *journeyReply) String() string { return fmt.Sprintf("%d %.700s", r.status, r.encoded) }

func (r journeyReply) decode(path string, into any) {
	r.t.Helper()
	current := json.RawMessage(r.encoded)
	for name := range strings.SplitSeq(path, ".") {
		var members map[string]json.RawMessage
		require.NoError(r.t, json.Unmarshal(current, &members), "%s in %s", path, r.encoded)
		require.Contains(r.t, members, name, "%s in %s", path, r.encoded)
		current = members[name]
	}
	require.NoError(r.t, json.Unmarshal(current, into), "%s in %s", path, r.encoded)
}

func (r journeyReply) value(path string) any {
	r.t.Helper()
	var value any
	r.decode(path, &value)
	return value
}

func (r journeyReply) text(path string) string {
	r.t.Helper()
	var value string
	r.decode(path, &value)
	return value
}

func (r journeyReply) number(path string) int64 {
	r.t.Helper()
	var value int64
	r.decode(path, &value)
	return value
}
