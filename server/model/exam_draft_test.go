// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var draftEditedAt = time.Date(2026, 9, 4, 12, 0, 0, 123456000, time.UTC)

func editableDraft(t *testing.T) *ExamDraft {
	t.Helper()
	draft, err := NewExamDraft(NewExamID(), "Systems", "Use **Go**.", DefaultExamPolicySet(), NewUserID(), draftEditedAt)
	require.NoError(t, err)
	return draft
}

// draftChanges is one valid change of every kind, each different from what
// editableDraft holds.
func draftChanges(t *testing.T) map[string]ExamDraftChange {
	t.Helper()
	title := "  Distributed Systems  "
	text := NewExamDraftText(&title, nil)
	native := DefaultNativeSecurityPolicy()
	require.NoError(t, json.Unmarshal([]byte(`{"id":"interactive_session","mode":"observe","outcome":"flag"}`), &native.Families[1]))
	browser, err := NewBrowserPolicy(true, "docs", []BrowserPolicyRule{{RuleID: "docs", Origin: "https://docs.example.edu",
		PathPrefix: "/", HostMatch: BrowserPolicyHostExact, BlockedNavigationOutcome: BrowserPolicyBlockedNavigationRecord}})
	require.NoError(t, err)
	return map[string]ExamDraftChange{
		"text": text,
		"focus loss": FocusLossPolicy{MinimumDuration: 500 * time.Millisecond, IncidentCount: 1, Window: 10 * time.Second,
			Outcome: IntegrityOutcomeFlag},
		"help":      HelpPolicy{Enabled: true, Requests: 3},
		"execution": ExecutionPolicy{Enabled: true, Profile: NewEnvironmentProfileID(), Terminals: 2},
		"assistant": AssistantPolicy{Enabled: true, ProfileID: NewAssistantProfileID(), Level: AssistantLevelTutor,
			Approvals: AssistantApprovalAlwaysAsk, Budgets: AssistantBudgets{Turns: 10, InputTokens: 1000, OutputTokens: 1000, CommandTimeoutSeconds: 60}},
		"native":  native,
		"browser": browser,
	}
}

func TestExamDraftEditRecordsWhoChangedItAndWhen(t *testing.T) {
	t.Parallel()
	for name, change := range draftChanges(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			draft, editor := editableDraft(t), NewUserID()
			changed, err := draft.Edit(change, editor, draftEditedAt.Add(time.Minute))
			require.NoError(t, err)
			require.True(t, changed)
			require.Equal(t, int64(2), draft.Revision)
			require.Equal(t, editor, draft.UpdatedByUserID)
			require.Equal(t, draftEditedAt.Add(time.Minute), draft.UpdatedAt)

			// The same change again is accepted and leaves no trace.
			before := *draft
			changed, err = draft.Edit(change, NewUserID(), draftEditedAt.Add(time.Hour))
			require.NoError(t, err)
			require.False(t, changed)
			require.Equal(t, before, *draft)
		})
	}
}

func TestExamDraftEditNeverMovesTheDraftBackInTime(t *testing.T) {
	t.Parallel()
	draft := editableDraft(t)
	changed, err := draft.Edit(HelpPolicy{Enabled: true, Requests: 1}, NewUserID(), draftEditedAt.Add(-time.Hour))
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, int64(2), draft.Revision)
	require.Equal(t, draftEditedAt, draft.UpdatedAt)
}

func TestExamDraftEditRefusesAnInvalidChangeAndKeepsTheDraft(t *testing.T) {
	t.Parallel()
	blank, tooLong := "", strings.Repeat("x", ExamInstructionsMarkdownMaxBytes+1)
	agent := draftChanges(t)["assistant"].(AssistantPolicy)
	agent.Level = AssistantLevelAgent
	for name, change := range map[string]ExamDraftChange{
		"no change":                    nil,
		"no text":                      ExamDraftText{},
		"blank title":                  ExamDraftText{Title: &blank},
		"instructions over the limit":  ExamDraftText{InstructionsMarkdown: &tooLong},
		"help with no requests":        HelpPolicy{Enabled: true},
		"browser policy with no rules": BrowserPolicy{Enabled: true, StartRuleID: "docs"},
		"execution with no profile":    ExecutionPolicy{Enabled: true, Terminals: 1},
		"agent while execution is off": agent,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			draft := editableDraft(t)
			before := *draft
			changed, err := draft.Edit(change, NewUserID(), draftEditedAt.Add(time.Minute))
			require.Error(t, err)
			require.False(t, changed)
			require.Equal(t, before, *draft)
		})
	}
}

func TestNewExamDraftTextKeepsWhatWasLeftOut(t *testing.T) {
	t.Parallel()
	title, cleared, invalid := "  Distributed Systems ", "", string([]byte{0xff})
	text := NewExamDraftText(&title, nil)
	require.Equal(t, "Distributed Systems", *text.Title)
	require.Nil(t, text.InstructionsMarkdown)

	draft := editableDraft(t)
	text = NewExamDraftText(nil, &cleared)
	_, err := draft.Edit(text, NewUserID(), draftEditedAt)
	require.NoError(t, err)
	require.Equal(t, "Systems", draft.Title, "a title left out stays")
	require.Empty(t, draft.InstructionsMarkdown, "empty instructions clear them")

	require.Error(t, NewExamDraftText(&invalid, nil).Validate())
	require.Error(t, NewExamDraftText(nil, &invalid).Validate())
}

func TestFocusLossPolicyBounds(t *testing.T) {
	t.Parallel()
	for name, policy := range map[string]FocusLossPolicy{
		"minimums": {MinimumDuration: 500 * time.Millisecond, IncidentCount: 1, Window: 10 * time.Second, Outcome: IntegrityOutcomeFlag},
		"maximums": {Enabled: true, MinimumDuration: 5 * time.Minute, IncidentCount: 100, Window: 4 * time.Hour, Outcome: IntegrityOutcomeFlagAndSuspend},
	} {
		require.NoError(t, policy.Validate(), name)
	}
	valid := FocusLossPolicy{Enabled: true, MinimumDuration: time.Second, IncidentCount: 1, Window: 10 * time.Second, Outcome: IntegrityOutcomeFlag}
	require.NoError(t, valid.Validate())
	for name, breakIt := range map[string]func(*FocusLossPolicy){
		"short minimum":          func(p *FocusLossPolicy) { p.MinimumDuration = 499 * time.Millisecond },
		"long minimum":           func(p *FocusLossPolicy) { p.MinimumDuration = 5*time.Minute + time.Millisecond; p.Window = time.Hour },
		"partial millisecond":    func(p *FocusLossPolicy) { p.MinimumDuration += time.Microsecond },
		"no incidents":           func(p *FocusLossPolicy) { p.IncidentCount = 0 },
		"too many incidents":     func(p *FocusLossPolicy) { p.IncidentCount = 101 },
		"short window":           func(p *FocusLossPolicy) { p.Window -= time.Millisecond },
		"long window":            func(p *FocusLossPolicy) { p.Window = 4*time.Hour + time.Millisecond },
		"window under a minimum": func(p *FocusLossPolicy) { p.MinimumDuration = 20 * time.Second },
		"unknown outcome":        func(p *FocusLossPolicy) { p.Outcome = "warn_only" },
	} {
		policy := valid
		breakIt(&policy)
		require.Error(t, policy.Validate(), name)
		set := DefaultExamPolicySet()
		set.FocusLoss = policy
		require.Error(t, set.Validate(), "the policy set accepted: %s", name)
	}
}
