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

func TestAccountEventsFitTheOutbox(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	user, other := model.NewUserID(), model.NewUserID()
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
	now := model.NowUTC()

	// The most sessions a user may hold must still fit the outbox's bound.
	sessions := make([]model.SessionID, 1000)
	for i := range sessions {
		sessions[i] = model.NewSessionID()
	}
	events := recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertSessionsEndedEvents(ctx, tx, user, model.SessionRevocationAdministratorAllSessions, now, "", sessions...)
	})
	require.Len(t, events, 10)
	var told []model.SessionID
	for i := range events {
		data, err := model.DecodeDomainEventData[model.SessionsEnded](&events[i], model.DomainEventTopicSessionsEnded)
		require.NoError(t, err)
		told = append(told, data.SessionIDs...)
	}
	require.ElementsMatch(t, sessions, told)

	events = recorded(t, func(ctx context.Context, tx *sqlxTxWrapper) error {
		return insertRoleBindingChangedEvent(ctx, tx, binding, other, true, now)
	})
	require.Len(t, events, 1)
	changed, err := model.DecodeDomainEventData[model.RoleBindingChanged](&events[0], model.DomainEventTopicRoleBindingChanged)
	require.NoError(t, err)
	require.Equal(t, other, changed.ActorUserID, "the handler tells the user only of what someone else did")
}

// errRollbackAccountEvent rolls each case back so the next starts clean.
var errRollbackAccountEvent = errors.New("roll back")
