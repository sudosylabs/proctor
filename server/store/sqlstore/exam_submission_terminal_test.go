// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"crypto/sha256"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestTerminalSubmissionCutoff(t *testing.T) {
	t.Parallel()
	end := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	admitted := end.Add(-time.Millisecond)
	input := store.ExamSubmissionSealAccess{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID: model.NewExamAttemptID(), CandidateUserID: model.NewUserID(), SessionID: model.NewSessionID(),
			ParticipationID: model.NewAttemptParticipationID(), Generation: 1, ConnectionID: model.NewAttemptConnectionID(),
		},
		ExpectedCurrentRevisionID: model.NewExamRevisionID(), KeyDigest: sha256.Sum256([]byte("submit")),
	}
	digest := submitAdmissionDigest(input)
	row := terminalSubmissionRow{
		SittingEndAt: end, SubmitAdmittedAt: sql.NullTime{Time: admitted, Valid: true}, SubmitAdmissionDigest: digest[:],
		ParticipationStartedAt: end.Add(-time.Minute), ConnectionOpenedAt: end.Add(-time.Minute),
	}
	row.SittingState = string(model.ExamSittingOpen)
	other := input
	other.KeyDigest = sha256.Sum256([]byte("other"))
	for _, offset := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
		t.Run(offset.String(), func(t *testing.T) {
			now := end.Add(offset)
			_, err := row.terminalDecision(now, admitted, model.ExamSubmissionCandidateSubmitted, &input)
			require.NoError(t, err)
			_, otherErr := row.terminalDecision(now, admitted, model.ExamSubmissionCandidateSubmitted, &other)
			_, managerErr := row.terminalDecision(now, admitted, model.ExamSubmissionManagerEndedAttempt, nil)
			if offset < 0 {
				require.NoError(t, otherErr)
				require.NoError(t, managerErr)
			} else {
				require.Error(t, otherErr)
				require.Error(t, managerErr)
				closing := row
				closing.SittingState = string(model.ExamSittingClosing)
				_, err = closing.terminalDecision(now, end, model.ExamSubmissionSittingClosed, nil)
				require.NoError(t, err)
			}
		})
	}
}
