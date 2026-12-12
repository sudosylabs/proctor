// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestImportJobRecovery exhausts retries and expires a final lease in an
// isolated store, then verifies durable progress and exactly one transition.
func TestImportJobRecovery(t *testing.T, ss store.Store, execution bool) model.OnboardingImportID {
	t.Helper()
	ctx := t.Context()
	_, class, actor, _ := invitationAdministrationFixture(t, ctx, ss, "import-job")
	session, credentials, _ := saveSession(t, ctx, ss, actor.ID.String(), 10)
	principal := model.Principal{UserID: actor.ID, SessionID: session.ID, CredentialID: model.PrincipalCredentialID(credentials[0].ID),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
		ClientType: session.ClientType, AuthenticatedAt: session.AuthenticatedAt}
	imports := ss.OnboardingImport()
	at := DatabaseNow(t, ss)
	var id model.OnboardingImportID
	kind := model.JobTypeOnboardingImportParse
	if execution {
		kind = model.JobTypeOnboardingImportExecute
		id = createExecutingStudentOnboardingImport(t, ctx, ss, actor, principal, class, at, "first@example.edu", "second@example.edu")
		_, err := imports.CompleteOnboardingImportRow(ctx, &store.OnboardingImportRowCompletion{
			ID: id, RowNumber: 1, Status: model.OnboardingImportRowNoOp, At: at.Add(3 * time.Second),
		})
		require.NoError(t, err)
	} else {
		id = createParsingStudentOnboardingImport(t, ctx, ss, actor, principal, class, at).ID
	}
	for i := range 3 {
		AdvanceClock(t, ss, time.Second)
		token := mustClaimToken(t)
		claim, err := ss.Job().ClaimNext(ctx, &store.JobClaimRequest{
			Types: []model.JobType{kind}, NodeID: "import-node", LeaseDuration: time.Minute, ClaimToken: token,
		})
		require.NoError(t, err)
		n, err := imports.ReconcileFailedOnboardingImports(ctx, 10)
		require.NoError(t, err)
		require.Zero(t, n)
		if execution && i == 2 {
			AdvanceClock(t, ss, 2*time.Minute)
			_, err = ss.Job().RecoverLostAttempts(ctx, 20)
		} else {
			_, err = ss.Job().Complete(ctx, &store.JobCompletion{AttemptID: claim.Attempt.ID, ClaimToken: token,
				Kind: store.JobCompletionRetryableFailure, RetryDelay: time.Millisecond, PublicErrorCode: "dependency.unavailable"})
		}
		require.NoError(t, err)
	}
	for _, want := range []int{1, 0} {
		n, err := imports.ReconcileFailedOnboardingImports(ctx, 10)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
	failed, err := imports.GetOnboardingImport(ctx, id)
	require.NoError(t, err)
	require.Equal(t, model.OnboardingImportFailed, failed.State)
	require.NotEmpty(t, failed.FailureCode)
	if execution {
		require.Equal(t, 1, failed.ProcessedRows)
		require.Equal(t, 1, failed.NoOpRows)
		_, err = imports.CompleteOnboardingImportRow(ctx, &store.OnboardingImportRowCompletion{
			ID: id, RowNumber: 2, Status: model.OnboardingImportRowNoOp, At: DatabaseNow(t, ss),
		})
		require.True(t, store.IsConflict(err))
	}
	return id
}
