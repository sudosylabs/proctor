// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/idempotency"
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

func TestSubmissionIdempotencyDocument(t *testing.T) {
	t.Parallel()
	userID := model.NewUserID()
	inv := invocation.New(model.Principal{UserID: userID}, model.RequestMetadata{})
	attemptID := model.NewExamAttemptID()
	revisionID := model.NewExamRevisionID()
	submitted, err := prepareSubmissionIdempotency(inv, "submit-key", attemptID, revisionID, 11, 7)
	require.NoError(t, err)
	assertPreparedIdempotency(t, submitted, userID, store.ExamSubmissionSealOperation, "submit-key",
		fmt.Sprintf(`{"exam_attempt_id":%q,"expected_current_revision_id":%q,"expected_workspace_cursor":11,"final_focus_loss_sequence":7}`,
			attemptID, revisionID))
}

func TestIdempotencyOperationCompatibility(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		store.ExamAttemptConnectOperation:        "exam.attempt.connect",
		store.ExamAttemptReallowOperation:        "exam.attempt.reallow",
		store.ExamAttemptWorkspaceBatchOperation: "exam.attempt.workspace.batch",
		store.ExamSubmissionSealOperation:        "exam.attempt.submit",
	}
	require.Len(t, tests, 4)
	for operation, want := range tests {
		assert.Equal(t, want, operation, "operation")
	}
}

func TestPrepareIdempotencyFaultMapping(t *testing.T) {
	t.Parallel()
	valid := invocation.New(model.Principal{UserID: model.NewUserID()}, model.RequestMetadata{})
	_, err := idempotency.Require(valid, "operation", "", struct{}{})
	require.Equal(t, "idempotency.key_required", faultCode(err), "missing key error")
	invalid := invocation.New(model.Principal{}, model.RequestMetadata{})
	_, err = idempotency.Require(invalid, "operation", "key", struct{}{})
	require.Equal(t, "idempotency.key_invalid", faultCode(err), "invalid principal error")
	_, err = idempotency.Require(valid, "operation", "key", make(chan struct{}))
	require.Equal(t, "request.invalid", faultCode(err), "encoding error")
}

func faultCode(err error) string {
	if fault, ok := apperror.As(err); ok {
		return fault.Code()
	}
	return ""
}
