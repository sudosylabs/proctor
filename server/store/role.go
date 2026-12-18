// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// RoleCreation creates a custom role and completes its recorded audit attempt.
type RoleCreation struct {
	Role         *model.Role
	AuditEventID model.AuditEventID
	AuditAt      time.Time
}

// Validate checks the role definition before the application persists it.
func (in *RoleCreation) Validate() error {
	if err := in.Role.ValidateDefinition(); err != nil {
		return NewErrInvalidInput("role", "value", nil).Wrap(err)
	}
	return nil
}

// RoleUpdate updates a custom role and completes its recorded audit attempt.
type RoleUpdate struct {
	Role         *model.Role
	AuditEventID model.AuditEventID
	AuditAt      time.Time
}

// Validate checks the role definition before the application persists it.
func (in *RoleUpdate) Validate() error {
	if err := in.Role.ValidateDefinition(); err != nil {
		return NewErrInvalidInput("role", "value", nil).Wrap(err)
	}
	return nil
}

// RoleArchive archives a custom role and completes its recorded audit attempt.
type RoleArchive struct {
	ID           model.RoleID
	ArchiveAt    time.Time
	ArchivedBy   model.UserID
	AuditEventID model.AuditEventID
	AuditAt      time.Time
}

// RoleStore persists permission sets; scopes belong to role bindings.
type RoleStore interface {
	Save(context.Context, *RoleCreation) (*model.Role, error)
	Get(context.Context, model.RoleID) (*model.Role, error)
	GetIncludingArchived(context.Context, model.RoleID) (*model.Role, error)
	GetByName(context.Context, string) (*model.Role, error)
	GetByIDs(context.Context, []model.RoleID) ([]*model.Role, error)
	List(context.Context) ([]*model.Role, error)
	Update(context.Context, *RoleUpdate) (*model.Role, error)
	Archive(context.Context, *RoleArchive) (*model.Role, error)
}

// RoleBindingCreation creates a binding and completes its recorded audit
// attempt.
type RoleBindingCreation struct {
	// Binding states the grant. Its StartsAt is either an explicit start,
	// future or past, kept as given, or zero with Immediate set.
	Binding *model.RoleBinding
	// Immediate starts the grant when the store decides it: the database's
	// time after the locks that can wait, the clock every authorization check
	// reads. A committed immediate grant therefore applies at once, and never
	// starts before it was decided. AuditAt stays the record's creation time,
	// which its audit and notice share.
	Immediate               bool
	ExpectedRoleUpdatedAt   time.Time
	ExpectedRolePermissions []string
	// Recipient is the User the Notice was written for; the write refuses it
	// if anything the mail was written from has changed since.
	Recipient *model.User
	Notice    *PreparedMail
	// Authority is what the grantor needs to make the grant: role binding
	// management at the scope and the right to delegate the role's
	// permissions there. The store proves it again under the transaction's
	// locks, so a grantor whose authority ends before the commit grants
	// nothing. A batch item's authority travels on Command instead. Only
	// trusted setup with no acting principal leaves both empty.
	Authority    *CommandAuthorization
	AuditEventID model.AuditEventID
	AuditAt      time.Time
	Command      *CommandIdempotency
	Replayed     bool
	NoOp         bool
}

// RoleBindingEnd ends a binding and completes its recorded audit attempt.
type RoleBindingEnd struct {
	ID model.RoleBindingID
	// Immediate uses database time under the binding lock. EndAt then
	// dates the prepared notice only. Otherwise EndAt is an explicit end.
	Immediate bool
	EndAt     time.Time
	// ActorUserID is who ended it; the bound user hears of it unless it was
	// them.
	ActorUserID model.UserID
	// Recipient is the User the Notice was written for; the write refuses it
	// if anything the mail was written from has changed since.
	Recipient    *model.User
	Notice       *PreparedMail
	Capabilities AccessDeploymentCapabilities
	AuditEventID model.AuditEventID
	AuditAt      time.Time
	Command      *CommandIdempotency
	Replayed     bool
	NoOp         bool
}

// RoleBindingSummaryOptions selects, for a page of users, up to Limit current
// bindings each whose scope lies within Visibility (as ListVisibleByUser
// defines it). Current means effective at Visibility.ActiveAt, which is
// required, with an unarchived role and scope. A binding outside Visibility is
// neither returned nor counted. ScopeType with ScopeID narrows to one scope.
type RoleBindingSummaryOptions struct {
	UserIDs    []model.UserID
	Visibility UserVisibilityScope
	ScopeType  model.RoleScopeType
	ScopeID    string
	Limit      int
}

// UserRoleBindingSummary is one user's visible current bindings, by start then
// ID; More counts the visible bindings past the limit.
type UserRoleBindingSummary struct {
	UserID   model.UserID
	Bindings []RoleBindingSummary
	More     int
}

// RoleBindingSummary is a binding's role name and the name of the
// institution, academic unit or class it is scoped to.
type RoleBindingSummary struct {
	RoleID      model.RoleID
	DisplayName string
	ScopeType   model.RoleScopeType
	ScopeID     string
	ScopeName   string
}

// MaximumRoleBindingListRoles is the most roles one ListCurrentByRoles call
// accepts.
const MaximumRoleBindingListRoles = 16

// RoleBindingRoleListOptions selects the visible current bindings (as
// RoleBindingSummaryOptions defines both) of any of RoleIDs, newest first by
// created_at then ID. BeforeCreatedAt and BeforeID are both set or both zero.
// Limit (1 to 201) includes the one-row look-ahead.
type RoleBindingRoleListOptions struct {
	RoleIDs         []model.RoleID
	Visibility      UserVisibilityScope
	BeforeCreatedAt time.Time
	BeforeID        model.RoleBindingID
	Limit           int
}

// RoleHolderCountOptions counts, for each of up to 200 RoleIDs, the visible
// current bindings (as RoleBindingSummaryOptions defines both). Maximum (1 to
// MaximumListCount) caps each role's count.
type RoleHolderCountOptions struct {
	RoleIDs    []model.RoleID
	Visibility UserVisibilityScope
	Maximum    int
}

// RoleHolderCount is one role's visible current holders. Bindings is capped
// at Maximum; Users and Scopes count distinct holders and scopes among those
// bindings only, so they are lower bounds when Bindings reached Maximum.
type RoleHolderCount struct {
	RoleID   model.RoleID
	Bindings int
	Users    int
	Scopes   int
}

// MaximumClassTeacherClasses is the most classes one ListTeachersByClasses
// call reads: one page of a class listing.
const MaximumClassTeacherClasses = 200

// ClassTeacherOptions selects, for a page of classes, up to Limit (1 to 10)
// teachers each, as current at ActiveAt.
type ClassTeacherOptions struct {
	ClassIDs []model.ClassID
	ActiveAt time.Time
	Limit    int
}

// ClassTeachers is one class's teachers: the distinct people holding a
// current Role Binding of an unarchived role at the class itself, by sort name
// then ID. More counts the teachers past the limit.
type ClassTeachers struct {
	ClassID model.ClassID
	UserIDs []model.UserID
	More    int
}

// RoleBindingStore persists time-bounded role assignments. Scope references
// are checked in the transaction because PostgreSQL cannot express a foreign
// key whose target table depends on scope_type.
// AcademicUnitAdministratorOptions names one page of units, at most
// MaximumAcademicUnitCountUnits, read at ActiveAt; each unit lists up to
// Limit administrators.
type AcademicUnitAdministratorOptions struct {
	AcademicUnitIDs []model.AcademicUnitID
	ActiveAt        time.Time
	Limit           int
}

// AcademicUnitAdministrators are the people holding a current binding,
// scoped exactly to the unit, of an unarchived role that grants
// academic_unit.manage. UserIDs is ordered by earliest such binding, then
// user ID; More counts the administrators past it.
type AcademicUnitAdministrators struct {
	AcademicUnitID model.AcademicUnitID
	UserIDs        []model.UserID
	More           int
}

// RoleBindingExpiryCursor continues a node's scan of crossed binding deadlines.
type RoleBindingExpiryCursor struct {
	At time.Time
	ID model.RoleBindingID
}

type RoleBindingExpiry struct {
	Cursor RoleBindingExpiryCursor
	UserID model.UserID
}

type RoleBindingExpiryPage struct {
	CheckedAt time.Time
	Items     []RoleBindingExpiry
}

// RoleGrantPageSize bounds both grant selection and the role lookup that
// follows it. A user may have more than one page.
const RoleGrantPageSize = 256

// RoleGrantQuery selects live grants for the actions a decision considers.
// AfterID continues in ascending binding identity order.
type RoleGrantQuery struct {
	Actions []string
	AfterID model.RoleBindingID
}

type RoleBindingStore interface {
	// ListExpiries reads crossed end_at deadlines in chronological order,
	// using the database clock. The zero cursor starts at the recent past.
	ListExpiries(context.Context, RoleBindingExpiryCursor, int) (RoleBindingExpiryPage, error)
	Save(context.Context, *RoleBindingCreation) (*model.RoleBinding, error)
	Get(context.Context, model.RoleBindingID) (*model.RoleBinding, error)
	ListByUser(context.Context, model.UserID) ([]*model.RoleBinding, error)
	ListVisibleByUser(context.Context, model.UserID, UserVisibilityScope) ([]*model.RoleBinding, error)
	// ListVisibleSummariesByUsers omits a user with no visible current
	// binding.
	ListVisibleSummariesByUsers(context.Context, RoleBindingSummaryOptions) ([]UserRoleBindingSummary, error)
	ListByScope(context.Context, model.RoleScopeType, string) ([]*model.RoleBinding, error)
	// ListTeachersByClasses omits a class with no teacher.
	ListTeachersByClasses(context.Context, ClassTeacherOptions) ([]ClassTeachers, error)
	// CountCurrentByRoles counts what ListCurrentByRoles would return across
	// every page, ignoring the keyset and limit, capped at maximum (see
	// MaximumListCount).
	ListCurrentByRoles(context.Context, RoleBindingRoleListOptions) ([]*model.RoleBinding, error)
	CountCurrentByRoles(context.Context, RoleBindingRoleListOptions, int) (int, error)
	// CountHoldersByRoles omits a role with no visible current holder.
	CountHoldersByRoles(context.Context, RoleHolderCountOptions) ([]RoleHolderCount, error)
	// ListCurrentGrants uses database time for authorization, one page per read.
	ListCurrentGrants(context.Context, model.UserID, RoleGrantQuery) ([]*model.RoleBinding, error)
	// ListActiveByUser is for explicit historical or scheduled checks. It
	// compares at UTC microsecond precision over [start, end) and excludes archived bindings.
	ListActiveByUser(context.Context, model.UserID, time.Time) ([]*model.RoleBinding, error)
	End(context.Context, *RoleBindingEnd) (*model.RoleBinding, error)
	// ListAcademicUnitAdministrators omits a unit with no administrator.
	ListAcademicUnitAdministrators(context.Context, AcademicUnitAdministratorOptions) ([]AcademicUnitAdministrators, error)
}
