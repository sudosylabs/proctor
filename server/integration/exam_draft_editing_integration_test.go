//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/vfs/memory"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
	"github.com/sudosylabs/proctor/server/store/storetest"
	"github.com/sudosylabs/proctor/server/testlib"
)

// draftEditing is one composed server and its PostgreSQL with one active exam.
// Its tests edit the draft over HTTP, as a client does, and judge the outcome
// by a separate read of the exam, the audit trail and the published hints.
type draftEditing struct {
	handler     http.Handler
	persistence *sqlstore.SQLStore
	replies     *losingDraftEditReplies
	uploads     *losingUploadReplies
	files       *memory.FS
	cluster     *userSettingsRecordingCluster
	institution model.InstitutionID
	admin       model.UserID
	teacher     model.UserID
	token       string
	examID      string
}

// draftEditingStore is the real Store, except that a test can lose the reply
// to a draft edit or to a resource upload.
type draftEditingStore struct {
	store.Store
	authoring *losingDraftEditReplies
	uploads   *losingUploadReplies
}

func (s *draftEditingStore) ExamAuthoring() store.ExamAuthoringStore { return s.authoring }
func (s *draftEditingStore) ExamResource() store.ExamResourceStore   { return s.uploads }

// losingDraftEditReplies commits a draft edit and then, when lose is set,
// reports a broken connection instead of the receipt. The server cannot tell
// this from an edit that never committed.
type losingDraftEditReplies struct {
	store.ExamAuthoringStore
	lose atomic.Bool
}

func (s *losingDraftEditReplies) EditDraft(ctx context.Context, edit *store.ExamDraftEdit, command *store.CommandIdempotency) (*store.ExamDraftEditReceipt, error) {
	receipt, err := s.ExamAuthoringStore.EditDraft(ctx, edit, command)
	if err == nil && s.lose.Load() {
		return nil, errors.New("connection lost after commit")
	}
	return receipt, err
}

// losingUploadReplies commits a resource upload and then, when lose is set,
// reports a broken connection instead of the receipt. After meet(n), the next
// n uploads finalize together, once all of them have stored their bytes.
type losingUploadReplies struct {
	store.ExamResourceStore
	lose     atomic.Bool
	together int32
	arrived  atomic.Int32
	all      chan struct{}
	replayed atomic.Int32
}

func (s *losingUploadReplies) meet(n int32) {
	s.together, s.all = n, make(chan struct{})
}

func (s *losingUploadReplies) FinalizeUpload(
	ctx context.Context,
	input *store.ExamResourceUploadFinalization,
	command *store.CommandIdempotency,
) (*store.ExamResourceReceipt, error) {
	if s.all != nil {
		if s.arrived.Add(1) == s.together {
			close(s.all)
		}
		select {
		case <-s.all:
		case <-time.After(10 * time.Second):
		}
	}
	receipt, err := s.ExamResourceStore.FinalizeUpload(ctx, input, command)
	if err == nil && receipt.Replayed {
		s.replayed.Add(1)
	}
	if err == nil && s.lose.Load() {
		return nil, errors.New("connection lost after commit")
	}
	return receipt, err
}

const draftEditingPassword = "correct horse battery staple"

func newDraftEditing(t *testing.T) *draftEditing {
	t.Helper()
	ctx := context.Background()
	persistence := openIsolatedAuthenticationStore(t)
	recorder := &userSettingsRecordingCluster{nodeID: "draft-editing-node"}
	replies := &losingDraftEditReplies{ExamAuthoringStore: persistence.ExamAuthoring()}
	uploads := &losingUploadReplies{ExamResourceStore: persistence.ExamResource()}
	helper := testlib.Setup(t, testlib.WithStore(&draftEditingStore{Store: persistence, authoring: replies, uploads: uploads}), testlib.WithCluster(recorder))
	bootstrap, err := helper.App.Identity.BootstrapInstallation(ctx, invocation.Invocation{}, identity.BootstrapInstallationCommand{
		InstitutionName: "northbridge", InstitutionDisplayName: "Northbridge University",
		AdministratorUsername: "draft-admin", AdministratorEmail: "draft-admin@example.edu",
		AdministratorDisplayName: "Draft Administrator", AdministratorLocale: "en", AdministratorTimezone: "UTC",
		Password: draftEditingPassword, BootstrapSecret: testlib.BootstrapSecret, Source: "203.0.113.10",
	})
	require.NoError(t, err)
	unit, err := storetest.SaveAcademicUnit(ctx, persistence, &model.AcademicUnit{
		InstitutionID: bootstrap.Institution.ID, Name: "computing", DisplayName: "Computing"})
	require.NoError(t, err)

	teacher, err := helper.App.Identity.CreateLocalUser(ctx, identity.CreateLocalUserCommand{
		User:     &model.User{Username: "draft-teacher", Email: "draft-teacher@example.edu", DisplayName: "Draft Teacher"},
		Password: draftEditingPassword})
	require.NoError(t, err)
	startsAt := model.TimeFromMillis(model.GetMillis() - 1_000)
	_, err = persistence.SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{AcademicUnitID: unit.ID, UserID: teacher.ID, StartsAt: startsAt})
	require.NoError(t, err)
	role, err := storetest.SaveRole(ctx, persistence, &model.Role{Name: "exam-author", DisplayName: "Exam Author",
		Permissions: []string{string(model.ActionExamCreate), string(model.ActionExamView), string(model.ActionExamManage)}})
	require.NoError(t, err)
	_, err = storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{UserID: teacher.ID, RoleID: role.ID,
		ScopeType: model.RoleScopeAcademicUnit, ScopeID: unit.ID.String(), StartsAt: startsAt})
	require.NoError(t, err)

	fixture := &draftEditing{
		handler: helper.Handler(), persistence: persistence, replies: replies, uploads: uploads, files: helper.VFS, cluster: recorder,
		institution: bootstrap.Institution.ID, admin: bootstrap.Administrator.ID, teacher: teacher.ID,
		token: loginIntegrationUser(t, helper.Handler(), teacher.Username, draftEditingPassword, model.SessionClientCLI, "draft-teacher-cli").Tokens.AccessToken,
	}
	created := fixture.send(t, http.MethodPost, "/api/v1/exams", "create-exam", fmt.Sprintf(
		`{"academic_unit_id":%q,"title":"Systems Programming","instructions_markdown":"Use **Go**."}`, unit.ID))
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var body draftEditingExam
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &body))
	fixture.examID = body.Exam.ID
	return fixture
}

type draftEditingExam struct {
	Exam struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	} `json:"exam"`
	Draft draftEditingDraft `json:"draft"`
}

type draftEditingDraft struct {
	Title           string                     `json:"title"`
	Instructions    string                     `json:"instructions_markdown"`
	Policy          map[string]json.RawMessage `json:"policy"`
	BrowserPolicy   json.RawMessage            `json:"browser_policy"`
	UpdatedAt       string                     `json:"updated_at"`
	UpdatedByUserID string                     `json:"updated_by_user_id"`
	Revision        int64                      `json:"revision"`
}

func (f *draftEditing) send(t testing.TB, method, path, key, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader([]byte(body)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+f.token)
	request.Header.Set("Idempotency-Key", key)
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f *draftEditing) draft(t *testing.T) draftEditingDraft {
	t.Helper()
	response := performJSONRequest(t, f.handler, http.MethodGet, "/api/v1/exams/"+f.examID, nil, f.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body draftEditingExam
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	return body.Draft
}

// hints are the draft revisions announced to other nodes, in order.
func (f *draftEditing) hints(t *testing.T) []int64 {
	t.Helper()
	f.cluster.mu.Lock()
	defer f.cluster.mu.Unlock()
	revisions := []int64{}
	for _, message := range f.cluster.events {
		if message.Event != cluster.Event("websocket.publish") || !bytes.Contains(message.Data, []byte(`"event":"exam_draft_updated"`)) {
			continue
		}
		var publication struct {
			Event struct {
				Data struct {
					Revision int64 `json:"draft_revision"`
				} `json:"data"`
			} `json:"event"`
		}
		require.NoError(t, json.Unmarshal(message.Data, &publication))
		revisions = append(revisions, publication.Event.Data.Revision)
	}
	return revisions
}

type draftEditReceipt struct {
	ExamID    string `json:"exam_id"`
	Revision  int64  `json:"revision"`
	Changed   bool   `json:"changed"`
	UpdatedAt string `json:"updated_at"`
}

func readDraftEditReceipt(t *testing.T, response *httptest.ResponseRecorder) draftEditReceipt {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var receipt draftEditReceipt
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &receipt))
	return receipt
}

type draftEditAudit struct {
	Status    string
	ErrorCode string
	Operation string
	Result    map[string]any
}

// audits are the audited edit attempts on the exam, oldest first.
// Authorization decisions are left out.
func (f *draftEditing) audits(t *testing.T) []draftEditAudit {
	t.Helper()
	var rows []struct {
		Status    string `db:"status"`
		ErrorCode string `db:"error_code"`
		Operation string `db:"operation"`
		Result    []byte `db:"result"`
	}
	require.NoError(t, f.persistence.GetMaster().Select(context.Background(), &rows, `
		SELECT status, error_code, parameters ->> 'operation' AS operation, result
		FROM audit_events
		WHERE resource_id = ? AND parameters ->> 'operation' <> 'permission_check'
		ORDER BY created_at, id`, f.examID))
	audits := make([]draftEditAudit, len(rows))
	for i, row := range rows {
		audits[i] = draftEditAudit{Status: row.Status, ErrorCode: row.ErrorCode, Operation: row.Operation}
		if len(row.Result) > 0 {
			require.NoError(t, json.Unmarshal(row.Result, &audits[i].Result))
		}
	}
	return audits
}

// draftEdit is one way to change a draft. changed is the request that changes
// it from its created state and part names what that request may touch.
type draftEdit struct {
	name    string
	method  string
	path    string
	changed string
	part    string
}

func (e draftEdit) body(revision int64) string {
	return strings.Replace(e.changed, "REVISION", fmt.Sprint(revision), 1)
}

func (f *draftEditing) edit(t testing.TB, edit draftEdit, key string, revision int64) *httptest.ResponseRecorder {
	return f.send(t, edit.method, "/api/v1/exams/"+f.examID+edit.path, key, edit.body(revision))
}

func draftTextEdit(body string) draftEdit {
	return draftEdit{name: "text", method: http.MethodPatch, path: "/draft", part: "text",
		changed: `{"expected_revision":REVISION,` + body + `}`}
}

// draftEdits is one change of every kind an author can make to a draft's text
// and policies.
func draftEdits(t *testing.T, f *draftEditing) []draftEdit {
	t.Helper()
	ctx := context.Background()
	environment := saveIntegrationEnvironmentProfile(t, ctx, f.persistence, f.institution, f.admin)
	budgets := model.AssistantBudgets{Turns: 10, InputTokens: 200_000, OutputTokens: 20_000, CommandTimeoutSeconds: 60}
	assistant := saveIntegrationAssistantProfile(t, ctx, f.persistence, f.institution, f.admin, model.AssistantLevelTutor, budgets)
	assistantPolicy, err := model.EncodeAssistantPolicy(model.AssistantPolicy{Enabled: true, ProfileID: assistant,
		Level: model.AssistantLevelTutor, Approvals: model.AssistantApprovalAlwaysAsk, ConceptsToAvoid: []string{}, Budgets: budgets, CodeLineBudget: 10})
	require.NoError(t, err)
	native := model.DefaultNativeSecurityPolicy()
	require.NoError(t, json.Unmarshal([]byte(`{"id":"interactive_session","mode":"observe","outcome":"flag"}`), &native.Families[1]))
	nativePolicy, err := json.Marshal(native)
	require.NoError(t, err)

	return []draftEdit{
		draftTextEdit(`"title":"  Distributed Systems  ","instructions_markdown":""`),
		{name: "focus loss", method: http.MethodPut, path: "/draft/policies/focus-loss", part: "focus_loss",
			changed: `{"expected_revision":REVISION,"enabled":false,"minimum_duration_milliseconds":500,"incident_count":100,"window_milliseconds":14400000,"outcome":"flag_and_suspend"}`},
		{name: "help", method: http.MethodPut, path: "/draft/policies/help", part: "help",
			changed: `{"expected_revision":REVISION,"help":{"enabled":true,"requests":3}}`},
		{name: "execution", method: http.MethodPut, path: "/draft/policies/execution", part: "execution",
			changed: `{"expected_revision":REVISION,"execution":{"enabled":true,"profile_id":"` + environment.String() + `","record_input":true,"terminals":2,"preview":{"enabled":true,"ports":[{"from":3000,"to":3010}]}}}`},
		{name: "assistant", method: http.MethodPut, path: "/draft/assistant", part: "assistant",
			changed: `{"expected_revision":REVISION,"assistant":` + string(assistantPolicy) + `}`},
		{name: "native", method: http.MethodPut, path: "/draft/policies/native", part: "native",
			changed: `{"expected_revision":REVISION,"native":` + string(nativePolicy) + `}`},
		{name: "browser", method: http.MethodPut, path: "/draft/browser-policy", part: "browser_policy",
			changed: `{"expected_revision":REVISION,"browser_policy":{"enabled":true,"start_rule_id":"docs","rules":[{"rule_id":"docs","origin":"https://DOCS.example.edu","path_prefix":"/","host_match":"exact","allow_redirects":false,"blocked_navigation_outcome":"record","institution_http_exception":false}]}}`},
	}
}

// parts splits a draft into what each kind of edit owns.
func (d draftEditingDraft) parts() map[string]string {
	parts := map[string]string{"text": d.Title + "\x00" + d.Instructions, "browser_policy": string(d.BrowserPolicy)}
	for name, document := range d.Policy {
		parts[name] = string(document)
	}
	return parts
}

// A manager needs current membership in this exact unit. Only the Store's
// clock advances; the HTTP server's local clock never crosses either boundary.
func TestExamViewUsesCurrentMembershipAtDatabaseTime(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	ctx := t.Context()
	path := "/api/v1/exams/" + f.examID
	view := func() *httptest.ResponseRecorder {
		return performJSONRequest(t, f.handler, http.MethodGet, path, nil, f.token)
	}
	start := storetest.DatabaseNow(t, f.persistence).Add(time.Minute)
	end := start.Add(time.Minute)
	result, err := f.persistence.GetMaster().Exec(ctx, `UPDATE academic_unit_members SET start_at = ?, end_at = ? WHERE user_id = ?`, start, end, f.teacher.String())
	require.NoError(t, err)
	count, err := result.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	assertProblemCode(t, view(), "resource.not_found")
	storetest.AdvanceClockPast(t, f.persistence, start)
	response := view()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	storetest.AdvanceClockPast(t, f.persistence, end)
	assertProblemCode(t, view(), "resource.not_found")
}

func TestDraftEditChangesOnlyItsOwnPart(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	for _, edit := range draftEdits(t, f) {
		before := f.draft(t)
		response := f.edit(t, edit, "edit-"+edit.part, before.Revision)
		require.Equal(t, http.StatusOK, response.Code, "%s: %s", edit.name, response.Body.String())

		after := f.draft(t)
		require.Equal(t, before.Revision+1, after.Revision, edit.name)
		require.Equal(t, draftEditReceipt{ExamID: f.examID, Revision: after.Revision, Changed: true, UpdatedAt: after.UpdatedAt},
			readDraftEditReceipt(t, response), edit.name)
		require.Equal(t, f.teacher.String(), after.UpdatedByUserID, edit.name)
		beforeParts, afterParts := before.parts(), after.parts()
		require.NotEqual(t, beforeParts[edit.part], afterParts[edit.part], "%s did not change its part", edit.name)
		delete(beforeParts, edit.part)
		delete(afterParts, edit.part)
		require.Equal(t, beforeParts, afterParts, "%s changed another part", edit.name)
	}

	final := f.draft(t)
	require.Equal(t, "Distributed Systems", final.Title, "the title is trimmed")
	require.Empty(t, final.Instructions)
	require.Contains(t, string(final.BrowserPolicy), `"https://docs.example.edu"`, "the origin is canonical")
	require.Equal(t, []int64{2, 3, 4, 5, 6, 7, 8}, f.hints(t))
	for _, audit := range f.audits(t)[1:] {
		require.Equal(t, "success", audit.Status, audit.Operation)
	}
}

func TestDraftEditRefusesAStaleRevision(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	edits := draftEdits(t, f)
	require.Equal(t, http.StatusOK, f.edit(t, draftTextEdit(`"title":"Compilers"`), "first", 1).Code)
	before := f.draft(t)
	for _, edit := range edits {
		response := f.edit(t, edit, "stale-"+edit.part, 1)
		require.Equal(t, http.StatusConflict, response.Code, "%s: %s", edit.name, response.Body.String())
		assertProblemCode(t, response, "exam.draft.revision_conflict")
	}

	// The content already in the draft is still stale against an old revision.
	same := f.edit(t, draftTextEdit(`"title":"Compilers"`), "stale-same", 1)
	assertProblemCode(t, same, "exam.draft.revision_conflict")
	require.Equal(t, before, f.draft(t))
	require.Equal(t, []int64{2}, f.hints(t))
	audits := f.audits(t)
	last := audits[len(audits)-1]
	require.Equal(t, "fail", last.Status)
	require.Equal(t, "exam.draft.revision_conflict", last.ErrorCode)
}

func TestDraftEditReplayReturnsTheFirstResult(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	edit := draftTextEdit(`"title":"Compilers"`)
	first := f.edit(t, edit, "once", 1)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	require.Equal(t, http.StatusOK, f.edit(t, draftTextEdit(`"title":"Databases"`), "later", 2).Code)
	before := f.draft(t)

	replay := f.edit(t, edit, "once", 1)
	require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
	require.JSONEq(t, first.Body.String(), replay.Body.String())
	require.Equal(t, before, f.draft(t), "a replay leaves the later edit in place")
	require.Equal(t, []int64{2, 3}, f.hints(t), "a replay announces nothing")
	audits := f.audits(t)
	require.Equal(t, "success", audits[len(audits)-1].Status)
	require.Equal(t, true, audits[len(audits)-1].Result["idempotency_replayed"])

	reused := f.edit(t, draftTextEdit(`"title":"Networks"`), "once", 1)
	assertProblemCode(t, reused, "idempotency.conflict")
	require.Equal(t, before, f.draft(t))
}

// A draft at its documented limits must stay editable.
func TestDraftEditAcceptsTheLongestInstructions(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	// Every byte is a quote, which doubles when the text is encoded as JSON.
	longest := strings.Repeat(`"`, model.ExamInstructionsMarkdownMaxBytes)
	encoded, err := json.Marshal(longest)
	require.NoError(t, err)
	response := f.edit(t, draftTextEdit(`"instructions_markdown":`+string(encoded)), "longest", 1)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, longest, f.draft(t).Instructions)
	tooLong := f.edit(t, draftTextEdit(`"instructions_markdown":"`+strings.Repeat("a", model.ExamInstructionsMarkdownMaxBytes+1)+`"`), "too-long", 2)
	assertProblemCode(t, tooLong, "exam.invalid")

	help := f.send(t, http.MethodPut, "/api/v1/exams/"+f.examID+"/draft/policies/help", "help",
		`{"expected_revision":2,"help":{"enabled":true,"requests":3}}`)
	require.Equal(t, http.StatusOK, help.Code, "another edit of a long draft: %s", help.Body.String())
}

func TestConcurrentDraftEditsCommitOnce(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	const editors = 8
	codes := make([]int, editors)
	var group sync.WaitGroup
	for i := range editors {
		group.Go(func() {
			codes[i] = f.edit(t, draftTextEdit(fmt.Sprintf(`"title":"Title %d"`, i)), fmt.Sprintf("editor-%d", i), 1).Code
		})
	}
	group.Wait()

	accepted := -1
	for i, code := range codes {
		if code == http.StatusOK {
			require.Equal(t, -1, accepted, "two edits of one revision were accepted")
			accepted = i
			continue
		}
		require.Equal(t, http.StatusConflict, code)
	}
	require.NotEqual(t, -1, accepted, "no edit was accepted")
	final := f.draft(t)
	require.Equal(t, fmt.Sprintf("Title %d", accepted), final.Title)
	require.Equal(t, int64(2), final.Revision)
	require.Equal(t, []int64{2}, f.hints(t))
}

func TestDraftEditNeedsTheManagerRelationship(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	// Hand the exam to the administrator, then drop the teacher.
	tx, err := f.persistence.GetMaster().DB().Beginx()
	require.NoError(t, err)
	tx.MustExec(`INSERT INTO exam_managers (exam_id, user_id, granted_by_user_id, granted_at) VALUES ($1, $2, $2, clock_timestamp())`, f.examID, f.admin.String())
	tx.MustExec(`UPDATE exams SET owner_user_id = $2 WHERE id = $1`, f.examID, f.admin.String())
	tx.MustExec(`DELETE FROM exam_managers WHERE exam_id = $1 AND user_id = $2`, f.examID, f.teacher.String())
	require.NoError(t, tx.Commit())

	response := f.edit(t, draftTextEdit(`"title":"Compilers"`), "former-manager", 1)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	assertProblemCode(t, response, "resource.not_found")
	require.Empty(t, f.hints(t))
}

func TestDraftEditRefusesAnArchivedExam(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	before := f.draft(t)
	archived := f.send(t, http.MethodPost, "/api/v1/exams/"+f.examID+"/archive", "archive", `{"expected_revision":1}`)
	require.Equal(t, http.StatusOK, archived.Code, archived.Body.String())
	for name, body := range map[string]string{"changed": `"title":"Compilers"`, "unchanged": `"title":"Systems Programming"`} {
		response := f.edit(t, draftTextEdit(body), "archived-"+name, 1)
		assertProblemCode(t, response, "exam.archived")
	}
	require.Equal(t, before, f.draft(t))
}

// Submitting what the draft already says succeeds and is audited, but the
// draft keeps its revision and nobody is told that it changed.
func TestDraftEditThatChangesNothingSucceeds(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	edits := draftEdits(t, f)
	for _, edit := range edits {
		readDraftEditReceipt(t, f.edit(t, edit, "change-"+edit.part, f.draft(t).Revision))
	}
	before, hints, audited := f.draft(t), f.hints(t), len(f.audits(t))

	for _, edit := range edits {
		receipt := readDraftEditReceipt(t, f.edit(t, edit, "same-"+edit.part, before.Revision))
		require.Equal(t, draftEditReceipt{ExamID: f.examID, Revision: before.Revision, UpdatedAt: before.UpdatedAt}, receipt, edit.name)
	}
	require.Equal(t, before, f.draft(t))
	require.Equal(t, hints, f.hints(t))
	audits := f.audits(t)[audited:]
	require.Len(t, audits, len(edits))
	for _, audit := range audits {
		require.Equal(t, "success", audit.Status, audit.Operation)
		require.Equal(t, true, audit.Result["no_op"], audit.Operation)
	}

	// The same content is a different request when the revision is stale, and
	// its replay is the first answer, whatever the draft says by then.
	assertProblemCode(t, f.edit(t, edits[0], "same-but-stale", before.Revision-1), "exam.draft.revision_conflict")
	readDraftEditReceipt(t, f.edit(t, draftTextEdit(`"title":"Databases"`), "later", before.Revision))
	replay := readDraftEditReceipt(t, f.edit(t, edits[0], "same-text", before.Revision))
	require.Equal(t, draftEditReceipt{ExamID: f.examID, Revision: before.Revision, UpdatedAt: before.UpdatedAt}, replay)
	require.Equal(t, "Databases", f.draft(t).Title)
}

// The client sees a failure, but the edit is in. Retrying under the same key
// finds out what happened without editing again.
func TestDraftEditWhoseReplyWasLostIsRecoveredByRetrying(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	edit := draftTextEdit(`"title":"Compilers"`)
	f.replies.lose.Store(true)
	lost := f.edit(t, edit, "once", 1)
	assertProblemCode(t, lost, "exam.unavailable")
	committed := f.draft(t)
	require.Equal(t, "Compilers", committed.Title)
	audits := f.audits(t)
	require.Equal(t, "success", audits[len(audits)-1].Status, "the audit keeps what was committed")

	f.replies.lose.Store(false)
	retried := readDraftEditReceipt(t, f.edit(t, edit, "once", 1))
	require.Equal(t, draftEditReceipt{ExamID: f.examID, Revision: 2, Changed: true, UpdatedAt: committed.UpdatedAt}, retried)
	require.Equal(t, committed, f.draft(t))
	assertProblemCode(t, f.edit(t, edit, "another-key", 1), "exam.draft.revision_conflict")
}

func TestTheSameDraftEditSubmittedTogetherCommitsOnce(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	responses := make([]*httptest.ResponseRecorder, 4)
	var group sync.WaitGroup
	for i := range responses {
		group.Go(func() { responses[i] = f.edit(t, draftTextEdit(`"title":"Compilers"`), "once", 1) })
	}
	group.Wait()
	want := draftEditReceipt{ExamID: f.examID, Revision: 2, Changed: true, UpdatedAt: f.draft(t).UpdatedAt}
	for _, response := range responses {
		require.Equal(t, want, readDraftEditReceipt(t, response))
	}
	require.Equal(t, []int64{2}, f.hints(t))
}

// whileUncommitted submits an edit behind a transaction that has written but
// not committed, waits until the edit is blocked by it, then commits it.
func (f *draftEditing) whileUncommitted(t *testing.T, write func(*sqlx.Tx), edit draftEdit) *httptest.ResponseRecorder {
	t.Helper()
	return f.behind(t, write, func() {}, edit)
}

// behind is whileUncommitted that also does something between the edit being
// blocked and the commit that lets it go on.
func (f *draftEditing) behind(t *testing.T, write func(*sqlx.Tx), meanwhile func(), edit draftEdit) *httptest.ResponseRecorder {
	t.Helper()
	database := f.persistence.GetMaster().DB()
	tx, err := database.Beginx()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var holder int
	require.NoError(t, tx.Get(&holder, `SELECT pg_backend_pid()`))
	write(tx)

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- f.edit(t, edit, "raced", 1) }()
	require.Eventually(t, func() bool {
		var blocked bool
		blockedErr := database.Get(&blocked, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, holder)
		return blockedErr == nil && blocked
	}, 10*time.Second, 5*time.Millisecond, "the edit did not wait for the other transaction")
	meanwhile()
	require.NoError(t, tx.Commit())
	return <-answered
}

func TestDraftEditSeesAProfileRetiredWhileItWaited(t *testing.T) {
	t.Parallel()
	for part, want := range map[string]string{
		"execution": "exam.execution.profile_unusable",
		"assistant": "exam.assistant.profile_unusable",
	} {
		t.Run(part, func(t *testing.T) {
			t.Parallel()
			f := newDraftEditing(t)
			table := map[string]string{"execution": "environment_profiles", "assistant": "assistant_profiles"}[part]
			var edit draftEdit
			for _, candidate := range draftEdits(t, f) {
				if candidate.part == part {
					edit = candidate
				}
			}
			before := f.draft(t)
			response := f.whileUncommitted(t, func(tx *sqlx.Tx) { tx.MustExec(`UPDATE ` + table + ` SET retired_at = clock_timestamp()`) }, edit)
			assertProblemCode(t, response, want)
			require.Equal(t, before, f.draft(t))
			require.Empty(t, f.hints(t))
		})
	}
}

func TestDraftEditSeesAManagerRemovedWhileItWaited(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	// The administrator owns the exam, so the teacher is only a manager.
	tx, err := f.persistence.GetMaster().DB().Beginx()
	require.NoError(t, err)
	tx.MustExec(`INSERT INTO exam_managers (exam_id, user_id, granted_by_user_id, granted_at) VALUES ($1, $2, $2, clock_timestamp())`, f.examID, f.admin.String())
	tx.MustExec(`UPDATE exams SET owner_user_id = $2 WHERE id = $1`, f.examID, f.admin.String())
	require.NoError(t, tx.Commit())

	// Removing a manager revises the exam, as the Store does.
	response := f.whileUncommitted(t, func(tx *sqlx.Tx) {
		tx.MustExec(`UPDATE exams SET revision = revision + 1 WHERE id = $1`, f.examID)
		tx.MustExec(`DELETE FROM exam_managers WHERE exam_id = $1 AND user_id = $2`, f.examID, f.teacher.String())
	}, draftTextEdit(`"title":"Compilers"`))
	assertProblemCode(t, response, "resource.not_found")
	var title string
	require.NoError(t, f.persistence.GetMaster().Get(context.Background(), &title, `SELECT title FROM exam_drafts WHERE exam_id = ?`, f.examID))
	require.Equal(t, "Systems Programming", title)
	require.Empty(t, f.hints(t))
}

func TestDraftEditSeesTheExamArchivedWhileItWaited(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	response := f.whileUncommitted(t, func(tx *sqlx.Tx) {
		tx.MustExec(`UPDATE exams SET archived_at = clock_timestamp(), revision = revision + 1 WHERE id = $1`, f.examID)
	}, draftTextEdit(`"title":"Compilers"`))
	assertProblemCode(t, response, "exam.archived")
	title, revision := f.storedDraft(t)
	require.Equal(t, "Systems Programming", title)
	require.EqualValues(t, 1, revision)
}

// Authors who saw the same revision do not overwrite each other.
func TestDifferentDraftEditsOfOneRevisionCommitOnce(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	responses := make([]*httptest.ResponseRecorder, 4)
	var group sync.WaitGroup
	for i := range responses {
		group.Go(func() {
			responses[i] = f.edit(t, draftTextEdit(fmt.Sprintf(`"title":"Compilers %d"`, i)), fmt.Sprintf("author-%d", i), 1)
		})
	}
	group.Wait()
	var accepted []string
	for i, response := range responses {
		if response.Code == http.StatusOK {
			accepted = append(accepted, fmt.Sprintf("Compilers %d", i))
			continue
		}
		assertProblemCode(t, response, "exam.draft.revision_conflict")
	}
	title, revision := f.storedDraft(t)
	require.Equal(t, []string{title}, accepted)
	require.EqualValues(t, 2, revision)
	require.Equal(t, []int64{2}, f.hints(t))
}

// storedDraft reads the draft without going through anyone's access to it.
func (f *draftEditing) storedDraft(t *testing.T) (title string, revision int64) {
	t.Helper()
	var row struct {
		Title    string `db:"title"`
		Revision int64  `db:"revision"`
	}
	require.NoError(t, f.persistence.GetMaster().Get(context.Background(), &row, `SELECT title, revision FROM exam_drafts WHERE exam_id = ?`, f.examID))
	return row.Title, row.Revision
}

// Authority is checked before the edit's transaction and can end while the
// edit waits its turn, so it has to hold when the edit is made.
func TestDraftEditSeesAuthorityLostWhileItWaited(t *testing.T) {
	t.Parallel()
	endMembership := `UPDATE academic_unit_members SET end_at = clock_timestamp(), revision = revision + 1 WHERE user_id = $1`
	endBinding := `UPDATE role_bindings SET end_at = clock_timestamp() WHERE user_id = $1`
	for name, test := range map[string]struct {
		lose     string
		override bool
		want     string
	}{
		"membership ended":         {lose: endMembership, want: "resource.not_found"},
		"role binding ended":       {lose: endBinding, want: "resource.not_found"},
		"role lost the permission": {lose: `UPDATE roles SET permissions = array_remove(permissions, 'exam.manage') WHERE id IN (SELECT role_id FROM role_bindings WHERE user_id = $1)`, want: "resource.not_found"},
		"role archived":            {lose: `UPDATE roles SET archived_at = clock_timestamp() WHERE id IN (SELECT role_id FROM role_bindings WHERE user_id = $1)`, want: "resource.not_found"},
		"override withdrawn":       {lose: endBinding, override: true, want: "resource.not_found"},
		"account disabled":         {lose: `UPDATE users SET disabled_at = clock_timestamp(), disabled_by_user_id = id, disabled_reason = 'left' WHERE id = $1`, want: "resource.not_found"},
		"session revoked":          {lose: `UPDATE sessions SET revoked_at = clock_timestamp(), revocation_reason = 'user_session' WHERE user_id = $1`, want: "authentication.token_invalid"},
		// Refreshing a session replaces its access credential.
		"session refreshed": {lose: `UPDATE session_credentials SET revoked_at = clock_timestamp() WHERE kind = 'access' AND session_id IN (SELECT id FROM sessions WHERE user_id = $1)`, want: "authentication.token_invalid"},
	} {
		// The loss commits either with the exam's own lock, as when the edit
		// queues behind another change to the exam, or by itself, so that the
		// edit waits for the very record that grants it.
		for waitsFor, lockExam := range map[string]bool{"behind the exam": true, "behind the change": false} {
			t.Run(name+"/"+waitsFor, func(t *testing.T) {
				t.Parallel()
				f := newDraftEditing(t)
				if test.override {
					f.useOverride(t)
				}
				response := f.whileUncommitted(t, func(tx *sqlx.Tx) {
					if lockExam {
						tx.MustExec(`SELECT id FROM exams WHERE id = $1 FOR UPDATE`, f.examID)
					}
					tx.MustExec(test.lose, f.teacher.String())
				}, draftTextEdit(`"title":"Compilers"`))
				assertProblemCode(t, response, test.want)
				title, revision := f.storedDraft(t)
				require.Equal(t, "Systems Programming", title)
				require.EqualValues(t, 1, revision)
				require.Empty(t, f.hints(t))
				audits := f.audits(t)
				require.Equal(t, "fail", audits[len(audits)-1].Status, "the attempt stays on record")
			})
		}
	}
}

// useOverride makes the author someone who may edit only by override.
func (f *draftEditing) useOverride(t *testing.T) {
	t.Helper()
	tx, err := f.persistence.GetMaster().DB().Beginx()
	require.NoError(t, err)
	tx.MustExec(`INSERT INTO exam_managers (exam_id, user_id, granted_by_user_id, granted_at) VALUES ($1, $2, $2, clock_timestamp())`, f.examID, f.admin.String())
	tx.MustExec(`UPDATE exams SET owner_user_id = $2 WHERE id = $1`, f.examID, f.admin.String())
	tx.MustExec(`DELETE FROM exam_managers WHERE exam_id = $1 AND user_id = $2`, f.examID, f.teacher.String())
	tx.MustExec(`UPDATE roles SET permissions = array_append(permissions, 'exam.manage.override') WHERE id IN (SELECT role_id FROM role_bindings WHERE user_id = $1)`, f.teacher.String())
	require.NoError(t, tx.Commit())
}

// Nobody changes anything here: the membership, grant or credential simply
// reaches its end while the edit waits.
func TestDraftEditSeesAuthorityExpireWhileItWaited(t *testing.T) {
	t.Parallel()
	for table, test := range map[string]struct{ ends, where, want string }{
		"academic_unit_members": {ends: "end_at", where: "user_id = $1", want: "resource.not_found"},
		"role_bindings":         {ends: "end_at", where: "user_id = $1", want: "resource.not_found"},
		"session_credentials": {ends: "expires_at", want: "authentication.token_invalid",
			where: "kind = 'access' AND session_id IN (SELECT id FROM sessions WHERE user_id = $1)"},
	} {
		// Waiting for the exam comes before authority is checked. Waiting for the
		// record itself comes after the first look at the clock.
		for waitsFor, lock := range map[string]string{
			"exam":   `SELECT id FROM exams WHERE id IN (SELECT exam_id FROM exam_managers WHERE user_id = $1) FOR UPDATE`,
			"record": `SELECT id FROM ` + table + ` WHERE ` + test.where + ` FOR UPDATE`,
			// The last thing the edit waits for, once its authority is locked.
			"profile": `SELECT id FROM environment_profiles WHERE $1 <> '' FOR UPDATE`,
		} {
			t.Run(table+"/behind the "+waitsFor, func(t *testing.T) {
				t.Parallel()
				f := newDraftEditing(t)
				execution := f.executionEdit(t)
				database := f.persistence.GetMaster().DB()
				database.MustExec(`UPDATE `+table+` SET `+test.ends+` = clock_timestamp() + interval '3 seconds' WHERE `+test.where, f.teacher.String())
				response := f.behind(t, func(tx *sqlx.Tx) { tx.MustExec(lock, f.teacher.String()) }, func() {
					database.MustExec(`SELECT pg_sleep(GREATEST(0, extract(epoch FROM max(`+test.ends+`) - clock_timestamp()) + 0.05)) FROM `+table+` WHERE `+test.where, f.teacher.String())
				}, execution)
				assertProblemCode(t, response, test.want)
				_, revision := f.storedDraft(t)
				require.EqualValues(t, 1, revision)
			})
		}
	}
}

// executionEdit turns execution on, so it waits for the exam, for the author's
// authority and for the profile it names, in that order.
func (f *draftEditing) executionEdit(t *testing.T) draftEdit {
	t.Helper()
	for _, edit := range draftEdits(t, f) {
		if edit.part == "execution" {
			return edit
		}
	}
	t.Fatal("no execution edit")
	return draftEdit{}
}

// The wait itself costs the author nothing while their authority lasts.
func TestDraftEditSurvivesAWaitForItsProfile(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	execution := f.executionEdit(t)
	readDraftEditReceipt(t, f.whileUncommitted(t, func(tx *sqlx.Tx) {
		tx.MustExec(`SELECT id FROM environment_profiles FOR UPDATE`)
	}, execution))
}

// A disabled policy may leave the profile out. Naming one badly is an error,
// not another way of leaving it out.
func TestDraftEditTellsAnAbsentProfileFromAMalformedOne(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	edit := f.executionEdit(t)
	disabled := func(profile string) draftEdit {
		edit.changed = `{"expected_revision":REVISION,"execution":{"enabled":false,` + profile + `"record_input":false,"terminals":0,"preview":{"enabled":false,"ports":[]}}}`
		return edit
	}
	for _, profile := range []string{`"profile_id":null,`, `"profile_id":"",`, `"profile_id":"not-an-id",`} {
		response := f.edit(t, disabled(profile), model.NewID(), 1)
		require.Equal(t, http.StatusBadRequest, response.Code, "%s: %s", profile, response.Body.String())
	}
	receipt := readDraftEditReceipt(t, f.edit(t, disabled(""), model.NewID(), 1))
	require.False(t, receipt.Changed)
}

// A role over the whole institution does not reach into an archived unit.
func TestDraftEditSeesTheUnitArchivedWhileItWaited(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	f.useOverride(t)
	f.persistence.GetMaster().DB().MustExec(`UPDATE role_bindings SET scope_type = 'institution', scope_id = (SELECT id FROM institutions) WHERE user_id = $1`, f.teacher.String())
	response := f.whileUncommitted(t, func(tx *sqlx.Tx) {
		tx.MustExec(`SELECT id FROM exams WHERE id = $1 FOR UPDATE`, f.examID)
		tx.MustExec(`UPDATE academic_units SET archived_at = clock_timestamp() WHERE id IN (SELECT academic_unit_id FROM exams WHERE id = $1)`, f.examID)
	}, draftTextEdit(`"title":"Compilers"`))
	assertProblemCode(t, response, "resource.not_found")
	title, _ := f.storedDraft(t)
	require.Equal(t, "Systems Programming", title)
}

// Override does not need the manager relationship or a membership.
func TestDraftEditByOverride(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	f.useOverride(t)
	f.persistence.GetMaster().DB().MustExec(`UPDATE academic_unit_members SET end_at = clock_timestamp() WHERE user_id = $1`, f.teacher.String())
	readDraftEditReceipt(t, f.edit(t, draftTextEdit(`"title":"Compilers"`), "override", 1))
}

// A replay changes nothing, but it still tells its caller about the exam.
func TestDraftEditReplayNeedsCurrentAuthority(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	edit := draftTextEdit(`"title":"Compilers"`)
	readDraftEditReceipt(t, f.edit(t, edit, "once", 1))
	f.persistence.GetMaster().DB().MustExec(`UPDATE role_bindings SET end_at = clock_timestamp() WHERE user_id = $1`, f.teacher.String())
	assertProblemCode(t, f.edit(t, edit, "once", 1), "resource.not_found")
}

// disablingEdits turn off the policies draftEdits turned on. Assistant and
// native policies have strict decoders of their own.
func disablingEdits(edits []draftEdit) []draftEdit {
	disabled := map[string]string{
		"focus_loss":     `"enabled":false,"minimum_duration_milliseconds":1000,"incident_count":1,"window_milliseconds":60000,"outcome":"flag"`,
		"help":           `"help":{"enabled":false,"requests":0}`,
		"execution":      `"execution":{"enabled":false,"record_input":false,"terminals":0,"preview":{"enabled":false,"ports":[]}}`,
		"browser_policy": `"browser_policy":{"enabled":false}`,
	}
	var result []draftEdit
	for _, edit := range edits {
		if body, ok := disabled[edit.part]; ok {
			edit.name, edit.changed = "disabled "+edit.name, `{"expected_revision":REVISION,`+body+`}`
			result = append(result, edit)
		}
	}
	return result
}

// A policy is replaced whole. A request that leaves part of it out, or says
// null, is a mistake and must not be read as the missing part being off.
func TestDraftEditRefusesAnIncompleteRequest(t *testing.T) {
	t.Parallel()
	f := newDraftEditing(t)
	edits := draftEdits(t, f)
	for _, edit := range edits {
		readDraftEditReceipt(t, f.edit(t, edit, "enable-"+edit.part, f.draft(t).Revision))
	}
	before := f.draft(t)

	tried := 0
	for _, edit := range append(edits, disablingEdits(edits)...) {
		for path, body := range incompleteBodies(t, edit.body(before.Revision)) {
			// Text edits name only what they change.
			if edit.part == "text" && !strings.HasPrefix(path, "expected_revision") {
				continue
			}
			tried++
			response := f.send(t, edit.method, "/api/v1/exams/"+f.examID+edit.path, fmt.Sprintf("incomplete-%d", tried), body)
			assert.Equal(t, http.StatusBadRequest, response.Code, "%s without %s: %s", edit.name, path, response.Body.String())
		}
	}
	require.Greater(t, tried, 100)
	require.Equal(t, before, f.draft(t))

	// The same policies can still be turned off by saying so.
	for _, edit := range disablingEdits(edits) {
		revision := f.draft(t).Revision
		readDraftEditReceipt(t, f.edit(t, edit, "disable-"+edit.part, revision))
		after := f.draft(t)
		require.Equal(t, revision+1, after.Revision, edit.name)
		require.NotEqual(t, before.parts()[edit.part], after.parts()[edit.part], edit.name)
	}
}

// incompleteBodies is the request with each member, at any depth, missing in
// turn and null in turn.
func incompleteBodies(t *testing.T, body string) map[string]string {
	t.Helper()
	bodies := map[string]string{}
	var document any
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	require.NoError(t, decoder.Decode(&document))
	record := func(path string) {
		encoded, err := json.Marshal(document)
		require.NoError(t, err)
		bodies[path] = string(encoded)
	}
	var walk func(node any, path string)
	walk = func(node any, path string) {
		switch node := node.(type) {
		case map[string]any:
			for _, name := range slices.Collect(maps.Keys(node)) {
				value, at := node[name], strings.TrimPrefix(path+"."+name, ".")
				delete(node, name)
				record(at)
				node[name] = nil
				record(at + " (null)")
				node[name] = value
				walk(value, at)
			}
		case []any:
			for i, value := range node {
				walk(value, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}
	walk(document, "")
	return bodies
}
