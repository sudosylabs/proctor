// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const (
	examSittingSealingPageSize    = 100
	examSittingSealingMaximumWork = 1000
)

// ExamSittingSealingCheckpoint is the resumable checkpoint of the sealing
// job. AfterAttemptID is the position in the current pass over the
// Sitting's unsealed Attempts; Processed and Sealed count across passes.
type ExamSittingSealingCheckpoint struct {
	AfterAttemptID model.ExamAttemptID `json:"after_attempt_id,omitempty"`
	Processed      int64               `json:"processed"`
	Sealed         int64               `json:"sealed"`
}

// ExamSittingSealingResult is the result of the sealing job.
type ExamSittingSealingResult struct {
	Processed int64                  `json:"processed"`
	Sealed    int64                  `json:"sealed"`
	Continued bool                   `json:"continued"`
	State     model.ExamSittingState `json:"state"`
	Revision  int64                  `json:"revision"`
}

type examSittingSealingHandler struct {
	sittings *sitting.Service
	attempts *submission.Service
	jobs     store.JobStore
	now      func() time.Time
	newID    func() model.JobID
}

func (h examSittingSealingHandler) Run(ctx context.Context, execution job.Execution) job.Outcome {
	if h.sittings == nil ||
		h.attempts == nil ||
		execution.Attempt == nil ||
		!execution.Job.ID.IsValid() ||
		!execution.Attempt.ID.IsValid() {
		return job.PermanentFailure("job.command.invalid", errors.New("Exam Sitting sealing execution is incomplete"))
	}

	command, err := model.DecodeExamSittingLifecycleCommand(execution.Job.Command)
	if err != nil {
		return job.PermanentFailure("job.command.invalid", err)
	}

	checkpoint, err := decodeExamSittingSealingCheckpoint(execution.Job.Checkpoint)
	if err != nil {
		return job.PermanentFailure("job.checkpoint.invalid", err)
	}

	if execution.Job.WorkReserved < 0 ||
		execution.Job.WorkReserved > examSittingSealingMaximumWork ||
		checkpoint.Processed > examSittingSealingMaximumWork ||
		execution.Job.WorkReserved < int(checkpoint.Processed) ||
		execution.Job.WorkReserved-int(checkpoint.Processed) > 1 {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("Exam Sitting sealing reservation and checkpoint disagree"))
	}

	// ReserveWork is durable and occurrence-wide, but a process can stop
	// before it records the matching checkpoint. Burn that one uncertain unit
	// first, so the hard work cap holds whether or not the transaction
	// committed; an unsealed attempt just takes a later unit (or a
	// continuation job) when it is seen again.
	if execution.Job.WorkReserved == int(checkpoint.Processed)+1 {
		checkpoint.Processed++
		if checkpointErr := checkpointExamSittingSealing(ctx, execution, checkpoint); checkpointErr != nil {
			return job.RetryableFailure("dependency.unavailable", checkpointErr)
		}
	}

	// An Attempt whose seal fails is passed over, so it cannot hold back the
	// rest of the Sitting; the pass then ends in failure and the retry starts
	// a new pass, where it is listed again.
	var sealFailure error
	remaining := examSittingSealingMaximumWork - execution.Job.WorkReserved
	for remaining > 0 {
		limit := min(remaining, examSittingSealingPageSize)
		page, listErr := h.attempts.ListAutomaticSealTargets(
			ctx,
			invocation.Job(execution.Job.ID, execution.Attempt.ID),
			command.ExamSittingID,
			checkpoint.AfterAttemptID,
			limit,
		)
		if listErr != nil {
			return examSittingSealingFailure(listErr)
		}
		if len(page) > limit {
			return job.PermanentFailure("job.invariant_failed", errors.New("Exam Sitting sealing returned an oversized page"))
		}
		if len(page) == 0 {
			return h.finishPass(ctx, execution, command, checkpoint, false, sealFailure)
		}

		for _, target := range page {
			if target.SittingID != command.ExamSittingID ||
				(!checkpoint.AfterAttemptID.IsZero() &&
					target.AttemptID.String() <= checkpoint.AfterAttemptID.String()) {
				return job.PermanentFailure("job.invariant_failed", errors.New("Exam Sitting sealing page is not strictly ordered"))
			}

			reserved, reserveErr := execution.ReserveWork(ctx, 1, examSittingSealingMaximumWork)
			if reserveErr != nil {
				return job.RetryableFailure("dependency.unavailable", reserveErr)
			}
			if !reserved {
				return h.finishPass(ctx, execution, command, checkpoint, true, sealFailure)
			}

			sealed, sealErr := h.attempts.SealForSittingClose(
				ctx,
				invocation.Job(execution.Job.ID, execution.Attempt.ID),
				target,
			)
			if sealErr != nil && sealFailure == nil {
				sealFailure = sealErr
			}

			checkpoint.AfterAttemptID = target.AttemptID
			checkpoint.Processed++
			if sealErr == nil && !sealed.Replayed {
				checkpoint.Sealed++
			}
			if checkpointErr := checkpointExamSittingSealing(ctx, execution, checkpoint); checkpointErr != nil {
				return job.RetryableFailure("dependency.unavailable", checkpointErr)
			}

			remaining--
			if remaining == 0 {
				break
			}
		}

		if len(page) < limit {
			return h.finishPass(ctx, execution, command, checkpoint, false, sealFailure)
		}
	}

	return h.finishPass(ctx, execution, command, checkpoint, true, sealFailure)
}

// finishPass closes the Sitting when nothing is left to seal. A pass that
// reached the end of the list with the Sitting still closing, because an
// Attempt failed to seal or was not yet sealable, starts over on the retry.
// sealFailure is the first seal that failed in this run.
func (h examSittingSealingHandler) finishPass(
	ctx context.Context,
	execution job.Execution,
	command model.ExamSittingLifecycleCommand,
	checkpoint ExamSittingSealingCheckpoint,
	continueIfClosing bool,
	sealFailure error,
) job.Outcome {
	if sealFailure != nil && continueIfClosing {
		// The continuation is a new Job, which starts a new pass.
		return h.restartPass(ctx, execution, checkpoint, examSittingSealingFailure(sealFailure))
	}
	finished := h.finish(ctx, execution, command.ExamSittingID, checkpoint)
	if finished.Kind != job.OutcomeSucceeded || len(finished.Result) == 0 {
		return finished
	}

	var result ExamSittingSealingResult
	if err := json.Unmarshal(finished.Result, &result); err != nil {
		return job.PermanentFailure("job.invariant_failed", err)
	}
	if result.State == model.ExamSittingClosed {
		return finished
	}
	if result.State != model.ExamSittingClosing {
		return job.PermanentFailure("job.invariant_failed", errors.New("Exam Sitting sealing finished in an invalid state"))
	}

	if !continueIfClosing {
		failure := job.RetryableFailure("dependency.unavailable",
			errors.New("Exam Sitting sealing has unfinished state without a sealable Attempt"))
		if sealFailure != nil {
			failure = examSittingSealingFailure(sealFailure)
		}
		return h.restartPass(ctx, execution, checkpoint, failure)
	}

	return h.continuePass(ctx, execution, command, result)
}

// restartPass checkpoints the start of a new pass and returns failure.
func (h examSittingSealingHandler) restartPass(
	ctx context.Context,
	execution job.Execution,
	checkpoint ExamSittingSealingCheckpoint,
	failure job.Outcome,
) job.Outcome {
	checkpoint.AfterAttemptID = ""
	if err := checkpointExamSittingSealing(ctx, execution, checkpoint); err != nil {
		return job.RetryableFailure("dependency.unavailable", err)
	}
	return failure
}

func decodeExamSittingSealingCheckpoint(document json.RawMessage) (ExamSittingSealingCheckpoint, error) {
	var value ExamSittingSealingCheckpoint
	if len(document) == 0 {
		return value, nil
	}
	if err := model.DecodeStrictJobDocument(document, &value); err != nil {
		return value, err
	}

	if (!value.AfterAttemptID.IsZero() && !value.AfterAttemptID.IsValid()) ||
		value.Processed < 0 ||
		value.Sealed < 0 ||
		value.Sealed > value.Processed ||
		(!value.AfterAttemptID.IsZero() && value.Processed == 0) {
		return value, errors.New("Exam Sitting sealing checkpoint is invalid")
	}

	return value, nil
}

func checkpointExamSittingSealing(
	ctx context.Context,
	execution job.Execution,
	checkpoint ExamSittingSealingCheckpoint,
) error {
	document, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}

	return execution.Checkpoint(
		ctx,
		job.CheckpointValue{Progress: &model.JobProgress{Current: checkpoint.Processed, Total: examSittingSealingMaximumWork, Stage: "sealing"},
			Document: document},
	)
}

func (h examSittingSealingHandler) finish(
	ctx context.Context,
	execution job.Execution,
	sittingID model.ExamSittingID,
	checkpoint ExamSittingSealingCheckpoint,
) job.Outcome {
	finished, err := h.sittings.FinishSealing(ctx, invocation.Job(execution.Job.ID, execution.Attempt.ID), sittingID)
	if err != nil {
		return examSittingSealingFailure(err)
	}

	result := &finished
	if err = validateExamSittingLifecycleJobResult(sittingID, result); err != nil {
		return job.PermanentFailure("job.invariant_failed", err)
	}

	document, err := json.Marshal(ExamSittingSealingResult{
		Processed: checkpoint.Processed,
		Sealed:    checkpoint.Sealed,
		State:     result.Value.Sitting.State,
		Revision:  result.Value.Sitting.Revision,
	})
	if err != nil {
		return job.PermanentFailure("job.invariant_failed", err)
	}

	return job.Outcome{Kind: job.OutcomeSucceeded, Result: document}
}

func (h examSittingSealingHandler) continuePass(
	ctx context.Context,
	execution job.Execution,
	command model.ExamSittingLifecycleCommand,
	result ExamSittingSealingResult,
) job.Outcome {
	if err := h.enqueueContinuation(ctx, command.ExamSittingID, execution.Job.ID); err != nil {
		return examSittingSealingFailure(err)
	}

	result.Continued = true
	resultDocument, err := json.Marshal(result)
	if err != nil {
		return job.PermanentFailure("job.invariant_failed", err)
	}

	return job.Outcome{Kind: job.OutcomeSucceeded, Result: resultDocument}
}

func (h examSittingSealingHandler) enqueueContinuation(
	ctx context.Context,
	sittingID model.ExamSittingID,
	parentJobID model.JobID,
) error {
	if h.jobs == nil || h.now == nil || h.newID == nil || !sittingID.IsValid() || !parentJobID.IsValid() {
		return store.NewErrInvalidInput("exam_sitting_sealing", "continuation", nil)
	}

	document, err := model.EncodeExamSittingLifecycleCommand(model.ExamSittingLifecycleCommand{ExamSittingID: sittingID})
	if err != nil {
		return store.NewErrInvalidInput("exam_sitting_sealing", "continuation", err)
	}

	at := model.TimeUTC(h.now())
	record, err := model.NewJobWithDedupePolicy(
		h.newID(),
		model.JobTypeExamSittingSealing,
		document,
		"exam-sitting-sealing-continuation:"+parentJobID.String(),
		model.JobDedupePermanent,
		at,
		at,
		8,
	)
	if err != nil {
		return store.NewErrInvalidInput("exam_sitting_sealing", "continuation", err)
	}

	_, _, err = h.jobs.Enqueue(ctx, &store.JobEnqueue{Job: record})
	return err
}

// examSittingSealingFailure fails permanently only for input the store
// refused. A database constraint rejection can come from a concurrent
// transition or clock skew, so it stays retryable within the attempt budget.
func examSittingSealingFailure(err error) job.Outcome {
	var invalid *store.ErrInvalidInput
	if (errors.As(err, &invalid) && !store.IsConstraintViolation(err)) || store.IsNotFound(err) {
		return job.PermanentFailure("job.invariant_failed", err)
	}
	return job.RetryableFailure("dependency.unavailable", err)
}

func examSittingSealingDescriptor(handler job.Handler) job.Descriptor {
	descriptor := job.NewDescriptor(model.JobTypeExamSittingSealing, handler)
	descriptor.Checkpoints = true
	descriptor.ProgressStages = []string{"sealing"}
	descriptor.PublicErrorCodes = []string{"dependency.unavailable", "job.checkpoint.invalid", "job.command.invalid", "job.invariant_failed"}
	descriptor.Concurrency = 4
	descriptor.ExplicitRetryStatuses = []model.JobStatus{model.JobStatusFailed}
	return descriptor
}

// NewExamSittingSealing registers the automatic sealing of attempts when a
// sitting closes.
func NewExamSittingSealing(
	sittings *sitting.Service,
	attempts *submission.Service,
	jobs store.JobStore,
	now func() time.Time,
	newID func() model.JobID,
) job.Registration {
	handler := examSittingSealingHandler{sittings: sittings, attempts: attempts, jobs: jobs, now: now, newID: newID}
	return job.Registration{Descriptor: examSittingSealingDescriptor(handler)}
}
