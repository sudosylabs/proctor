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

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
)

func TestJobCanonicalIDConstraintsRejectNoncanonicalValues(t *testing.T) {
	t.Parallel()
	ss := openTestStore(t)
	resetTestStore(t, ss)
	ctx := context.Background()
	now := model.NowUTC()
	jobID := model.NewJobID()
	_, err := ss.GetMaster().Exec(ctx, `INSERT INTO jobs (id, type, status, created_at, updated_at, available_at, command, dedupe_key, dedupe_policy, maximum_attempts, revision) VALUES (?, ?, 'queued', ?, ?, ?, '{}'::jsonb, ?, ?, 3, 1)`, jobID.String(), string(model.JobTypeCleanup), now, now, now, jobID.String(), model.JobDedupeActive)
	require.NoError(t, err)
	token, err := model.NewJobClaimToken()
	require.NoError(t, err)
	attemptID := model.NewJobAttemptID()
	_, err = ss.GetMaster().Exec(ctx, `INSERT INTO job_attempts (id, job_id, number, status, node_id, claim_token, started_at, heartbeat_at, lease_expires_at) VALUES (?, ?, 1, 'running', 'node-a', ?, ?, ?, ?)`, attemptID.String(), jobID.String(), string(token), now, now, now.Add(time.Minute))
	require.NoError(t, err)
	_, err = ss.GetMaster().Exec(ctx, `INSERT INTO job_permanent_occurrences (type, dedupe_key, job_id, created_at) VALUES (?, ?, ?, ?)`, string(model.JobTypeCleanup), "occurrence", jobID.String(), now)
	require.NoError(t, err)

	tests := []struct {
		name       string
		query      string
		argument   string
		constraint string
	}{
		{name: "job id", query: "UPDATE jobs SET id = 'bad' WHERE id = ?", argument: jobID.String(), constraint: "jobs_id_canonical_check"},
		{name: "attempt id", query: "UPDATE job_attempts SET id = 'bad' WHERE id = ?", argument: attemptID.String(), constraint: "job_attempts_id_canonical_check"},
		{name: "attempt job id", query: "UPDATE job_attempts SET job_id = 'bad' WHERE id = ?", argument: attemptID.String(), constraint: "job_attempts_job_id_canonical_check"},
		{name: "occurrence job id", query: "UPDATE job_permanent_occurrences SET job_id = 'bad' WHERE dedupe_key = ?", argument: "occurrence", constraint: "job_permanent_occurrences_job_id_canonical_check"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ss.GetMaster().Exec(ctx, test.query, test.argument)
			var postgresErr *pq.Error
			require.ErrorAs(t, err, &postgresErr, "constraint error")
			require.Equal(t, "23514", string(postgresErr.Code), "constraint error")
			require.Equal(t, test.constraint, postgresErr.Constraint, "constraint error")
		})
	}
}
