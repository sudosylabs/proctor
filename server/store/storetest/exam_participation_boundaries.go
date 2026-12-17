// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func newTestRenewal(t *testing.T, ctx context.Context, ss store.Store,
	editor store.ExamAttemptWorkspaceEditorAccess,
) *store.ExamAttemptParticipationRenewal {
	t.Helper()
	input := &store.ExamAttemptParticipationRenewal{
		CandidateAttemptProof:              store.CandidateAttemptProof(editor),
		DesktopCompatibilityPolicyRevision: 1,
		Sequence:                           1,
	}
	prepareParticipationSecurityControl(t, ctx, ss, input)
	return input
}

func testSittingExtensionLeases(t *testing.T, ctx context.Context, ss store.Store, probe ExamSubmissionSQLProbe) {
	t.Helper()
	for _, test := range []struct {
		name      string
		remaining time.Duration
		lapsed    bool
	}{
		{name: "extension restores only the clipped portion of a renewal", remaining: 10 * time.Second},
		{name: "extension does not revive a lapsed renewal", remaining: time.Minute, lapsed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newExamAttemptFixture(t, ctx, ss)
			sitting := fixture.sitting
			oldEnd := DatabaseNow(t, ss).Add(test.remaining)
			require.NoError(t, probe.SetSittingDeadline(ctx, sitting.ID, oldEnd))
			_, editor := connectEnvironmentFixture(t, ctx, ss, fixture, "extension-connect")
			input := newTestRenewal(t, ctx, ss, editor)
			attempts := ss.ExamAttemptParticipation()
			renewed, err := attempts.RenewParticipation(ctx, input)
			require.NoError(t, err)
			if test.lapsed {
				require.True(t, renewed.LeaseExpiresAt.Before(oldEnd))
				AdvanceClockPast(t, ss, renewed.LeaseExpiresAt)
			} else {
				require.True(t, renewed.LeaseExpiresAt.Equal(oldEnd))
				AdvanceClock(t, ss, 2*time.Second)
			}

			revision := sitting.Revision
			extend := func(end time.Time, key string, fail bool, start chan struct{}) {
				t.Helper()
				_, job := newExamSittingLifecycleJobs(t, sitting.ID, revision+1, sitting.ScheduledStartAt, end)
				audit := saveExamSittingAudit(t, ctx, ss, fixture.manager.ID, fixture.examID, fixture.unitID)
				if fail {
					audit.ID = model.NewAuditEventID()
				}
				extension := &store.ExamSittingExtension{
					ExamID: fixture.examID, SittingID: sitting.ID, Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage),
					ExpectedRevision: revision, ScheduledEndAt: end, DeadlineJob: job,
					PrivateReason: "added time", ChangedAt: DatabaseNow(t, ss), AuditEventID: audit.ID, AuditAt: audit.CreatedAt,
				}
				if start != nil {
					close(start)
				}
				_, extendErr := ss.ExamSitting().Extend(ctx, extension, examCommand(fixture.manager.ID, "exam.sitting.extend", key, key))
				if fail {
					require.Error(t, extendErr)
					return
				}
				require.NoError(t, extendErr)
				requireSuccessfulAudit(t, ctx, ss, audit.ID)
				revision++
			}
			if !test.lapsed {
				intermediate := oldEnd.Add(3 * time.Second)
				extend(intermediate, "failed-extension", true, nil)
				before, renewErr := attempts.RenewParticipation(ctx, input)
				require.NoError(t, renewErr)
				require.True(t, before.LeaseExpiresAt.Equal(oldEnd))
				extend(intermediate, "short-extension", false, nil)
				after, renewErr := attempts.RenewParticipation(ctx, input)
				require.NoError(t, renewErr)
				require.True(t, after.LeaseExpiresAt.Equal(intermediate))
				input.Sequence++
				start := make(chan struct{})
				racing := make(chan error, 1)
				go func() {
					<-start
					var raceErr error
					renewed, raceErr = attempts.RenewParticipation(ctx, input)
					racing <- raceErr
				}()
				extend(sitting.ScheduledEndAt, "full-extension", false, start)
				require.NoError(t, <-racing)
				require.False(t, renewed.Duplicate)
				require.Equal(t, input.Sequence, renewed.AcceptedSequence)
				require.True(t, renewed.DatabaseTime.After(after.DatabaseTime))
			} else {
				extend(sitting.ScheduledEndAt, "full-extension", false, nil)
			}
			duplicate, err := attempts.RenewParticipation(ctx, input)
			if test.lapsed {
				requireConflictConstraint(t, err, "attempt_participation_expired")
				return
			}
			require.NoError(t, err)
			require.True(t, duplicate.Duplicate)
			require.True(t, duplicate.DatabaseTime.Equal(renewed.DatabaseTime))
			require.True(t, duplicate.LeaseExpiresAt.Equal(renewed.DatabaseTime.Add(model.AttemptParticipationInitialLease)))
			AdvanceClockPast(t, ss, oldEnd)
			input.Sequence++
			_, err = attempts.RenewParticipation(ctx, input)
			require.NoError(t, err)
		})
	}
}
