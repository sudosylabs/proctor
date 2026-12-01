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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestPersonalAccessTokenPreparationMaintenanceIsBoundedAndAppendOnly(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	institution, err := persistence.SeedInstitution(ctx, &model.Institution{Name: "pat-preparations", DisplayName: "PAT Preparations"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, persistence, &model.User{Username: "pat-preparations", Email: "pat-preparations@example.edu", DisplayName: "PAT Preparations"})
	session := savePersonalAccessTokenMutationSession(t, ctx, persistence, user.ID)

	for range 2 {
		_, prepareErr := persistence.PersonalAccessToken().PrepareMutation(ctx, &store.PersonalAccessTokenMutationPreparation{
			UserID: user.ID, Kind: store.PersonalAccessTokenMutationCreate, Lifetime: 30 * time.Second,
			AuditEvent: personalAccessTokenPreparationAudit(user.ID, session.ID, institution.ID),
		})
		require.NoError(t, prepareErr)
	}

	storetest.AdvanceClock(t, persistence, time.Minute)
	first, err := persistence.PersonalAccessToken().MaintainMutationPreparations(ctx, 1)
	require.NoError(t, err, "first maintenance=%#v err", first)
	require.Equal(t, 1, first.Failed, "first maintenance=%#v err", first)
	require.True(t, first.More, "first maintenance=%#v err", first)
	second, err := persistence.PersonalAccessToken().MaintainMutationPreparations(ctx, 1)
	require.NoError(t, err, "second maintenance=%#v err", second)
	require.Equal(t, 1, second.Failed, "second maintenance=%#v err", second)
	require.False(t, second.More, "second maintenance=%#v err", second)
	var remaining int
	require.NoError(t, persistence.GetMaster().Get(ctx, &remaining, `SELECT COUNT(*) FROM personal_access_token_mutation_preparations`), "remaining preparations")
	require.Equal(t, 0, remaining, "remaining preparations")
	events, err := persistence.Audit().List(ctx, store.AuditListOptions{ActorID: user.ID, Actions: []string{"personal_access_token.create"}, Limit: 10, Visibility: store.AuditVisibilityScope{InstitutionWide: true}})
	require.NoError(t, err)
	require.Len(t, events, 2, "terminal failure audits")
	for _, event := range events {
		require.Equal(t, model.AuditStatusFail, event.Status)
		require.Equal(t, personalAccessTokenPreparationFailureCode, event.ErrorCode)
	}
}

// TestPersonalAccessTokenPreparationExpiryIsCheckedAfterUserFence proves that
// a terminal mutation cannot validate a preparation against time sampled
// before waiting behind the canonical per-user PAT fence.
func TestPersonalAccessTokenPreparationExpiryIsCheckedAfterUserFence(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	institution, err := persistence.SeedInstitution(ctx, &model.Institution{Name: "pat-preparation-fence", DisplayName: "PAT Preparation Fence"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, persistence, &model.User{Username: "pat-preparation-fence", Email: "pat-preparation-fence@example.edu"})
	session := savePersonalAccessTokenMutationSession(t, ctx, persistence, user.ID)
	token := &model.PersonalAccessToken{
		UserID: user.ID, Description: "fenced expiry", TokenHash: model.HashToken(model.NewCredentialToken()),
		Scopes: []string{string(model.ActionClassView)}, ExpiresAt: storetest.DatabaseNow(t, persistence).Add(time.Hour),
	}
	token.PrepareCreate(model.NewPersonalAccessTokenID(), storetest.DatabaseNow(t, persistence))
	require.NoError(t, insertPersonalAccessToken(ctx, persistence.GetMaster(), token))
	preparation, err := persistence.PersonalAccessToken().PrepareMutation(ctx, &store.PersonalAccessTokenMutationPreparation{
		UserID: user.ID, TokenID: token.ID, Kind: store.PersonalAccessTokenMutationDisable, Lifetime: 30 * time.Second,
		AuditEvent: &model.AuditEvent{ActorID: user.ID, SessionID: session.ID, Action: "personal_access_token.disable",
			Resource: model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}, ScopeType: model.RoleScopeInstitution,
			ScopeID: institution.ID.String(), Status: model.AuditStatusAttempt, NodeID: "pat-preparation-fence"},
	})
	require.NoError(t, err)

	controller, err := persistence.GetMaster().DB().Conn(ctx)
	require.NoError(t, err)
	defer controller.Close()
	fenceKey := advisoryLockKey("personal-access-token-user", user.ID.String())
	_, err = controller.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, fenceKey)
	require.NoError(t, err)
	locked := true
	defer func() {
		if locked {
			_, _ = controller.ExecContext(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, fenceKey)
		}
	}()
	var controllerPID int
	err = controller.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&controllerPID)
	require.NoError(t, err)
	result := make(chan error, 1)
	go func() {
		_, changeErr := persistence.PersonalAccessToken().ChangeState(ctx, &store.PersonalAccessTokenStateMutation{
			ID: token.ID, UserID: user.ID, Disabled: true, MaximumActive: 10,
			PreparationID: preparation.ID,
		})
		result <- changeErr
	}()
	_ = waitForBlockedQuery(t, ctx, persistence, controllerPID, "pg_advisory_xact_lock")
	storetest.AdvanceClock(t, persistence, time.Minute)
	_, err = controller.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, fenceKey)
	require.NoError(t, err)
	locked = false
	require.True(t, store.IsConflict((<-result)), "ChangeState() after blocked expiry error")
}

func TestPersonalAccessTokenMutationRequiresLiveSourceSession(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := t.Context()
	institution, err := persistence.SeedInstitution(ctx, &model.Institution{Name: "pat-source", DisplayName: "PAT Source"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, persistence, &model.User{Username: "pat-source", Email: "pat-source@example.edu"})
	session := savePersonalAccessTokenMutationSession(t, ctx, persistence, user.ID)
	token := &model.PersonalAccessToken{
		UserID: user.ID, Description: "source fence", TokenHash: model.HashToken(model.NewCredentialToken()),
		Scopes: []string{string(model.ActionClassView)}, ExpiresAt: storetest.DatabaseNow(t, persistence).Add(time.Hour),
	}
	token.PrepareCreate(model.NewPersonalAccessTokenID(), storetest.DatabaseNow(t, persistence))
	require.NoError(t, insertPersonalAccessToken(ctx, persistence.GetMaster(), token))
	audit := personalAccessTokenPreparationAudit(user.ID, session.ID, institution.ID)
	audit.Action = "personal_access_token.disable"
	input := &store.PersonalAccessTokenMutationPreparation{
		UserID: user.ID, TokenID: token.ID, Kind: store.PersonalAccessTokenMutationDisable,
		Lifetime: 30 * time.Second, AuditEvent: audit,
	}
	preparation, err := persistence.PersonalAccessToken().PrepareMutation(ctx, input)
	require.NoError(t, err)
	_, err = persistence.Session().Withdraw(ctx, &store.SessionWithdrawal{
		ID: session.ID, UserID: user.ID, Reason: model.SessionRevocationInactiveUser,
		RevokedAt: storetest.DatabaseNow(t, persistence),
	})
	require.NoError(t, err)

	_, err = persistence.PersonalAccessToken().ChangeState(ctx, &store.PersonalAccessTokenStateMutation{
		ID: token.ID, UserID: user.ID, Disabled: true, MaximumActive: 10, PreparationID: preparation.ID,
		Notice: storetest.PersonalAccessTokenNoticeFixture(t, user.ID, model.MailTemplateIdentityPersonalAccessTokenDisabled, preparation.ActionAt, token.ExpiresAt),
	})
	require.True(t, store.IsNotFound(err), "revoked caller finished token mutation: %v", err)
	_, err = persistence.PersonalAccessToken().PrepareMutation(ctx, input)
	require.True(t, store.IsNotFound(err), "revoked caller prepared token mutation: %v", err)
}

func personalAccessTokenPreparationAudit(userID model.UserID, sessionID model.SessionID, institutionID model.InstitutionID) *model.AuditEvent {
	return &model.AuditEvent{
		ActorID: userID, SessionID: sessionID, Action: "personal_access_token.create",
		Resource:  model.Resource{Type: model.ResourceInstitution, ID: institutionID.String()},
		ScopeType: model.RoleScopeInstitution, ScopeID: institutionID.String(),
		Status: model.AuditStatusAttempt, NodeID: "pat-preparation-test",
		ClientType: string(model.SessionClientWeb), AuthMethod: "password",
	}
}

func savePersonalAccessTokenMutationSession(t *testing.T, ctx context.Context, persistence *SQLStore, userID model.UserID) *model.Session {
	t.Helper()
	now := storetest.DatabaseNow(t, persistence)
	session, _, err := storetest.SaveSession(ctx, persistence, sessionCreationForSQLTest(t, ctx, persistence, &model.Session{
		UserID: userID, ClientType: model.SessionClientWeb,
		AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
		IdleExpiresAt: now.Add(time.Hour), ExpiresAt: now.Add(2 * time.Hour),
	}, []*model.SessionCredential{
		{Kind: model.SessionCredentialAccess, TokenHash: model.HashToken(model.NewCredentialToken()), ExpiresAt: now.Add(30 * time.Minute)},
		{Kind: model.SessionCredentialRefresh, TokenHash: model.HashToken(model.NewCredentialToken()), ExpiresAt: now.Add(2 * time.Hour)},
	}, 100))
	require.NoError(t, err)
	return session
}
