// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package onboarding

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/model"
)

func TestInvitationAdministrationUsesAuthorizedSafeLifecycleCommands(t *testing.T) {
	now := model.TimeFromMillis(1_800_000_000_000)
	classID := model.NewClassID()
	invitation, err := model.NewStudentClassInvitation(model.StudentClassInvitationInput{ID: model.NewInvitationID(),
		TargetEmail: "student@example.edu", ClassID: classID, AcademicPeriodID: model.NewAcademicPeriodID(),
		IntendedStartsAt: now, InviterUserID: model.NewUserID(), ScopeType: model.RoleScopeClass,
		ScopeID: classID.String(), ClaimHash: model.HashInvitationClaim(model.NewCredentialToken()), IssuedAt: now})
	require.NoError(t, err)
	persistence := &invitationStoreFake{invitation: invitation}
	callerID := model.NewUserID()
	authorization := permissiveAccess(t, accesstest.Options{}, []model.UserID{callerID})
	composer, rendered := newTestMail(t, true)
	service := newInvitationServiceForTest(t, persistence, invitationAcademicUnitStoreFake{}, invitationRoleStoreFake{}, authorization, composer, now.Add(time.Hour))
	inv := sessionCaller(callerID, now)

	page, err := service.ListInvitations(context.Background(), inv, ListInvitationsQuery{TargetEmail: "STUDENT@example.edu", Limit: 25})
	require.NoError(t, err)
	require.Len(t, page.Items, 1, "Invitation list = %#v / %#v", page, persistence.listOptions)
	require.Equal(t, invitation.TargetEmail, page.Items[0].TargetEmail, "Invitation list = %#v / %#v", page, persistence.listOptions)
	require.Equal(t, invitation.TargetEmail, persistence.listOptions.TargetEmail, "Invitation list = %#v / %#v", page, persistence.listOptions)
	require.Equal(t, 25, persistence.listOptions.Limit, "Invitation list = %#v / %#v", page, persistence.listOptions)

	resent, err := service.ResendInvitation(context.Background(), inv, ResendInvitationCommand{ID: invitation.ID, ExpectedRevision: invitation.Revision})
	require.NoError(t, err)
	require.NotNil(t, persistence.resent, "Invitation resend = %#v / %#v", resent, persistence.resent)
	require.NotEqual(t, invitation.ClaimHash, persistence.resent.ClaimHash, "Invitation resend = %#v / %#v", resent, persistence.resent)
	require.NotContains(t, resent.String(), persistence.resent.ClaimHash, "Invitation resend = %#v / %#v", resent, persistence.resent)
	require.Equal(t, 1, rendered.Count())
	require.Contains(t, openedMail(t, persistence.resent.Delivery).Text, "/join#token=", "Invitation resend = %#v / %#v", resent, persistence.resent)

	revoked, err := service.RevokeInvitation(context.Background(), inv, RevokeInvitationCommand{ID: invitation.ID, ExpectedRevision: invitation.Revision})
	require.NoError(t, err)
	require.NotNil(t, persistence.revoked, "Invitation revoke = %#v", revoked)
	require.Equal(t, model.InvitationRevoked, revoked.State, "Invitation revoke = %#v", revoked)
	require.NotNil(t, persistence.revoked.RevocationNotice, "Invitation revoke = %#v", revoked)
	require.Equal(t, model.MailTemplateAccessInvitationRevoked, persistence.revoked.RevocationNotice.Delivery.TemplateKey, "Invitation revoke = %#v", revoked)
	require.Equal(t, []model.Action{model.ActionInvitationView, model.ActionInvitationManage, model.ActionInvitationManage}, decidedActions(authorization), "Invitation administration authorization")
}

// A repeated resend shows the invitation as it is now, and only to someone who
// may view it: managing invitations does not imply seeing what others have
// done to one since.
func TestRepeatedResendShowsTheInvitationOnlyToWhoeverMayViewIt(t *testing.T) {
	now := model.TimeFromMillis(1_800_000_000_000)
	classID := model.NewClassID()
	invitation, err := model.NewStudentClassInvitation(model.StudentClassInvitationInput{ID: model.NewInvitationID(),
		TargetEmail: "student@example.edu", ClassID: classID, AcademicPeriodID: model.NewAcademicPeriodID(),
		IntendedStartsAt: now, InviterUserID: model.NewUserID(), ScopeType: model.RoleScopeClass,
		ScopeID: classID.String(), ClaimHash: model.HashInvitationClaim(model.NewCredentialToken()), IssuedAt: now})
	require.NoError(t, err)

	for _, test := range []struct {
		name    string
		actions []model.Action
		allowed bool
	}{
		{name: "manager who may view", actions: []model.Action{model.ActionInvitationManage, model.ActionInvitationView}, allowed: true},
		{name: "manager who may not view", actions: []model.Action{model.ActionInvitationManage}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Someone else resent the invitation twice after the first resend.
			later := *invitation
			later.Revision += 2
			later.UpdatedAt = now.Add(time.Minute)
			persistence := &invitationStoreFake{invitation: &later, administrationReplayed: true}
			callerID := model.NewUserID()
			authorization := permissiveAccess(t, accesstest.Options{Grants: []accesstest.Grant{{UserID: callerID, Actions: test.actions}}}, nil)
			composer, _ := newTestMail(t, true)
			service := newInvitationServiceForTest(t, persistence, invitationAcademicUnitStoreFake{}, invitationRoleStoreFake{}, authorization, composer, now.Add(time.Hour))

			repeated, err := service.ResendInvitation(context.Background(), sessionCaller(callerID, now),
				ResendInvitationCommand{ID: invitation.ID, ExpectedRevision: invitation.Revision})
			if !test.allowed {
				require.Error(t, err, "repeat=%#v", repeated)
				require.Equal(t, InvitationAdministrationView{}, repeated)
				return
			}
			require.NoError(t, err)
			require.True(t, repeated.Replayed)
			require.Equal(t, later.Revision, repeated.Revision, "a repeat shows the invitation as it is now, with its own revision")
			require.Equal(t, later.UpdatedAt, repeated.UpdatedAt)
			require.Nil(t, repeated.Delivery, "no delivery from the first submission sits beside the current invitation")
		})
	}
}
