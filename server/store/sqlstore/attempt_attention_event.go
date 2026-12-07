// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// insertAttemptAttentionEvent records, in the caller's transaction, that the
// attempt's call on a manager changed. The sitting's managers are told from
// the outbox; the event holds IDs only.
func insertAttemptAttentionEvent(ctx context.Context, tx *sqlxTxWrapper, attemptID model.ExamAttemptID,
	change model.AttemptAttentionChange, at time.Time,
) error {
	var scope struct {
		ExamID    model.ExamID        `db:"exam_id"`
		SittingID model.ExamSittingID `db:"exam_sitting_id"`
	}
	if err := tx.Get(ctx, &scope, `SELECT exam_id, exam_sitting_id FROM exam_attempts WHERE id = ?`, attemptID.String()); err != nil {
		return fmt.Errorf("read Exam Attempt scope: %w", err)
	}
	event, err := model.NewAttemptAttentionChangedEvent(model.NewDomainEventID(), at, model.AttemptAttentionChanged{
		AttemptID: attemptID, SittingID: scope.SittingID, ExamID: scope.ExamID, Change: change,
	})
	if err != nil {
		return fmt.Errorf("build attempt attention event: %w", err)
	}
	return insertDomainEvent(ctx, tx, event, model.NewJobID())
}
