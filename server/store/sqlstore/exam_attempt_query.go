// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

// These joins use the same aliases so callers can put their own projections,
// capability predicates and lock clauses around the shared scope.
const (
	attemptSittingJoin = `
		JOIN exam_sittings s ON s.id = a.exam_sitting_id AND s.exam_id = a.exam_id`
	attemptCandidateJoin = `
		JOIN users u ON u.id = a.candidate_user_id`

	attemptSittingFrom   = `FROM exam_attempts a` + attemptSittingJoin
	attemptCandidateFrom = `FROM exam_attempts a` + attemptCandidateJoin

	attemptIdentityColumns        = `a.exam_id, a.exam_sitting_id, a.candidate_user_id`
	attemptSittingIdentityColumns = attemptIdentityColumns + `, s.class_id`
	effectiveSittingEnd           = `LEAST(s.scheduled_end_at, s.closing_at)`

	attemptCandidateWhere = `
		WHERE a.id = ?
			AND a.candidate_user_id = ?`
)
