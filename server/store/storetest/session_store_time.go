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

func testSessionNativeTimeBoundaries(t *testing.T, ss store.Store) {
	// The deadline deliberately lies inside a millisecond, and far enough in
	// the future that real persistence creation clocks cannot cross it.
	deadline := DatabaseNow(t, ss).Add(time.Hour).Truncate(time.Second).Add(123_700 * time.Microsecond)
	for _, expiry := range []string{"idle", "absolute"} {
		t.Run(expiry, func(t *testing.T) {
			t.Run("ListActive", func(t *testing.T) {
				user, session, _ := saveSessionTimeFixture(t, ss, expiry, deadline)
				for _, test := range sessionDecisionCases(deadline) {
					t.Run(test.name, func(t *testing.T) {
						active, err := ss.Session().ListActiveByUser(context.Background(), user.ID, test.at)
						require.NoError(t, err)
						require.False(t, test.expired && len(active) != 0, "active Sessions at %v = %#v", test.at, active)
						require.False(t, !test.expired && (len(active) != 1 || active[0].ID != session.ID), "active Sessions at %v = %#v", test.at, active)
					})
				}
			})
			for _, test := range sessionDecisionCases(deadline) {
				t.Run("UpdateActivity/"+test.name, func(t *testing.T) {
					_, session, _ := saveSessionTimeFixture(t, ss, expiry, deadline)
					idle := test.at.Add(time.Hour + 500*time.Microsecond)
					err := ss.Session().UpdateActivity(context.Background(), &store.SessionActivityUpdate{ID: session.ID, LastActivityAt: test.at, IdleExpiresAt: idle})
					if test.expired {
						require.True(t, store.IsNotFound(err), "UpdateActivity(expired)")
					} else {
						require.NoError(t, err)
					}
					saved, err := ss.Session().Get(context.Background(), session.ID)
					require.NoError(t, err)
					if test.expired {
						require.True(t, saved.LastActivityAt.Equal(session.LastActivityAt), "activity update revived an expired Session")
						require.True(t, saved.IdleExpiresAt.Equal(session.IdleExpiresAt), "activity update revived an expired Session")
						return
					}
					wantIdle := model.TimeUTC(idle)
					if session.ExpiresAt.Before(wantIdle) {
						wantIdle = session.ExpiresAt
					}
					require.True(t, saved.LastActivityAt.Equal(model.TimeUTC(test.at)), "activity precision")
					require.True(t, saved.IdleExpiresAt.Equal(wantIdle), "activity precision")
				})
			}
		})
	}
	for _, expiry := range []string{"refresh", "idle", "absolute"} {
		t.Run("RotateRefresh/"+expiry, func(t *testing.T) {
			for _, phase := range []string{"before", "after"} {
				t.Run(phase, func(t *testing.T) {
					deadline := DatabaseNow(t, ss).Add(time.Minute)
					_, session, raw := saveSessionTimeFixture(t, ss, expiry, deadline)
					expired := phase == "after"
					if expired {
						AdvanceClockPast(t, ss, deadline)
					}
					before := DatabaseNow(t, ss)
					result, err := ss.SessionCredential().RotateRefresh(t.Context(), &store.SessionRefreshRotation{
						TokenHash: model.HashToken(raw.refresh),
						Access:    &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())},
						Refresh:   &model.SessionCredential{TokenHash: model.HashToken(model.NewCredentialToken())},
						AccessTTL: 15 * time.Minute, RefreshTTL: time.Hour, IdleTTL: time.Hour + 500*time.Microsecond,
					})
					after := DatabaseNow(t, ss)
					if expired && expiry == "refresh" {
						require.ErrorAs(t, err, new(*store.ErrConflict))
						require.Nil(t, result)
						return
					}
					require.NoError(t, err)
					require.Equal(t, expired, result.Expired)
					require.False(t, result.ReplayDetected)
					at := result.Session.LastActivityAt
					if expired {
						at = result.Session.RevokedAt.Time
						require.Nil(t, result.AccessCredential)
						require.Nil(t, result.RefreshCredential)
					} else {
						require.Equal(t, at, result.AccessCredential.CreatedAt)
						require.Equal(t, at, result.RefreshCredential.CreatedAt)
						require.Equal(t, minTime(at.Add(15*time.Minute), session.ExpiresAt), result.AccessCredential.ExpiresAt)
						require.Equal(t, minTime(at.Add(time.Hour), session.ExpiresAt), result.RefreshCredential.ExpiresAt)
						require.Equal(t, minTime(at.Add(time.Hour+500*time.Microsecond), session.ExpiresAt), result.Session.IdleExpiresAt)
					}
					require.WithinRange(t, at, before, after)
					old, saved, err := ss.SessionCredential().GetSessionByTokenHash(t.Context(), model.HashToken(raw.access), model.SessionCredentialAccess)
					require.NoError(t, err)
					require.Equal(t, at, old.RevokedAt.Time)
					if expired {
						require.Equal(t, at, saved.RevokedAt.Time)
					}
				})
			}
		})
	}
}

type sessionDecisionCase struct {
	name    string
	at      time.Time
	expired bool
}

func sessionDecisionCases(deadline time.Time) []sessionDecisionCase {
	return []sessionDecisionCase{
		{name: "before", at: deadline.Add(-time.Microsecond)},
		{name: "normalized before", at: deadline.Add(-time.Nanosecond)},
		{name: "at", at: deadline, expired: true},
		{name: "after", at: deadline.Add(time.Microsecond), expired: true},
		{name: "normalized at", at: deadline.Add(999 * time.Nanosecond).In(time.FixedZone("offset", 7200)), expired: true},
	}
}

func saveSessionTimeFixture(t *testing.T, ss store.Store, expiry string, deadline time.Time) (*model.User, *model.Session, rawSessionCredentials) {
	t.Helper()
	ctx := context.Background()
	user := saveUser(t, ctx, ss)
	session, credentials, raw := newSessionAt(user.ID.String(), DatabaseNow(t, ss))
	session.ExpiresAt = deadline.Add(2 * time.Hour)
	session.IdleExpiresAt = deadline.Add(time.Hour)
	credentials[0].ExpiresAt = deadline
	credentials[1].ExpiresAt = session.ExpiresAt
	switch expiry {
	case "refresh":
		credentials[1].ExpiresAt = deadline
	case "idle":
		session.IdleExpiresAt = deadline
	case "absolute":
		session.IdleExpiresAt, session.ExpiresAt = deadline, deadline
		credentials[1].ExpiresAt = deadline
	}
	saved, _, err := SaveSession(ctx, ss, testSessionCreation(t, ctx, ss, session, credentials, 10))
	require.NoError(t, err)
	return user, saved, raw
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
