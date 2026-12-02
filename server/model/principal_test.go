// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPersonalAccessTokenPrincipalValidation(t *testing.T) {
	principal := Principal{
		UserID: UserID(modelTestID()), CredentialID: PrincipalCredentialID(modelTestID()),
		CredentialType:       CredentialPersonalAccessToken,
		AuthenticationMethod: "personal_access_token",
		ClientType:           SessionClientCLI,
		CredentialScopes:     []string{string(ActionClassView)},
		AcademicUnitID:       AcademicUnitID(modelTestID()),
	}
	require.NoError(t, principal.Validate())
	principal.SessionID = SessionID(modelTestID())
	require.Error(t, principal.Validate(), "PAT principal with a session ID was accepted")
	principal.SessionID = ""
	principal.CredentialScopes = []string{"unknown.action"}
	require.Error(t, principal.Validate(), "PAT principal with an unknown action was accepted")
	principal.CredentialScopes = []string{string(ActionExamSittingParticipate)}
	require.Error(t, principal.Validate(), "PAT principal with a relationship-only action was accepted")
	principal.CredentialScopes = []string{string(ActionRoleBindingManage)}
	require.Error(t, principal.Validate(), "PAT principal with an interactive-only action was accepted")
}

func modelTestID() string {
	return NewID()
}

func TestSessionPrincipalUsesNativeAssuranceTimes(t *testing.T) {
	now := time.Date(2026, time.August, 8, 12, 0, 0, 0, time.UTC)
	principal := Principal{
		UserID:                 NewUserID(),
		SessionID:              NewSessionID(),
		CredentialID:           PrincipalCredentialID(NewID()),
		CredentialType:         CredentialSessionAccess,
		AuthenticationMethod:   "password",
		AuthenticationStrength: AuthenticationMultiFactor,
		ClientType:             SessionClientCLI,
		AuthenticatedAt:        now.Add(-time.Hour),
		MFACompletedAt:         OptionalTimeFrom(now.Add(-time.Minute)),
	}
	require.NoError(t, principal.Validate())
	require.True(t, principal.LastAuthenticationAt().Equal(now.Add(-time.Hour)))
	require.False(t, principal.IsRecentlyAuthenticated(now, 15*time.Minute), "an MFA completion alone refreshed recency")
	require.True(t, principal.IsRecentlyAuthenticated(now, 2*time.Hour), "primary proof within the window was rejected")

	// A clock that reads nanoseconds sees a proof as recent at the instant it
	// was made.
	principal.AuthenticatedAt = now.Add(-time.Minute + 999*time.Nanosecond)
	require.True(t, principal.IsRecentlyAuthenticated(principal.AuthenticatedAt, time.Minute), "a proof was later than the instant it was made")
}

func TestSessionPrincipalRetainsExactExternalProviderIdentity(t *testing.T) {
	t.Parallel()

	principal := Principal{
		UserID: NewUserID(), SessionID: NewSessionID(),
		CredentialID: PrincipalCredentialID(NewID()), CredentialType: CredentialSessionAccess,
		AuthenticationMethod: "oidc", AuthenticationProviderID: "0-campus.oidc", ExternalIdentityID: NewExternalIdentityID(),
		AuthenticationStrength: AuthenticationSingleFactor, ClientType: SessionClientWeb,
		AuthenticatedAt: time.Now().UTC(),
	}
	require.NoError(t, principal.Validate())
	principal.AuthenticationProviderID = ""
	require.Error(t, principal.Validate(), "external principal without an exact provider identity was accepted")
	principal.AuthenticationProviderID = "0-campus.oidc"
	principal.ExternalIdentityID = ""
	require.Error(t, principal.Validate(), "external principal without exact identity provenance was accepted")
}

func TestPrincipalContractsDoNotDeclareWireTags(t *testing.T) {
	for _, contract := range []reflect.Type{
		reflect.TypeOf(Principal{}),
		reflect.TypeOf(AuthenticationTokens{}),
	} {
		for i := 0; i < contract.NumField(); i++ {
			field := contract.Field(i)
			require.Empty(t, field.Tag.Get("json"))
		}
	}
}
