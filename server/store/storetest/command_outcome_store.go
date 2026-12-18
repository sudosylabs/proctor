// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestCommandOutcomeStore(t *testing.T, ss store.Store) {
	t.Run("AuthorityFollowsActionInheritance", func(t *testing.T) { testCommandAuthorityFollowsActionInheritance(t, ss) })
	t.Run("RoleBindingGrantRechecksTheGrantor", func(t *testing.T) { testRoleBindingGrantRechecksTheGrantor(t, ss) })
	t.Run("AuthorityAppliesTokenCeiling", func(t *testing.T) { testCommandAuthorityAppliesTokenCeiling(t, ss) })
	ctx := context.Background()
	institution := saveInstitution(t, ctx, ss)
	user := saveUser(t, ctx, ss)
	period := &model.AcademicPeriod{Owner: model.NewInstitutionAcademicPeriodOwner(institution.ID), Name: "expiring-outcome", DisplayName: "Expiring Outcome", StartsAt: model.TimeFromMillis(10), EndsAt: model.TimeFromMillis(20)}
	period.PrepareCreate(model.NewAcademicPeriodID(), DatabaseNow(t, ss))
	audit := saveAcademicPeriodAuditAttempt(t, ctx, ss, institution.ID.String())
	command := &store.CommandIdempotency{UserID: user.ID, Operation: "academic_period.create", KeyDigest: sha256.Sum256([]byte("expiring")), Fingerprint: sha256.Sum256([]byte("command")), Retention: time.Minute, Wait: time.Second}
	_, err := ss.AcademicPeriod().Create(ctx, &store.AcademicPeriodCreation{Period: period, AuditEventID: audit.ID, AuditAt: DatabaseNow(t, ss)}, command)
	require.NoError(t, err)
	found, err := ss.CommandOutcome().Has(ctx, command)
	require.NoError(t, err, "Has(committed)")
	require.True(t, found, "Has(committed)")
	AdvanceClock(t, ss, command.Retention)
	// Retention only makes the outcome removable. Until the cleanup removes it, a
	// late retry is still the same command and must not run again.
	again := *period
	again.ID = model.NewAcademicPeriodID()
	late, err := ss.AcademicPeriod().Create(ctx, &store.AcademicPeriodCreation{Period: &again, AuditEventID: saveAcademicPeriodAuditAttempt(t, ctx, ss, institution.ID.String()).ID, AuditAt: DatabaseNow(t, ss)}, command)
	require.NoError(t, err)
	require.True(t, late.Replayed)
	require.Equal(t, period.ID, late.Value.ID)
	deleted, err := ss.CommandOutcome().DeleteExpired(ctx, 500)
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted, "expired command outcome was not deleted")
	found, err = ss.CommandOutcome().Has(ctx, command)
	require.NoError(t, err, "Has(expired)")
	require.False(t, found, "Has(expired)")
	_, err = ss.CommandOutcome().DeleteExpired(ctx, 0)
	require.Error(t, err, "DeleteExpired accepted an invalid limit")
}
