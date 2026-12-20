// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestRecordsRefusalsNameWhatIsInTheWay covers what a manager and the audit
// trail are told for each state the Store refuses. A stale read stays
// exam.conflict.
func TestRecordsRefusalsNameWhatIsInTheWay(t *testing.T) {
	complete := func(f authoringFixture, records *Records, scope model.RetentionHoldScope) error {
		_, err := records.CompleteExamSittingRecords(context.Background(), f.inv,
			CompleteRecordsCommand{Scope: scope, ExpectedRevision: 1, IdempotencyKey: "records-key"})
		return err
	}
	waive := func(f authoringFixture, records *Records, scope model.RetentionHoldScope) error {
		scope.SubmissionID = model.NewSubmissionID()
		_, err := records.WaiveSubmissionReview(context.Background(), f.inv, WaiveReviewCommand{Scope: scope,
			ReasonCode: "review_not_required", PrivateReason: "Not needed.", IdempotencyKey: "records-key"})
		return err
	}
	for _, test := range []struct {
		name, constraint, code string
		run                    func(authoringFixture, *Records, model.RetentionHoldScope) error
	}{
		{"complete an open sitting", "sitting_not_closed", "exam.records.sitting_not_closed", complete},
		{"complete with a review pending", "reviews_pending", "exam.records.reviews_pending", complete},
		{"complete while evidence may arrive", "late_evidence_open", "exam.records.late_evidence_open", complete},
		{"complete from a stale read", "revision", "exam.conflict", complete},
		{"waive in an open sitting", "sitting_not_closed", "exam.records.sitting_not_closed", waive},
		{"waive an undecided flag", "undecided_flags", "exam.records.undecided_flags", waive},
		{"waive a finalized review", "review_finalized", "exam.records.review_finalized", waive},
		{"waive from a stale read", "inventory_changed", "exam.conflict", waive},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, records, persistence := newRecordsFixture(t)
			persistence.err = store.NewErrConflict("exam_records", test.constraint, nil)
			err := test.run(f, records, persistence.scope.Scope)
			var fault *apperror.Error
			require.ErrorAs(t, err, &fault)
			require.Equal(t, test.code, fault.Code())
			require.Equal(t, test.code, f.failedCode(t), "the audit record names the same refusal")
		})
	}
}
