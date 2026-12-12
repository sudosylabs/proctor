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
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/migrations"
)

func TestUpgradeRestoresHoldReviewDateWithoutChangingReleaseState(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	tx, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	for _, statement := range []string{
		`CREATE TEMP TABLE retention_holds (id text PRIMARY KEY, until timestamptz) ON COMMIT DROP`,
		`CREATE TEMP TABLE command_outcomes (operation text, outcome jsonb) ON COMMIT DROP`,
		`INSERT INTO retention_holds VALUES ('dated','2026-12-10T12:34:56.123456+01'), ('open',NULL)`,
		`INSERT INTO command_outcomes VALUES
 ('exam.records.hold.create','{"id":"dated","revision":1}'),
 ('exam.records.hold.release','{"id":"dated","revision":2}'),
 ('exam.records.hold.create','{"id":"open","revision":1}'),
 ('unrelated','{"id":"dated"}')`,
	} {
		_, err = tx.Exec(ctx, statement)
		require.NoError(t, err)
	}
	apply := func(direction string) {
		t.Helper()
		script, readErr := migrations.Assets.ReadFile("postgres/000008_hold_review_dates." + direction + ".sql")
		require.NoError(t, readErr)
		_, execErr := tx.Exec(ctx, string(script))
		require.NoError(t, execErr)
	}
	apply("up")
	var dates []string
	require.NoError(t, tx.Select(ctx, &dates, `SELECT outcome->>'until' FROM command_outcomes WHERE jsonb_exists(outcome,'until') ORDER BY operation`))
	require.Len(t, dates, 2)
	for _, date := range dates {
		at, parseErr := time.Parse(time.RFC3339Nano, date)
		require.NoError(t, parseErr)
		require.Equal(t, "2026-12-10T11:34:56.123456Z", at.UTC().Format(time.RFC3339Nano))
	}
	apply("down")
	var original int
	require.NoError(t, tx.Get(ctx, &original, `SELECT count(*) FROM command_outcomes WHERE
 (operation='exam.records.hold.create' AND outcome IN ('{"id":"dated","revision":1}', '{"id":"open","revision":1}'))
 OR (operation='exam.records.hold.release' AND outcome='{"id":"dated","revision":2}')
 OR (operation='unrelated' AND outcome='{"id":"dated"}')`))
	require.Equal(t, 4, original)
}
