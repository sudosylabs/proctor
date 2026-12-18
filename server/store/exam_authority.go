// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import "github.com/sudosylabs/proctor/server/model"

// ExamAuthority is who acts on an exam and what the application authorized them
// to do: an action of the exam's managers, or the override that lets someone
// else take it (model.ExamOverride). The credential, the role and, for a
// manager's action, the manager relationship and a membership of the exam's
// unit must still hold when the change commits. A change whose authority ended
// before that is refused as an "authorization" conflict.
type ExamAuthority struct {
	Principal model.Principal
	Action    model.Action
}

// IsFor reports whether the authority names a principal who was authorized for
// this manager action, either as one of the exam's managers or by its override.
// Every operation on an exam takes authority for one action only.
func (a ExamAuthority) IsFor(action model.Action) bool {
	override, found := model.ExamOverride(action)
	return found && a.Principal.Validate() == nil && (a.Action == action || a.Action == override)
}

// NeedsManager reports whether the action belongs to the exam's managers.
func (a ExamAuthority) NeedsManager() bool {
	_, found := model.ExamOverride(a.Action)
	return found
}

// UserID is the acting user.
func (a ExamAuthority) UserID() model.UserID { return a.Principal.UserID }

// ExamCreationAuthority is who creates an exam in an academic unit and what the
// application authorized them to do: exam.create as a member of the unit, or
// exam.create.override for someone else. Like ExamAuthority, it must still hold
// when the exam is committed.
type ExamCreationAuthority struct {
	Principal model.Principal
	Action    model.Action
}

// IsValid reports whether the authority names a principal and a creation action.
func (a ExamCreationAuthority) IsValid() bool {
	return a.Principal.Validate() == nil && (a.NeedsMembership() || a.Action == model.ActionExamCreateOverride)
}

// NeedsMembership reports whether the action belongs to the unit's members.
func (a ExamCreationAuthority) NeedsMembership() bool { return a.Action == model.ActionExamCreate }

// ExamDraftContentChange is what every change to a draft's resources or starter
// workspace has in common. The draft must still be at ExpectedDraftRevision, and
// the change advances it. AuditEventID is a begun attempt of this submission's
// own, also when the command is a replay.
type ExamDraftContentChange struct {
	ExamID                model.ExamID
	Authority             ExamAuthority
	ExpectedDraftRevision int64
	AuditEventID          model.AuditEventID
}

// IsValid reports whether the change names everything it needs.
func (c ExamDraftContentChange) IsValid() bool {
	return c.ExamID.IsValid() && c.Authority.IsFor(model.ActionExamManage) && c.ExpectedDraftRevision > 0 && c.AuditEventID.IsValid()
}
