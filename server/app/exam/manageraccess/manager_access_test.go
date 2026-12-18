// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package manageraccess_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/manageraccess"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSelectActionRequiresCurrentManagerAndExactUnitMembership(t *testing.T) {
	t.Parallel()
	userID, unitID := model.NewUserID(), model.NewAcademicUnitID()
	failure := errors.New("membership unavailable")
	for _, test := range []struct {
		name       string
		manager    bool
		memberOf   model.AcademicUnitID
		lookupErr  error
		wantAction model.Action
		wantErr    error
	}{
		{name: "current manager and exact unit", manager: true, memberOf: unitID, wantAction: model.ActionSubmissionView},
		{name: "membership does not make a manager", memberOf: unitID, wantAction: model.ActionSubmissionViewOverride},
		{name: "non-manager skips unavailable lookup", lookupErr: failure, wantAction: model.ActionSubmissionViewOverride},
		{name: "manager without current membership", manager: true, wantAction: model.ActionSubmissionViewOverride},
		{name: "another unit is insufficient", manager: true, memberOf: model.NewAcademicUnitID(), wantAction: model.ActionSubmissionViewOverride},
		{name: "failed lookup selects neither action", manager: true, lookupErr: failure, wantErr: failure},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			memberships := membershipLookupFake{lookup: func(ctx context.Context, user model.UserID, unit model.AcademicUnitID) (bool, error) {
				calls++
				require.Equal(t, t.Context(), ctx)
				require.Equal(t, userID, user)
				require.Equal(t, unitID, unit)
				return unit == test.memberOf, test.lookupErr
			}}
			access := &store.ExamAccessSnapshot{Exam: &model.Exam{AcademicUnitID: unitID}, ActorIsManager: test.manager}
			action, err := manageraccess.SelectAction(t.Context(), memberships, userID, access, model.ActionSubmissionView)
			require.Equal(t, test.wantAction, action)
			require.ErrorIs(t, err, test.wantErr)
			if test.manager {
				require.Equal(t, 1, calls)
			} else {
				require.Zero(t, calls)
			}
		})
	}
}

func TestSelectActionRechecksMembershipForEachCall(t *testing.T) {
	t.Parallel()
	userID, unitID := model.NewUserID(), model.NewAcademicUnitID()
	current := true
	memberships := membershipLookupFake{lookup: func(context.Context, model.UserID, model.AcademicUnitID) (bool, error) { return current, nil }}
	access := &store.ExamAccessSnapshot{Exam: &model.Exam{AcademicUnitID: unitID}, ActorIsManager: true}
	first, err := manageraccess.SelectAction(t.Context(), memberships, userID, access, model.ActionExamPublish)
	require.NoError(t, err)
	require.Equal(t, model.ActionExamPublish, first)
	current = false
	second, err := manageraccess.SelectAction(t.Context(), memberships, userID, access, model.ActionExamPublish)
	require.NoError(t, err)
	require.Equal(t, model.ActionExamPublishOverride, second)
}

type membershipLookupFake struct {
	store.AcademicUnitMemberStore
	lookup func(context.Context, model.UserID, model.AcademicUnitID) (bool, error)
}

func (l membershipLookupFake) IsCurrentMember(ctx context.Context, userID model.UserID, unitID model.AcademicUnitID) (bool, error) {
	return l.lookup(ctx, userID, unitID)
}
