// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// ExamDraft is the one mutable authoring state of an exam. Published revisions
// are separate immutable snapshots.
type ExamDraft struct {
	ExamID               ExamID
	Title                string
	InstructionsMarkdown string
	Policy               ExamPolicySet
	BrowserPolicy        BrowserPolicy
	BaseRevisionID       ExamRevisionID
	UpdatedAt            time.Time
	// UpdatedByUserID is who made the latest change. The draft a Revision
	// freezes carries none.
	UpdatedByUserID UserID
	Revision        int64
}

func NewExamDraft(
	examID ExamID,
	title, instructionsMarkdown string,
	policy ExamPolicySet,
	createdBy UserID,
	at time.Time,
) (*ExamDraft, error) {
	draft := &ExamDraft{
		ExamID:               examID,
		Title:                strings.TrimSpace(title),
		InstructionsMarkdown: instructionsMarkdown,
		Policy:               policy.Clone(),
		BrowserPolicy:        DisabledBrowserPolicy(),
		UpdatedAt:            TimeUTC(at),
		UpdatedByUserID:      createdBy,
		Revision:             1,
	}
	if !createdBy.IsValid() {
		return nil, invalidModelError("NewExamDraft", "exam_draft", "updated_by_user_id", "must be a valid identifier", "")
	}
	if err := draft.Validate(); err != nil {
		return nil, err
	}

	return draft, nil
}

func (d *ExamDraft) Validate() error {
	const where = "ExamDraft.Validate"
	if d == nil {
		return invalidModelError(where, "exam_draft", "value", "is required", "")
	}
	if !d.ExamID.IsValid() {
		return invalidModelError(where, "exam_draft", "exam_id", "must be a valid identifier", "")
	}

	details := "exam_id=" + d.ExamID.String()
	if !validExamTitle(d.Title) {
		return invalidModelError(where, "exam_draft", "title", "must contain 1 to 200 Unicode characters", details)
	}

	if !validExamInstructions(d.InstructionsMarkdown) {
		return invalidModelError(where, "exam_draft", "instructions_markdown", "must be valid bounded UTF-8", details)
	}
	if !d.BaseRevisionID.IsZero() && !d.BaseRevisionID.IsValid() {
		return invalidModelError(where, "exam_draft", "base_revision_id", "must be empty or a valid identifier", details)
	}
	if d.UpdatedAt.IsZero() {
		return invalidModelError(where, "exam_draft", "updated_at", "must be set", details)
	}
	if !d.UpdatedByUserID.IsZero() && !d.UpdatedByUserID.IsValid() {
		return invalidModelError(where, "exam_draft", "updated_by_user_id", "must be empty or a valid identifier", details)
	}
	if d.Revision < 1 {
		return invalidModelError(where, "exam_draft", "revision", "must be positive", details)
	}
	if _, err := EncodeExamPolicySet(d.Policy); err != nil {
		return invalidModelError(where, "exam_draft", "", fmt.Sprintf("%s: policy", where), "").wrap(err)
	}

	browserPolicy := d.BrowserPolicy
	if err := browserPolicy.Validate(); err != nil {
		return invalidModelError(where, "exam_draft", "", fmt.Sprintf("%s: browser policy", where), "").wrap(err)
	}

	return nil
}

func validExamTitle(title string) bool {
	return title != "" &&
		utf8.ValidString(title) &&
		strings.TrimSpace(title) == title &&
		utf8.RuneCountInString(title) <= ExamTitleMaxRunes
}

func validExamInstructions(markdown string) bool {
	return utf8.ValidString(markdown) && len(markdown) <= ExamInstructionsMarkdownMaxBytes
}

// Edit makes one change to the draft and reports whether it changed anything.
// A change that does advances the revision and records who made it and when. A
// valid change to what the draft already says leaves the draft as it was,
// revision included, and so does a refused one.
func (d *ExamDraft) Edit(change ExamDraftChange, editor UserID, at time.Time) (bool, error) {
	const where = "ExamDraft.Edit"
	if d == nil || change == nil {
		return false, invalidModelError(where, "exam_draft", "change", "is required", "")
	}
	if !editor.IsValid() {
		return false, invalidModelError(where, "exam_draft", "updated_by_user_id", "must be a valid identifier", "")
	}
	if err := change.Validate(); err != nil {
		return false, err
	}

	edited := *d
	change.applyTo(&edited)
	if edited.sameContent(d) {
		return false, nil
	}

	edited.Revision++
	edited.UpdatedByUserID = editor
	// A clock that stepped back must not make the draft look older than the
	// edit before it.
	if at = TimeUTC(at); at.After(d.UpdatedAt) {
		edited.UpdatedAt = at
	}
	if err := edited.Validate(); err != nil {
		return false, err
	}
	*d = edited
	return true, nil
}

func (d *ExamDraft) sameContent(other *ExamDraft) bool {
	return d.Title == other.Title &&
		d.InstructionsMarkdown == other.InstructionsMarkdown &&
		d.Policy.Equal(other.Policy) &&
		d.BrowserPolicy.Equal(other.BrowserPolicy)
}

// ExamDraftChange replaces one separately edited part of a draft and leaves
// the rest alone. Validate judges the new part by itself; rules between parts
// belong to ExamPolicySet.Validate, and rules about stored records, such as
// whether a named profile is still usable, to the store.
//
// The connection loss policy is fixed, so there is no change for it.
//
// A new policy belongs to ExamPolicySet first, in its validation and its stored
// form. Drafts are compared by that form, so a policy missing from it would
// always look unchanged. To make it editable, implement this interface, then say
//   - in the application's describeDraftEdit, how the edit is audited and told
//     apart from another under the same idempotency key;
//   - in the store's requireUsableProfile, whether it names a stored record;
//   - in httpapi, which route and request carry it.
//
// The first two fail on a kind they do not know.
type ExamDraftChange interface {
	Validate() error
	applyTo(draft *ExamDraft)
}

func (t ExamDraftText) applyTo(draft *ExamDraft) {
	if t.Title != nil {
		draft.Title = *t.Title
	}
	if t.InstructionsMarkdown != nil {
		draft.InstructionsMarkdown = *t.InstructionsMarkdown
	}
}

func (p FocusLossPolicy) applyTo(draft *ExamDraft)      { draft.Policy.FocusLoss = p }
func (p HelpPolicy) applyTo(draft *ExamDraft)           { draft.Policy.Help = p }
func (p ExecutionPolicy) applyTo(draft *ExamDraft)      { draft.Policy.Execution = p.Clone() }
func (p AssistantPolicy) applyTo(draft *ExamDraft)      { draft.Policy.Assistant = p.Clone() }
func (p NativeSecurityPolicy) applyTo(draft *ExamDraft) { draft.Policy.Native = p.Clone() }
func (p BrowserPolicy) applyTo(draft *ExamDraft)        { draft.BrowserPolicy = p.Clone() }

// ExamDraftText is a new title, new instructions or both. A nil field keeps
// the draft's current value; empty instructions clear it.
type ExamDraftText struct {
	Title                *string
	InstructionsMarkdown *string
}

// NewExamDraftText is the text with its title trimmed, as drafts keep it.
func NewExamDraftText(title, instructionsMarkdown *string) ExamDraftText {
	text := ExamDraftText{InstructionsMarkdown: instructionsMarkdown}
	if title != nil {
		trimmed := strings.TrimSpace(*title)
		text.Title = &trimmed
	}
	return text
}

func (t ExamDraftText) Validate() error {
	const where = "ExamDraftText.Validate"
	if t.Title == nil && t.InstructionsMarkdown == nil {
		return invalidModelError(where, "exam_draft", "fields", "a title or instructions are required", "")
	}
	if t.Title != nil && !validExamTitle(*t.Title) {
		return invalidModelError(where, "exam_draft", "title", "must contain 1 to 200 Unicode characters", "")
	}
	if t.InstructionsMarkdown != nil && !validExamInstructions(*t.InstructionsMarkdown) {
		return invalidModelError(where, "exam_draft", "instructions_markdown", "must be valid bounded UTF-8", "")
	}
	return nil
}
