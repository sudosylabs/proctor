// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package resource

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/manageraccess"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
)

type authorizationDecision struct {
	action         model.Action
	academicUnitID model.AcademicUnitID
}

func (s *Service) authorizeExam(
	ctx context.Context,
	inv invocation.Invocation,
	examID model.ExamID,
	manage bool,
) (authorizationDecision, error) {
	principal := inv.Principal()
	if principal.Validate() != nil {
		return authorizationDecision{}, apperror.Invalid("exam.resource.invalid", "principal")
	}

	examAccess, err := s.exams.Access(ctx, examID, principal.UserID)
	if err != nil {
		return authorizationDecision{}, storeErrors.Translate(err)
	}

	var at time.Time
	if examAccess.ActorIsManager {
		at = s.now()
	}

	managerAction := model.ActionExamView
	if manage {
		managerAction = model.ActionExamManage
	}

	action, err := manageraccess.SelectAction(ctx, s.academicUnitMembers, principal.UserID, examAccess, at, managerAction)
	if err != nil {
		return authorizationDecision{}, apperror.New("exam.resource.unavailable").Wrap(err)
	}
	if err = s.authorizer.Authorize(ctx, inv, action, model.Resource{Type: model.ResourceExam, ID: examID.String()}); err != nil {
		return authorizationDecision{}, err
	}

	return authorizationDecision{action: action, academicUnitID: examAccess.Exam.AcademicUnitID}, nil
}
