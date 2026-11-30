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
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestDeliveryExpiryStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestDeliveryExpiryStore(t, s, func(t *testing.T, ctx context.Context, attemptID model.ExamAttemptID, deadline time.Time) {
		for _, target := range []struct{ table, key string }{
			{"exam_attempt_security_owners", "participation_id"},
			{"browser_activity_sources", "id"},
		} {
			var row struct {
				ID      string
				Closure []byte
			}
			require.NoError(t, s.GetMaster().Get(ctx, &row, `SELECT `+target.key+` AS id, closure_canonical AS closure FROM `+target.table+` WHERE exam_attempt_id=?`, attemptID.String()))
			var closure model.DeliveryClosure
			require.NoError(t, json.Unmarshal(row.Closure, &closure))
			closure.UploadExpiresAt = &deadline
			raw, err := canonicalPreflightValue(closure)
			require.NoError(t, err)
			_, err = s.GetMaster().Exec(ctx, `UPDATE `+target.table+` SET closure_canonical=?, upload_expires_at=? WHERE `+target.key+`=?`, raw, deadline, row.ID)
			require.NoError(t, err)
		}
	}, func(source, raw string) func() {
		ctx := context.Background()
		var original []byte
		require.NoError(t, s.GetMaster().Get(ctx, &original, `SELECT closure_canonical FROM exam_attempt_security_owners WHERE delivery_stream_id=?`, source))
		_, err := s.GetMaster().Exec(ctx, `UPDATE exam_attempt_security_owners SET closure_canonical=? WHERE delivery_stream_id=?`, []byte(raw), source)
		require.NoError(t, err)
		return func() {
			_, err := s.GetMaster().Exec(ctx, `UPDATE exam_attempt_security_owners SET closure_canonical=? WHERE delivery_stream_id=?`, original, source)
			require.NoError(t, err)
		}
	})
}

func TestDeliveryBudgetStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestDeliveryBudgetStore(t, s)
}

func TestBrowserIntegrityStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestBrowserIntegrityStore(t, s)
}

func TestBrowserReviewWaiverStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestBrowserReviewWaiverStore(t, s)
}

func TestBrowserSecurityWatermarks(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestBrowserSecurityWatermarks(t, s)
}

func TestBrowserIntegrityGroupCapacity(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestBrowserIntegrityGroupCapacity(t, s, func(t *testing.T, ctx context.Context, id model.AttemptParticipationID) {
		refreshParticipationLease(t, ctx, s, id)
	})
}

func TestBrowserIntegrityCopyBoundaries(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	resetTestStore(t, s)
	storetest.TestBrowserIntegrityCopyBoundaries(t, s, func(t *testing.T, ctx context.Context, attempt model.ExamAttemptID, records, bytes int64) {
		_, err := s.GetMaster().Exec(ctx, `UPDATE exam_attempt_delivery_budgets SET browser_evidence_records=?,browser_evidence_bytes=? WHERE exam_attempt_id=?`, records, bytes, attempt.String())
		require.NoError(t, err)
	})
}
