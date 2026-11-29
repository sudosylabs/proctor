// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package submission

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ViewAuthorizer resolves the canonical submission before the sitting area's
// authorization. A manager cannot use their position to view their own work.
type ViewAuthorizer struct {
	Sittings    *sitting.Service
	Submissions store.ExamSubmissionStore
	Audit       *access.Auditor
}

// AuthorizeSubmissionView denies the submission's own candidate, whatever
// role they hold, before any manager decision is asked; the denial is
// concealed as not found.
func (a ViewAuthorizer) AuthorizeSubmissionView(
	ctx context.Context,
	inv invocation.Invocation,
	submissionID model.SubmissionID,
) error {
	if a.Submissions == nil || a.Audit == nil || !submissionID.IsValid() {
		return apperror.New("exam.attempt.unavailable").Wrap(errors.New("Submission authorization dependencies are invalid"))
	}

	authorization, err := a.Submissions.Resolve(ctx, submissionID)
	if err != nil {
		if store.IsNotFound(err) {
			return apperror.New("exam.attempt.not_found").Wrap(err)
		}
		return apperror.New("exam.attempt.unavailable").Wrap(err)
	}

	// The candidate is denied below, so the projection must be the requested
	// submission's, whatever the store returned.
	if !authorization.ConsistentWith(submissionID) {
		return apperror.New("exam.attempt.unavailable").Wrap(errors.New("Submission authorization projection is incomplete"))
	}

	if authorization.CandidateUserID == inv.Principal().UserID {
		if err = a.Audit.RecordAuthorizationDecision(
			ctx,
			inv.Principal(),
			model.ActionSubmissionView,
			model.Resource{Type: model.ResourceSubmission, ID: authorization.SubmissionID.String()},
			model.RoleScopeAcademicUnit,
			authorization.AcademicUnitID.String(),
			inv.RequestMetadata(),
			false,
		); err != nil {
			return err
		}

		return apperror.New("exam.attempt.not_found")
	}

	return a.Sittings.AuthorizeSubmissionView(
		ctx,
		inv,
		authorization.ExamID,
		submissionID,
	)
}
