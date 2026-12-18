// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package allowedaction

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// allowedFixture is the real service and authorizer over a few records: a
// class in one unit, an enabled and a disabled user, and two invitations.
type allowedFixture struct {
	access   *accesstest.Fixture
	service  *Service
	inv      invocation.Invocation
	unit     model.AcademicUnitID
	class    *model.Class
	enabled  *model.User
	disabled *model.User
	pending  model.InvitationID
	accepted model.InvitationID
	// mfaEnabled can change while the service runs, as the setting can.
	mfaEnabled bool
}

func newAllowedFixture(t *testing.T, mfaEnabled bool, grant func(caller model.UserID, unit model.AcademicUnitID) []accesstest.Grant) *allowedFixture {
	t.Helper()
	caller := model.NewUserID()
	now := time.Now()
	f := &allowedFixture{
		unit:     model.NewAcademicUnitID(),
		enabled:  &model.User{ID: model.NewUserID(), Username: "enabled", Revision: 1},
		disabled: &model.User{ID: model.NewUserID(), Username: "disabled", Revision: 1, DisabledAt: model.OptionalTimeFrom(now)},
		pending:  model.NewInvitationID(),
		accepted: model.NewInvitationID(),

		mfaEnabled: mfaEnabled,
	}
	period := &periods{}
	f.class = &model.Class{ID: model.NewClassID(), ProgrammeLevelID: model.NewProgrammeLevelID(), AcademicPeriodID: model.NewAcademicPeriodID(), Name: "cs-204", DisplayName: "CS 204"}
	users := &users{byID: map[model.UserID]*model.User{
		caller: {ID: caller, Username: "caller", Revision: 1}, f.enabled.ID: f.enabled, f.disabled.ID: f.disabled,
	}}
	f.access = accesstest.New(t, accesstest.Options{
		Grants: grant(caller, f.unit), Users: users, Units: []*model.AcademicUnit{{ID: f.unit, Name: "computing"}},
		Classes: classes{class: f.class, unit: f.unit}, AcademicPeriods: period,
	})
	period.period = &model.AcademicPeriod{ID: f.class.AcademicPeriodID, Owner: model.NewInstitutionAcademicPeriodOwner(f.access.Institution.ID),
		Name: "2026", DisplayName: "2026", StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour)}
	f.service = New(Dependencies{
		Authorizer: f.access.Authorizer, Users: users, MFAEnabled: func() bool { return f.mfaEnabled },
		Invitations: invitations{byID: map[model.InvitationID]model.InvitationState{
			f.pending: model.InvitationPending, f.accepted: model.InvitationAccepted,
		}},
	})
	f.inv = invocation.New(model.Principal{
		UserID: caller, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewSessionCredentialID()),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password",
		AuthenticationStrength: model.AuthenticationSingleFactor, ClientType: model.SessionClientWeb, AuthenticatedAt: now,
	}, model.RequestMetadata{})
	return f
}

func (f *allowedFixture) allowed(t *testing.T, items ...Item) [][]Action {
	t.Helper()
	answers, err := f.service.Allowed(context.Background(), f.inv, items)
	require.NoError(t, err)
	require.Len(t, answers, len(items))
	actions := make([][]Action, 0, len(answers))
	for index, item := range items {
		require.Equal(t, item, answers[index].Item, "answers keep request order")
		actions = append(actions, answers[index].Actions)
	}
	return actions
}

func institutionGrant(caller model.UserID, actions ...model.Action) accesstest.Grant {
	return accesstest.Grant{UserID: caller, Actions: actions}
}

// Each answer is the decision the action's own use case makes, read without
// recording: the table runs every grant through both and compares.
func TestAllowedActionsAgreeWithEachActionsOwnDecision(t *testing.T) {
	t.Parallel()
	every := []model.Action{model.ActionUserView, model.ActionUserManage, model.ActionUserMFAReset,
		model.ActionClassMembersManage, model.ActionRoleBindingManage, model.ActionInvitationManage}
	for name, grant := range map[string]func(model.UserID, model.AcademicUnitID) []accesstest.Grant{
		"no grants": func(model.UserID, model.AcademicUnitID) []accesstest.Grant { return nil },
		"everything Institution-wide": func(caller model.UserID, _ model.AcademicUnitID) []accesstest.Grant {
			return []accesstest.Grant{institutionGrant(caller, every...)}
		},
		"the class's unit": func(caller model.UserID, unit model.AcademicUnitID) []accesstest.Grant {
			return []accesstest.Grant{{UserID: caller, Actions: every, ScopeType: model.RoleScopeAcademicUnit, ScopeID: unit.String()}}
		},
		"another unit": func(caller model.UserID, _ model.AcademicUnitID) []accesstest.Grant {
			return []accesstest.Grant{{UserID: caller, Actions: every, ScopeType: model.RoleScopeAcademicUnit, ScopeID: model.NewAcademicUnitID().String()}}
		},
		"user.view only": func(caller model.UserID, _ model.AcademicUnitID) []accesstest.Grant {
			return []accesstest.Grant{institutionGrant(caller, model.ActionUserView)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAllowedFixture(t, true, grant)
			ctx := context.Background()
			answers := f.allowed(t, Item{ItemUser, f.enabled.ID.String()}, Item{ItemClass, f.class.ID.String()})
			require.Empty(t, f.access.Audits.Decisions(), "allowed actions recorded a decision")
			require.Empty(t, f.access.Audits.Events(), "allowed actions wrote audit")

			userActions, classActions := answers[0], answers[1]
			// Only an Institution-wide directory names this user, so a
			// scoped caller sees nothing, whatever it holds.
			visible := name == "everything Institution-wide" || name == "user.view only"
			manage := f.access.Authorizer.AuthorizeAccountStateManage(ctx, f.inv, f.enabled.ID) == nil
			require.Equal(t, visible && manage, slices.Contains(userActions, UserDisable))
			reset := f.access.Authorizer.Authorize(ctx, f.inv, model.ActionUserMFAReset, model.Resource{Type: model.ResourceUser, ID: f.enabled.ID.String()}) == nil
			require.Equal(t, visible && reset, slices.Contains(userActions, UserMFAReset))
			enroll := f.access.Authorizer.Authorize(ctx, f.inv, model.ActionClassMembersManage, model.Resource{Type: model.ResourceClass, ID: f.class.ID.String()}) == nil
			require.Equal(t, enroll, slices.Contains(classActions, ClassMemberCreate))
			require.Equal(t, name == "everything Institution-wide" || name == "the class's unit", enroll, "the table reaches both outcomes")
		})
	}
}

func TestAllowedActionsFollowTheItemsState(t *testing.T) {
	t.Parallel()
	everything := func(caller model.UserID, _ model.AcademicUnitID) []accesstest.Grant {
		return []accesstest.Grant{institutionGrant(caller, model.ActionUserView, model.ActionUserManage, model.ActionUserMFAReset,
			model.ActionRoleBindingManage, model.ActionInvitationManage)}
	}
	f := newAllowedFixture(t, true, everything)
	caller := f.inv.Principal().UserID
	require.Equal(t, [][]Action{
		{UserDisable, UserMFAReset, RoleBindingCreate},
		{UserEnable, RoleBindingCreate}, // MFA reset's decision resolves only an enabled user
		{RoleBindingCreate},
		{},
		{InvitationRevoke},
		{},
		{},
		{},
	}, f.allowed(t,
		Item{ItemUser, f.enabled.ID.String()},
		Item{ItemUser, f.disabled.ID.String()},
		Item{ItemUser, caller.String()},
		Item{ItemUser, model.NewUserID().String()},
		Item{ItemInvitation, f.pending.String()},
		Item{ItemInvitation, f.accepted.String()},
		Item{ItemInvitation, model.NewInvitationID().String()},
		Item{ItemClass, model.NewClassID().String()},
	), "the caller can't disable themself; missing items answer nothing")

	f.mfaEnabled = false
	require.Equal(t, [][]Action{{UserDisable, RoleBindingCreate}}, f.allowed(t, Item{ItemUser, f.enabled.ID.String()}),
		"without MFA there is nothing to reset")
	require.Empty(t, f.access.Audits.Events())
}

func TestAllowedActionsRefuseAMalformedRequest(t *testing.T) {
	t.Parallel()
	f := newAllowedFixture(t, true, func(model.UserID, model.AcademicUnitID) []accesstest.Grant { return nil })
	tooMany := make([]Item, MaximumItems+1)
	for index := range tooMany {
		tooMany[index] = Item{ItemClass, model.NewClassID().String()}
	}
	for name, items := range map[string][]Item{
		"no items":     nil,
		"too many":     tooMany,
		"unknown type": {{"exam", model.NewID()}},
		"bad id":       {{ItemUser, "not-an-id"}},
	} {
		_, err := f.service.Allowed(context.Background(), f.inv, items)
		require.True(t, apperror.Is(err, "allowed_actions.invalid"), "%s: %v", name, err)
	}
}

type users struct {
	store.UserStore
	byID map[model.UserID]*model.User
}

func (s *users) Get(_ context.Context, id model.UserID) (*model.User, error) {
	if user, ok := s.byID[id]; ok {
		copied := *user
		return &copied, nil
	}
	return nil, store.NewErrNotFound("user", id.String())
}

// ListVisibleDisplayNames names users only Institution-wide, as the
// directory does for these users, who belong to no unit or class.
func (s *users) ListVisibleDisplayNames(_ context.Context, ids []model.UserID, visibility store.UserVisibilityScope) ([]store.UserDisplayName, error) {
	named := []store.UserDisplayName{}
	for _, id := range ids {
		if user, ok := s.byID[id]; ok && visibility.InstitutionWide {
			named = append(named, store.UserDisplayName{UserID: id, DisplayName: user.Username})
		}
	}
	return named, nil
}

func (s *users) ListAcademicUnitIDs(context.Context, model.UserID, time.Time) ([]model.AcademicUnitID, error) {
	return nil, nil
}

type classes struct {
	store.ClassStore
	class *model.Class
	unit  model.AcademicUnitID
}

func (s classes) Get(_ context.Context, id model.ClassID) (*model.Class, error) {
	if id != s.class.ID {
		return nil, store.NewErrNotFound("class", id.String())
	}
	copied := *s.class
	return &copied, nil
}

func (s classes) GetAcademicUnitID(_ context.Context, id model.ClassID) (model.AcademicUnitID, error) {
	if id != s.class.ID {
		return "", store.NewErrNotFound("class", id.String())
	}
	return s.unit, nil
}

type periods struct {
	store.AcademicPeriodStore
	period *model.AcademicPeriod
}

func (s *periods) Get(_ context.Context, id model.AcademicPeriodID) (*model.AcademicPeriod, error) {
	if s.period == nil || id != s.period.ID {
		return nil, store.NewErrNotFound("academic_period", id.String())
	}
	copied := *s.period
	return &copied, nil
}

// invitations finds an invitation only Institution-wide, as these belong
// to no unit or class.
type invitations struct {
	store.InvitationStore
	byID map[model.InvitationID]model.InvitationState
}

func (s invitations) GetForAdministration(_ context.Context, id model.InvitationID, visibility store.InvitationVisibilityScope) (*store.InvitationAdministrationRecord, error) {
	state, ok := s.byID[id]
	if !ok || !visibility.InstitutionWide {
		return nil, store.NewErrNotFound("invitation", id.String())
	}
	return &store.InvitationAdministrationRecord{Invitation: &model.Invitation{ID: id, State: state}}, nil
}
