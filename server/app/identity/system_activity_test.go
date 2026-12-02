// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type systemActivityReader struct{ calls int }

func (r *systemActivityReader) Read(context.Context) (store.SystemActivityCounts, error) {
	r.calls++
	return store.SystemActivityCounts{OpenSittings: 1}, nil
}

func TestSystemActivityRequiresSystemAdministratorPermission(t *testing.T) {
	t.Parallel()
	admin, outsider := model.NewUserID(), model.NewUserID()
	fixture := grantedAccess(t, nil,
		institutionGrant(admin, model.ActionSystemActivityView),
		institutionGrant(outsider, model.ActionInstitutionManage))
	reader := &systemActivityReader{}
	service := withAccess(&Service{systemActivity: reader}, fixture)
	inv := func(id model.UserID) invocation.Invocation {
		return invocation.New(model.Principal{
			UserID: id, SessionID: model.NewSessionID(),
			CredentialID:         model.PrincipalCredentialID(model.NewID()),
			CredentialType:       model.CredentialSessionAccess,
			AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
			AuthenticatedAt: model.NowUTC(), ClientType: model.SessionClientWeb,
		}, model.RequestMetadata{})
	}

	_, err := service.SystemActivity(t.Context(), inv(outsider))
	require.True(t, apperror.Is(err, "authorization.denied"), "%v", err)
	require.Zero(t, reader.calls)

	counts, err := service.SystemActivity(t.Context(), inv(admin))
	require.NoError(t, err)
	require.Equal(t, int64(1), counts.OpenSittings)
	require.Equal(t, 1, reader.calls)
}
