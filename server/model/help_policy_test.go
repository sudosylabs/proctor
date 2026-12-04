// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHelpPolicyValidate(t *testing.T) {
	t.Parallel()
	require.NoError(t, HelpPolicy{}.Validate())
	require.NoError(t, HelpPolicy{Enabled: true, Requests: 1}.Validate())
	require.NoError(t, HelpPolicy{Enabled: true, Requests: HelpPolicyMaximumRequests}.Validate())
	require.Error(t, HelpPolicy{Enabled: true}.Validate())
	require.Error(t, HelpPolicy{Enabled: true, Requests: HelpPolicyMaximumRequests + 1}.Validate())
	require.Error(t, HelpPolicy{Requests: 1}.Validate())
}

func TestExamPolicySetCarriesTheHelpPolicy(t *testing.T) {
	t.Parallel()
	policy := DefaultExamPolicySet()
	policy.Help = HelpPolicy{Enabled: true, Requests: 4}
	encoded, err := EncodeExamPolicySet(policy)
	require.NoError(t, err)
	decoded, err := DecodeExamPolicySet(encoded)
	require.NoError(t, err)
	require.Equal(t, policy.Help, decoded.Help)

	draft := ExamDraft{Policy: DefaultExamPolicySet(), Revision: 1, UpdatedAt: time.Unix(10, 0).UTC()}
	changed, err := draft.ApplyHelpPolicy(HelpPolicy{}, time.Unix(20, 0))
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, int64(1), draft.Revision)
}
