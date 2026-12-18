// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package manageraccess

import (
	"context"
	"fmt"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SelectAction returns action, one that belongs to an exam's managers, for a
// current manager with current membership in the exam's exact unit, and its
// override otherwise. access, access.Exam and memberships must be non-nil. A
// lookup failure selects neither and is returned unchanged.
func SelectAction(
	ctx context.Context,
	memberships store.AcademicUnitMemberStore,
	userID model.UserID,
	access *store.ExamAccessSnapshot,
	action model.Action,
) (model.Action, error) {
	override, found := model.ExamOverride(action)
	if !found {
		return "", fmt.Errorf("%q is not an exam manager's action", action)
	}
	if access.ActorIsManager {
		ordinary, err := memberships.IsCurrentMember(ctx, userID, access.Exam.AcademicUnitID)
		if err != nil {
			return "", err
		}
		if ordinary {
			return action, nil
		}
	}

	return override, nil
}
