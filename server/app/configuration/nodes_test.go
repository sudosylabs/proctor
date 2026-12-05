// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type forgetNodeStore struct {
	store.SettingsStore
	calls int
	input *store.SettingsNodeForget
	key   *store.CommandIdempotency
	err   error
	audit *accesstest.Audits
}

func (s *forgetNodeStore) ForgetNode(ctx context.Context, input *store.SettingsNodeForget, key *store.CommandIdempotency) error {
	s.calls++
	s.input, s.key = input, key
	if s.err != nil {
		return s.err
	}
	_, err := s.audit.Complete(ctx, &store.AuditCompletion{ID: input.AuditEventID, Status: model.AuditStatusSuccess, UpdateAt: input.AuditAt})
	return err
}

func TestForgetNodeRequiresClusterPermissionAndStrongRecentSession(t *testing.T) {
	t.Parallel()
	now := model.NowUTC()
	admin, reader := model.NewUserID(), model.NewUserID()
	fixture := accesstest.New(t, accesstest.Options{Grants: []accesstest.Grant{
		{UserID: admin, Actions: []model.Action{model.ActionClusterSettingsManage}},
		{UserID: reader, Actions: []model.Action{model.ActionSettingsView}},
	}})
	persistence := &forgetNodeStore{audit: fixture.Audits}
	service := New(persistence, nil, fixture.Authorizer, func() time.Time { return now })
	service.EnableAuditAndNotices(fixture.Auditor, nil)
	principal := settingsAdminPrincipal(admin, now)
	remove := func(p model.Principal, key string) error {
		return service.ForgetNode(t.Context(), invocation.New(p, model.RequestMetadata{}), "server-a", key)
	}
	unwired := remove(principal, "remove-server")
	require.True(t, apperror.Is(unwired, "authentication.reauthentication_required"), "%v", unwired)
	require.Zero(t, persistence.calls)
	require.Empty(t, fixture.Audits.Attempts())

	service.SetRecentAuthenticationTTL(func() time.Duration { return time.Minute })
	for _, test := range []struct {
		code   string
		change func(*model.Principal)
	}{
		{"authorization.denied", func(p *model.Principal) { p.UserID = reader }},
		{"authentication.strong_required", func(p *model.Principal) {
			p.AuthenticationStrength, p.MFACompletedAt = model.AuthenticationSingleFactor, model.OptionalTime{}
		}},
		{"authentication.reauthentication_required", func(p *model.Principal) { p.AuthenticatedAt = now.Add(-2 * time.Minute) }},
	} {
		caller := principal
		test.change(&caller)
		require.True(t, apperror.Is(remove(caller, "remove-server"), test.code), "%s", test.code)
	}
	require.True(t, apperror.Is(remove(principal, ""), "idempotency.key_required"))
	require.Zero(t, persistence.calls)
	require.Empty(t, fixture.Audits.Attempts())

	require.NoError(t, remove(principal, "remove-server"))
	require.Equal(t, "server-a", persistence.input.Hostname)
	require.Equal(t, admin, persistence.key.UserID)
	require.Equal(t, store.SettingsForgetNodeOperation, persistence.key.Operation)
	attempt := fixture.Audits.Attempts()[0]
	require.Equal(t, attempt.ID, persistence.input.AuditEventID)
	require.Equal(t, string(model.ActionClusterSettingsManage), attempt.Action)
	require.Equal(t, model.AuditStatusSuccess, attempt.Status)
	require.JSONEq(t, `{"operation":"forget_node","value":{"hostname":"server-a"}}`, string(attempt.Parameters))

	persistence.err = store.NewErrConflict("node_settings", "node_online", nil)
	require.True(t, apperror.Is(remove(principal, "remove-online"), "settings.node_online"))
	attempts := fixture.Audits.Attempts()
	require.Len(t, attempts, 2)
	require.Equal(t, model.AuditStatusFail, attempts[1].Status)
	require.Equal(t, "settings.node_online", attempts[1].ErrorCode)

	fixture.Audits.FailAttempts(errors.New("audit unavailable"))
	require.True(t, apperror.Is(remove(principal, "remove-server"), "audit.unavailable"))
	require.Equal(t, 2, persistence.calls)
}

func TestSettingsAuthorizationLookupFailure(t *testing.T) {
	t.Parallel()
	now, admin := model.NowUTC(), model.NewUserID()
	lookupErr := errors.New("institution lookup failed")
	fixture := accesstest.New(t, accesstest.Options{
		Grants: []accesstest.Grant{{UserID: admin, Actions: []model.Action{
			model.ActionSettingsView, model.ActionClusterSettingsManage,
		}}},
		InstitutionLookupError: lookupErr,
	})
	inventory, persistence := &inventorySpy{}, &forgetNodeStore{audit: fixture.Audits}
	service := New(persistence, nil, fixture.Authorizer, func() time.Time { return now })
	service.EnableAuditAndNotices(fixture.Auditor, nil)
	service.EnableAPI(Reads{ExecutionHosts: inventory}, nil)
	service.SetRecentAuthenticationTTL(func() time.Duration { return time.Minute })
	inv := invocation.New(settingsAdminPrincipal(admin, now), model.RequestMetadata{})

	_, err := service.ExecutionHosts(t.Context(), inv)
	require.True(t, apperror.Is(err, "authorization.unavailable"), "%v", err)
	require.ErrorIs(t, err, lookupErr)

	err = service.ForgetNode(t.Context(), inv, "server-a", "remove-server")
	require.True(t, apperror.Is(err, "authorization.unavailable"), "%v", err)
	require.ErrorIs(t, err, lookupErr)
	require.Zero(t, inventory.calls)
	require.Zero(t, persistence.calls)
	require.Empty(t, fixture.Audits.Attempts())
}

func settingsAdminPrincipal(userID model.UserID, now time.Time) model.Principal {
	return model.Principal{
		UserID: userID, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password",
		AuthenticationStrength: model.AuthenticationMultiFactor, AuthenticatedAt: now,
		MFACompletedAt: model.OptionalTimeFrom(now), ClientType: model.SessionClientWeb,
	}
}
