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
)

func TestReleaseAllFinalizedProvidesContinuation(t *testing.T) {
	t.Parallel()
	at := model.TimeUTC(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC))
	rows := make([]store.SubmissionListItem, store.SubmissionListMaximum+1)
	for i := range rows {
		rows[i] = store.SubmissionListItem{
			SubmissionID: model.NewSubmissionID(), SubmittedAt: at.Add(-time.Duration(i) * time.Second),
		}
	}
	start := &store.ExamResultReleaseBatchStart{
		ExamID: model.NewExamID(), SittingID: model.NewExamSittingID(), AllFinalized: true,
	}
	viewer := model.NewUserID()
	read := func(_ context.Context, opts store.SubmissionListOptions) (*store.SubmissionListPage, error) {
		require.Equal(t, start.ExamID, opts.ExamID)
		require.Equal(t, start.SittingID, opts.SittingID)
		require.Equal(t, viewer, opts.ExcludeCandidateUserID)
		require.Equal(t, []store.SubmissionListReviewState{store.SubmissionListReviewFinalized}, opts.Filter.ReviewStates)
		require.Equal(t, []model.SubmissionReviewReleaseState{model.SubmissionReviewWithheld}, opts.Filter.ReleaseStates)
		return &store.SubmissionListPage{Items: rows[:min(opts.Limit, len(rows))]}, nil
	}

	ids, next, err := releaseBatchSelection(t.Context(), start, viewer, read)

	require.NoError(t, err)
	require.Len(t, ids, store.SubmissionListMaximum)
	last := rows[len(ids)-1]
	require.Equal(t, last.SubmissionID, ids[len(ids)-1])
	require.Equal(t, &store.SubmissionListCursor{SubmissionID: last.SubmissionID, SubmittedAt: last.SubmittedAt}, next)
}
