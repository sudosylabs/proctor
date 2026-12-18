// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDefaultExamPolicySet(t *testing.T) {
	t.Parallel()
	policy := DefaultExamPolicySet()
	require.NoError(t, policy.Validate())
	require.Equal(t, ExamPolicySchemaVersion, policy.SchemaVersion)
	require.Equal(t, IntegrityOutcomeFlagAndSuspend, policy.ConnectionLoss.Outcome)
	require.True(t, policy.FocusLoss.Enabled)
	require.Equal(t, 2*time.Second, policy.FocusLoss.MinimumDuration)
	require.Equal(t, 3, policy.FocusLoss.IncidentCount)
	require.Equal(t, 5*time.Minute, policy.FocusLoss.Window)
	require.Equal(t, IntegrityOutcomeFlagAndWarn, policy.FocusLoss.Outcome)
}

func TestExamPolicySetCanonicalRoundTrip(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile("testdata/default_exam_policy.json")
	require.NoError(t, err)
	encoded, err := EncodeExamPolicySet(DefaultExamPolicySet())
	require.NoError(t, err)
	require.True(t, bytes.Equal(encoded, want), "encoded = %s", encoded)
	decoded, err := DecodeExamPolicySet(encoded)
	require.NoError(t, err)
	require.True(t, decoded.Equal(DefaultExamPolicySet()))
}

func TestExamPolicySetRejectsUnsafeDocuments(t *testing.T) {
	t.Parallel()
	validBytes, err := os.ReadFile("testdata/default_exam_policy.json")
	require.NoError(t, err)
	valid := string(validBytes)
	tests := map[string]string{
		"unknown version":      strings.Replace(valid, `"native":`, `"schema_version":2,"native":`, 1),
		"unknown field":        strings.Replace(valid, `"native":`, `"future":true,"native":`, 1),
		"duplicate field":      strings.Replace(valid, `"connection_loss":`, `"connection_loss":{},"connection_loss":`, 1),
		"missing policy":       `{"schema_version":1,"connection_loss":{"outcome":"flag_and_suspend"}}`,
		"trailing JSON":        valid + `{}`,
		"zero focus duration":  strings.Replace(valid, `2000`, `0`, 1),
		"overflowing duration": strings.Replace(valid, `2000`, `9223372036854775807`, 1),
	}
	for name, document := range tests {
		name, document := name, document
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, decodeErr := DecodeExamPolicySet([]byte(document))
			require.Error(t, decodeErr, "expected strict decode failure")
		})
	}
	oversized := append([]byte(valid), bytes.Repeat([]byte(" "), ExamPolicySetMaxBytes-len(valid)+1)...)
	_, err = DecodeExamPolicySet(oversized)
	require.Error(t, err, "expected oversized document to fail")
}
