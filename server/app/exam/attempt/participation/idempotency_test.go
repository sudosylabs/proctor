// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package participation

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func assertPreparedIdempotency(t *testing.T, got *store.CommandIdempotency, userID model.UserID, operation, key, document string) {
	t.Helper()
	wantKey := sha256.Sum256([]byte(key))
	wantFingerprint := sha256.Sum256([]byte(operation + "\x00" + document))
	require.NotNil(t, got, "prepared idempotency")
	require.Equal(t, userID, got.UserID, "prepared idempotency")
	require.Equal(t, operation, got.Operation, "prepared idempotency")
	require.Equal(t, wantKey, got.KeyDigest, "prepared idempotency")
	require.Equal(t, wantFingerprint, got.Fingerprint, "prepared idempotency")
	require.Equal(t, 24*time.Hour, got.Retention, "prepared idempotency")
	require.Equal(t, 2*time.Second, got.Wait, "prepared idempotency")
}

func TestCommandIdempotencyDocumentsAndStoreBoundaryCompatibility(t *testing.T) {
	t.Parallel()
	userID, sessionID := model.NewUserID(), model.NewSessionID()
	inv := invocation.New(model.Principal{UserID: userID, SessionID: sessionID}, model.RequestMetadata{})
	sittingID, attemptID := model.NewExamSittingID(), model.NewExamAttemptID()
	credential := model.NewCredentialToken()

	manifest := model.CurrentAttemptConfigurationManifestFingerprint()
	security := model.ConnectSecurity{Kind: "preflight", PreflightID: "fixture-preflight", ReportDigest: model.SHA256Fingerprint([]byte("fixture-report"))}
	connected, err := prepareConnectIdempotency(inv, ConnectCommand{Security: security, SittingID: sittingID,
		ContinuityCredential: credential, ConfigurationManifestFingerprint: manifest, IdempotencyKey: "connect-key"})
	require.NoError(t, err)
	assertPreparedIdempotency(t, connected, userID, store.ExamAttemptConnectOperation, "connect-key",
		fmt.Sprintf(`{"exam_sitting_id":%q,"session_id":%q,"continuity_credential_hash":%q,"configuration_manifest_fingerprint":%q,"initial_configuration":null,"security":{"kind":"preflight","preflight_id":"fixture-preflight","report_digest":%q}}`,
			sittingID, sessionID, model.HashToken(credential), manifest, security.ReportDigest))

	examID, suspensionID := model.NewExamID(), model.NewAttemptSuspensionID()
	reallowed, err := prepareReallowIdempotency(inv, ReallowCommand{ExamID: examID, SittingID: sittingID,
		AttemptID: attemptID, SuspensionID: suspensionID, ExpectedAttemptRevision: 3,
		PrivateReason: "reviewed", IdempotencyKey: "reallow-key"})
	require.NoError(t, err)
	assertPreparedIdempotency(t, reallowed, userID, store.ExamAttemptReallowOperation, "reallow-key",
		fmt.Sprintf(`{"exam_id":%q,"exam_sitting_id":%q,"exam_attempt_id":%q,"suspension_id":%q,"expected_attempt_revision":3,"private_reason":"reviewed"}`,
			examID, sittingID, attemptID, suspensionID))

}
