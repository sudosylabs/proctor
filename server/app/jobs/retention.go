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
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const retentionJobMaximumBatch = 100

// RetentionContentPurger removes the content of an attempt workspace object
// or a screen clip whose retention has ended.
type RetentionContentPurger interface {
	PurgeRetiredAttemptWorkspaceObject(context.Context, model.AttemptWorkspaceObjectID) error
	PurgeRetiredScreenClip(context.Context, model.ScreenClipID, int) error
}

// RetentionSystemAuditor opens the audit attempt of one submission's
// retention reconciliation and fails it when the reconciliation does not
// commit.
type RetentionSystemAuditor interface {
	BeginRetention(context.Context, model.InstitutionID, model.SubmissionID) (model.AuditEventID, error)
	FailRetention(context.Context, model.AuditEventID) error
}

// RetentionCommand is the immutable command of the retention job.
type RetentionCommand struct {
	BatchSize         int                `json:"batch_size"`
	AfterSubmissionID model.SubmissionID `json:"after_submission_id,omitempty"`
}

// RetentionCheckpoint is the resumable checkpoint of the retention job.
type RetentionCheckpoint struct {
	AfterSubmissionID model.SubmissionID `json:"after_submission_id,omitempty"`
	Examined          int                `json:"examined"`
	Changed           int                `json:"changed"`
	Failed            int                `json:"failed,omitempty"`
	Done              bool               `json:"done"`
}

type retentionHandler struct {
	records store.RetentionStore
	content RetentionContentPurger
	audit   RetentionSystemAuditor
	jobs    store.JobStore
	now     func() time.Time
	purge   bool
}

func (h retentionHandler) Run(ctx context.Context, e job.Execution) job.Outcome {
	if h.records == nil || h.jobs == nil || h.now == nil || (!h.purge && h.audit == nil) || (h.purge && h.content == nil) {
		return job.PermanentFailure("job.command.invalid", errors.New("retention dependencies are unavailable"))
	}

	var command RetentionCommand
	if decodeStrictJobDocument(e.Job.Command, &command) != nil ||
		command.BatchSize < 1 ||
		command.BatchSize > retentionJobMaximumBatch ||
		(!command.AfterSubmissionID.IsZero() && !command.AfterSubmissionID.IsValid()) ||
		(h.purge && !command.AfterSubmissionID.IsZero()) {
		return job.PermanentFailure("job.command.invalid", errors.New("invalid retention command"))
	}

	if h.purge {
		return h.runPurge(ctx, e, command)
	}

	cp := RetentionCheckpoint{AfterSubmissionID: command.AfterSubmissionID}
	if len(e.Job.Checkpoint) > 0 && (decodeStrictJobDocument(e.Job.Checkpoint, &cp) != nil) {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("invalid retention checkpoint"))
	}

	if cp.Examined < 0 ||
		cp.Examined > command.BatchSize ||
		cp.Changed < 0 ||
		cp.Changed > cp.Examined ||
		cp.Failed < 0 ||
		cp.Failed > cp.Examined-cp.Changed ||
		(!cp.AfterSubmissionID.IsZero() && !cp.AfterSubmissionID.IsValid()) ||
		cp.AfterSubmissionID < command.AfterSubmissionID ||
		e.Job.WorkReserved < cp.Examined ||
		e.Job.WorkReserved > command.BatchSize {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("retention work or cursor is invalid"))
	}

	remaining := command.BatchSize - e.Job.WorkReserved
	if cp.Done || remaining == 0 {
		return h.finish(ctx, e.Job, command, cp)
	}

	if err := h.reconcilePage(ctx, e, command, &cp, remaining); err != nil {
		return job.RetryableFailure("retention.unavailable", errors.New("retention maintenance did not complete"))
	}

	return h.finish(ctx, e.Job, command, cp)
}

func (h retentionHandler) reconcilePage(
	ctx context.Context,
	e job.Execution,
	command RetentionCommand,
	cp *RetentionCheckpoint,
	limit int,
) error {
	control, err := h.records.GetControl(ctx)
	if store.IsNotFound(err) {
		cp.Done = true
		return saveRetentionCheckpoint(ctx, e, *cp)
	}

	if err != nil {
		return err
	}
	if control.Validate() != nil {
		return errors.New("invalid retention control")
	}

	if control.State != model.RetentionControlEnabled {
		cp.Done = true
		return saveRetentionCheckpoint(ctx, e, *cp)
	}

	page, err := h.records.ListRecords(ctx, store.RetentionRecordListOptions{AfterSubmissionID: cp.AfterSubmissionID, Limit: limit})
	if err != nil {
		return err
	}
	if page == nil ||
		len(page.Items) > model.RetentionRecordsPerSubmission*limit ||
		len(page.Items)%model.RetentionRecordsPerSubmission != 0 ||
		(page.HasMore && len(page.Items) == 0) {
		return errors.New("invalid retention page")
	}

	for i := 0; i < len(page.Items); i += model.RetentionRecordsPerSubmission {
		work, integrity, browser, security := page.Items[i], page.Items[i+1], page.Items[i+2], page.Items[i+3]
		id := work.Record.Scope.SubmissionID
		if !id.IsValid() ||
			id <= cp.AfterSubmissionID ||
			integrity.Record.Scope != work.Record.Scope ||
			work.Record.Category != model.RetentionCategoryWork ||
			integrity.Record.Category != model.RetentionCategoryIntegrity ||
			browser.Record.Scope != work.Record.Scope ||
			security.Record.Scope != work.Record.Scope ||
			browser.Record.Category != model.RetentionCategoryBrowserActivity ||
			security.Record.Category != model.RetentionCategorySecurityOperational {
			return errors.New("invalid retention category ordering")
		}

		reserved, err := e.ReserveWork(ctx, 1, command.BatchSize)
		if err != nil {
			return err
		}
		if !reserved {
			return nil
		}

		needed := false
		for _, item := range page.Items[i : i+4] {
			needed = needed ||
				item.Eligibility.Blocker == model.RetentionBlockerNone ||
				item.Retirement != nil && item.Retirement.State == model.RetentionRetirementGrace
		}

		if needed {
			changed, reconcileErr := h.reconcileSubmission(ctx, control.InstitutionID, id)
			if reconcileErr != nil {
				if err = recordBatchItemFailure(ctx, &cp.Failed); err != nil {
					return err
				}
			} else if changed {
				cp.Changed++
			}
		}

		cp.Examined++
		cp.AfterSubmissionID = id
		if err = saveRetentionCheckpoint(ctx, e, *cp); err != nil {
			return err
		}
	}

	cp.Done = !page.HasMore
	return saveRetentionCheckpoint(ctx, e, *cp)
}

func (h retentionHandler) reconcileSubmission(ctx context.Context, institution model.InstitutionID, id model.SubmissionID) (bool, error) {
	auditID, err := h.audit.BeginRetention(ctx, institution, id)
	if err != nil {
		return false, err
	}
	result, err := h.records.ReconcileSubmission(ctx, &store.RetentionReconciliation{SubmissionID: id,
		AuditEventID: auditID, AuditAt: h.now()})
	if err != nil {
		return false, errors.Join(err, h.audit.FailRetention(ctx, auditID))
	}
	if result == nil || result.Scheduled < 0 || result.Canceled < 0 || result.Retired < 0 ||
		result.Scheduled > 4 || result.Canceled > 4 || result.Retired > 4 {
		return false, errors.New("invalid retention result")
	}
	return result.Scheduled+result.Canceled+result.Retired > 0, nil
}

func (h retentionHandler) runPurge(ctx context.Context, e job.Execution, command RetentionCommand) job.Outcome {
	unavailable := func() job.Outcome {
		return job.RetryableFailure("retention.unavailable", errors.New("retention purge did not complete"))
	}
	if e.Job.WorkReserved < 0 || e.Job.WorkReserved > command.BatchSize {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("invalid retention purge reservation"))
	}
	var cp store.RetentionPurgeCheckpoint
	if len(e.Job.Checkpoint) != 0 && decodeStrictJobDocument(e.Job.Checkpoint, &cp) != nil {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("invalid retention purge checkpoint"))
	}
	if cp.Pending == nil {
		if e.Job.WorkReserved != 0 {
			// A previous version did not keep the selected identities.
			return h.finish(ctx, e.Job, command, RetentionCheckpoint{Examined: cp.Examined, Changed: cp.Changed, Done: cp.Done})
		}
		if e.Attempt == nil || !e.Attempt.ID.IsValid() || !e.Attempt.ClaimToken.IsValid() {
			return job.PermanentFailure("job.command.invalid", errors.New("retention purge requires a claim"))
		}
		var err error
		cp, err = h.records.BeginJobPurgeBatch(ctx, &store.RetentionPurgeJobBatch{JobID: e.Job.ID,
			AttemptID: e.Attempt.ID, ClaimToken: e.Attempt.ClaimToken, Limit: command.BatchSize})
		if err != nil {
			return unavailable()
		}
	}
	if !cp.Valid(command.BatchSize) {
		return unavailable()
	}
	for i := 0; i < len(cp.Pending); {
		if ctx.Err() != nil {
			return unavailable()
		}
		if err := h.purgeObject(ctx, cp.Pending[i]); err != nil {
			i++
			continue
		}
		cp.Pending = slices.Delete(cp.Pending, i, i+1)
		cp.Changed++
		document, err := json.Marshal(cp)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}
		if err = e.Checkpoint(ctx, job.CheckpointValue{Document: document}); err != nil {
			return unavailable()
		}
	}
	if len(cp.Pending) != 0 {
		return unavailable()
	}
	return h.finish(ctx, e.Job, command, RetentionCheckpoint{Examined: cp.Examined, Changed: cp.Changed, Done: cp.Done})
}

func (h retentionHandler) purgeObject(ctx context.Context, object store.RetentionPurgeObject) error {
	var err error
	if object.ScreenClipID != "" {
		err = h.content.PurgeRetiredScreenClip(ctx, object.ScreenClipID, object.ChunkCount)
	} else {
		err = h.content.PurgeRetiredAttemptWorkspaceObject(ctx, object.ObjectID)
	}
	if err != nil {
		return err
	}
	return h.records.CompletePurge(ctx, &store.RetentionPurgeCompletion{RetirementID: object.RetirementID,
		ObjectID: object.ObjectID, ScreenClipID: object.ScreenClipID})
}

func saveRetentionCheckpoint(ctx context.Context, e job.Execution, cp RetentionCheckpoint) error {
	document, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	return e.Checkpoint(ctx, job.CheckpointValue{Document: document})
}

func (h retentionHandler) finish(ctx context.Context, parent *model.Job, command RetentionCommand, cp RetentionCheckpoint) job.Outcome {
	// A failed or uncheckpointed purge batch must stay visibly failed; its
	// keys are already deferred to hourly work. Only a completed, nonempty
	// batch may create an immediate successor, or repeated failures saving an
	// empty checkpoint could spawn an unbounded chain of jobs with fresh
	// budgets.
	if h.purge && (cp.Changed != cp.Examined || (!cp.Done && cp.Examined != command.BatchSize)) {
		return job.PermanentFailure("retention.unavailable", errors.New("retention purge batch did not complete"))
	}

	if !cp.Done {
		command.AfterSubmissionID = cp.AfterSubmissionID
		document, err := json.Marshal(command)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}

		at := model.TimeUTC(h.now())
		// A short delay avoids a tight retry chain after repeated uncertainty,
		// and each permanent dedupe key has one successor.
		successor, err := model.NewJobWithDedupePolicy(
			model.NewJobID(),
			parent.Type,
			document,
			string(parent.Type)+":after:"+parent.ID.String(),
			model.JobDedupePermanent,
			at,
			at.Add(time.Second),
			5,
		)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}
		if _, _, err = h.jobs.Enqueue(ctx, &store.JobEnqueue{Job: successor}); err != nil {
			return job.RetryableFailure("retention.unavailable", errors.New("retention maintenance did not complete"))
		}
	}

	if cp.Failed > 0 {
		return job.PermanentFailure("retention.unavailable", errors.New("some retention items could not be processed"))
	}
	document, err := json.Marshal(cp)
	return job.Outcome{Kind: job.OutcomeSucceeded, Result: document, Err: err}
}

type retentionProposer struct {
	jobs    store.JobStore
	now     func() time.Time
	jobType model.JobType
}

func (p retentionProposer) Propose(ctx context.Context, occurrence time.Time) error {
	document, err := json.Marshal(RetentionCommand{BatchSize: retentionJobMaximumBatch})
	if err != nil {
		return err
	}

	at := model.TimeUTC(p.now())
	interval := time.Hour
	if p.jobType == model.JobTypeRetentionNotices {
		interval = 10 * time.Minute
	}

	job, err := model.NewJobWithDedupePolicy(
		model.NewJobID(),
		p.jobType,
		document,
		string(p.jobType)+":"+model.TimeUTC(occurrence).Truncate(interval).Format(time.RFC3339),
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

func retentionDescriptor(jobType model.JobType, handler job.Handler) job.Descriptor {
	descriptor := job.NewDescriptor(jobType, handler)
	descriptor.Checkpoints = true
	descriptor.PublicErrorCodes = []string{"retention.unavailable", "job.command.invalid", "job.checkpoint.invalid", "job.invariant_failed"}
	return descriptor
}

// NewRetentionReconcile registers the hourly reconciliation of retention
// state against current policy.
func NewRetentionReconcile(
	records store.RetentionStore,
	audit RetentionSystemAuditor,
	jobs store.JobStore,
	now func() time.Time,
) job.Registration {
	handler := retentionHandler{records: records, audit: audit, jobs: jobs, now: now}
	return job.Registration{
		Descriptor: retentionDescriptor(model.JobTypeRetentionReconcile, handler),
		Recurrence: &job.Recurrence{
			Name:     "retention-reconcile",
			Interval: time.Hour,
			Proposer: retentionProposer{jobs: jobs, now: now, jobType: model.JobTypeRetentionReconcile},
		},
	}
}

// NewRetentionPurge registers the hourly purge of content whose retention has
// ended.
func NewRetentionPurge(
	records store.RetentionStore,
	content RetentionContentPurger,
	jobs store.JobStore,
	now func() time.Time,
) job.Registration {
	handler := retentionHandler{records: records, content: content, jobs: jobs, now: now, purge: true}
	return job.Registration{
		Descriptor: retentionDescriptor(model.JobTypeRetentionPurge, handler),
		Recurrence: &job.Recurrence{
			Name:     "retention-purge",
			Interval: time.Hour,
			Proposer: retentionProposer{jobs: jobs, now: now, jobType: model.JobTypeRetentionPurge},
		},
	}
}
