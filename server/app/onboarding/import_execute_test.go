// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package onboarding

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestOnboardingImportRetriesAcademicAdministrationMailOutages(t *testing.T) {
	t.Parallel()
	require.True(t, onboardingImportRetryablePublicCode("mail.unavailable"), "academic administration mail outage was classified as a terminal row failure")
}

func TestOnboardingImportTransientRowCodesRemainRetryable(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"administration.unavailable", "authorization.unavailable", "audit.unavailable", "invitation.mail_unavailable", "invitation.unavailable"} {
		require.True(t, onboardingImportRetryablePublicCode(code))
	}
	require.False(t, onboardingImportRetryablePublicCode("invitation.conflict"), "semantic conflict was made retryable")
}

func TestOnboardingImportTargetReadFailuresRemainRetryable(t *testing.T) {
	t.Parallel()
	dependencyErr := errors.New("database unavailable")
	service := &Service{classes: onboardingImportClassStoreFake{err: dependencyErr}, now: time.Now}
	current := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportStudentClass, ScopeType: model.RoleScopeClass,
		ScopeID: model.NewClassID().String(), ActorUserID: model.NewUserID()}
	_, _, _, err := service.parseImportCSV(context.Background(), invocation.Invocation{}, current, strings.NewReader("email\nstudent@example.edu\n"))
	require.True(t, onboardingImportRetryableError(err), "parse target error")
	row := store.OnboardingImportRow{Operation: string(InvitationBatchStudentClassCreate), ScopeType: model.RoleScopeClass, ScopeID: current.ScopeID}
	err = service.revalidateFrozenTarget(context.Background(), row)
	require.True(t, onboardingImportRetryableError(err), "execution target error")
}

func TestOnboardingImportExecutionJobResumesSafeTerminalCheckpointAcrossWorkers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 20, 9, 0, 0, 0, time.UTC)
	id := model.NewOnboardingImportID()
	record, err := newOnboardingImportJob(model.JobTypeOnboardingImportExecute, id, at)
	require.NoError(t, err)
	record.Checkpoint = json.RawMessage(`{"after_row":41,"processed":37}`)
	service := &Service{imports: onboardingImportPersistenceFake{value: &store.OnboardingImport{ID: id, State: model.OnboardingImportCompleted, ValidRows: 37}}}
	handler := jobs.NewOnboardingImportExecute(onboardingImportJobs{service: service}).Descriptor.Handler
	for worker := 0; worker < 2; worker++ {
		outcome := handler.Run(context.Background(), job.NewExecution(record, &model.JobAttempt{ID: model.NewJobAttemptID()}, func(context.Context, job.CheckpointValue) error {
			require.FailNow(t, "terminal recovery must not write another checkpoint")
			return nil
		}, nil))
		require.Equal(t, job.OutcomeSucceeded, outcome.Kind, "worker %d outcome = %#v", worker, outcome)
		require.Equal(t, `{"after_row":41,"processed":37}`, string(outcome.Result), "worker %d outcome = %#v", worker, outcome)
	}

	record.Checkpoint = json.RawMessage(`{"after_row":-1,"processed":37}`)
	outcome := handler.Run(context.Background(), job.Execution{Job: record, Attempt: &model.JobAttempt{ID: model.NewJobAttemptID(), JobID: record.ID}})
	require.Equal(t, job.OutcomePermanentFailure, outcome.Kind)
	require.Equal(t, "job.checkpoint.invalid", outcome.PublicErrorCode)
}

// executionRowsFake serves one executing import and its rows, and records
// which rows completed, in order.
type executionRowsFake struct {
	store.OnboardingImportStore
	value     *store.OnboardingImport
	rows      []store.OnboardingImportRow
	completed []store.OnboardingImportRowCompletion
	finished  bool
}

func (f *executionRowsFake) GetOnboardingImport(context.Context, model.OnboardingImportID) (*store.OnboardingImport, error) {
	return f.value, nil
}

func (f *executionRowsFake) ListOnboardingImportRows(_ context.Context, _ model.OnboardingImportID, after, limit int) (*store.OnboardingImportPage, error) {
	page := &store.OnboardingImportPage{}
	for _, row := range f.rows {
		if row.RowNumber <= after {
			continue
		}
		if len(page.Rows) == limit {
			page.More = true
			break
		}
		page.Rows = append(page.Rows, row)
	}
	return page, nil
}

func (f *executionRowsFake) CompleteOnboardingImportRow(_ context.Context, completion *store.OnboardingImportRowCompletion) (*store.OnboardingImport, error) {
	f.completed = append(f.completed, *completion)
	return f.value, nil
}

func (f *executionRowsFake) FinishOnboardingImport(context.Context, *store.OnboardingImportFinish) (*store.OnboardingImport, error) {
	f.finished = true
	return f.value, nil
}

// endedSessionAccounts answers that the Session behind a saved principal has
// ended, as it does once its User signs out.
type endedSessionAccounts struct{ AccountOperations }

func (endedSessionAccounts) ValidatePrincipal(context.Context, model.Principal) error {
	return access.InvalidTokenAppError()
}

// TestOnboardingImportExecutionResumesInRowOrderWithoutRepeatingARow resumes
// a run whose checkpoint lags its last finished row, as it does after a crash
// between the two writes: the finished row is not run again, the rest run in
// row order, and with the committing Session ended each of them fails
// without acting.
func TestOnboardingImportExecutionResumesInRowOrderWithoutRepeatingARow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	id := model.NewOnboardingImportID()
	imports := &executionRowsFake{value: &store.OnboardingImport{ID: id, Mode: model.OnboardingImportAcademicAdministration,
		State: model.OnboardingImportExecuting, Principal: sessionPrincipal(model.AuthenticationMultiFactor, now)}}
	for number := 1; number <= store.OnboardingImportPageSize+3; number++ {
		status := model.OnboardingImportRowPending
		if number <= 3 {
			status = model.OnboardingImportRowSucceeded
		}
		imports.rows = append(imports.rows, store.OnboardingImportRow{ImportID: id, RowNumber: number, Status: status})
	}
	service := &Service{imports: imports, identity: endedSessionAccounts{}, now: func() time.Time { return now }}

	checkpoints := []int{}
	err := service.executeImport(context.Background(), id, 2, func(after, _ int) error {
		checkpoints = append(checkpoints, after)
		return nil
	})
	require.NoError(t, err)
	require.True(t, imports.finished)
	require.Len(t, imports.completed, store.OnboardingImportPageSize)
	for index, completion := range imports.completed {
		require.Equal(t, index+4, completion.RowNumber, "rows run once each, in row order, across pages")
		require.Equal(t, model.OnboardingImportRowFailed, completion.Status)
		require.Equal(t, "authentication.token_invalid", completion.PublicCode)
	}
	require.Equal(t, 4, checkpoints[0], "the row finished before the crash is skipped, not checkpointed again")
	require.Equal(t, store.OnboardingImportPageSize+3, checkpoints[len(checkpoints)-1])
}
