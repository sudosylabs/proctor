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
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestActiveJobEnqueueRetriesIfTheConflictingJobEnds(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetPristineTestStore(t, persistence)
	ctx := t.Context()
	at := storetest.DatabaseNow(t, persistence)
	old, err := model.NewJob(model.NewJobID(), model.JobTypeCleanup, json.RawMessage(`{}`), "test:active-race", at, at, 3)
	require.NoError(t, err)
	_, inserted, err := persistence.Job().Enqueue(ctx, &store.JobEnqueue{Job: old})
	require.NoError(t, err)
	require.True(t, inserted)

	// Force the existing job to become terminal after the conflict is
	// observed but before Enqueue reads the deduplicated job.
	_, err = persistence.GetMaster().Exec(ctx, `CREATE FUNCTION finish_conflicting_job() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			UPDATE jobs SET status = 'canceled', completed_at = clock_timestamp(), public_error_code = 'job.canceled'
			WHERE dedupe_key = 'test:active-race' AND status = 'queued'
				AND id = (SELECT id FROM jobs WHERE dedupe_key = 'test:active-race' ORDER BY created_at, id LIMIT 1);
			RETURN NULL;
		END;
		$$`)
	require.NoError(t, err)
	_, err = persistence.GetMaster().Exec(ctx, `CREATE TRIGGER finish_conflicting_job AFTER INSERT ON jobs
		FOR EACH STATEMENT EXECUTE FUNCTION finish_conflicting_job()`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := persistence.GetMaster().Exec(context.Background(), `DROP TRIGGER finish_conflicting_job ON jobs`)
		require.NoError(t, dropErr)
		_, dropErr = persistence.GetMaster().Exec(context.Background(), `DROP FUNCTION finish_conflicting_job()`)
		require.NoError(t, dropErr)
	})
	proposed, err := model.NewJob(model.NewJobID(), old.Type, json.RawMessage(`{}`), old.DedupeKey, at.Add(time.Second), at.Add(time.Second), 3)
	require.NoError(t, err)

	loaded, inserted, err := persistence.Job().Enqueue(ctx, &store.JobEnqueue{Job: proposed})

	require.NoError(t, err)
	require.True(t, inserted)
	require.Equal(t, proposed.ID, loaded.ID)
	loaded, err = persistence.Job().Get(ctx, proposed.ID)
	require.NoError(t, err)
	require.Equal(t, model.JobStatusQueued, loaded.Status)
}
