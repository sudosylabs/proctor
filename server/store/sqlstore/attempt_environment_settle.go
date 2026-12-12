// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// The Sitting lock serializes closing with environment creation. Every
// live guest gets the same deadline, even when the wake event runs late.
func requestClosingSettles(ctx context.Context, tx *sqlxTxWrapper, sittingID model.ExamSittingID, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE exam_attempt_environments e
		SET desired = 'frozen', closing_settle_requested = true,
			settle_requested = settle_requested + 1, settle_requested_at = GREATEST(e.updated_at, ?),
			revision = e.revision + 1, updated_at = GREATEST(e.updated_at, ?)
		FROM exam_attempts a
		WHERE e.exam_sitting_id = ? AND a.id = e.exam_attempt_id
			AND a.state IN ('active', 'ready', 'suspended')
			AND e.desired <> 'ended' AND NOT e.closing_settle_requested`, at, at, sittingID.String())
	if err != nil {
		return fmt.Errorf("request closing environment settles: %w", err)
	}
	return nil
}

// Every seal holds the Attempt. A failed wait or evidence write must not
// silently omit a pending settle from the sealed inventory.
func (d terminalSubmissionDecision) finishSettle(ctx context.Context, tx *sqlxTxWrapper, id model.ExamAttemptID) error {
	at := d.databaseNow
	closing := d.provenance == model.ExamSubmissionSittingClosed
	var row attemptEnvironmentRow
	err := tx.Get(ctx, &row, `SELECT `+attemptEnvironmentColumns+`
		FROM exam_attempt_environments WHERE exam_attempt_id = ? AND desired <> 'ended'
			AND ((? AND NOT closing_settle_requested) OR settle_completed < settle_requested)
		FOR UPDATE`, id.String(), closing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock environment for submission: %w", err)
	}
	environment, err := row.model()
	if err != nil {
		return err
	}
	if closing && !environment.ClosingSettleRequested {
		// Submission can lock the Attempt before the owner requests settlement.
		environment.ClosingSettleRequested = true
		environment.RequestSettle(at)
		if err = saveAttemptEnvironmentFact(ctx, tx, environment); err != nil {
			return err
		}
	}
	return recordSettleGap(ctx, tx, environment, &store.AttemptEnvironmentSettleGap{
		AttemptID: id, Settle: environment.SettleRequested, EvidenceID: model.NewIntegrityEvidenceID(), ObservedAt: at,
	})
}

func recordSettleGap(ctx context.Context, tx *sqlxTxWrapper, environment *model.AttemptEnvironment, input *store.AttemptEnvironmentSettleGap) error {
	detail, err := json.Marshal(map[string]any{"gap": "settle_incomplete", "settle": input.Settle})
	if err != nil {
		return err
	}
	author := model.NewEnvironmentWorkspaceAuthor(environment.Incarnation, "settle")
	if _, err = appendAttemptEvidence(ctx, tx, input.AttemptID, input.EvidenceID, model.AttemptEvidenceGap, author,
		input.Settle, detail, input.ObservedAt, false); err != nil {
		return err
	}
	// The environment row is already locked for settle completion.
	if _, err = tx.Exec(ctx, `UPDATE exam_attempt_environments
		SET settle_completed = ?, revision = revision + 1, updated_at = GREATEST(updated_at, `+sqlClockNow+`)
		WHERE exam_attempt_id = ?`, input.Settle, tx.clock().offsetMicroseconds(), input.AttemptID.String()); err != nil {
		return fmt.Errorf("complete attempt environment settle: %w", err)
	}
	return nil
}
