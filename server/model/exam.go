// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ExamTitleMaxRunes                = 200
	ExamInstructionsMarkdownMaxBytes = 64 * 1024
)

// Exam is the stable authoring identity owned by one academic unit. Creator
// never changes; OwnerUserID is whoever is responsible now.
type Exam struct {
	ID                ExamID
	AcademicUnitID    AcademicUnitID
	CreatorUserID     UserID
	OwnerUserID       UserID
	DefaultRevisionID ExamRevisionID
	CreatedAt         time.Time
	UpdatedAt         time.Time
	ArchivedAt        OptionalTime
	Revision          int64
}

func NewExam(id ExamID, academicUnitID AcademicUnitID, creatorUserID UserID, at time.Time) (*Exam, error) {
	at = TimeUTC(at)
	exam := &Exam{
		ID:             id,
		AcademicUnitID: academicUnitID,
		CreatorUserID:  creatorUserID,
		OwnerUserID:    creatorUserID,
		CreatedAt:      at,
		UpdatedAt:      at,
		Revision:       1,
	}
	if err := exam.Validate(); err != nil {
		return nil, err
	}

	return exam, nil
}

func (e *Exam) Validate() error {
	const where = "Exam.Validate"
	if e == nil {
		return invalidModelError(where, "exam", "value", "is required", "")
	}
	if !e.ID.IsValid() {
		return invalidModelError(where, "exam", "id", "must be a valid identifier", "")
	}

	details := "id=" + e.ID.String()
	if !e.AcademicUnitID.IsValid() {
		return invalidModelError(where, "exam", "academic_unit_id", "must be a valid identifier", details)
	}
	if !e.CreatorUserID.IsValid() {
		return invalidModelError(where, "exam", "creator_user_id", "must be a valid identifier", details)
	}
	if !e.OwnerUserID.IsValid() {
		return invalidModelError(where, "exam", "owner_user_id", "must be a valid identifier", details)
	}
	if !e.DefaultRevisionID.IsZero() && !e.DefaultRevisionID.IsValid() {
		return invalidModelError(where, "exam", "default_revision_id", "must be empty or a valid identifier", details)
	}
	if e.CreatedAt.IsZero() || e.UpdatedAt.IsZero() || e.UpdatedAt.Before(e.CreatedAt) {
		return invalidModelError(where, "exam", "timestamps", "must be ordered and nonzero", details)
	}
	if e.ArchivedAt.Valid && e.ArchivedAt.Time.Before(e.CreatedAt) {
		return invalidModelError(where, "exam", "archived_at", "must not precede created_at", details)
	}
	if e.Revision < 1 {
		return invalidModelError(where, "exam", "revision", "must be positive", details)
	}

	return nil
}

func (e *Exam) IsArchived() bool { return e != nil && e.ArchivedAt.Valid }

// Archive retires an active exam without deleting its authored or historical
// state, and bumps the revision.
func (e *Exam) Archive(at time.Time) error {
	if e == nil {
		return invalidModelError("Exam.Archive", "exam", "value", "is required", "")
	}
	if e.IsArchived() {
		return invalidModelError("Exam.Archive", "exam", "archived_at", "is already set", "id="+e.ID.String())
	}
	candidate := *e
	candidate.ArchivedAt = OptionalTimeFrom(at)
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(e.UpdatedAt) {
		candidate.UpdatedAt = e.UpdatedAt
		candidate.ArchivedAt = OptionalTimeFrom(e.UpdatedAt)
	}
	candidate.Revision++
	if err := candidate.Validate(); err != nil {
		return err
	}
	*e = candidate
	return nil
}

// Unarchive returns an archived exam to active use and bumps the revision.
// Archiving deleted nothing, so this only clears the archive time.
func (e *Exam) Unarchive(at time.Time) error {
	if e == nil {
		return invalidModelError("Exam.Unarchive", "exam", "value", "is required", "")
	}
	if !e.IsArchived() {
		return invalidModelError("Exam.Unarchive", "exam", "archived_at", "is not set", "id="+e.ID.String())
	}
	candidate := *e
	candidate.ArchivedAt = OptionalTime{}
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(e.UpdatedAt) {
		candidate.UpdatedAt = e.UpdatedAt
	}
	candidate.Revision++
	if err := candidate.Validate(); err != nil {
		return err
	}
	*e = candidate
	return nil
}

func (e *Exam) Auditable() map[string]any {
	if e == nil {
		return map[string]any{}
	}
	return map[string]any{
		"id":                  e.ID.String(),
		"academic_unit_id":    e.AcademicUnitID.String(),
		"creator_user_id":     e.CreatorUserID.String(),
		"owner_user_id":       e.OwnerUserID.String(),
		"default_revision_id": e.DefaultRevisionID.String(),
		"revision":            e.Revision,
	}
}

func (e *Exam) ResourceID() string {
	if e == nil {
		return ""
	}
	return e.ID.String()
}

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
	if d.Title == "" ||
		!utf8.ValidString(d.Title) ||
		strings.TrimSpace(d.Title) != d.Title ||
		utf8.RuneCountInString(d.Title) > ExamTitleMaxRunes {
		return invalidModelError(where, "exam_draft", "title", "must contain 1 to 200 Unicode characters", details)
	}

	if !utf8.ValidString(d.InstructionsMarkdown) || len(d.InstructionsMarkdown) > ExamInstructionsMarkdownMaxBytes {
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

// ApplyBrowserPolicy replaces the whole authored browser policy. Rules are
// canonicalized before comparison so rule order and URL spelling cannot make a
// draft change.
func (d *ExamDraft) ApplyBrowserPolicy(policy BrowserPolicy, at time.Time) (bool, error) {
	if d == nil {
		return false, invalidModelError("ExamDraft.ApplyBrowserPolicy", "exam_draft", "value", "is required", "")
	}

	canonical, err := NewBrowserPolicy(policy.Enabled, policy.StartRuleID, policy.Rules)
	if err != nil {
		return false, err
	}

	currentPolicy := d.BrowserPolicy
	current, err := EncodeBrowserPolicy(currentPolicy)
	if err != nil {
		return false, err
	}

	proposed, err := EncodeBrowserPolicy(canonical)
	if err != nil {
		return false, err
	}
	if string(current) == string(proposed) {
		return false, nil
	}

	candidate := *d
	candidate.BrowserPolicy = canonical
	candidate.Revision++
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(d.UpdatedAt) {
		candidate.UpdatedAt = d.UpdatedAt
	}
	if err = candidate.Validate(); err != nil {
		return false, err
	}

	*d = candidate
	return true, nil
}

// ApplyTextPatch updates the title and instructions. A nil pointer keeps the
// current value and an empty instructions value clears it. A no-op leaves the
// revision and time untouched.
func (d *ExamDraft) ApplyTextPatch(title, instructionsMarkdown *string, at time.Time) (bool, error) {
	if d == nil || title == nil && instructionsMarkdown == nil {
		return false, invalidModelError("ExamDraft.ApplyTextPatch", "exam_draft", "fields", "at least one authored field is required", "")
	}
	candidate := *d
	if title != nil {
		candidate.Title = strings.TrimSpace(*title)
	}
	if instructionsMarkdown != nil {
		candidate.InstructionsMarkdown = *instructionsMarkdown
	}
	if candidate.Title == d.Title && candidate.InstructionsMarkdown == d.InstructionsMarkdown {
		return false, nil
	}
	candidate.Revision++
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(d.UpdatedAt) {
		candidate.UpdatedAt = d.UpdatedAt
	}
	if err := candidate.Validate(); err != nil {
		return false, err
	}
	*d = candidate
	return true, nil
}

// ApplyFocusLossPolicy replaces only the configurable focus loss rule; the
// required connection loss rule stays. A no-op leaves the revision and time
// untouched.
func (d *ExamDraft) ApplyFocusLossPolicy(policy FocusLossPolicy, at time.Time) (bool, error) {
	if d == nil {
		return false, invalidModelError("ExamDraft.ApplyFocusLossPolicy", "exam_draft", "value", "is required", "")
	}
	if policy == d.Policy.FocusLoss {
		return false, nil
	}
	candidate := *d
	candidate.Policy.FocusLoss = policy
	candidate.Revision++
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(d.UpdatedAt) {
		candidate.UpdatedAt = d.UpdatedAt
	}
	if err := candidate.Validate(); err != nil {
		return false, err
	}
	*d = candidate
	return true, nil
}

// ApplyHelpPolicy replaces only whether candidates may ask for help and how
// often. A no-op leaves the revision and time untouched.
func (d *ExamDraft) ApplyHelpPolicy(policy HelpPolicy, at time.Time) (bool, error) {
	if d == nil {
		return false, invalidModelError("ExamDraft.ApplyHelpPolicy", "exam_draft", "value", "is required", "")
	}
	if policy == d.Policy.Help {
		return false, nil
	}
	candidate := *d
	candidate.Policy.Help = policy
	candidate.Revision++
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(d.UpdatedAt) {
		candidate.UpdatedAt = d.UpdatedAt
	}
	if err := candidate.Validate(); err != nil {
		return false, err
	}
	*d = candidate
	return true, nil
}

// ApplyExecutionPolicy replaces the draft's execution policy. Whether the
// profile it names is usable is checked by the store and at publication.
func (d *ExamDraft) ApplyExecutionPolicy(policy ExecutionPolicy, at time.Time) (bool, error) {
	if d == nil {
		return false, invalidModelError("ExamDraft.ApplyExecutionPolicy", "exam_draft", "value", "is required", "")
	}
	if policy.Equal(d.Policy.Execution) {
		return false, nil
	}
	candidate := *d
	candidate.Policy = d.Policy.Clone()
	policy.Preview.Ports = slices.Clone(policy.Preview.Ports)
	candidate.Policy.Execution = policy
	candidate.Revision++
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(d.UpdatedAt) {
		candidate.UpdatedAt = d.UpdatedAt
	}
	if err := candidate.Validate(); err != nil {
		return false, err
	}
	*d = candidate
	return true, nil
}

// ApplyAssistantPolicy replaces the draft's assistant policy. Whether the
// profile it names is usable is checked by the store and at publication.
func (d *ExamDraft) ApplyAssistantPolicy(policy AssistantPolicy, at time.Time) (bool, error) {
	if d == nil {
		return false, invalidModelError("ExamDraft.ApplyAssistantPolicy", "exam_draft", "value", "is required", "")
	}
	if policy.Equal(d.Policy.Assistant) {
		return false, nil
	}
	candidate := *d
	candidate.Policy = d.Policy.Clone()
	candidate.Policy.Assistant = policy.Clone()
	candidate.Revision++
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(d.UpdatedAt) {
		candidate.UpdatedAt = d.UpdatedAt
	}
	if err := candidate.Validate(); err != nil {
		return false, err
	}
	*d = candidate
	return true, nil
}

// ExamManager grants authoring responsibility independently of role bindings.
type ExamManager struct {
	ExamID          ExamID
	UserID          UserID
	GrantedByUserID UserID
	GrantedAt       time.Time
}

func NewExamManager(examID ExamID, userID, grantedByUserID UserID, at time.Time) (*ExamManager, error) {
	manager := &ExamManager{ExamID: examID, UserID: userID, GrantedByUserID: grantedByUserID, GrantedAt: TimeUTC(at)}
	if err := manager.Validate(); err != nil {
		return nil, err
	}
	return manager, nil
}

func (m *ExamManager) Validate() error {
	const where = "ExamManager.Validate"
	if m == nil || !m.ExamID.IsValid() || !m.UserID.IsValid() || !m.GrantedByUserID.IsValid() || m.GrantedAt.IsZero() {
		return invalidModelError(where, "exam_manager", "", fmt.Sprintf("%s: manager identity and grant time are required", where), "")
	}
	return nil
}

var _ Auditable = (*Exam)(nil)

// ApplyNativePolicy replaces the optional family selections; the mandatory
// baseline always stays.
func (d *ExamDraft) ApplyNativePolicy(policy NativeSecurityPolicy, at time.Time) (bool, error) {
	if d == nil {
		return false, invalidModelError("ExamDraft.ApplyNativePolicy", "exam_draft", "value", "is required", "")
	}
	if policy.Validate() != nil {
		return false, errNativePolicy
	}
	before, _ := encodeCanonicalExamDocument(d.Policy.Native)
	after, err := encodeCanonicalExamDocument(policy)
	if err != nil {
		return false, err
	}
	if bytes.Equal(before, after) {
		return false, nil
	}
	candidate := *d
	candidate.Policy.Native = policy.Clone()
	candidate.Revision++
	candidate.UpdatedAt = TimeUTC(at)
	if candidate.UpdatedAt.Before(d.UpdatedAt) {
		candidate.UpdatedAt = d.UpdatedAt
	}
	if err := candidate.Validate(); err != nil {
		return false, err
	}
	*d = candidate
	return true, nil
}
