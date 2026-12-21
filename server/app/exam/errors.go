// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/operational"
)

// publicFailures turns unexpected errors into exam.unavailable and reports
// denial as exam.not_found, so callers cannot probe for exams.
var publicFailures = apperror.Concealment{
	Unavailable: "exam.unavailable",
	Concealed:   []apperror.Code{"exam.not_found"},
}

var examStoreErrors = apperror.StoreTable{
	Constraints: map[string]apperror.Code{
		"exam_archived":                   "exam.archived",
		"exam_active":                     "exam.active",
		"exam_draft_revision":             "exam.draft.revision_conflict",
		"exam_revision":                   "exam.revision_conflict",
		"exam_revision_no_changes":        "exam.revision.no_changes",
		"exam_revision_capacity":          "exam.revision.capacity_exceeded",
		"exam_manager_exists":             "exam.manager.exists",
		"exam_manager_missing":            "exam.manager.not_found",
		"exam_manager_ineligible":         "exam.manager.ineligible",
		"exam_manager_candidate_conflict": "exam.manager.candidate_conflict",
		"exam_owner_manager":              "exam.manager.owner_protected",
		"exam_owner_no_changes":           "exam.owner.no_changes",
		"environment_profile_unusable":    "exam.execution.profile_unusable",
		"assistant_disabled":              "exam.assistant.disabled",
		"assistant_profile_unusable":      "exam.assistant.profile_unusable",
		"execution_disabled":              "exam.execution.disabled",
	},
	AuthorityLost: "exam.not_found",
	NotFound:      "exam.not_found",
	Conflict:      "exam.conflict",
	Invalid:       "exam.invalid",
	Unavailable:   "exam.unavailable",
}

// examRecordsStoreErrors names each state that keeps a sitting's records from
// being completed or a review from being waived, since each asks the manager for
// something different. Anything else that moved since they looked is
// exam.conflict: they read the records again.
var examRecordsStoreErrors = apperror.StoreTable{
	Rules: apperror.Conflicts("exam_records", map[string]apperror.Code{
		"sitting_not_closed": "exam.records.sitting_not_closed",
		"reviews_pending":    "exam.records.reviews_pending",
		"late_evidence_open": "exam.records.late_evidence_open",
		"undecided_flags":    "exam.records.undecided_flags",
		"review_finalized":   "exam.records.review_finalized",
	}),
	AuthorityLost: "exam.not_found",
	NotFound:      "exam.not_found",
	Conflict:      "exam.conflict",
	Invalid:       "exam.invalid",
	Unavailable:   "exam.unavailable",
}

func (a *Authoring) recordOperational(event string, err error) {
	if a.operational != nil {
		operational.Record(a.operational, "exam", event, err)
	}
}

func (p *Publication) recordOperational(event string, err error) {
	if p.operational != nil {
		operational.Record(p.operational, "exam", event, err)
	}
}

var examExportStoreErrors = apperror.StoreTable{
	Rules: apperror.Conflicts("exam_export", map[string]apperror.Code{
		"policy_unconfigured": "exam.export.policy_unconfigured",
		"limit":               "exam.export.limit",
		"source_retired":      "exam.export.source_retired",
		"scope_changed":       "exam.export.scope_changed",
		"expired":             "exam.export.expired",
		"claim_lost":          "exam.export.claim_lost",
	}),
	AuthorityLost: "exam.export.not_found",
	NotFound:      "exam.export.not_found",
	Conflict:      "exam.export.conflict",
	Unavailable:   "exam.export.unavailable",
}
