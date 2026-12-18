// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestAcademicUnitMemberStore(t *testing.T, ss store.Store) {
	t.Run("StablePages", func(t *testing.T) { testAcademicUnitMemberPaging(t, ss) })
	t.Run("PagesCanLeaveOutDisabledAccounts", func(t *testing.T) { testAcademicUnitMemberPageExcludesDisabledUsers(t, ss) })
	t.Run("ActiveIntervalPrecision", func(t *testing.T) { testAcademicUnitMemberActiveIntervalPrecision(t, ss) })
	t.Run("EndBeforeModification", func(t *testing.T) { testAcademicUnitMemberEndBeforeModification(t, ss) })
	t.Run("ImmediateEndUsesDatabaseTime", func(t *testing.T) { testAcademicUnitMemberImmediateEnd(t, ss) })
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "member-unit")
	user := saveUser(t, ctx, ss)
	start := model.NowUTC().Add(1000 * time.Millisecond)
	saved, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: user.ID, StartsAt: model.TimeUTC(start),
	})
	require.NoError(t, err)
	active, err := ss.AcademicUnitMember().ListByAcademicUnit(ctx, unit.ID, start.Add(1*time.Millisecond))
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, saved.ID, active[0].ID)
	byUser, err := ss.AcademicUnitMember().ListActiveByUser(ctx, user.ID, model.TimeUTC(start.Add(1*time.Millisecond)))
	require.NoError(t, err)
	require.Len(t, byUser, 1)
	require.Equal(t, unit.ID, byUser[0].AcademicUnitID)
	_, err = seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: user.ID, StartsAt: model.TimeUTC(start.Add(2 * time.Millisecond)),
	})
	var conflict *store.ErrConflict
	require.ErrorAs(t, err, &conflict)
	ended, err := EndAcademicUnitMember(ctx, ss, saved.ID, saved.Revision, start.Add(10*time.Millisecond))
	require.NoError(t, err)
	require.True(t, start.Add(10*time.Millisecond).Equal(ended.EndsAt.Time))
	history, err := ss.AcademicUnitMember().ListByUser(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.True(t, history[0].EndsAt.Valid)
	_, err = seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: user.ID, StartsAt: model.TimeUTC(start.Add(10 * time.Millisecond)),
	})
	require.NoError(t, err)
	auditedUser := saveUser(t, ctx, ss)
	createAttempt := saveAcademicUnitAuditAttempt(t, ctx, ss, unit.ID.String())
	candidate := &model.AcademicUnitMember{AcademicUnitID: unit.ID, UserID: auditedUser.ID, StartsAt: model.TimeUTC(start)}
	candidate.PrepareCreate(model.NewAcademicUnitMemberID(), model.NowUTC())
	createNotice := classMemberPreparedMail(t, &model.ClassMember{UserID: auditedUser.ID},
		model.MailTemplateAcademicUnitAssigned, candidate.CreatedAt)
	created, err := ss.AcademicUnitMember().Create(ctx, &store.AcademicUnitMemberCreation{Member: candidate,
		Recipient: new(*auditedUser), Notice: createNotice,
		AuditEventID: createAttempt.ID, AuditAt: model.NowUTC()})
	require.NoError(t, err)
	require.NoError(t, requireClassMemberMail(t, ctx, ss, createNotice, model.MailTemplateAcademicUnitAssigned))
	// A change the notice never reads, as a default profile picture is, moves
	// the revision; the end notice written before it still commits.
	firstName := "Renamed"
	renamed, err := ss.User().UpdateProfile(ctx, &store.UserProfileUpdate{
		UserID: auditedUser.ID, Changes: model.UserProfileChanges{FirstName: &firstName}, ExpectedRevision: auditedUser.Revision,
		AuditEventID: saveUserProfileAuditAttempt(t, ctx, ss, auditedUser.ID.String()).ID, AuditAt: model.NowUTC(),
	})
	require.NoError(t, err)
	require.Greater(t, renamed.Revision, auditedUser.Revision)
	endAttempt := saveAcademicUnitAuditAttempt(t, ctx, ss, unit.ID.String())
	endAt := model.TimeUTC(start.Add(20 * time.Millisecond))
	endNotice := classMemberPreparedMail(t, &model.ClassMember{UserID: auditedUser.ID},
		model.MailTemplateAcademicUnitAssignmentEnded, endAt)
	endedAudited, err := ss.AcademicUnitMember().End(ctx, &store.AcademicUnitMemberEnd{ID: created.ID,
		ExpectedRevision: created.Revision, Recipient: new(*auditedUser), Notice: endNotice,
		EndAt: start.Add(20 * time.Millisecond), AuditEventID: endAttempt.ID, AuditAt: model.NowUTC()})
	require.NoError(t, err)
	require.NoError(t, requireClassMemberMail(t, ctx, ss, endNotice, model.MailTemplateAcademicUnitAssignmentEnded))
	require.Equal(t, created.Revision+1, endedAudited.Revision)
	_, err = EndAcademicUnitMember(ctx, ss, created.ID, created.Revision, start.Add(21*time.Millisecond))
	require.True(t, store.IsConflict(err), "stale End() error")
}

func testAcademicUnitMemberActiveIntervalPrecision(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "precise-member-unit")
	user := saveUser(t, ctx, ss)
	start := time.Date(2026, 9, 5, 12, 0, 0, 123200000, time.FixedZone("offset", 3600))
	end := start.Add(time.Second + 500*time.Microsecond)
	member, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: user.ID, StartsAt: start, EndsAt: model.OptionalTimeFrom(end),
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
			active, err := ss.AcademicUnitMember().ListActiveByUser(ctx, user.ID, test.at)
			require.NoError(t, err)
			if test.active {
				require.Len(t, active, 1, "active memberships at %v", test.at)
				require.Equal(t, member.ID, active[0].ID, "active memberships at %v", test.at)
			} else {
				require.Empty(t, active, "active memberships at %v", test.at)
			}
		})
	}
}

// testAcademicUnitMemberEndBeforeModification ends a backdated membership at
// an effective instant earlier than the row's creation, as a millisecond
// mutation instant or a trailing peer clock can.
func testAcademicUnitMemberEndBeforeModification(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "member-backdated-"+model.NewID())
	user := saveUser(t, ctx, ss)
	now := model.NowUTC()
	saved, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{
		AcademicUnitID: unit.ID, UserID: user.ID, StartsAt: now.Add(-2_000_000 * time.Millisecond),
	})
	require.NoError(t, err)
	endAt := now.Add(-1_000_000 * time.Millisecond)
	ended, err := EndAcademicUnitMember(ctx, ss, saved.ID, saved.Revision, endAt)
	require.NoError(t, err)
	require.True(t, endAt.Equal(ended.EndsAt.Time), "End(before creation) = %#v, created %#v", ended, saved)
	require.True(t, ended.UpdatedAt.Equal(saved.UpdatedAt), "End(before creation) = %#v, created %#v", ended, saved)
	stored, err := ss.AcademicUnitMember().Get(ctx, saved.ID)
	require.NoError(t, err)
	require.Equal(t, *ended, *stored, "Get() = %#v, want %#v", stored, ended)
}

// testAcademicUnitMemberImmediateEnd removes members on a node whose clock is
// ahead of or behind the database. The membership ends when the store decides
// it, by the database's clock: no longer current once the change commits, and
// never before it was decided.
func testAcademicUnitMemberImmediateEnd(t *testing.T, ss store.Store) {
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	unit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "immediate-end-unit")
	otherUnit := saveAcademicUnit(t, ctx, ss, institution.ID.String(), "", "other-unit")
	otherUser := saveUser(t, ctx, ss)
	members := ss.AcademicUnitMember()
	check := func(userID model.UserID, unitID model.AcademicUnitID, want bool) {
		t.Helper()
		current, err := members.IsCurrentMember(ctx, userID, unitID)
		require.NoError(t, err)
		require.Equal(t, want, current)
	}
	for name, skew := range map[string]time.Duration{"node ahead": 2 * time.Second, "node behind": -2 * time.Second} {
		user := saveUser(t, ctx, ss)
		member, err := seeder(ss).SeedAcademicUnitMember(ctx, &model.AcademicUnitMember{AcademicUnitID: unit.ID, UserID: user.ID,
			StartsAt: DatabaseNow(t, ss).Add(-time.Hour)})
		require.NoError(t, err, name)
		check(user.ID, unit.ID, true)
		check(user.ID, otherUnit.ID, false)
		check(otherUser.ID, unit.ID, false)
		requestedAt := DatabaseNow(t, ss).Add(skew)
		before := DatabaseNow(t, ss)
		ended, err := ss.AcademicUnitMember().End(ctx, &store.AcademicUnitMemberEnd{ID: member.ID, ExpectedRevision: member.Revision,
			Immediate: true, EndAt: requestedAt,
			AuditEventID: saveAcademicUnitAuditAttempt(t, ctx, ss, unit.ID.String()).ID, AuditAt: requestedAt})
		require.NoError(t, err, name)
		after := DatabaseNow(t, ss)
		require.False(t, ended.EndsAt.Time.Before(before), "%s: the membership ended before it was decided", name)
		require.False(t, ended.EndsAt.Time.After(after), "%s: the membership ends by the database's clock", name)
		check(user.ID, unit.ID, false)
		historical, err := members.ListActiveByUser(ctx, user.ID, member.StartsAt)
		require.NoError(t, err, name)
		require.Len(t, historical, 1, "ending a membership must not hide its history")
		current, err := members.ListActiveByUser(ctx, user.ID, after)
		require.NoError(t, err, name)
		require.Empty(t, current, "%s: a removed member is no longer current", name)
	}
}
