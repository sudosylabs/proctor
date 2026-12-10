// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
)

// A candidate who also manages the sitting must not learn that a clip was
// requested or evidence was added to their own attempt.
func TestBoardHintsExcludeTheAttemptsCandidate(t *testing.T) {
	t.Parallel()
	examID, sittingID, attemptID, candidate := model.NewExamID(), model.NewExamSittingID(), model.NewExamAttemptID(), model.NewUserID()
	clip, err := NewScreenClipChangedEvent(examID, sittingID, attemptID, model.NewScreenClipID(), candidate)
	require.NoError(t, err)
	evidence, err := NewAttemptEvidenceChangedEvent(examID, sittingID, attemptID, candidate, time.Now())
	require.NoError(t, err)

	for _, event := range []Event{clip, evidence} {
		require.Equal(t, candidate, event.ExcludedUserID, event.Name)
		require.NoError(t, event.ValidateForPublish(), event.Name)
		event.ExcludedUserID = ""
		require.Error(t, event.ValidateForPublish(), "%s must name the candidate it excludes", event.Name)
	}
}
