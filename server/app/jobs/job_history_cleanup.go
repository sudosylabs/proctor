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

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const maximumJobHistoryCleanupBatch = 200

// JobHistoryCleanupCommand is the immutable command of the history cleanup
// job.
type JobHistoryCleanupCommand struct {
	BatchSize int `json:"batch_size"`
}

// JobHistoryCleanupResult is the result of the history cleanup job.
type JobHistoryCleanupResult struct {
	Deleted int64 `json:"deleted"`
}

// EncodeJobHistoryCleanupCommand validates and encodes a command.
func EncodeJobHistoryCleanupCommand(value JobHistoryCleanupCommand) (json.RawMessage, error) {
	if value.BatchSize < 1 || value.BatchSize > maximumJobHistoryCleanupBatch {
		return nil, errors.New("job history cleanup batch size is invalid")
	}
	return json.Marshal(value)
}

// DecodeJobHistoryCleanupCommand decodes and validates a command strictly.
func DecodeJobHistoryCleanupCommand(document json.RawMessage) (JobHistoryCleanupCommand, error) {
	var value JobHistoryCleanupCommand
	if err := decodeStrictJobDocument(document, &value); err != nil {
		return value, err
	}
	if value.BatchSize < 1 || value.BatchSize > maximumJobHistoryCleanupBatch {
		return value, errors.New("job history cleanup batch size is invalid")
	}
	return value, nil
}

func decodeJobHistoryCleanupCheckpoint(document json.RawMessage) (model.JobHistoryCleanupCheckpoint, error) {
	var value model.JobHistoryCleanupCheckpoint
	if err := decodeStrictJobDocument(document, &value); err != nil {
		return value, err
	}
	if !value.Valid() {
		return value, errors.New("job history cleanup checkpoint is invalid")
	}
	return value, nil
}

type jobHistoryCleanupHandler struct {
	jobs          store.JobStore
	continuations store.JobStore
	policies      []store.JobRetentionPolicy
	now           func() time.Time
}

func (h jobHistoryCleanupHandler) Run(ctx context.Context, execution job.Execution) job.Outcome {
	if !execution.Job.ID.IsValid() || h.jobs == nil || h.continuations == nil || h.now == nil {
		return job.PermanentFailure("job.command.invalid", errors.New("job history cleanup dependencies or execution are missing"))
	}

	command, err := DecodeJobHistoryCleanupCommand(execution.Job.Command)
	if err != nil {
		return job.PermanentFailure("job.command.invalid", err)
	}
	if execution.Job.WorkReserved < 0 || execution.Job.WorkReserved > command.BatchSize {
		return job.PermanentFailure("job.invariant_failed", errors.New("job history cleanup reservation exceeds its work bound"))
	}

	checkpoint := model.JobHistoryCleanupCheckpoint{}
	if len(execution.Job.Checkpoint) != 0 {
		checkpoint, err = decodeJobHistoryCleanupCheckpoint(execution.Job.Checkpoint)
		if err != nil {
			return job.PermanentFailure("job.checkpoint.invalid", err)
		}

		return h.finish(ctx, execution.Job, command, checkpoint)
	}

	if execution.Job.WorkReserved != 0 {
		// An older attempt could have committed a deletion without its
		// checkpoint. That unknown batch still counts toward its limit.
		return job.PermanentFailure("dependency.unavailable", errors.New("job history cleanup batch did not complete"))
	}
	if execution.Attempt == nil || !execution.Attempt.ID.IsValid() || !execution.Attempt.ClaimToken.IsValid() {
		return job.PermanentFailure("job.command.invalid", errors.New("job history cleanup requires a claim"))
	}
	page, err := h.jobs.DeleteTerminalHistory(ctx, &store.JobHistoryCleanup{
		AttemptID: execution.Attempt.ID, ClaimToken: execution.Attempt.ClaimToken,
		ExcludeJobID: execution.Job.ID, Policies: h.policies, Limit: command.BatchSize,
	})
	if err != nil {
		return job.RetryableFailure("dependency.unavailable", err)
	}
	if page == nil || page.Deleted > int64(command.BatchSize) {
		return job.PermanentFailure("job.invariant_failed", errors.New("job history cleanup returned an invalid page"))
	}
	checkpoint = model.JobHistoryCleanupCheckpoint{Deleted: page.Deleted, AfterCompletedAt: page.LastCompletedAt,
		AfterJobID: page.LastJobID, Done: page.Done}
	if !checkpoint.Valid() {
		return job.PermanentFailure("job.invariant_failed", errors.New("job history cleanup returned an invalid page"))
	}
	return h.finish(ctx, execution.Job, command, checkpoint)
}

func (h jobHistoryCleanupHandler) finish(
	ctx context.Context,
	parent *model.Job,
	command JobHistoryCleanupCommand,
	checkpoint model.JobHistoryCleanupCheckpoint,
) job.Outcome {
	// Only a completed, nonempty batch creates an immediate successor.
	if !checkpoint.Done && checkpoint.Deleted > 0 {
		document, err := EncodeJobHistoryCleanupCommand(command)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}

		at := model.TimeUTC(h.now())
		successor, err := model.NewJobWithDedupePolicy(
			model.NewJobID(),
			model.JobTypeCleanup,
			document,
			"job-history-cleanup:after:"+parent.ID.String(),
			model.JobDedupePermanent,
			at,
			at,
			5,
		)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}
		if _, _, err = h.continuations.Enqueue(ctx, &store.JobEnqueue{Job: successor}); err != nil {
			return job.RetryableFailure("dependency.unavailable", err)
		}
	}

	document, marshalErr := json.Marshal(JobHistoryCleanupResult{Deleted: checkpoint.Deleted})
	return job.Outcome{Kind: job.OutcomeSucceeded, Result: document, Err: marshalErr}
}

type jobHistoryCleanupProposer struct {
	jobs store.JobStore
	now  func() time.Time
}

func (p jobHistoryCleanupProposer) Propose(ctx context.Context, occurrence time.Time) error {
	at := model.TimeUTC(p.now())
	command, err := EncodeJobHistoryCleanupCommand(JobHistoryCleanupCommand{BatchSize: 100})
	if err != nil {
		return err
	}
	key := "job-history-cleanup:" + model.TimeUTC(occurrence).Format("2006-01-02")
	job, err := model.NewJobWithDedupePolicy(model.NewJobID(), model.JobTypeCleanup, command, key, model.JobDedupePermanent, at, at, 5)
	if err != nil {
		return err
	}
	_, _, err = p.jobs.Enqueue(ctx, &store.JobEnqueue{Job: job})
	return err
}

func jobHistoryCleanupDescriptor(handler job.Handler) job.Descriptor {
	descriptor := job.NewDescriptor(model.JobTypeCleanup, handler)
	descriptor.Checkpoints = true
	descriptor.ProgressStages = []string{"completed"}
	descriptor.PublicErrorCodes = []string{"dependency.unavailable", "job.checkpoint.invalid", "job.command.invalid", "job.invariant_failed"}
	return descriptor
}

// NewJobHistoryCleanup registers the daily deletion of terminal job history.
// Each type is kept for the retention its descriptor in registered declares,
// so this job must be built after all the others.
func NewJobHistoryCleanup(
	jobs store.JobStore,
	continuations store.JobStore,
	now func() time.Time,
	registered []job.Descriptor,
) job.Registration {
	handler := jobHistoryCleanupHandler{
		jobs:          jobs,
		continuations: continuations,
		now:           now,
		policies: append(retentionPolicies(registered), store.JobRetentionPolicy{
			Type:                 model.JobTypeCleanup,
			SucceededCanceledAge: 30 * 24 * time.Hour,
			FailedAge:            90 * 24 * time.Hour,
		}),
	}
	return job.Registration{
		Descriptor: jobHistoryCleanupDescriptor(handler),
		Recurrence: &job.Recurrence{Name: "job-history-cleanup", Proposer: jobHistoryCleanupProposer{jobs: jobs, now: now}},
	}
}

func retentionPolicies(descriptors []job.Descriptor) []store.JobRetentionPolicy {
	policies := make([]store.JobRetentionPolicy, 0, len(descriptors))
	for _, descriptor := range descriptors {
		policies = append(policies, store.JobRetentionPolicy{
			Type:                 descriptor.Type,
			SucceededCanceledAge: descriptor.SuccessRetention,
			FailedAge:            descriptor.FailureRetention,
		})
	}

	return policies
}
