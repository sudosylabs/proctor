// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/manageraccess"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (a *Authoring) actionForAccess(
	ctx context.Context,
	userID model.UserID,
	examAccess *store.ExamAccessSnapshot,
	at time.Time,
	managerAction model.Action,
) (model.Action, error) {
	action, err := manageraccess.SelectAction(ctx, a.academicUnitMembers, userID, examAccess, at, managerAction)
	if err != nil {
		return "", apperror.New("exam.unavailable").Wrap(err)
	}

	return action, nil
}

// authorizeExamView is the decision that showing an exam's current content
// takes: a manager with a current membership in its unit needs exam.view, and
// anyone else the view override, each through the caller's roles and token
// scope. Every path that returns an exam as it is now makes this decision,
// including the answer to a repeated creation or copy, which may show what
// others have added since.
func authorizeExamView(
	ctx context.Context,
	exams store.ExamAuthoringStore,
	members store.AcademicUnitMemberStore,
	authorizer *access.Authorizer,
	inv invocation.Invocation,
	examID model.ExamID,
	now time.Time,
) error {
	userID := inv.Principal().UserID
	examAccess, err := exams.Access(ctx, examID, userID)
	if err != nil {
		return examStoreErrors.Translate(err)
	}
	action, err := manageraccess.SelectAction(ctx, members, userID, examAccess, model.TimeUTC(now), model.ActionExamView)
	if err != nil {
		return apperror.New("exam.unavailable").Wrap(err)
	}
	return authorizer.Authorize(ctx, inv, action, model.Resource{Type: model.ResourceExam, ID: examID.String()})
}
