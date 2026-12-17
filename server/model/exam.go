// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"fmt"
	"time"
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
