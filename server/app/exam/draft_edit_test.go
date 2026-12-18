// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// newDraftEditFixture is an exam whose manager is the caller, and a Store that
// accepts the edit as revision 2.
func newDraftEditFixture(t *testing.T, actions ...model.Action) authoringFixture {
	t.Helper()
	fixture := newAuthoringFixture(t, actions...)
	fixture.persistence.actorIsManager = true
	fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
	fixture.persistence.draftReceipt = &store.ExamDraftEditReceipt{Revision: 2, UpdatedAt: authoringNow(), Changed: true}
	return fixture
}

func (f authoringFixture) editDraft(change model.ExamDraftChange) (EditedDraft, error) {
	return f.service.EditDraft(context.Background(), f.inv, EditDraftCommand{
		ExamID: f.examID, ExpectedDraftRevision: 1, Change: change, IdempotencyKey: "test-key",
	})
}

// Every kind of change runs the same use case. What differs is how it is named
// and what the audit and the idempotency fingerprint say about it.
func TestEditDraftRecordsEveryKindOfChange(t *testing.T) {
	t.Parallel()
	title, instructions := "Distributed Systems", "Use **Go** and submit all files."
	environment, profile := model.NewEnvironmentProfileID(), model.NewAssistantProfileID()
	assistant := model.DefaultAssistantPolicy()
	assistant.Enabled, assistant.ProfileID, assistant.Level = true, profile, model.AssistantLevelTutor
	assistant.Budgets = model.AssistantBudgets{Turns: 10, InputTokens: 10000, OutputTokens: 1000, CommandTimeoutSeconds: 60}
	assistantDocument, err := model.EncodeAssistantPolicy(assistant)
	require.NoError(t, err)
	browser, err := model.NewBrowserPolicy(true, "start", []model.BrowserPolicyRule{{RuleID: "start", Origin: "http://institution.example",
		PathPrefix: "/", HostMatch: model.BrowserPolicyHostExact, BlockedNavigationOutcome: model.BrowserPolicyBlockedNavigationRecord, InstitutionHTTPException: true}})
	require.NoError(t, err)
	browserDocument, err := model.EncodeBrowserPolicy(browser)
	require.NoError(t, err)
	native := model.DefaultNativeSecurityPolicy()
	nativeDocument, err := json.Marshal(native)
	require.NoError(t, err)

	for _, test := range []struct {
		operation      string
		auditOperation string
		change         model.ExamDraftChange
		document       string
		audited        map[string]any
	}{
		{"exam.draft.text.edit", "edit_draft_text", model.ExamDraftText{Title: &title, InstructionsMarkdown: &instructions},
			`{"title":"Distributed Systems","instructions_markdown":"Use **Go** and submit all files."}`, nil},
		{"exam.draft.focus_loss.configure", "configure_draft_focus_loss", model.FocusLossPolicy{MinimumDuration: 500 * time.Millisecond, IncidentCount: 100,
			Window: 4 * time.Hour, Outcome: model.IntegrityOutcomeFlagAndSuspend},
			`{"enabled":false,"minimum_duration_milliseconds":500,"incident_count":100,"window_milliseconds":14400000,"outcome":"flag_and_suspend"}`, nil},
		{"exam.draft.help.configure", "configure_draft_help", model.HelpPolicy{Enabled: true, Requests: 3}, `{"enabled":true,"requests":3}`,
			map[string]any{"help_enabled": true, "help_requests": int64(3)}},
		{"exam.draft.execution.configure", "configure_draft_execution", model.ExecutionPolicy{Enabled: true, Profile: environment, RecordInput: true, Terminals: 2,
			Preview: model.PreviewPolicy{Enabled: true, Ports: []model.PortRange{{From: 3000, To: 3000}}}},
			fmt.Sprintf(`{"enabled":true,"profile_id":%q,"record_input":true,"terminals":2,"preview":{"enabled":true,"ports":[{"from":3000,"to":3000}]}}`, environment),
			map[string]any{"execution_enabled": true}},
		{"exam.draft.assistant.configure", "configure_draft_assistant", assistant, string(assistantDocument), map[string]any{"assistant_enabled": true}},
		{"exam.draft.native_policy.configure", "configure_draft_native_policy", native, string(nativeDocument), nil},
		{"exam.draft.browser_policy.configure", "configure_draft_browser_policy", browser, string(browserDocument), map[string]any{"browser_policy_enabled": true}},
	} {
		t.Run(test.operation, func(t *testing.T) {
			t.Parallel()
			fixture := newDraftEditFixture(t)
			edited, editErr := fixture.editDraft(test.change)
			require.NoError(t, editErr)
			require.Equal(t, EditedDraft{ExamID: fixture.examID, Revision: 2, UpdatedAt: authoringNow(), Changed: true}, edited)
			require.Equal(t, &store.ExamDraftEdit{ExamID: fixture.examID, Authority: store.ExamAuthority{Principal: fixture.inv.Principal(), Action: model.ActionExamManage}, ExpectedRevision: 1,
				Change: test.change, AuditEventID: fixture.onlyAttempt(t).ID}, fixture.persistence.draftEdit)

			// Equality also shows that no authored text or profile is audited.
			audited := map[string]any{"exam_id": fixture.examID.String(), "expected_draft_revision": int64(1)}
			for name, value := range test.audited {
				audited[name] = value
			}
			require.Equal(t, audited, fixture.attemptValue(t))
			var attempt struct {
				Operation string `json:"operation"`
			}
			require.NoError(t, json.Unmarshal(fixture.onlyAttempt(t).Parameters, &attempt))
			require.Equal(t, test.auditOperation, attempt.Operation)
			require.Equal(t, test.operation, fixture.persistence.idempotency.Operation)
			assertStoreIdempotency(t, fixture.persistence.idempotency, fixture.userID, test.operation, "test-key",
				fmt.Sprintf(`{"exam_id":%q,"expected_draft_revision":1,"change":%s}`, fixture.examID, test.document))
			require.Equal(t, []realtimetest.Call{draftUpdated(t, fixture.examID, 2)}, fixture.publisher.Calls())
			require.Equal(t, []string{"store.access", "membership", "grants", "decision:exam.manage:success",
				"audit-begin:exam.manage", "store.edit_draft", "effect.updated"}, *fixture.order)
		})
	}
}

func TestEditDraftPublishesOnlyAnEditThatChangedTheDraft(t *testing.T) {
	t.Parallel()
	for name, receipt := range map[string]store.ExamDraftEditReceipt{
		"unchanged":           {Revision: 1, UpdatedAt: authoringNow()},
		"replayed":            {Revision: 2, UpdatedAt: authoringNow(), Changed: true, Replayed: true},
		"unchanged, replayed": {Revision: 1, UpdatedAt: authoringNow(), Replayed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newDraftEditFixture(t)
			fixture.persistence.draftReceipt = &receipt
			edited, err := fixture.editDraft(model.HelpPolicy{Enabled: true, Requests: 3})
			require.NoError(t, err)
			require.Equal(t, EditedDraft{ExamID: fixture.examID, Revision: receipt.Revision, UpdatedAt: receipt.UpdatedAt, Changed: receipt.Changed}, edited)
			require.NotNil(t, fixture.persistence.draftEdit)
			require.Empty(t, fixture.publisher.Calls())
		})
	}
}

func TestEditDraftRecordsWhyTheStoreRefused(t *testing.T) {
	t.Parallel()
	for want, refusal := range map[string]error{
		"exam.archived":                   store.NewErrConflict("exam", "exam_archived", nil),
		"exam.draft.revision_conflict":    store.NewErrConflict("exam_draft", "exam_draft_revision", nil),
		"exam.execution.profile_unusable": store.NewErrConflict("exam_draft", "environment_profile_unusable", nil),
		"exam.assistant.profile_unusable": store.NewErrConflict("exam_draft", "assistant_profile_unusable", nil),
		"exam.unavailable":                errors.New("connection lost"),
	} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			fixture := newDraftEditFixture(t)
			fixture.persistence.draftEditErr = refusal
			_, err := fixture.editDraft(model.HelpPolicy{Enabled: true, Requests: 3})
			require.Equal(t, want, apperror.CodeOf(err, ""))
			require.Equal(t, want, fixture.failedCode(t))
			require.Empty(t, fixture.publisher.Calls())
		})
	}
}

func TestEditDraftRefusesAnInvalidChangeBeforeAnythingElse(t *testing.T) {
	t.Parallel()
	untitled := ""
	native := model.DefaultNativeSecurityPolicy()
	native.BaselineID = "disabled"
	foreign, err := model.NewBrowserPolicy(true, "start", []model.BrowserPolicyRule{{RuleID: "start", Origin: "http://unrelated.example",
		PathPrefix: "/", HostMatch: model.BrowserPolicyHostExact, BlockedNavigationOutcome: model.BrowserPolicyBlockedNavigationRecord, InstitutionHTTPException: true}})
	require.NoError(t, err)
	otherPort := foreign.Clone()
	otherPort.Rules[0].Origin = "http://institution.example:8080"
	for name, change := range map[string]model.ExamDraftChange{
		"text naming nothing":           model.ExamDraftText{},
		"empty title":                   model.ExamDraftText{Title: &untitled},
		"focus loss without a rule":     model.FocusLossPolicy{},
		"help without requests":         model.HelpPolicy{Enabled: true},
		"help with too many requests":   model.HelpPolicy{Enabled: true, Requests: model.HelpPolicyMaximumRequests + 1},
		"help disabled with requests":   model.HelpPolicy{Requests: 2},
		"execution without a profile":   model.ExecutionPolicy{Enabled: true, Terminals: 1},
		"assistant without a profile":   model.AssistantPolicy{Enabled: true},
		"native without its baseline":   native,
		"another site's HTTP exception": foreign,
		"another port's HTTP exception": otherPort,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newDraftEditFixture(t)
			_, editErr := fixture.editDraft(change)
			require.Equal(t, "exam.invalid", apperror.CodeOf(editErr, ""))
			require.Empty(t, *fixture.order)
		})
	}
}

// Only a kind someone forgot to describe gets here, so it is the server's
// failure and not the caller's.
func TestEditDraftFailsOnAChangeNobodyDescribed(t *testing.T) {
	t.Parallel()
	for _, change := range []model.ExamDraftChange{nil, &model.HelpPolicy{Enabled: true, Requests: 3}} {
		fixture := newDraftEditFixture(t)
		_, err := fixture.editDraft(change)
		require.Equal(t, "exam.unavailable", apperror.CodeOf(err, ""))
		require.ErrorContains(t, errors.Unwrap(err), "unknown change")
		require.Empty(t, *fixture.order)
	}
}

func TestEditDraftUsesTheOverrideOnlyForSomeoneWhoIsNotAManager(t *testing.T) {
	t.Parallel()
	outsider := newDraftEditFixture(t)
	outsider.persistence.actorIsManager = false
	_, err := outsider.editDraft(model.HelpPolicy{Enabled: true, Requests: 2})
	require.NoError(t, err)
	require.Equal(t, model.ActionExamManageOverride, outsider.persistence.draftEdit.Authority.Action)
	require.Equal(t, []string{decided(model.ActionExamManageOverride, outsider.examResource(), model.AuditStatusSuccess)}, outsider.decisions())

	// A manager needs exam.manage; holding the override does not stand in.
	manager := newDraftEditFixture(t, model.ActionExamManageOverride)
	_, err = manager.editDraft(model.HelpPolicy{Enabled: true, Requests: 2})
	require.Equal(t, "resource.not_found", apperror.CodeOf(err, ""))
	require.Nil(t, manager.persistence.draftEdit)
	require.Empty(t, manager.access.Audits.Attempts())
}
