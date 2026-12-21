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
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestAttemptEvidence(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	for _, test := range []struct {
		name     string
		decorate func(*testing.T, *SQLStore) store.Store
	}{
		{"SQL", func(_ *testing.T, s *SQLStore) store.Store { return s }},
		{"Timer", newTimerConformanceStore},
	} {
		t.Run(test.name, func(t *testing.T) {
			resetTestStore(t, persistence)
			storetest.TestAttemptEvidence(t, test.decorate(t, persistence), attemptEvidenceExportProbe(persistence))
		})
	}
}

// attemptEvidenceExportProbe captures a Submission's integrity records as
// an Examination Export does.
func attemptEvidenceExportProbe(persistence *SQLStore) storetest.AttemptEvidenceExportProbe {
	return func(t *testing.T, ctx context.Context, submissionID model.SubmissionID, attemptID model.ExamAttemptID, appendLate func() error) map[string][]json.RawMessage {
		t.Helper()
		var appended chan error
		// appendLate writes outside this transaction, so the body runs once.
		captured, err := runSQLTransactionOnce(ctx, persistence.GetMaster().Begin, "capture export integrity", func(
			ctx context.Context, tx *sqlxTxWrapper,
		) ([]byte, error) {
			probe := &exportQueryProbe{exportReader: tx}
			if appendLate != nil {
				var pid int
				if err := tx.Get(ctx, &pid, `SELECT pg_backend_pid()`); err != nil {
					return nil, err
				}
				probe.afterEvidence = func() {
					appended = make(chan error, 1)
					go func() { appended <- appendLate() }()
					require.Eventually(t, func() bool {
						var blocked bool
						err := persistence.GetMaster().Get(ctx, &blocked, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
                            WHERE datname=current_database() AND ? = ANY(pg_blocking_pids(pid)))`, pid)
						return err == nil && blocked
					}, 5*time.Second, 10*time.Millisecond, "late append must wait for the export")
				}
			}
			return captureExamExportSnapshot(ctx, probe, &model.ExamExport{Categories: []model.RetentionCategory{model.RetentionCategoryIntegrity}},
				[]store.ExamSubmissionAuthorization{{SubmissionID: submissionID, AttemptID: attemptID}})
		})
		require.NoError(t, err)
		if appended != nil {
			require.NoError(t, <-appended)
		}
		var snapshot struct {
			Submissions []struct {
				Integrity map[string][]json.RawMessage `json:"integrity"`
			} `json:"submissions"`
		}
		require.NoError(t, json.Unmarshal(captured, &snapshot))
		require.Len(t, snapshot.Submissions, 1)
		records := snapshot.Submissions[0].Integrity
		return records
	}
}

// TestAttemptEvidenceSchemaRejectsRecordUpdates checks the append-only guard.
func TestAttemptEvidenceSchemaRejectsRecordUpdates(t *testing.T) {
	t.Parallel()
	persistence := openTestStore(t)
	resetTestStore(t, persistence)
	ctx := context.Background()
	storetest.TestAttemptEvidence(t, persistence, nil)

	var id string
	require.NoError(t, persistence.GetMaster().Get(ctx, &id, `SELECT e.id
		FROM exam_attempt_evidence e
		JOIN exam_submissions s ON s.exam_attempt_id = e.exam_attempt_id
		ORDER BY e.id LIMIT 1`))
	_, err := persistence.GetMaster().Exec(ctx, `UPDATE exam_attempt_evidence SET sequence = sequence + 1 WHERE id = ?`, id)
	var postgresErr *pq.Error
	require.ErrorAs(t, err, &postgresErr)
	require.Equal(t, "55000", string(postgresErr.Code), "%v", err)
}

type exportQueryProbe struct {
	exportReader
	statements    int
	afterEvidence func()
}

func (p *exportQueryProbe) Get(ctx context.Context, dest any, q string, args ...any) error {
	p.statements++
	return p.exportReader.Get(ctx, dest, q, args...)
}

func (p *exportQueryProbe) Select(ctx context.Context, dest any, q string, args ...any) error {
	p.statements++
	return p.exportReader.Select(ctx, dest, q, args...)
}

func (p *exportQueryProbe) readExportRows(ctx context.Context, q string, consume func(string, []byte) error, args ...any) error {
	p.statements++
	err := p.exportReader.readExportRows(ctx, q, consume, args...)
	if err == nil && p.afterEvidence != nil && strings.Contains(q, "FROM exam_attempt_evidence\n") {
		p.afterEvidence()
	}
	return err
}
