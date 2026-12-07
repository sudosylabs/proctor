//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
)

func TestAccountEventsSkipWhatTheUserDidThemself(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	user, other, here, there := model.NewUserID(), model.NewUserID(), model.NewSessionID(), model.NewSessionID()
	binding := &model.RoleBinding{ID: model.NewRoleBindingID(), UserID: user, RoleID: model.NewRoleID()}

	recorded := func(t *testing.T, write func(context.Context, *sqlxTxWrapper) error) []model.DomainEvent {
		t.Helper()
		var events []model.DomainEvent
		_, err := runSQLTransaction(ctx, persistence.GetMaster().Begin, "account event", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			if err := write(ctx, tx); err != nil {
				return struct{}{}, err
			}
			var rows []domainEventRow
			if err := tx.Select(ctx, &rows, `SELECT id, topic, data, occurred_at FROM domain_events
				WHERE data->>'user_id' = ? ORDER BY occurred_at, id`, user.String()); err != nil {
				return struct{}{}, err
			}
			for _, row := range rows {
				event, err := row.model()
				if err != nil {
					return struct{}{}, err
				}
				events = append(events, *event)
			}
			return struct{}{}, errRollbackAccountEvent
		})
		require.ErrorIs(t, err, errRollbackAccountEvent)
		return events
	}
	ended := func(t *testing.T, events []model.DomainEvent) model.SessionsEnded {
		t.Helper()
		require.Len(t, events, 1)
		data, err := model.DecodeDomainEventData[model.SessionsEnded](&events[0], model.DomainEventTopicSessionsEnded)
		require.NoError(t, err)
		return data
	}
	now := model.NowUTC()

	require.Empty(t, recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertSessionsEndedEvent(ctx, tx, user, model.SessionRevocationUserSession, now, here, here)
	}), "signing this session out")
	require.Empty(t, recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertSessionsEndedEvent(ctx, tx, user, model.SessionRevocationUserAllSessions, now, "", here, there)
	}), "signing out everywhere")
	require.Empty(t, recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertSessionsEndedEvent(ctx, tx, user, model.SessionRevocationPasswordChanged, now, "", there)
	}), "a security revocation sends its own mail")

	fromHere := ended(t, recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertSessionsEndedEvent(ctx, tx, user, model.SessionRevocationUserSession, now, here, there)
	}))
	require.Equal(t, []model.SessionID{there}, fromHere.SessionIDs)
	require.False(t, fromHere.ByAdministrator)

	byAdministrator := ended(t, recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertSessionsEndedEvent(ctx, tx, user, model.SessionRevocationAdministratorAllSessions, now, "", here, there)
	}))
	require.Equal(t, []model.SessionID{here, there}, byAdministrator.SessionIDs)
	require.True(t, byAdministrator.ByAdministrator)

	require.Empty(t, recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertRoleBindingChangedEvent(ctx, tx, binding, user, true, now)
	}), "the user ended their own binding")
	events := recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertRoleBindingChangedEvent(ctx, tx, binding, other, true, now)
	})
	require.Len(t, events, 1)
	require.Equal(t, model.DomainEventTopicRoleBindingChanged, events[0].Topic)
}

// errRollbackAccountEvent rolls each case back so the next starts clean.
var errRollbackAccountEvent = errors.New("roll back")
