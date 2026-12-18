// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// examAuthority is what lets userID take one action on an exam: a live session,
// a current membership of the exam's unit and a role that grants it. Whether
// they also manage the exam is up to the caller. Without that, only an override
// is worth asking for.
func examAuthority(t *testing.T, ctx context.Context, ss store.Store, examID model.ExamID, userID model.UserID, action model.Action) store.ExamAuthority {
	t.Helper()
	exam, err := ss.ExamAuthoring().Resolve(ctx, examID)
	require.NoError(t, err)
	return store.ExamAuthority{Principal: examPrincipal(t, ctx, ss, userID, exam.AcademicUnitID), Action: action}
}

// examCreationAuthority lets userID create exams in a unit as its member.
func examCreationAuthority(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID, unitID model.AcademicUnitID) store.ExamCreationAuthority {
	t.Helper()
	return store.ExamCreationAuthority{Principal: examPrincipal(t, ctx, ss, userID, unitID), Action: model.ActionExamCreate}
}

// examActions are the actions that change an exam or what hangs off it.
// examPrincipal's role grants each with its override. It grants no reading, so
// a suite can still decide what its users see.
var examActions = []model.Action{
	model.ActionExamManage, model.ActionExamPublish,
	model.ActionExamSittingCreate, model.ActionExamSittingManage,
	model.ActionSubmissionReview, model.ActionSubmissionRelease,
}

type examPrincipalKey struct {
	ss     store.Store
	userID model.UserID
	unitID model.AcademicUnitID
}

type signedInExamUser struct {
	principal model.Principal
	until     time.Time
}

// examPrincipals keeps the principals of examPrincipal. A suite asks for the
// same few users often, and a user can have only so many sessions.
var examPrincipals sync.Map

// examPrincipal signs the user in as a member of the unit who may take every one
// of examActions on its exams. It returns the same session until that is close
// to expiring on the Store's clock. What a test takes away from the user stays
// taken away until then.
func examPrincipal(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID, unitID model.AcademicUnitID) model.Principal {
	t.Helper()
	key := examPrincipalKey{ss: ss, userID: userID, unitID: unitID}
	now := DatabaseNow(t, ss)
	if found, ok := examPrincipals.Load(key); ok {
		if user := found.(signedInExamUser); now.Before(user.until) && !now.Before(user.principal.AuthenticatedAt) {
			return user.principal
		}
	}
	granted := []model.Action{model.ActionExamCreate, model.ActionExamCreateOverride}
	for _, action := range examActions {
		override, _ := model.ExamOverride(action)
		granted = append(granted, action, override)
	}
	principal := examAuthorPrincipal(t, ctx, ss, userID, unitID, granted...)
	examPrincipals.Store(key, signedInExamUser{principal: principal, until: now.Add(10 * time.Minute)})
	return principal
}

// examAuthorPrincipal signs the user in as a current member of the unit whose
// role, held only there, allows the actions.
func examAuthorPrincipal(
	t *testing.T, ctx context.Context, ss store.Store,
	userID model.UserID, unitID model.AcademicUnitID, actions ...model.Action,
) model.Principal {
	t.Helper()
	now := DatabaseNow(t, ss)
	currentUnitMember(t, ctx, ss, userID, unitID)
	grantInUnit(t, ctx, ss, userID, unitID, actions...)
	// Suites move the store's clock ahead. A session records its start by this
	// machine's clock, but the store decides whether it has expired.
	session, credentials, _ := newSessionAt(userID.String(), now)
	session.AuthenticatedAt = model.NowUTC()
	if now.Before(session.AuthenticatedAt) {
		session.AuthenticatedAt = now
	}
	session.LastActivityAt = session.AuthenticatedAt
	session, credentials, err := SaveSession(ctx, ss, testSessionCreation(t, ctx, ss, session, credentials, 10))
	require.NoError(t, err)
	return sessionPrincipal(session, credentials[0])
}

func sessionPrincipal(session *model.Session, access *model.SessionCredential) model.Principal {
	return model.Principal{UserID: session.UserID, SessionID: session.ID, CredentialID: model.PrincipalCredentialID(access.ID),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password", AuthenticationStrength: session.AuthenticationStrength,
		AuthenticatedAt: session.AuthenticatedAt, ClientType: session.ClientType}
}

// grantInUnit gives the user a role, held only in the unit, that allows the
// actions.
func grantInUnit(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID, unitID model.AcademicUnitID, actions ...model.Action) {
	t.Helper()
	permissions := make([]string, len(actions))
	for index, action := range actions {
		permissions[index] = string(action)
	}
	role, err := SaveRole(ctx, ss, &model.Role{Name: "author-" + model.NewRoleID().String(), DisplayName: "Exam author", Permissions: permissions})
	require.NoError(t, err)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: userID, RoleID: role.ID,
		ScopeType: model.RoleScopeAcademicUnit, ScopeID: unitID.String(), StartsAt: DatabaseNow(t, ss).Add(-time.Minute)})
	require.NoError(t, err)
}

// currentUnitMember returns the user's current membership of the unit, and
// makes them a member if they have none.
func currentUnitMember(t *testing.T, ctx context.Context, ss store.Store, userID model.UserID, unitID model.AcademicUnitID) *model.AcademicUnitMember {
	t.Helper()
	now := DatabaseNow(t, ss)
	memberships, err := ss.AcademicUnitMember().ListActiveByUser(ctx, userID, now)
	require.NoError(t, err)
	for _, membership := range memberships {
		if membership.AcademicUnitID == unitID {
			return membership
		}
	}
	membership, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{AcademicUnitID: unitID, UserID: userID, StartsAt: now.Add(-time.Minute)})
	require.NoError(t, err)
	return membership
}
