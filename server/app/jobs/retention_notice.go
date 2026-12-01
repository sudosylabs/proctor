// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// RetentionNoticeDispatcher sends one pending retention notice.
type RetentionNoticeDispatcher interface {
	DispatchRetentionNotice(context.Context, model.RetentionNotice) error
}
type retentionNoticeHandler struct {
	notices    store.RetentionStore
	dispatcher RetentionNoticeDispatcher
	jobs       store.JobStore
	now        func() time.Time
}

func (h retentionNoticeHandler) Run(ctx context.Context, e job.Execution) job.Outcome {
	var command RetentionCommand
	if h.notices == nil ||
		h.dispatcher == nil ||
		h.jobs == nil ||
		h.now == nil ||
		decodeStrictJobDocument(e.Job.Command, &command) != nil ||
		command.BatchSize < 1 ||
		command.BatchSize > retentionJobMaximumBatch ||
		!command.AfterSubmissionID.IsZero() {
		return job.PermanentFailure("job.command.invalid", errors.New("invalid retention notice command"))
	}

	var cp RetentionCheckpoint
	if len(e.Job.Checkpoint) > 0 && (decodeStrictJobDocument(e.Job.Checkpoint, &cp) != nil) {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("invalid retention notice checkpoint"))
	}

	if cp.Examined < 0 ||
		cp.Examined > e.Job.WorkReserved ||
		e.Job.WorkReserved > command.BatchSize ||
		!cp.AfterSubmissionID.IsZero() ||
		cp.Changed < 0 ||
		cp.Changed > cp.Examined ||
		cp.Failed != cp.Examined-cp.Changed {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("invalid retention notice work"))
	}

	finish := retentionHandler{jobs: h.jobs, now: h.now}
	remaining := command.BatchSize - e.Job.WorkReserved
	if cp.Done || remaining == 0 {
		return finish.finish(ctx, e.Job, command, cp)
	}

	items, err := h.notices.ListPendingNotices(ctx, remaining)
	if err != nil {
		return job.RetryableFailure("retention.unavailable", errors.New("retention maintenance did not complete"))
	}
	if len(items) > remaining {
		return job.PermanentFailure("job.invariant_failed", errors.New("invalid retention notice page"))
	}

	for _, item := range items {
		reserved, reserveErr := e.ReserveWork(ctx, 1, command.BatchSize)
		if reserveErr != nil {
			return job.RetryableFailure("retention.unavailable", errors.New("retention maintenance did not complete"))
		}
		if !reserved {
			return finish.finish(ctx, e.Job, command, cp)
		}
		if dispatchErr := h.dispatcher.DispatchRetentionNotice(ctx, item); dispatchErr != nil {
			if err = recordBatchItemFailure(ctx, &cp.Failed); err != nil {
				return job.RetryableFailure("retention.unavailable", err)
			}
		} else {
			cp.Changed++
		}
		cp.Examined++
		if err = saveRetentionCheckpoint(ctx, e, cp); err != nil {
			return job.RetryableFailure("retention.unavailable", errors.New("retention maintenance did not complete"))
		}
	}

	// A continuation could select failed notices again. Leave them to the
	// next scheduled pass when this page made no progress.
	cp.Done = len(items) < remaining || (cp.Failed > 0 && cp.Changed == 0)
	if err = saveRetentionCheckpoint(ctx, e, cp); err != nil {
		return job.RetryableFailure("retention.unavailable", errors.New("retention maintenance did not complete"))
	}

	return finish.finish(ctx, e.Job, command, cp)
}

// NewRetentionNotice registers the dispatch of pending retention notices
// every ten minutes.
func NewRetentionNotice(
	notices store.RetentionStore,
	dispatcher RetentionNoticeDispatcher,
	jobs store.JobStore,
	now func() time.Time,
) job.Registration {
	handler := retentionNoticeHandler{notices: notices, dispatcher: dispatcher, jobs: jobs, now: now}
	return job.Registration{
		Descriptor: retentionDescriptor(model.JobTypeRetentionNotices, handler),
		Recurrence: &job.Recurrence{
			Name:     "retention-notices",
			Interval: 10 * time.Minute,
			Proposer: retentionProposer{jobs: jobs, now: now, jobType: model.JobTypeRetentionNotices},
		},
	}
}
