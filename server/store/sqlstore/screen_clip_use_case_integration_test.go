//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestScreenClipUploadConcealsAnotherParticipation(t *testing.T) {
	t.Parallel()
	StoreTestWithAuthenticationPolicy(t, nil, func(t *testing.T, persistence store.Store) {
		service := integrity.New(integrity.Dependencies{ScreenClips: persistence.ExamAttemptScreenClip()})
		storetest.TestScreenClipParticipationOwnership(t, persistence, func(t *testing.T, session *model.Session,
			proof store.CandidateAttemptProof, credential string, clipID model.ScreenClipID,
		) {
			principal := model.Principal{
				UserID: session.UserID, SessionID: session.ID, CredentialID: model.PrincipalCredentialID(model.NewID()),
				CredentialType: model.CredentialSessionAccess, ClientType: session.ClientType,
				AuthenticationMethod: session.AuthenticationMethod, AuthenticationStrength: session.AuthenticationStrength,
				AuthenticatedAt: session.AuthenticatedAt, RegisteredDesktopKey: true,
				DesktopRegistrationID: session.DesktopRegistrationID, DPoPKeyThumbprint: session.DPoPKeyThumbprint,
				DesktopPlatform: session.DesktopPlatform, DesktopArchitecture: session.DesktopArchitecture,
				DesktopRelease: session.DesktopRelease, DesktopBuildID: session.DesktopBuildID,
				DesktopRealtimeProtocol: session.DesktopRealtimeProtocol,
			}
			require.NoError(t, principal.Validate())
			current, err := persistence.ExamAttemptParticipation().ResolveCandidateAccess(t.Context(), proof)
			require.NoError(t, err)
			require.True(t, current.ConsistentWith(proof))
			access := participation.CandidateAccess{AttemptID: proof.AttemptID, ConnectionID: proof.ConnectionID,
				ContinuityCredential: credential}
			status, err := service.ScreenClipUploadStatus(t.Context(), invocation.New(principal, model.RequestMetadata{}), access, clipID)
			require.True(t, apperror.Is(err, "resource.not_found"), "%v", err)
			require.Empty(t, status)
		})
	})
}
