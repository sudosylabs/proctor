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

// editExamDraft submits one change under a key of its own, as an exam's
// manager. The same key and change is a replay.
func editExamDraft(
	t *testing.T, ctx context.Context, ss store.Store,
	examID model.ExamID, actorID model.UserID, expectedRevision int64, change model.ExamDraftChange, key string,
) (*store.ExamDraftEditReceipt, error) {
	t.Helper()
	edit := newExamDraftEdit(t, ctx, ss, examID, actorID, expectedRevision, change)
	return ss.ExamAuthoring().EditDraft(ctx, edit, examCommand(actorID, "exam.draft.edit", key, key))
}

// newExamDraftEdit is an edit with its audit attempt begun, by an actor who
// holds every grant that editing needs. Whether they are also one of the exam's
// managers is up to the caller.
func newExamDraftEdit(
	t *testing.T, ctx context.Context, ss store.Store,
	examID model.ExamID, actorID model.UserID, expectedRevision int64, change model.ExamDraftChange,
) *store.ExamDraftEdit {
	t.Helper()
	exam, err := ss.ExamAuthoring().Resolve(ctx, examID)
	require.NoError(t, err)
	audit := saveExamSittingAudit(t, ctx, ss, actorID, examID, exam.AcademicUnitID)
	return &store.ExamDraftEdit{ExamID: examID, Principal: examAuthorPrincipal(t, ctx, ss, actorID, exam.AcademicUnitID),
		Action: model.ActionExamManage, ExpectedRevision: expectedRevision, Change: change, AuditEventID: audit.ID}
}

// examAuthorPrincipal signs the user in as a current member of the unit whose
// role allows managing its exams, also by override.
func examAuthorPrincipal(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID, unitID model.AcademicUnitID) model.Principal {
	t.Helper()
	now := DatabaseNow(t, ss)
	currentUnitMember(t, ctx, ss, userID, unitID)
	role, err := SaveRole(ctx, ss, &model.Role{Name: "author-" + model.NewRoleID().String(), DisplayName: "Exam author",
		Permissions: []string{string(model.ActionExamManage), string(model.ActionExamManageOverride)}})
	require.NoError(t, err)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: userID, RoleID: role.ID,
		ScopeType: model.RoleScopeAcademicUnit, ScopeID: unitID.String(), StartsAt: now.Add(-time.Minute)})
	require.NoError(t, err)
	// Suites move the store's clock ahead. A session records its start by this
	// machine's clock, but the store decides whether it has expired.
	session, credentials, _ := newSessionAt(userID.String(), now)
	session.AuthenticatedAt = model.NowUTC()
	if now.Before(session.AuthenticatedAt) {
		session.AuthenticatedAt = now
	}
	session.LastActivityAt = session.AuthenticatedAt
	session, credentials, err = SaveSession(ctx, ss, testSessionCreation(t, ctx, ss, session, credentials, 10))
	require.NoError(t, err)
	return model.Principal{UserID: userID, SessionID: session.ID, CredentialID: model.PrincipalCredentialID(credentials[0].ID),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password", AuthenticationStrength: session.AuthenticationStrength,
		AuthenticatedAt: session.AuthenticatedAt, ClientType: session.ClientType}
}

// currentUnitMember returns the user's current membership of the unit, and
// makes them a member if they have none.
func currentUnitMember(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID, unitID model.AcademicUnitID) *model.AcademicUnitMember {
	t.Helper()
	now := DatabaseNow(t, ss)
	memberships, err := ss.AcademicUnitMember().ListActiveByUser(ctx, userID, now)
	require.NoError(t, err)
	for _, membership := range memberships {
		if membership.AcademicUnitID == unitID {
			return membership
		}
	}
	membership, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{AcademicUnitID: unitID, UserID: userID, StartsAt: now.Add(-time.Minute)})
	require.NoError(t, err)
	return membership
}

// examDraftFixture is one active exam at draft revision 1.
type examDraftFixture struct {
	ss      store.Store
	examID  model.ExamID
	manager *model.User
}

func newExamDraftFixture(t *testing.T, ss store.Store, name string) examDraftFixture {
	t.Helper()
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", name)
	manager := saveUser(t, ctx, ss)
	created := createCatalogExam(t, ctx, ss, unit.ID, manager.ID, DatabaseNow(t, ss), name)
	return examDraftFixture{ss: ss, examID: created.Value.Exam.ID, manager: manager}
}

func (f examDraftFixture) draft(t *testing.T) model.ExamDraft {
	t.Helper()
	current, err := f.ss.ExamAuthoring().Get(context.Background(), f.examID, f.manager.ID)
	require.NoError(t, err)
	return *current.Draft
}

func (f examDraftFixture) audit(t *testing.T, id model.AuditEventID) (*model.AuditEvent, map[string]any) {
	t.Helper()
	event, err := f.ss.Audit().Get(context.Background(), id)
	require.NoError(t, err)
	var result map[string]any
	if len(event.Result) > 0 {
		require.NoError(t, json.Unmarshal(event.Result, &result))
	}
	return event, result
}

func testExamDraftEdit(t *testing.T, ss store.Store) {
	t.Run("EveryKindOfChange", func(t *testing.T) { testExamDraftEditEveryKind(t, ss) })
	t.Run("UnchangedSubmission", func(t *testing.T) { testExamDraftEditUnchanged(t, ss) })
	t.Run("Replay", func(t *testing.T) { testExamDraftEditReplay(t, ss) })
	t.Run("Refusals", func(t *testing.T) { testExamDraftEditRefusals(t, ss) })
	t.Run("Authority", func(t *testing.T) { testExamDraftEditAuthority(t, ss) })
	t.Run("LongestInstructions", func(t *testing.T) { testExamDraftEditLongestInstructions(t, ss) })
	t.Run("CommitsWhollyOrNotAtAll", func(t *testing.T) { testExamDraftEditAtomicity(t, ss) })
}

// Execution and assistant policies name stored profiles; the profile suites
// cover their edits.
func testExamDraftEditEveryKind(t *testing.T, ss store.Store) {
	ctx := context.Background()
	f := newExamDraftFixture(t, ss, "draft-edit-kinds")
	editor := saveUser(t, ctx, ss)
	title, cleared := "Distributed Systems", ""
	focus := model.FocusLossPolicy{MinimumDuration: 500 * time.Millisecond, IncidentCount: 100, Window: 4 * time.Hour,
		Outcome: model.IntegrityOutcomeFlagAndSuspend}
	help := model.HelpPolicy{Enabled: true, Requests: 3}
	native := model.DefaultNativeSecurityPolicy()
	require.NoError(t, json.Unmarshal([]byte(`{"id":"interactive_session","mode":"observe","outcome":"flag"}`), &native.Families[1]))
	browser, err := model.NewBrowserPolicy(true, "start", []model.BrowserPolicyRule{{RuleID: "start", Label: "Exam portal",
		Origin: "http://institution.example:8080", PathPrefix: "/exam", HostMatch: model.BrowserPolicyHostExact,
		BlockedNavigationOutcome: model.BrowserPolicyBlockedNavigationIntegrityEvidence, InstitutionHTTPException: true}})
	require.NoError(t, err)

	created := f.draft(t)
	require.Equal(t, f.manager.ID, created.UpdatedByUserID, "a new draft names its creator")
	want := created
	for _, step := range []struct {
		change model.ExamDraftChange
		expect func()
	}{
		{model.ExamDraftText{Title: &title, InstructionsMarkdown: &cleared}, func() { want.Title, want.InstructionsMarkdown = title, "" }},
		{focus, func() { want.Policy.FocusLoss = focus }},
		{help, func() { want.Policy.Help = help }},
		{native, func() { want.Policy.Native = native }},
		{browser, func() { want.BrowserPolicy = browser }},
	} {
		edit := newExamDraftEdit(t, ctx, ss, f.examID, editor.ID, want.Revision, step.change)
		edit.Action = model.ActionExamManageOverride
		receipt, editErr := ss.ExamAuthoring().EditDraft(ctx, edit, examCommand(editor.ID, "exam.draft.edit", edit.AuditEventID.String(), "kinds"))
		require.NoError(t, editErr)
		require.True(t, receipt.Changed)
		require.False(t, receipt.Replayed)
		require.False(t, receipt.UpdatedAt.Before(want.UpdatedAt))

		step.expect()
		want.Revision++
		want.UpdatedAt, want.UpdatedByUserID = receipt.UpdatedAt, editor.ID
		require.Equal(t, want.Revision, receipt.Revision)
		require.Equal(t, want, f.draft(t), "the edit changed only its own part, and names its editor")
		event, result := f.audit(t, edit.AuditEventID)
		require.Equal(t, model.AuditStatusSuccess, event.Status)
		require.Equal(t, map[string]any{"exam_id": f.examID.String(), "draft_revision": float64(want.Revision)}, result)
	}
}

func testExamDraftEditUnchanged(t *testing.T, ss store.Store) {
	ctx := context.Background()
	f := newExamDraftFixture(t, ss, "draft-edit-unchanged")
	before := f.draft(t)
	title := before.Title
	edit := newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, 1, model.ExamDraftText{Title: &title})
	command := examCommand(f.manager.ID, "exam.draft.edit", "unchanged", "unchanged")
	receipt, err := ss.ExamAuthoring().EditDraft(ctx, edit, command)
	require.NoError(t, err)
	require.Equal(t, &store.ExamDraftEditReceipt{Revision: 1, UpdatedAt: before.UpdatedAt}, receipt)
	require.Equal(t, before, f.draft(t))
	event, result := f.audit(t, edit.AuditEventID)
	require.Equal(t, model.AuditStatusSuccess, event.Status)
	require.Equal(t, true, result["no_op"])
	require.Equal(t, float64(1), result["draft_revision"])

	// Its replay still says it changed nothing, after someone else's edit too.
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 1, model.HelpPolicy{Enabled: true, Requests: 1}, "in-between")
	require.NoError(t, err)
	again := newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, 1, model.ExamDraftText{Title: &title})
	replayed, err := ss.ExamAuthoring().EditDraft(ctx, again, command)
	require.NoError(t, err)
	require.Equal(t, &store.ExamDraftEditReceipt{Revision: 1, UpdatedAt: before.UpdatedAt, Replayed: true}, replayed)
	_, result = f.audit(t, again.AuditEventID)
	require.Equal(t, true, result["no_op"])
	require.Equal(t, true, result["idempotency_replayed"])
}

func testExamDraftEditReplay(t *testing.T, ss store.Store) {
	ctx := context.Background()
	f := newExamDraftFixture(t, ss, "draft-edit-replay")
	help := model.HelpPolicy{Enabled: true, Requests: 3}
	command := examCommand(f.manager.ID, "exam.draft.edit", "replay", "replay")
	original := newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, 1, help)
	first, err := ss.ExamAuthoring().EditDraft(ctx, original, command)
	require.NoError(t, err)
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 2, model.HelpPolicy{}, "later")
	require.NoError(t, err)
	later := f.draft(t)

	again := newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, 1, help)
	replayed, err := ss.ExamAuthoring().EditDraft(ctx, again, command)
	require.NoError(t, err)
	want := *first
	want.Replayed = true
	require.Equal(t, &want, replayed)
	require.Equal(t, later, f.draft(t), "the replay did not touch the draft")
	event, result := f.audit(t, again.AuditEventID)
	require.Equal(t, model.AuditStatusSuccess, event.Status)
	require.Equal(t, map[string]any{"exam_id": f.examID.String(), "draft_revision": float64(2), "idempotency_replayed": true,
		"original_audit_event_id": original.AuditEventID.String()}, result)

	different := examCommand(f.manager.ID, "exam.draft.edit", "replay", "another request")
	_, err = ss.ExamAuthoring().EditDraft(ctx, newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, 3, help), different)
	var conflict *store.ErrIdempotencyConflict
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, later, f.draft(t))
}

func testExamDraftEditRefusals(t *testing.T, ss store.Store) {
	ctx := context.Background()
	f := newExamDraftFixture(t, ss, "draft-edit-refusals")
	outsider := saveUser(t, ctx, ss)
	help := model.HelpPolicy{Enabled: true, Requests: 3}
	_, err := editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 1, help, "accepted")
	require.NoError(t, err)
	before := f.draft(t)

	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 1, help, "stale-unchanged")
	requireConflictConstraint(t, err, "exam_draft_revision")
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 1, model.HelpPolicy{}, "stale")
	requireConflictConstraint(t, err, "exam_draft_revision")
	_, err = editExamDraft(t, ctx, ss, f.examID, outsider.ID, 2, model.HelpPolicy{}, "outsider")
	requireConflictConstraint(t, err, "authority")
	var invalid *store.ErrInvalidInput
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 2, model.HelpPolicy{Enabled: true}, "invalid")
	require.ErrorAs(t, err, &invalid)
	// A pointer satisfies the interface too, but names no known kind of change.
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 2, &model.ExecutionPolicy{Enabled: true,
		Profile: model.NewEnvironmentProfileID(), Terminals: 1}, "unknown-kind")
	require.ErrorContains(t, err, "unknown change")
	batched := examCommand(f.manager.ID, "exam.draft.edit", "batched", "batched")
	batched.Batch = &store.CommandBatch{GroupDigest: batched.KeyDigest}
	_, err = ss.ExamAuthoring().EditDraft(ctx, newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, 2, model.HelpPolicy{}), batched)
	require.ErrorAs(t, err, &invalid, "a command whose batch would be ignored")
	require.Equal(t, before, f.draft(t))

	exam, err := ss.ExamAuthoring().Resolve(ctx, f.examID)
	require.NoError(t, err)
	audit := saveExamSittingAudit(t, ctx, ss, f.manager.ID, f.examID, exam.AcademicUnitID)
	at := DatabaseNow(t, ss)
	_, err = ss.ExamAuthoring().Archive(ctx, &store.ExamArchive{ExamID: f.examID, ActorUserID: f.manager.ID, ExpectedRevision: exam.Revision,
		At: at, AuditEventID: audit.ID, AuditAt: at}, examCommand(f.manager.ID, "exam.archive", "draft-edit-archive", "draft-edit-archive"))
	require.NoError(t, err)
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 2, help, "archived-unchanged")
	requireConflictConstraint(t, err, "exam_archived")
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 1, help, "archived-stale")
	requireConflictConstraint(t, err, "exam_archived")

	replayed, err := editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 1, help, "accepted")
	require.NoError(t, err, "archiving does not undo an edit that was accepted")
	require.True(t, replayed.Replayed)
}

// The store takes the application's word for which action was authorized, but
// not for its being allowed.
func testExamDraftEditAuthority(t *testing.T, ss store.Store) {
	ctx := context.Background()
	f := newExamDraftFixture(t, ss, "draft-edit-authority")
	exam, err := ss.ExamAuthoring().Resolve(ctx, f.examID)
	require.NoError(t, err)
	before := f.draft(t)
	stranger := saveUser(t, ctx, ss)
	try := func(principal model.Principal, action model.Action, key string) error {
		edit := newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, f.draft(t).Revision, model.HelpPolicy{Enabled: true, Requests: 3})
		edit.Principal, edit.Action = principal, action
		_, editErr := ss.ExamAuthoring().EditDraft(ctx, edit, examCommand(principal.UserID, "exam.draft.edit", key, key))
		return editErr
	}
	token := func(ceiling model.AcademicUnitID, actions ...model.Action) model.Principal {
		return commandAuthorityTokenPrincipal(t, ctx, ss, f.manager, actions, ceiling)
	}
	elsewhere := saveAcademicUnit(t, ctx, ss, saveInstitution(t, ctx, ss).ID.String(), "", "draft-edit-elsewhere")

	// Signed in, but with no role.
	requireCommandAuthorityRefused(t, try(saveRecordsPrincipal(t, ctx, ss, stranger.ID, false), model.ActionExamManageOverride, "no-grant"))
	var invalid *store.ErrInvalidInput
	require.ErrorAs(t, try(token("", model.ActionExamView), model.ActionExamView, "other-action"), &invalid)
	requireConflictConstraint(t, try(token("", model.ActionExamView), model.ActionExamManage, "token-scope"), "credential_scope")
	requireCommandAuthorityRefused(t, try(token(elsewhere.ID, model.ActionExamManage), model.ActionExamManage, "token-ceiling"))
	require.Equal(t, before, f.draft(t))
	require.NoError(t, try(token(exam.AcademicUnitID, model.ActionExamManage), model.ActionExamManage, "token"))
}

func testExamDraftEditLongestInstructions(t *testing.T, ss store.Store) {
	ctx := context.Background()
	f := newExamDraftFixture(t, ss, "draft-edit-longest")
	longest := strings.Repeat(`"`, model.ExamInstructionsMarkdownMaxBytes)
	_, err := editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 1, model.ExamDraftText{InstructionsMarkdown: &longest}, "longest")
	require.NoError(t, err)
	require.Equal(t, longest, f.draft(t).InstructionsMarkdown)
	_, err = editExamDraft(t, ctx, ss, f.examID, f.manager.ID, 2, model.HelpPolicy{Enabled: true, Requests: 1}, "beside-longest")
	require.NoError(t, err)
}

// An edit whose audit cannot complete leaves neither a change nor a receipt:
// the same command is then new, not a replay.
func testExamDraftEditAtomicity(t *testing.T, ss store.Store) {
	ctx := context.Background()
	f := newExamDraftFixture(t, ss, "draft-edit-atomicity")
	before := f.draft(t)
	edit := newExamDraftEdit(t, ctx, ss, f.examID, f.manager.ID, 1, model.HelpPolicy{Enabled: true, Requests: 3})
	command := examCommand(f.manager.ID, "exam.draft.edit", "atomic", "atomic")
	missing := *edit
	missing.AuditEventID = model.NewAuditEventID()
	_, err := ss.ExamAuthoring().EditDraft(ctx, &missing, command)
	require.Error(t, err)
	require.Equal(t, before, f.draft(t))

	receipt, err := ss.ExamAuthoring().EditDraft(ctx, edit, command)
	require.NoError(t, err)
	require.False(t, receipt.Replayed)
	require.Equal(t, int64(2), receipt.Revision)
}
