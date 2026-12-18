// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// This conformance structure is adapted from Mattermost's per-model store
// tests. See server/NOTICE for exact provenance.

package storetest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestRoleBindingStore(t *testing.T, ss store.Store) {
	t.Run("CurrentGrantsUseDatabaseTime", func(t *testing.T) { testCurrentGrantsAtDatabaseTime(t, ss) })
	t.Run("ImmediateGrantStartsAtDatabaseTime", func(t *testing.T) { testImmediateGrantStartsAtDatabaseTime(t, ss) })
	t.Run("CurrentGrantsPageByAction", func(t *testing.T) { testCurrentGrantsPageByAction(t, ss) })
	t.Run("CancelBeforeStart", func(t *testing.T) { testRoleBindingCancelBeforeStart(t, ss) })
	t.Run("ExpiryDeadlines", func(t *testing.T) { testRoleBindingExpiryDeadlines(t, ss) })
	t.Run("ActiveIntervalPrecision", func(t *testing.T) { testRoleBindingActiveIntervalPrecision(t, ss) })
	t.Run("VisibleSummariesByUsers", func(t *testing.T) { testRoleBindingVisibleSummariesByUsers(t, ss) })
	t.Run("TeachersByClasses", func(t *testing.T) { testRoleBindingTeachersByClasses(t, ss) })
	t.Run("ClassScopeNeedsUnitMember", func(t *testing.T) { testRoleBindingClassScopeNeedsUnitMember(t, ss) })
	t.Run("CurrentByRoles", func(t *testing.T) { testRoleBindingCurrentByRoles(t, ss) })
	t.Run("HoldersByRoles", func(t *testing.T) { testRoleBindingHoldersByRoles(t, ss) })
	t.Run("AuditedMutations", func(t *testing.T) {
		ctx := context.Background()
		institution := saveInstitution(t, ctx, ss)
		user := saveUser(t, ctx, ss)
		role, err := SaveRole(ctx, ss, &model.Role{Name: "audited-binding-role", DisplayName: "Audited", Permissions: []string{string(model.ActionClassView)}})
		require.NoError(t, err)
		at := model.NowUTC()
		_, err = ss.RoleBinding().Save(ctx, &store.RoleBindingCreation{
			Binding: &model.RoleBinding{
				UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
				ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(at),
				GrantedByUserID: user.ID, GrantedVia: model.RoleBindingGrantedManually,
			},
			AuditEventID: model.NewAuditEventID(), AuditAt: at,
		})
		require.Error(t, err, "Save succeeded without audit attempt")
		attempt, err := ss.Audit().Save(ctx, &model.AuditEvent{
			Action:    string(model.ActionRoleManage),
			Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
			ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
			Status: model.AuditStatusAttempt, NodeID: "test-node",
		})
		require.NoError(t, err)
		staleUpdatedAt := role.UpdatedAt
		stalePermissions := append([]string(nil), role.Permissions...)
		role.DisplayName = "Audited Updated"
		role, err = UpdateRole(ctx, ss, role)
		require.NoError(t, err)
		_, err = ss.RoleBinding().Save(ctx, &store.RoleBindingCreation{
			Binding: &model.RoleBinding{
				UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
				ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(at),
				GrantedByUserID: user.ID, GrantedVia: model.RoleBindingGrantedManually,
			},
			ExpectedRoleUpdatedAt: staleUpdatedAt, ExpectedRolePermissions: stalePermissions,
			AuditEventID: attempt.ID, AuditAt: at,
		})
		require.True(t, store.IsConflict(err), "Save(stale role snapshot) error")
		attempt, err = ss.Audit().Save(ctx, &model.AuditEvent{
			Action: string(model.ActionRoleManage), Resource: model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
			ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(), Status: model.AuditStatusAttempt, NodeID: "test-node",
		})
		require.NoError(t, err)
		createNotice := classMemberPreparedMail(t, &model.ClassMember{UserID: user.ID},
			model.MailTemplateAuthorizationInstitutionRoleAssigned, model.TimeUTC(at))
		saved, err := ss.RoleBinding().Save(ctx, &store.RoleBindingCreation{
			Binding: &model.RoleBinding{
				UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
				ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(at),
				GrantedByUserID: user.ID, GrantedVia: model.RoleBindingGrantedManually,
			},
			ExpectedRoleUpdatedAt: role.UpdatedAt, ExpectedRolePermissions: append([]string(nil), role.Permissions...),
			Recipient: new(*user), Notice: createNotice,
			AuditEventID: attempt.ID, AuditAt: at,
		})
		require.NoError(t, err)
		require.Equal(t, model.RoleBindingGrantedManually, saved.GrantedVia, "the grant keeps how it was made")
		require.Equal(t, user.ID, saved.GrantedByUserID, "the grant keeps who made it")
		require.NoError(t, requireClassMemberMail(t, ctx, ss, createNotice, model.MailTemplateAuthorizationInstitutionRoleAssigned))
		endAttempt, err := ss.Audit().Save(ctx, &model.AuditEvent{
			Action:    string(model.ActionRoleManage),
			Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
			ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
			Status: model.AuditStatusAttempt, NodeID: "test-node",
		})
		require.NoError(t, err)
		endNotice := classMemberPreparedMail(t, &model.ClassMember{UserID: user.ID},
			model.MailTemplateAuthorizationInstitutionRoleEnded, model.TimeUTC(at.Add(1*time.Millisecond)))
		ended, err := ss.RoleBinding().End(ctx, &store.RoleBindingEnd{
			ID: saved.ID, EndAt: at.Add(1 * time.Millisecond), Recipient: new(*user), Notice: endNotice,
			AuditEventID: endAttempt.ID, AuditAt: at.Add(1 * time.Millisecond),
		})
		require.NoError(t, err)
		require.NoError(t, requireClassMemberMail(t, ctx, ss, endNotice, model.MailTemplateAuthorizationInstitutionRoleEnded))
		require.True(t, at.Add(1*time.Millisecond).Equal(ended.EndsAt.Time))
	})
	t.Run("ScopedUserProjection", func(t *testing.T) {
		ctx := context.Background()
		institution := saveInstitution(t, ctx, ss)
		root := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "binding-root")
		child := saveAcademicUnit(t, ctx, ss, institution.ID.String(), root.ID.String(), "binding-child")
		sibling := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "binding-sibling")
		programme := saveProgramme(t, ctx, ss, child.ID.String(), "binding-programme")
		level := saveProgrammeLevel(t, ctx, ss, programme.ID.String(), "binding-level")
		period := saveAcademicPeriod(t, ctx, ss, institution.ID.String(), "binding-period", 1_800_000_000_000)
		class := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "binding-class")
		user := saveUser(t, ctx, ss)
		role, err := SaveRole(ctx, ss, &model.Role{Name: "binding-scope-reader", DisplayName: "Reader", Permissions: []string{string(model.ActionClassView)}})
		require.NoError(t, err)
		start := model.GetMillis()
		bindings := make([]*model.RoleBinding, 0, 4)
		for _, scope := range []struct {
			kind model.RoleScopeType
			id   string
		}{
			{model.RoleScopeInstitution, institution.ID.String()},
			{model.RoleScopeAcademicUnit, child.ID.String()},
			{model.RoleScopeAcademicUnit, sibling.ID.String()},
			{model.RoleScopeClass, class.ID.String()},
		} {
			saved, saveErr := SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: scope.kind, ScopeID: scope.id, StartsAt: model.TimeFromMillis(start)})
			require.NoError(t, saveErr)
			bindings = append(bindings, saved)
		}
		visible, err := ss.RoleBinding().ListVisibleByUser(ctx, user.ID, store.UserVisibilityScope{AcademicUnitRootIDs: []model.AcademicUnitID{root.ID}})
		require.NoError(t, err)
		seen := map[model.RoleBindingID]bool{}
		for _, binding := range visible {
			seen[binding.ID] = true
		}
		require.Len(t, visible, 2)
		require.True(t, seen[bindings[1].ID])
		require.True(t, seen[bindings[3].ID])
		require.False(t, seen[bindings[0].ID])
		require.False(t, seen[bindings[2].ID])
	})
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	user := saveUserWithPassword(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{
		Name: "class-reader", DisplayName: "Class Reader",
		Permissions: []string{string(model.ActionClassView)},
	})
	require.NoError(t, err)
	start := model.NowUTC()
	binding, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{
		UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(start),
	})
	require.NoError(t, err)
	require.True(t, binding.ID.IsValid())
	got, err := ss.RoleBinding().Get(ctx, binding.ID)
	require.NoError(t, err)
	byUser, err := ss.RoleBinding().ListByUser(ctx, user.ID)
	require.NoError(t, err)
	byScope, err := ss.RoleBinding().ListByScope(
		ctx, model.RoleScopeInstitution, institution.ID.String(),
	)
	require.NoError(t, err)
	active, err := ss.RoleBinding().ListActiveByUser(ctx, user.ID, model.TimeUTC(start.Add(1*time.Millisecond)))
	require.NoError(t, err)
	require.Equal(t, binding.ID, got.ID, "binding queries = %#v/%d/%d", got, len(byUser), len(byScope))
	require.Len(t, byUser, 1, "binding queries = %#v/%d/%d", got, len(byUser), len(byScope))
	require.Len(t, byScope, 1, "binding queries = %#v/%d/%d", got, len(byUser), len(byScope))
	require.Len(t, active, 1, "binding queries = %#v/%d/%d", got, len(byUser), len(byScope))
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{
		UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(start.Add(1 * time.Millisecond)),
	})
	require.True(t, store.IsConflict(err), "overlapping Save() error")
	ended, err := EndRoleBinding(ctx, ss, binding.ID, start.Add(2*time.Millisecond))
	require.NoError(t, err)
	require.True(t, start.Add(2*time.Millisecond).Equal(ended.EndsAt.Time))
	active, err = ss.RoleBinding().ListActiveByUser(ctx, user.ID, model.TimeUTC(start.Add(3*time.Millisecond)))
	require.NoError(t, err)
	require.Empty(t, active)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{
		UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeClass,
		ScopeID: model.NewID(), StartsAt: model.TimeUTC(start),
	})
	var reference *store.ErrReference
	require.ErrorAs(t, err, &reference)
	require.Equal(t, "role_bindings_class_scope_fkey", reference.Constraint)

	adminRole, err := SaveRole(ctx, ss, &model.Role{
		Name: model.SystemAdministratorRoleName, DisplayName: "System Administrator",
		Permissions: model.AllActions(), BuiltIn: true,
	})
	require.NoError(t, err)
	firstAdmin, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{
		UserID: user.ID, RoleID: adminRole.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(start),
	})
	require.NoError(t, err)
	_, err = EndRoleBinding(ctx, ss, firstAdmin.ID, start.Add(10*time.Millisecond))
	require.True(t, store.IsConflict(err), "End(last system administrator) error")
	secondUser := saveUserWithPassword(t, ctx, ss)
	secondAdmin, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{
		UserID: secondUser.ID, RoleID: adminRole.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(start),
	})
	require.NoError(t, err)
	_, err = EndRoleBinding(ctx, ss, firstAdmin.ID, start.Add(10*time.Millisecond))
	require.NoError(t, err)
	thirdUser := saveUserWithPassword(t, ctx, ss)
	thirdAdmin, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{
		UserID: thirdUser.ID, RoleID: adminRole.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: model.TimeUTC(start),
	})
	require.NoError(t, err)
	startRace := make(chan struct{})
	endErrors := make(chan error, 2)
	var workers sync.WaitGroup
	for _, id := range []string{secondAdmin.ID.String(), thirdAdmin.ID.String()} {
		id := id
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-startRace
			_, endErr := EndRoleBinding(ctx, ss, model.RoleBindingID(id), start.Add(20*time.Millisecond))
			endErrors <- endErr
		}()
	}
	close(startRace)
	workers.Wait()
	close(endErrors)
	succeeded, conflicted := 0, 0
	for endErr := range endErrors {
		switch {
		case endErr == nil:
			succeeded++
		case store.IsConflict(endErr):
			conflicted++
		default:
			require.FailNow(t, fmt.Sprintf("concurrent administrator End() error = %v", endErr))
		}
	}
	require.Equal(t, 1, succeeded, "concurrent administrator End() results = success")
	require.Equal(t, 1, conflicted, "concurrent administrator End() results = success")

	// This case advances the shared Store clock beyond the grant.
	t.Run("ImmediateGrantWithEnd", func(t *testing.T) { testImmediateGrantWithEnd(t, ss) })
}

func testRoleBindingActiveIntervalPrecision(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	user := saveUser(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{
		Name: "precise-binding-reader", DisplayName: "Precise Binding Reader",
		Permissions: []string{string(model.ActionClassView)},
	})
	require.NoError(t, err)
	start := time.Date(2026, 9, 5, 12, 0, 0, 123200000, time.FixedZone("offset", 3600))
	end := start.Add(time.Second + 500*time.Microsecond)
	binding, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{
		UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: start, EndsAt: model.OptionalTimeFrom(end),
	})
	require.NoError(t, err)
	for _, test := range []struct {
		name   string
		at     time.Time
		active bool
	}{
		{"before start", start.Add(-time.Microsecond), false},
		{"at start", start, true},
		{"before end", end.Add(-time.Microsecond), true},
		{"submicrosecond before end", end.Add(-time.Nanosecond), true},
		{"at end", end, false},
		{"after end in same millisecond", end.Add(time.Microsecond), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			active, err := ss.RoleBinding().ListActiveByUser(ctx, user.ID, test.at)
			require.NoError(t, err)
			if test.active {
				require.Len(t, active, 1, "active bindings at %v", test.at)
				require.Equal(t, binding.ID, active[0].ID, "active bindings at %v", test.at)
			} else {
				require.Empty(t, active, "active bindings at %v", test.at)
			}
		})
	}
}

// testRoleBindingTeachersByClasses pins that a Class's teachers are the
// distinct current holders of an unarchived role bound at the Class itself,
// by name, counted past the limit, for a whole page in one read.
func testRoleBindingClassScopeNeedsUnitMember(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := model.NewID()[:12]
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "member-unit-"+token)
	otherUnit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "member-other-"+token)
	programme := saveProgramme(t, ctx, ss, unit.ID.String(), "member-programme-"+token)
	level := saveProgrammeLevel(t, ctx, ss, programme.ID.String(), "member-level-"+token)
	period := saveAcademicPeriod(t, ctx, ss, institution.ID.String(), "member-period-"+token, 1_800_000_000_000)
	class := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "member-class-"+token)
	role, err := SaveRole(ctx, ss, &model.Role{Name: "member-teaching-" + strings.ToLower(token), DisplayName: "Teaching", Permissions: []string{string(model.ActionExamManage)}})
	require.NoError(t, err)
	start := model.TimeUTC(model.NowUTC().Add(-time.Second))
	grant := func(user *model.User, startsAt time.Time) error {
		t.Helper()
		auditID, at, auditErr := beginFixtureAudit(ctx, ss)
		require.NoError(t, auditErr)
		_, saveErr := ss.RoleBinding().Save(ctx, &store.RoleBindingCreation{
			Binding: &model.RoleBinding{
				UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeClass, ScopeID: class.ID.String(), StartsAt: startsAt,
				GrantedByUserID: user.ID, GrantedVia: model.RoleBindingGrantedManually,
			},
			ExpectedRoleUpdatedAt: role.UpdatedAt, ExpectedRolePermissions: role.Permissions,
			AuditEventID: auditID, AuditAt: at,
		})
		return saveErr
	}
	member := func(user *model.User, unitID model.AcademicUnitID, startsAt time.Time) {
		t.Helper()
		_, saveErr := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{AcademicUnitID: unitID, UserID: user.ID, StartsAt: startsAt})
		require.NoError(t, saveErr)
	}
	requireRefused := func(err error, message string) {
		t.Helper()
		var conflict *store.ErrConflict
		require.ErrorAs(t, err, &conflict, message)
		require.Equal(t, "role_bindings_class_scope_member", conflict.Constraint, message)
	}

	stranger := saveUser(t, ctx, ss)
	requireRefused(grant(stranger, start), "an account outside the unit")

	elsewhere := saveUser(t, ctx, ss)
	member(elsewhere, otherUnit.ID, start)
	requireRefused(grant(elsewhere, start), "a member of another unit")

	later := saveUser(t, ctx, ss)
	member(later, unit.ID, start.Add(time.Hour))
	requireRefused(grant(later, start), "a member whose membership starts after the binding")
	require.NoError(t, grant(later, start.Add(time.Hour)), "a binding that starts with the membership")

	teacher := saveUser(t, ctx, ss)
	member(teacher, unit.ID, start)
	require.NoError(t, grant(teacher, start), "a current member of the class's unit")

	// Adding someone to the unit and then giving them a class role, both at
	// once, on a node whose clock is ahead of or behind the database: the
	// membership and the grant both start by the database's clock, so the
	// grant finds the membership it needs.
	for name, skew := range map[string]time.Duration{"node ahead": 2 * time.Second, "node behind": -2 * time.Second} {
		joined := saveUser(t, ctx, ss)
		requestedAt := DatabaseNow(t, ss).Add(skew)
		candidate := &model.AcademicUnitMember{AcademicUnitID: unit.ID, UserID: joined.ID}
		candidate.PrepareCreate(model.NewAcademicUnitMemberID(), requestedAt)
		before := DatabaseNow(t, ss)
		membership, createErr := ss.AcademicUnitMember().Create(ctx, &store.AcademicUnitMemberCreation{Member: candidate,
			Immediate: true, AuditEventID: saveAcademicUnitAuditAttempt(t, ctx, ss, unit.ID.String()).ID, AuditAt: requestedAt})
		require.NoError(t, createErr, name)
		require.False(t, membership.StartsAt.Before(before), "%s: the membership started before it was decided", name)
		require.False(t, membership.StartsAt.After(DatabaseNow(t, ss)), "%s: the membership starts by the database's clock", name)
		require.True(t, membership.CreatedAt.Equal(model.TimeUTC(requestedAt)), "%s: the record keeps the request's instant", name)
		auditID, _, auditErr := beginFixtureAudit(ctx, ss)
		require.NoError(t, auditErr)
		_, saveErr := ss.RoleBinding().Save(ctx, &store.RoleBindingCreation{
			Binding: &model.RoleBinding{UserID: joined.ID, RoleID: role.ID, ScopeType: model.RoleScopeClass, ScopeID: class.ID.String(),
				GrantedByUserID: joined.ID, GrantedVia: model.RoleBindingGrantedManually},
			Immediate: true, ExpectedRoleUpdatedAt: role.UpdatedAt, ExpectedRolePermissions: role.Permissions,
			AuditEventID: auditID, AuditAt: requestedAt,
		})
		require.NoError(t, saveErr, "%s: an immediate class grant to the new member", name)
	}
}

func testRoleBindingTeachersByClasses(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := model.NewID()[:12]
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "teachers-unit-"+token)
	programme := saveProgramme(t, ctx, ss, unit.ID.String(), "teachers-programme-"+token)
	level := saveProgrammeLevel(t, ctx, ss, programme.ID.String(), "teachers-level-"+token)
	period := saveAcademicPeriod(t, ctx, ss, institution.ID.String(), "teachers-period-"+token, 1_800_000_000_000)
	class := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "teachers-class-"+token)
	other := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "teachers-other-"+token)
	empty := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "teachers-empty-"+token)
	role := func(name string, permission model.Action) *model.Role {
		saved, err := SaveRole(ctx, ss, &model.Role{Name: "teachers-" + name + "-" + strings.ToLower(token), DisplayName: name, Permissions: []string{string(permission)}})
		require.NoError(t, err)
		return saved
	}
	teaching := role("teaching", model.ActionExamManage)
	marking := role("marking", model.ActionSubmissionReview)
	retired := role("retired", model.ActionExamManage)
	observer := role("observer", model.ActionClassView)
	named := func(name string) *model.User {
		user := newUser()
		user.DisplayName = name + " " + token
		saved, err := createUser(t, ctx, ss, user)
		require.NoError(t, err)
		return saved
	}
	ada, brook, cleo, dev, eli := named("Ada"), named("Brook"), named("Cleo"), named("Dev"), named("Eli")
	start := model.NowUTC().Add(-time.Second)
	bind := func(user *model.User, role *model.Role, scopeType model.RoleScopeType, scopeID string) *model.RoleBinding {
		saved, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{
			UserID: user.ID, RoleID: role.ID, ScopeType: scopeType, ScopeID: scopeID, StartsAt: model.TimeUTC(start),
		})
		require.NoError(t, err)
		return saved
	}
	// Dev holds two roles at the Class and is one teacher.
	bind(dev, teaching, model.RoleScopeClass, class.ID.String())
	bind(dev, marking, model.RoleScopeClass, class.ID.String())
	bind(brook, teaching, model.RoleScopeClass, class.ID.String())
	bind(cleo, marking, model.RoleScopeClass, class.ID.String())
	bind(ada, teaching, model.RoleScopeClass, class.ID.String())
	// Not teachers of the Class: an ended binding, an archived role, a
	// binding at the Class's unit, and a binding at another Class.
	ended := bind(eli, teaching, model.RoleScopeClass, class.ID.String())
	_, err := EndRoleBinding(ctx, ss, ended.ID, start.Add(10*time.Millisecond))
	require.NoError(t, err)
	// A role is archived only once nobody holds it.
	held := bind(eli, retired, model.RoleScopeClass, class.ID.String())
	bind(eli, observer, model.RoleScopeClass, class.ID.String())
	_, err = EndRoleBinding(ctx, ss, held.ID, start.Add(10*time.Millisecond))
	require.NoError(t, err)
	_, err = ArchiveRole(ctx, ss, retired.ID, model.NowUTC())
	require.NoError(t, err)
	bind(eli, teaching, model.RoleScopeAcademicUnit, unit.ID.String())
	bind(eli, teaching, model.RoleScopeClass, other.ID.String())

	read := func(limit int) []store.ClassTeachers {
		t.Helper()
		teachers, readErr := ss.RoleBinding().ListTeachersByClasses(ctx, store.ClassTeacherOptions{
			ClassIDs: []model.ClassID{class.ID, other.ID, empty.ID}, ActiveAt: model.NowUTC(), Limit: limit,
		})
		require.NoError(t, readErr)
		return teachers
	}
	got := read(3)
	byClass := map[model.ClassID]store.ClassTeachers{}
	for _, teachers := range got {
		byClass[teachers.ClassID] = teachers
	}
	require.Len(t, got, 2, "a Class with no teacher is omitted")
	require.Equal(t, store.ClassTeachers{ClassID: class.ID, UserIDs: []model.UserID{ada.ID, brook.ID, cleo.ID}, More: 1}, byClass[class.ID],
		"the first three distinct current teachers by name, and the one past them")
	require.Equal(t, store.ClassTeachers{ClassID: other.ID, UserIDs: []model.UserID{eli.ID}}, byClass[other.ID])

	none, err := ss.RoleBinding().ListTeachersByClasses(ctx, store.ClassTeacherOptions{ActiveAt: model.NowUTC(), Limit: 3})
	require.NoError(t, err)
	require.Empty(t, none)

	var invalid *store.ErrInvalidInput
	for name, options := range map[string]store.ClassTeacherOptions{
		"missing clock": {ClassIDs: []model.ClassID{class.ID}, Limit: 3},
		"zero limit":    {ClassIDs: []model.ClassID{class.ID}, ActiveAt: model.NowUTC()},
		"invalid class": {ClassIDs: []model.ClassID{"not-an-id"}, ActiveAt: model.NowUTC(), Limit: 3},
	} {
		t.Run(name, func(t *testing.T) {
			_, readErr := ss.RoleBinding().ListTeachersByClasses(ctx, options)
			require.ErrorAs(t, readErr, &invalid)
		})
	}
}

func testRoleBindingVisibleSummariesByUsers(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := model.NewID()[:12]
	institution := saveInstitution(t, ctx, ss)
	root := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "summary-root-"+token)
	child := saveAcademicUnit(t, ctx, ss, institution.ID.String(), root.ID.String(), "summary-child-"+token)
	sibling := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "summary-sibling-"+token)
	programme := saveProgramme(t, ctx, ss, child.ID.String(), "summary-programme-"+token)
	level := saveProgrammeLevel(t, ctx, ss, programme.ID.String(), "summary-level-"+token)
	period := saveAcademicPeriod(t, ctx, ss, institution.ID.String(), "summary-period-"+token, 1_800_000_000_000)
	class := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "summary-class-"+token)
	role := func(name string) *model.Role {
		saved, err := SaveRole(ctx, ss, &model.Role{Name: "summary-" + strings.ToLower(name) + "-" + strings.ToLower(token), DisplayName: name, Permissions: []string{string(model.ActionClassView)}})
		require.NoError(t, err)
		return saved
	}
	reader, reviewer, marker := role("Reader"), role("Reviewer"), role("Marker")
	user := saveUser(t, ctx, ss)
	other := saveUser(t, ctx, ss)
	start := model.NowUTC().Add(-time.Second)
	offset := 0
	bind := func(user *model.User, role *model.Role, scopeType model.RoleScopeType, scopeID string) *model.RoleBinding {
		offset++
		saved, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{
			UserID: user.ID, RoleID: role.ID, ScopeType: scopeType, ScopeID: scopeID,
			StartsAt: model.TimeUTC(start.Add(time.Duration(offset) * time.Millisecond)),
		})
		require.NoError(t, err)
		return saved
	}
	bind(user, reader, model.RoleScopeInstitution, institution.ID.String())
	bind(user, reader, model.RoleScopeAcademicUnit, child.ID.String())
	bind(user, reviewer, model.RoleScopeAcademicUnit, sibling.ID.String())
	bind(user, reviewer, model.RoleScopeClass, class.ID.String())
	bind(user, marker, model.RoleScopeAcademicUnit, child.ID.String())
	endedBinding := bind(user, marker, model.RoleScopeAcademicUnit, root.ID.String())
	_, err := EndRoleBinding(ctx, ss, endedBinding.ID, start.Add(100*time.Millisecond))
	require.NoError(t, err)
	activeAt := model.TimeUTC(start.Add(time.Second))
	summary := func(role *model.Role, scopeType model.RoleScopeType, scopeID, scopeName string) store.RoleBindingSummary {
		return store.RoleBindingSummary{RoleID: role.ID, DisplayName: role.DisplayName, ScopeType: scopeType, ScopeID: scopeID, ScopeName: scopeName}
	}
	read := func(visibility store.UserVisibilityScope, limit int) []store.UserRoleBindingSummary {
		t.Helper()
		visibility.ActiveAt = activeAt
		summaries, readErr := ss.RoleBinding().ListVisibleSummariesByUsers(ctx, store.RoleBindingSummaryOptions{
			UserIDs: []model.UserID{user.ID, other.ID}, Visibility: visibility, Limit: limit,
		})
		require.NoError(t, readErr)
		return summaries
	}

	require.Equal(t, []store.UserRoleBindingSummary{{UserID: user.ID, More: 2, Bindings: []store.RoleBindingSummary{
		summary(reader, model.RoleScopeInstitution, institution.ID.String(), institution.DisplayName),
		summary(reader, model.RoleScopeAcademicUnit, child.ID.String(), child.DisplayName),
		summary(reviewer, model.RoleScopeAcademicUnit, sibling.ID.String(), sibling.DisplayName),
	}}}, read(store.UserVisibilityScope{InstitutionWide: true}, 3),
		"Institution-wide: the oldest three of five current bindings, named; the ended binding and a User with none are absent")
	require.Equal(t, []store.UserRoleBindingSummary{{UserID: user.ID, More: 1, Bindings: []store.RoleBindingSummary{
		summary(reader, model.RoleScopeAcademicUnit, child.ID.String(), child.DisplayName),
		summary(reviewer, model.RoleScopeClass, class.ID.String(), class.DisplayName),
	}}}, read(store.UserVisibilityScope{AcademicUnitRootIDs: []model.AcademicUnitID{root.ID}}, 2),
		"a unit scope lists and counts only bindings in its subtree and its Classes; the Institution and sibling bindings are not counted")
	require.Equal(t, []store.UserRoleBindingSummary{{UserID: user.ID, Bindings: []store.RoleBindingSummary{
		summary(reviewer, model.RoleScopeClass, class.ID.String(), class.DisplayName),
	}}}, read(store.UserVisibilityScope{ClassIDs: []model.ClassID{class.ID}}, 3), "a Class scope reads its own bindings")
	require.Empty(t, read(store.UserVisibilityScope{}, 3), "no scope reads nothing")
	exact, err := ss.RoleBinding().ListVisibleSummariesByUsers(ctx, store.RoleBindingSummaryOptions{
		UserIDs:    []model.UserID{user.ID, other.ID},
		Visibility: store.UserVisibilityScope{AcademicUnitRootIDs: []model.AcademicUnitID{child.ID}, ActiveAt: activeAt},
		ScopeType:  model.RoleScopeAcademicUnit, ScopeID: child.ID.String(), Limit: 1,
	})
	require.NoError(t, err)
	require.Equal(t, []store.UserRoleBindingSummary{{UserID: user.ID, More: 1, Bindings: []store.RoleBindingSummary{
		summary(reader, model.RoleScopeAcademicUnit, child.ID.String(), child.DisplayName),
	}}}, exact, "an exact scope keeps only the unit's own bindings, not its Classes'")

	var invalid *store.ErrInvalidInput
	for name, options := range map[string]store.RoleBindingSummaryOptions{
		"missing clock": {UserIDs: []model.UserID{user.ID}, Visibility: store.UserVisibilityScope{InstitutionWide: true}, Limit: 3},
		"zero limit":    {UserIDs: []model.UserID{user.ID}, Visibility: store.UserVisibilityScope{InstitutionWide: true, ActiveAt: activeAt}},
		"invalid user":  {UserIDs: []model.UserID{"not-an-id"}, Visibility: store.UserVisibilityScope{InstitutionWide: true, ActiveAt: activeAt}, Limit: 3},
		"partial scope": {UserIDs: []model.UserID{user.ID}, Visibility: store.UserVisibilityScope{InstitutionWide: true, ActiveAt: activeAt}, ScopeType: model.RoleScopeAcademicUnit, Limit: 3},
	} {
		t.Run(name, func(t *testing.T) {
			_, readErr := ss.RoleBinding().ListVisibleSummariesByUsers(ctx, options)
			require.ErrorAs(t, readErr, &invalid)
		})
	}
}

func testRoleBindingExpiryDeadlines(t *testing.T, ss store.Store) {
	ctx := t.Context()
	institution := saveInstitution(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{
		Name: "expiry-reader", DisplayName: "Expiry Reader", Permissions: []string{string(model.ActionClassView)},
	})
	require.NoError(t, err)
	bindings := ss.RoleBinding()
	page, err := bindings.ListExpiries(ctx, store.RoleBindingExpiryCursor{}, 1)
	require.NoError(t, err)
	// Use the same database clock as the scanner, with no timing wait.
	deadline := page.CheckedAt.Add(-time.Second)
	var expired []model.RoleBindingID
	for _, end := range []time.Time{deadline, deadline, page.CheckedAt.Add(time.Hour)} {
		user := saveUser(t, ctx, ss)
		binding, saveErr := SaveRoleBinding(ctx, ss, &model.RoleBinding{
			UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
			ScopeID: institution.ID.String(), StartsAt: deadline.Add(-time.Hour), EndsAt: model.OptionalTimeFrom(end),
		})
		require.NoError(t, saveErr)
		if end.Equal(deadline) {
			expired = append(expired, binding.ID)
		}
	}

	page, err = bindings.ListExpiries(ctx, store.RoleBindingExpiryCursor{At: deadline.Add(-time.Microsecond)}, 1)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	first := page.Items[0]
	page, err = bindings.ListExpiries(ctx, first.Cursor, 1)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	second := page.Items[0]
	require.ElementsMatch(t, expired, []model.RoleBindingID{first.Cursor.ID, second.Cursor.ID})
	require.True(t, first.Cursor.At.Equal(second.Cursor.At))
	require.NotEqual(t, first.UserID, second.UserID)

	page, err = bindings.ListExpiries(ctx, store.RoleBindingExpiryCursor{At: deadline}, 5)
	require.NoError(t, err)
	require.Empty(t, page.Items, "scanned time and the future deadlines do not reappear")
}

func testRoleBindingCancelBeforeStart(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	user := saveUser(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{
		Name: "scheduled-class-reader", DisplayName: "Scheduled Class Reader",
		Permissions: []string{string(model.ActionClassView)},
	})
	require.NoError(t, err)
	now := model.NowUTC()
	proposed := model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: institution.ID.String(), StartsAt: now.Add(time.Hour)}
	saved, err := SaveRoleBinding(ctx, ss, &proposed)
	require.NoError(t, err)

	auditID, auditAt, err := beginFixtureAudit(ctx, ss)
	require.NoError(t, err)
	ended, err := ss.RoleBinding().End(ctx, &store.RoleBindingEnd{
		ID: saved.ID, EndAt: now, AuditEventID: auditID, AuditAt: auditAt,
	})
	require.NoError(t, err)
	require.True(t, ended.StartsAt.Equal(ended.EndsAt.Time))
	audit, err := ss.Audit().Get(ctx, auditID)
	require.NoError(t, err)
	require.Equal(t, model.AuditStatusSuccess, audit.Status)
	active, err := ss.RoleBinding().ListActiveByUser(ctx, user.ID, ended.StartsAt)
	require.NoError(t, err)
	require.Empty(t, active)

	proposed.StartsAt = proposed.StartsAt.Add(-time.Minute)
	replacement, err := SaveRoleBinding(ctx, ss, &proposed)
	require.NoError(t, err)
	require.NotEqual(t, saved.ID, replacement.ID)
}

func testCurrentGrantsAtDatabaseTime(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := t.Context()
	inst := saveInstitution(t, ctx, ss)
	user := saveUser(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{Name: "time-reader", DisplayName: "Reader",
		Permissions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)
	now := DatabaseNow(t, ss)
	binding, err := SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: inst.ID.String(), StartsAt: now.Add(-time.Hour), EndsAt: model.OptionalTimeFrom(now.Add(time.Hour))})
	require.NoError(t, err)
	query := store.RoleGrantQuery{Actions: []string{string(model.ActionClassView)}}
	before, err := ss.RoleBinding().ListCurrentGrants(ctx, user.ID, query)
	require.NoError(t, err)
	require.Len(t, before, 1)
	auditID, auditAt, err := beginFixtureAudit(ctx, ss)
	require.NoError(t, err)
	ended, err := ss.RoleBinding().End(ctx, &store.RoleBindingEnd{
		ID: binding.ID, Immediate: true, EndAt: now.Add(2 * time.Hour), AuditEventID: auditID, AuditAt: auditAt,
	})
	require.NoError(t, err)
	require.False(t, ended.EndsAt.Time.Before(now))
	require.False(t, ended.EndsAt.Time.After(DatabaseNow(t, ss)))
	// An explicit historical lookup on a slow node can still see the
	// grant. Authorization uses the current query, independent of that node.
	history, err := ss.RoleBinding().ListActiveByUser(ctx, user.ID, now.Add(-time.Minute))
	require.NoError(t, err)
	require.Len(t, history, 1)
	after, err := ss.RoleBinding().ListCurrentGrants(ctx, user.ID, query)
	require.NoError(t, err)
	require.Empty(t, after)
}

// testImmediateGrantStartsAtDatabaseTime saves grants requested by a node
// whose clock is ahead of or behind the database. A grant with no start takes
// effect when the store decides it, by the database's clock, so it is usable
// as soon as it commits and never starts before it was decided. The request's
// own instant stays the record's creation time, which its audit and notice
// share. An explicit start, future or past, is kept as given.
func testImmediateGrantStartsAtDatabaseTime(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := t.Context()
	inst := saveInstitution(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{Name: "immediate-reader", DisplayName: "Reader",
		Permissions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)
	query := store.RoleGrantQuery{Actions: []string{string(model.ActionClassView)}}
	grant := func(user *model.User, startsAt time.Time, requestedAt time.Time) *model.RoleBinding {
		t.Helper()
		auditID, _, auditErr := beginFixtureAudit(ctx, ss)
		require.NoError(t, auditErr)
		saved, saveErr := ss.RoleBinding().Save(ctx, &store.RoleBindingCreation{
			Binding: &model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
				ScopeID: inst.ID.String(), StartsAt: startsAt, GrantedByUserID: user.ID, GrantedVia: model.RoleBindingGrantedManually},
			Immediate:             startsAt.IsZero(),
			ExpectedRoleUpdatedAt: role.UpdatedAt, ExpectedRolePermissions: role.Permissions,
			AuditEventID: auditID, AuditAt: requestedAt,
		})
		require.NoError(t, saveErr)
		return saved
	}

	t.Run("end before the database's start", func(t *testing.T) {
		// The node is 2s behind and asks for a grant that ends 1s after its
		// own clock: valid against the provisional start, already over by
		// the database's.
		user := saveUser(t, ctx, ss)
		requestedAt := DatabaseNow(t, ss).Add(-2 * time.Second)
		auditID, _, auditErr := beginFixtureAudit(ctx, ss)
		require.NoError(t, auditErr)
		_, saveErr := ss.RoleBinding().Save(ctx, &store.RoleBindingCreation{
			Binding: &model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
				ScopeID: inst.ID.String(), GrantedByUserID: user.ID, GrantedVia: model.RoleBindingGrantedManually,
				EndsAt: model.OptionalTimeFrom(requestedAt.Add(time.Second))},
			Immediate:             true,
			ExpectedRoleUpdatedAt: role.UpdatedAt, ExpectedRolePermissions: role.Permissions,
			AuditEventID: auditID, AuditAt: requestedAt,
		})
		var invalid *store.ErrInvalidInput
		require.ErrorAs(t, saveErr, &invalid, "an interval over before it starts is invalid input: %v", saveErr)
		require.False(t, store.IsConstraintViolation(saveErr), "the store refuses it, not the database's check")
		current, listErr := ss.RoleBinding().ListCurrentGrants(ctx, user.ID, query)
		require.NoError(t, listErr)
		require.Empty(t, current)
	})

	for name, skew := range map[string]time.Duration{"node ahead": 2 * time.Second, "node behind": -2 * time.Second} {
		t.Run(name, func(t *testing.T) {
			user := saveUser(t, ctx, ss)
			before := DatabaseNow(t, ss)
			requestedAt := before.Add(skew)
			saved := grant(user, time.Time{}, requestedAt)
			after := DatabaseNow(t, ss)
			require.False(t, saved.StartsAt.Before(before), "an immediate grant must not start before it was decided: %v < %v", saved.StartsAt, before)
			require.False(t, saved.StartsAt.After(after), "an immediate grant must start by the database's clock: %v > %v", saved.StartsAt, after)
			require.True(t, saved.CreatedAt.Equal(model.TimeUTC(requestedAt)), "the record keeps the request's instant")
			current, listErr := ss.RoleBinding().ListCurrentGrants(ctx, user.ID, query)
			require.NoError(t, listErr)
			require.Len(t, current, 1, "a committed immediate grant must apply at once")
			stored, getErr := ss.RoleBinding().Get(ctx, saved.ID)
			require.NoError(t, getErr)
			require.True(t, stored.StartsAt.Equal(saved.StartsAt), "the stored start is the one returned")
		})
	}

	t.Run("explicit starts are kept", func(t *testing.T) {
		now := DatabaseNow(t, ss)
		future := saveUser(t, ctx, ss)
		futureStart := now.Add(time.Hour).Truncate(time.Microsecond)
		saved := grant(future, futureStart, now.Add(2*time.Second))
		require.True(t, saved.StartsAt.Equal(futureStart))
		current, listErr := ss.RoleBinding().ListCurrentGrants(ctx, future.ID, query)
		require.NoError(t, listErr)
		require.Empty(t, current, "a scheduled grant must not apply early")

		past := saveUser(t, ctx, ss)
		pastStart := now.Add(-time.Hour).Truncate(time.Microsecond)
		saved = grant(past, pastStart, now.Add(2*time.Second))
		require.True(t, saved.StartsAt.Equal(pastStart))
		current, listErr = ss.RoleBinding().ListCurrentGrants(ctx, past.ID, query)
		require.NoError(t, listErr)
		require.Len(t, current, 1)
	})
}

func testCurrentGrantsPageByAction(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := t.Context()
	inst := saveInstitution(t, ctx, ss)
	user := saveUser(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{Name: "scope-reader", DisplayName: "Reader", Permissions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)
	other, err := SaveRole(ctx, ss, &model.Role{Name: "other-reader", DisplayName: "Other", Permissions: []string{string(model.ActionUserView)}})
	require.NoError(t, err)
	at := DatabaseNow(t, ss).Add(-time.Hour)
	_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: user.ID, RoleID: other.ID, ScopeType: model.RoleScopeInstitution,
		ScopeID: inst.ID.String(), StartsAt: at})
	require.NoError(t, err)
	var roots []model.AcademicUnitID
	for i := 1; i <= 257; i++ {
		unit := saveAcademicUnit(t, ctx, ss, inst.ID.String(), "", fmt.Sprintf("scope-%d", i))
		roots = append(roots, unit.ID)
		_, err = SaveRoleBinding(ctx, ss, &model.RoleBinding{UserID: user.ID, RoleID: role.ID, ScopeType: model.RoleScopeAcademicUnit,
			ScopeID: unit.ID.String(), StartsAt: at})
		require.NoError(t, err)
		if i < 255 {
			continue
		}
		query := store.RoleGrantQuery{Actions: []string{string(model.ActionClassView)}}
		seen := map[string]bool{}
		for {
			page, listErr := ss.RoleBinding().ListCurrentGrants(ctx, user.ID, query)
			require.NoError(t, listErr)
			require.LessOrEqual(t, len(page), store.RoleGrantPageSize)
			for _, grant := range page {
				require.Equal(t, role.ID, grant.RoleID)
				require.False(t, seen[grant.ScopeID])
				seen[grant.ScopeID] = true
			}
			if len(page) < store.RoleGrantPageSize {
				break
			}
			query.AfterID = page[len(page)-1].ID
		}
		require.Len(t, seen, i)
	}
	programme := saveProgramme(t, ctx, ss, roots[len(roots)-1].String(), "last-root")
	level := saveProgrammeLevel(t, ctx, ss, programme.ID.String(), "year")
	period := saveAcademicPeriod(t, ctx, ss, inst.ID.String(), "visible-period", model.MillisFromTime(at))
	last := saveClass(t, ctx, ss, level.ID.String(), period.ID.String(), "visible-class")
	visible, err := ss.Class().SearchVisible(ctx, store.ClassSearchOptions{
		Visibility: store.ClassVisibilityScope{AcademicUnitRootIDs: roots}, Term: last.Name, Limit: 5,
	})
	require.NoError(t, err)
	require.Len(t, visible, 1)
	require.Equal(t, last.ID, visible[0].ID)
}

// An immediate grant can have an explicit end. The request clock neither
// decides whether the interval is valid nor invalidates an earlier outcome.
func testImmediateGrantWithEnd(t *testing.T, ss store.Store) {
	ctx := t.Context()
	inst := saveInstitution(t, ctx, ss)
	role, err := SaveRole(ctx, ss, &model.Role{Name: "temporary-reader", DisplayName: "Temporary Reader",
		Permissions: []string{string(model.ActionClassView)}})
	require.NoError(t, err)
	grant := func(t *testing.T, user model.UserID, end, auditAt time.Time) (*model.RoleBinding, bool) {
		t.Helper()
		id, _, err := beginFixtureAudit(ctx, ss)
		require.NoError(t, err)
		input := &store.RoleBindingCreation{
			Binding: &model.RoleBinding{UserID: user, RoleID: role.ID, ScopeType: model.RoleScopeInstitution,
				ScopeID: inst.ID.String(), EndsAt: model.OptionalTimeFrom(end), GrantedByUserID: user, GrantedVia: model.RoleBindingGrantedManually},
			Immediate: true, ExpectedRoleUpdatedAt: role.UpdatedAt, ExpectedRolePermissions: role.Permissions,
			AuditEventID: id, AuditAt: auditAt,
			Command: &store.CommandIdempotency{UserID: user, Operation: "role_binding.create",
				KeyDigest: sha256.Sum256([]byte("grant")), Fingerprint: sha256.Sum256([]byte(end.String())), Retention: time.Hour, Wait: time.Second},
		}
		saved, err := ss.RoleBinding().Save(ctx, input)
		require.NoError(t, err)
		return saved, input.Replayed
	}

	t.Run("end between the two clocks", func(t *testing.T) {
		user := saveUser(t, ctx, ss)
		now := DatabaseNow(t, ss)
		end := now.Add(time.Minute)
		saved, replayed := grant(t, user.ID, end, now.Add(2*time.Minute))
		require.False(t, replayed)
		require.True(t, saved.EndsAt.Time.Equal(end))
		require.True(t, saved.IsActiveAt(DatabaseNow(t, ss)))
	})
	t.Run("retry after expiry", func(t *testing.T) {
		user := saveUser(t, ctx, ss)
		now := DatabaseNow(t, ss)
		end := now.Add(time.Minute)
		first, replayed := grant(t, user.ID, end, now)
		require.False(t, replayed)
		AdvanceClockPast(t, ss, end)
		retry, replayed := grant(t, user.ID, end, DatabaseNow(t, ss))
		require.True(t, replayed)
		require.Equal(t, first, retry)
		require.False(t, retry.IsActiveAt(DatabaseNow(t, ss)))
	})
}
