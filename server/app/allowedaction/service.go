// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package allowedaction tells a client which actions it may take on items
// right now, so menus offer only what the server would accept. It never
// grants anything: each action is checked again when it runs. The answers
// come from the same decisions the actions' own use cases make, read
// without recording.
package allowedaction

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ItemType names the kind of item an action applies to.
type ItemType string

// The item types actions are offered on.
const (
	ItemUser       ItemType = "user"
	ItemClass      ItemType = "class"
	ItemInvitation ItemType = "invitation"
)

// Action names something a client may offer to do with an item. The names
// are the client's, not authorization actions.
type Action string

// The actions, by the item type they apply to.
const (
	UserDisable       Action = "user.disable"
	UserEnable        Action = "user.enable"
	UserMFAReset      Action = "user.mfa_reset"
	RoleBindingCreate Action = "role_binding.create"
	ClassMemberCreate Action = "class_member.create"
	InvitationRevoke  Action = "invitation.revoke"
)

// MaximumItems bounds one request.
const MaximumItems = 20

// Item is one thing a client asks about.
type Item struct {
	Type ItemType
	ID   string
}

// Answer is the actions the caller may take on one item now, in a fixed
// order. An item the caller can't see, or that doesn't exist, answers none,
// the same as one the caller may do nothing with.
type Answer struct {
	Item    Item
	Actions []Action
}

// Dependencies are the collaborators of Service.
type Dependencies struct {
	Authorizer  *access.Authorizer
	Users       store.UserStore
	Invitations store.InvitationStore
	// MFAEnabled answers whether this deployment offers MFA now, a setting
	// that can change while it runs. Required.
	MFAEnabled func() bool
}

// Service answers which actions a caller may take.
type Service struct {
	deps Dependencies
}

// New builds a Service from deps.
func New(deps Dependencies) *Service {
	if deps.MFAEnabled == nil {
		panic("allowedaction: MFAEnabled is required")
	}
	return &Service{deps: deps}
}

// Allowed answers each item in order. It records nothing: these are not
// decisions, only what a menu should offer.
func (s *Service) Allowed(ctx context.Context, inv invocation.Invocation, items []Item) ([]Answer, error) {
	if len(items) == 0 || len(items) > MaximumItems {
		return nil, apperror.Invalid("allowed_actions.invalid", "items")
	}
	for _, item := range items {
		if !validItem(item) {
			return nil, apperror.Invalid("allowed_actions.invalid", "items")
		}
	}

	decider := &decider{deps: s.deps, inv: inv}
	answers := make([]Answer, 0, len(items))
	for _, item := range items {
		actions, err := decider.decide(ctx, item)
		if err != nil {
			return nil, err
		}
		answers = append(answers, Answer{Item: item, Actions: actions})
	}
	return answers, nil
}

func validItem(item Item) bool {
	switch item.Type {
	case ItemUser:
		return model.UserID(item.ID).IsValid()
	case ItemClass:
		return model.ClassID(item.ID).IsValid()
	case ItemInvitation:
		return model.InvitationID(item.ID).IsValid()
	}
	return false
}

// decider answers the items of one request, reading each caller-wide scope
// at most once.
type decider struct {
	deps Dependencies
	inv  invocation.Invocation

	userVisibility *store.UserVisibilityScope
	grantsRoles    *bool
	invitations    *store.InvitationVisibilityScope
}

func (d *decider) decide(ctx context.Context, item Item) ([]Action, error) {
	switch item.Type {
	case ItemUser:
		return d.user(ctx, model.UserID(item.ID))
	case ItemClass:
		return d.class(ctx, model.ClassID(item.ID))
	default:
		return d.invitation(ctx, model.InvitationID(item.ID))
	}
}

// user offers what the account state, MFA reset and role binding use cases
// would allow, on a user the caller can see in the directory.
func (d *decider) user(ctx context.Context, id model.UserID) ([]Action, error) {
	visible, err := d.userVisible(ctx, id)
	if err != nil || !visible {
		return []Action{}, err
	}
	user, err := d.deps.Users.Get(ctx, id)
	if store.IsNotFound(err) {
		return []Action{}, nil
	}
	if err != nil {
		return nil, access.ResourceError("user", err)
	}

	caller := d.inv.Principal().UserID
	actions := []Action{}
	manage, err := d.deps.Authorizer.CanManageAccountState(ctx, d.inv, id)
	if err != nil {
		return nil, err
	}
	switch {
	case manage && user.DisabledAt.IsZero() && id != caller:
		actions = append(actions, UserDisable)
	case manage && !user.DisabledAt.IsZero():
		actions = append(actions, UserEnable)
	}

	if d.deps.MFAEnabled() && id != caller {
		reset, resetErr := d.deps.Authorizer.Can(ctx, d.inv.Principal(), model.ActionUserMFAReset,
			model.Resource{Type: model.ResourceUser, ID: id.String()})
		if resetErr != nil && !apperror.Is(resetErr, "resource.not_found") {
			return nil, resetErr
		}
		if reset {
			actions = append(actions, UserMFAReset)
		}
	}

	grants, err := d.grantsRoleBindings(ctx)
	if err != nil {
		return nil, err
	}
	if grants {
		actions = append(actions, RoleBindingCreate)
	}
	return actions, nil
}

// userVisible applies the directory's visibility, which names a disabled
// user only Institution-wide.
func (d *decider) userVisible(ctx context.Context, id model.UserID) (bool, error) {
	if d.userVisibility == nil {
		visibility, err := d.deps.Authorizer.GrantedUserVisibility(ctx, d.inv.Principal())
		if err != nil {
			return false, err
		}
		d.userVisibility = &visibility
	}
	named, err := d.deps.Users.ListVisibleDisplayNames(ctx, []model.UserID{id}, *d.userVisibility)
	if err != nil {
		return false, access.ResourceError("user", err)
	}
	return len(named) == 1, nil
}

// grantsRoleBindings reports role_binding.manage at any scope: the caller
// may start a grant, which is checked at the scope it names when it runs.
func (d *decider) grantsRoleBindings(ctx context.Context) (bool, error) {
	if d.grantsRoles == nil {
		constraint, err := d.deps.Authorizer.GrantedScopes(ctx, d.inv.Principal(), model.ActionRoleBindingManage, model.ResourceInstitution)
		if err != nil {
			return false, err
		}
		grants := constraint.InstitutionWide || len(constraint.AcademicUnitRootIDs) > 0 || len(constraint.ClassIDs) > 0
		d.grantsRoles = &grants
	}
	return *d.grantsRoles, nil
}

// class offers enrolment as the enrolment use case authorizes it.
func (d *decider) class(ctx context.Context, id model.ClassID) ([]Action, error) {
	enroll, err := d.deps.Authorizer.Can(ctx, d.inv.Principal(), model.ActionClassMembersManage,
		model.Resource{Type: model.ResourceClass, ID: id.String()})
	if apperror.Is(err, "resource.not_found") {
		return []Action{}, nil
	}
	if err != nil {
		return nil, err
	}
	if enroll {
		return []Action{ClassMemberCreate}, nil
	}
	return []Action{}, nil
}

// invitation offers revoking a pending invitation within the scope the
// revoke use case reads it through.
func (d *decider) invitation(ctx context.Context, id model.InvitationID) ([]Action, error) {
	if d.invitations == nil {
		constraint, err := d.deps.Authorizer.GrantedScopes(ctx, d.inv.Principal(), model.ActionInvitationManage, model.ResourceInstitution)
		if err != nil {
			return nil, err
		}
		d.invitations = &store.InvitationVisibilityScope{InstitutionWide: constraint.InstitutionWide,
			AcademicUnitRootIDs: constraint.AcademicUnitRootIDs, ClassIDs: constraint.ClassIDs}
	}
	scope := *d.invitations
	if !scope.InstitutionWide && len(scope.AcademicUnitRootIDs) == 0 && len(scope.ClassIDs) == 0 {
		return []Action{}, nil
	}
	record, err := d.deps.Invitations.GetForAdministration(ctx, id, scope)
	if store.IsNotFound(err) {
		return []Action{}, nil
	}
	if err != nil {
		return nil, access.ResourceError("invitation", err)
	}
	if record.Invitation != nil && record.Invitation.State == model.InvitationPending {
		return []Action{InvitationRevoke}, nil
	}
	return []Action{}, nil
}
