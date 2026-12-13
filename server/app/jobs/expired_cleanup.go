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

const maximumExpiredCleanupBatch = 500

// ExpiredCleanupCommand is the immutable command of a cleanup job.
type ExpiredCleanupCommand struct {
	BatchSize int `json:"batch_size"`
}

// ExpiredCleanupResult is the result of a cleanup job.
type ExpiredCleanupResult struct {
	Deleted int64 `json:"deleted"`
}

// expiredCleanup deletes rows past their lifetime in batches. name keys the
// daily recurrence and each job's deduplication.
type expiredCleanup struct {
	jobType       model.JobType
	name          string
	deleteExpired func(ctx context.Context, limit int) (int64, error)
}

type expiredCleanupHandler struct {
	cleanup       expiredCleanup
	continuations store.JobStore
	now           func() time.Time
}

// expiredCleanupContinuationDelay spaces successors so a backlog drains
// steadily without a tight chain of jobs.
const expiredCleanupContinuationDelay = time.Second

func (h expiredCleanupHandler) Run(ctx context.Context, execution job.Execution) job.Outcome {
	var command ExpiredCleanupCommand
	if err := decodeStrictJobDocument(
		execution.Job.Command,
		&command,
	); err != nil || command.BatchSize < 1 || command.BatchSize > maximumExpiredCleanupBatch {
		return job.PermanentFailure("job.command.invalid", errors.New(h.cleanup.name+" command is invalid"))
	}

	deleted, err := h.cleanup.deleteExpired(ctx, command.BatchSize)
	if err != nil {
		return job.RetryableFailure("dependency.unavailable", err)
	}

	// A full batch may leave more behind. One successor, permanently
	// deduplicated on this job, keeps draining; a retry or an unknown enqueue
	// outcome cannot fork the chain, and it ends at the first short batch.
	if deleted >= int64(command.BatchSize) {
		if err = h.enqueueContinuation(ctx, execution.Job, command); err != nil {
			return job.RetryableFailure("dependency.unavailable", err)
		}
	}

	document, err := json.Marshal(ExpiredCleanupResult{Deleted: deleted})
	return job.Outcome{Kind: job.OutcomeSucceeded, Result: document, Err: err}
}

func (h expiredCleanupHandler) enqueueContinuation(ctx context.Context, parent *model.Job, command ExpiredCleanupCommand) error {
	document, err := json.Marshal(command)
	if err != nil {
		return err
	}

	at := model.TimeUTC(h.now())
	successor, err := model.NewJobWithDedupePolicy(
		model.NewJobID(),
		h.cleanup.jobType,
		document,
		h.cleanup.name+":after:"+parent.ID.String(),
		model.JobDedupePermanent,
		at,
		at.Add(expiredCleanupContinuationDelay),
		5,
	)
	if err != nil {
		return err
	}

	_, _, err = h.continuations.Enqueue(ctx, &store.JobEnqueue{Job: successor})
	return err
}

type expiredCleanupProposer struct {
	cleanup expiredCleanup
	jobs    store.JobStore
	now     func() time.Time
}

func (p expiredCleanupProposer) Propose(ctx context.Context, occurrence time.Time) error {
	command, err := json.Marshal(ExpiredCleanupCommand{BatchSize: maximumExpiredCleanupBatch})
	if err != nil {
		return err
	}

	at := model.TimeUTC(p.now())
	key := p.cleanup.name + ":" + model.TimeUTC(occurrence).Format("2006-01-02")
	job, err := model.NewJobWithDedupePolicy(
		model.NewJobID(),
		p.cleanup.jobType,
		command,
		key,
		model.JobDedupePermanent,
		at,
		at,
		5,
	)
	if err != nil {
		return err
	}

	_, _, err = p.jobs.Enqueue(ctx, &store.JobEnqueue{Job: job})
	return err
}

func newExpiredCleanup(cleanup expiredCleanup, jobs store.JobStore, now func() time.Time) job.Registration {
	descriptor := job.NewDescriptor(cleanup.jobType, expiredCleanupHandler{cleanup: cleanup, continuations: jobs, now: now})
	descriptor.PublicErrorCodes = []string{"dependency.unavailable", "job.command.invalid"}
	descriptor.Timeout = 5 * time.Minute
	return job.Registration{
		Descriptor: descriptor,
		Recurrence: &job.Recurrence{Name: cleanup.name, Proposer: expiredCleanupProposer{cleanup: cleanup, jobs: jobs, now: now}},
	}
}

// NewCommandOutcomeCleanup registers the deletion of expired command
// outcomes, proposed daily and continued while full batches remain.
func NewCommandOutcomeCleanup(outcomes store.CommandOutcomeStore, jobs store.JobStore, now func() time.Time) job.Registration {
	deleteExpired := func(ctx context.Context, limit int) (int64, error) { return outcomes.DeleteExpired(ctx, limit) }
	return newExpiredCleanup(expiredCleanup{jobType: model.JobTypeCommandOutcomeCleanup, name: "command-outcome-cleanup", deleteExpired: deleteExpired}, jobs, now)
}

// NewRecentItemCleanup registers the deletion of recent items not opened
// for 90 days, proposed daily and continued while full batches remain.
func NewRecentItemCleanup(items store.RecentItemStore, jobs store.JobStore, now func() time.Time) job.Registration {
	deleteExpired := func(ctx context.Context, limit int) (int64, error) { return items.DeleteExpired(ctx, limit) }
	return newExpiredCleanup(expiredCleanup{jobType: model.JobTypeRecentItemCleanup, name: "recent-item-cleanup", deleteExpired: deleteExpired}, jobs, now)
}
