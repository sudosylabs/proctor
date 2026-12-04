// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
)

func TestConfigureDraftHelpAuthorizesAuditsPersistsAndPublishes(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	fixture.persistence.actorIsManager = true
	fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
	help := model.HelpPolicy{Enabled: true, Requests: 3}
	view, err := fixture.service.ConfigureExamDraftHelp(context.Background(), fixture.inv, ConfigureDraftHelpCommand{
		ExamID: fixture.examID, ExpectedDraftRevision: 1, Help: help, IdempotencyKey: "test-key",
	})
	require.NoError(t, err)
	require.Equal(t, help, view.Draft.Policy.Help)
	require.Equal(t, int64(2), view.Draft.Revision)
	require.Equal(t, help, fixture.persistence.helpUpdate.Help)
	value := fixture.attemptValue(t)
	require.Equal(t, true, value["help_enabled"])
	require.Equal(t, int64(3), value["help_requests"])
	require.Equal(t, []realtimetest.Call{draftUpdated(t, fixture.examID, 2)}, fixture.publisher.Calls())
	assertStoreIdempotency(t, fixture.persistence.idempotency, fixture.userID, idempotencyOperationConfigureDraftHelp, "test-key",
		fmt.Sprintf(`{"exam_id":%q,"expected_draft_revision":1,"enabled":true,"requests":3}`, fixture.examID))
	accesstest.RequireContract(t, *fixture.order, []string{"store.get"},
		"store.access", "membership", "grants", "decision:exam.manage:success", "audit-begin:exam.manage", "store.update_help", "effect.updated")
}

func TestConfigureDraftHelpRejectsAnInconsistentPolicyBeforeAuthorization(t *testing.T) {
	t.Parallel()
	for _, help := range []model.HelpPolicy{
		{Enabled: true, Requests: 0},
		{Enabled: true, Requests: model.HelpPolicyMaximumRequests + 1},
		{Enabled: false, Requests: 2},
	} {
		fixture := newAuthoringFixture(t)
		_, err := fixture.service.ConfigureExamDraftHelp(context.Background(), fixture.inv, ConfigureDraftHelpCommand{
			ExamID: fixture.examID, ExpectedDraftRevision: 1, Help: help, IdempotencyKey: "test-key",
		})
		var fault *apperror.Error
		require.ErrorAs(t, err, &fault, "%+v", help)
		require.Equal(t, "exam.invalid", fault.Code(), "%+v", help)
		require.Empty(t, fixture.decisions(), "%+v", help)
		require.Nil(t, fixture.persistence.helpUpdate, "%+v", help)
	}
}

func TestConfigureDraftHelpNoChangeIsNotPersisted(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	fixture.persistence.actorIsManager = true
	fixture.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: fixture.unitID, UserID: fixture.userID}}
	_, err := fixture.service.ConfigureExamDraftHelp(context.Background(), fixture.inv, ConfigureDraftHelpCommand{
		ExamID: fixture.examID, ExpectedDraftRevision: 1, IdempotencyKey: "test-key",
	})
	var fault *apperror.Error
	require.ErrorAs(t, err, &fault)
	require.Equal(t, "exam.draft.no_changes", fault.Code())
	require.Empty(t, fixture.access.Audits.Attempts())
	require.Nil(t, fixture.persistence.helpUpdate)
	require.Empty(t, fixture.publisher.Calls())
}

func TestConfigureDraftHelpUsesExplicitOverrideWithoutManagerMembership(t *testing.T) {
	t.Parallel()
	fixture := newAuthoringFixture(t)
	_, err := fixture.service.ConfigureExamDraftHelp(context.Background(), fixture.inv, ConfigureDraftHelpCommand{
		ExamID: fixture.examID, ExpectedDraftRevision: 1, Help: model.HelpPolicy{Enabled: true, Requests: 2}, IdempotencyKey: "test-key",
	})
	require.NoError(t, err)
	require.Equal(t, []string{decided(model.ActionExamManageOverride, fixture.examResource(), model.AuditStatusSuccess)}, fixture.decisions())
	require.NotNil(t, fixture.persistence.helpUpdate)
	require.True(t, fixture.persistence.helpUpdate.ManagerOverride)
	accesstest.RequireContract(t, *fixture.order, []string{"store.get"},
		"store.access", "grants", "decision:exam.manage.override:success", "audit-begin:exam.manage.override", "store.update_help", "effect.updated")
}
