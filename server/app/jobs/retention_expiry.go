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

// RetentionExpirySystemAuditor opens and fails the durable audit attempts of
// retention expiry and prepares the audit event of a retention cleanup.
type RetentionExpirySystemAuditor interface {
	BeginRetentionExpiry(context.Context, model.InstitutionID, model.RetentionExpiryKind, string) (model.AuditEventID, error)
	FailRetention(context.Context, model.AuditEventID) error
	PrepareRetentionCleanupAudit(context.Context, model.InstitutionID) (*model.AuditEvent, error)
}

// RetentionExpiryCommand is the immutable command of the retention expiry
// job.
type RetentionExpiryCommand struct {
	CleanupAudit bool                      `json:"cleanup_audit,omitempty"`
	Kind         model.RetentionExpiryKind `json:"kind"`
	BatchSize    int                       `json:"batch_size"`
	AfterID      string                    `json:"after_id,omitempty"`
	Before       time.Time                 `json:"before,omitempty"`
}

// RetentionExpiryCheckpoint is the resumable checkpoint of the retention
// expiry job.
type RetentionExpiryCheckpoint struct {
	AfterID  string    `json:"after_id,omitempty"`
	Before   time.Time `json:"before,omitempty"`
	Examined int       `json:"examined"`
	Changed  int       `json:"changed"`
	Failed   int       `json:"failed,omitempty"`
	Done     bool      `json:"done"`
}

type retentionExpiryHandler struct {
	records store.RetentionStore
	audit   RetentionExpirySystemAuditor
	jobs    store.JobStore
	now     func() time.Time
}

func (h retentionExpiryHandler) Run(ctx context.Context, e job.Execution) job.Outcome {
	if h.records == nil || h.audit == nil || h.jobs == nil || h.now == nil {
		return job.PermanentFailure("job.command.invalid", errors.New("retention expiry dependencies unavailable"))
	}

	var command RetentionExpiryCommand
	if decodeStrictJobDocument(e.Job.Command, &command) != nil ||
		!command.Kind.IsValid() ||
		(command.CleanupAudit && command.Kind != model.RetentionExpiryAudit) ||
		command.BatchSize < 1 ||
		command.BatchSize > retentionJobMaximumBatch ||
		(command.AfterID != "" && !model.AuditEventID(command.AfterID).IsValid()) ||
		(command.AfterID != "" && command.Before.IsZero()) {
		return job.PermanentFailure("job.command.invalid", errors.New("invalid retention expiry command"))
	}

	cp := RetentionExpiryCheckpoint{AfterID: command.AfterID, Before: command.Before}
	if len(e.Job.Checkpoint) > 0 && (decodeStrictJobDocument(e.Job.Checkpoint, &cp) != nil) {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("invalid retention expiry checkpoint"))
	}

	if cp.Examined < 0 ||
		cp.Changed < 0 ||
		cp.Changed > cp.Examined ||
		cp.Failed < 0 ||
		cp.Failed > cp.Examined-cp.Changed ||
		cp.Examined > command.BatchSize ||
		e.Job.WorkReserved < cp.Examined ||
		e.Job.WorkReserved > command.BatchSize ||
		cp.AfterID < command.AfterID ||
		(e.Job.WorkReserved > 0 && cp.Before.IsZero()) ||
		(cp.AfterID != "" && (!model.AuditEventID(cp.AfterID).IsValid() || cp.Before.IsZero())) ||
		(!command.Before.IsZero() && !cp.Before.Equal(command.Before)) {
		return job.PermanentFailure("job.checkpoint.invalid", errors.New("invalid retention expiry work budget or cursor"))
	}

	remaining := command.BatchSize - e.Job.WorkReserved
	if cp.Done || remaining == 0 {
		return h.finish(ctx, e.Job, command, cp)
	}

	control, err := h.records.GetControl(ctx)
	if store.IsNotFound(err) {
		cp.Done = true
		return h.finish(ctx, e.Job, command, cp)
	}

	if err != nil {
		return job.RetryableFailure("retention.unavailable", err)
	}
	if control.Validate() != nil {
		return job.PermanentFailure("job.invariant_failed", errors.New("invalid retention expiry control"))
	}

	if control.State != model.RetentionControlEnabled {
		cp.Done = true
		return h.finish(ctx, e.Job, command, cp)
	}

	page, err := h.records.ListExpiryRecords(ctx, store.RetentionExpiryListOptions{
		Kind:         command.Kind,
		CleanupAudit: command.CleanupAudit,
		AfterID:      cp.AfterID,
		Before:       cp.Before,
		Limit:        remaining,
	})
	if err != nil {
		return job.RetryableFailure("retention.unavailable", err)
	}

	if page == nil ||
		page.InstitutionID != control.InstitutionID ||
		page.Before.IsZero() ||
		(!cp.Before.IsZero() && !page.Before.Equal(cp.Before)) ||
		len(page.Items) > remaining ||
		(page.HasMore && len(page.Items) == 0) {
		return job.PermanentFailure("job.invariant_failed", errors.New("invalid retention expiry page"))
	}

	// Persist the finite scan boundary before reserving or mutating a record.
	// If this checkpoint is uncertain, a retry may set a new boundary only
	// while no work was spent; an exhausted parent cannot silently widen it.
	if cp.Before.IsZero() {
		cp.Before = page.Before
		document, err := json.Marshal(cp)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}
		if err = e.Checkpoint(ctx, job.CheckpointValue{Document: document}); err != nil {
			return job.RetryableFailure("retention.unavailable", err)
		}
	}

	if command.CleanupAudit {
		return h.cleanupAuditBatch(ctx, e, command, cp, control.InstitutionID, remaining)
	}

	return h.expiryRecordBatch(ctx, e, command, cp, control.InstitutionID, page)
}

func (h retentionExpiryHandler) expiryRecordBatch(
	ctx context.Context,
	e job.Execution,
	command RetentionExpiryCommand,
	cp RetentionExpiryCheckpoint,
	institution model.InstitutionID,
	page *store.RetentionExpiryPage,
) job.Outcome {
	for _, record := range page.Items {
		if record.Validate() != nil || record.Kind != command.Kind || record.ID <= cp.AfterID {
			return job.PermanentFailure("job.invariant_failed", errors.New("invalid retention expiry record"))
		}

		reserved, err := e.ReserveWork(ctx, 1, command.BatchSize)
		if err != nil {
			return job.RetryableFailure("retention.unavailable", err)
		}
		if !reserved {
			return h.finish(ctx, e.Job, command, cp)
		}

		needsChange := !record.ScheduledAt.Valid && record.Blocker == model.RetentionExpiryEligible ||
			record.ScheduledAt.Valid && (record.Blocker != model.RetentionExpiryEligible || !record.ExpiresAfter.Time.After(model.TimeUTC(h.now())))
		if needsChange {
			changed, reconcileErr := h.reconcileExpiry(ctx, institution, record)
			if reconcileErr != nil {
				if err = recordBatchItemFailure(ctx, &cp.Failed); err != nil {
					return job.RetryableFailure("retention.unavailable", err)
				}
			} else if changed {
				cp.Changed++
			}
		}

		cp.AfterID = record.ID
		cp.Examined++
		document, err := json.Marshal(cp)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}
		if err = e.Checkpoint(ctx, job.CheckpointValue{Document: document}); err != nil {
			return job.RetryableFailure("retention.unavailable", err)
		}
	}

	cp.Done = !page.HasMore
	return h.finish(ctx, e.Job, command, cp)
}

func (h retentionExpiryHandler) reconcileExpiry(ctx context.Context, institution model.InstitutionID, record model.RetentionExpiryRecord) (bool, error) {
	auditID, err := h.audit.BeginRetentionExpiry(ctx, institution, record.Kind, record.ID)
	if err != nil {
		return false, err
	}
	result, err := h.records.ReconcileExpiry(ctx, &store.RetentionExpiryReconciliation{Kind: record.Kind,
		RecordID: record.ID, AuditEventID: auditID, AuditAt: h.now()})
	if err != nil {
		return false, errors.Join(err, h.audit.FailRetention(ctx, auditID))
	}
	if result == nil || (result.Scheduled && result.Expired) {
		return false, errors.New("invalid retention expiry outcome")
	}
	return result.Scheduled || result.Canceled || result.Expired, nil
}

func (h retentionExpiryHandler) finish(
	ctx context.Context,
	parent *model.Job,
	command RetentionExpiryCommand,
	cp RetentionExpiryCheckpoint,
) job.Outcome {
	if !cp.Done {
		command.AfterID = cp.AfterID
		command.Before = cp.Before
		document, err := json.Marshal(command)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}

		at := model.TimeUTC(h.now())
		successor, err := model.NewJobWithDedupePolicy(
			model.NewJobID(),
			model.JobTypeRetentionExpire,
			document,
			"retention.expire:after:"+parent.ID.String(),
			model.JobDedupePermanent,
			at,
			at.Add(time.Second),
			5,
		)
		if err != nil {
			return job.PermanentFailure("job.invariant_failed", err)
		}
		if _, _, err = h.jobs.Enqueue(ctx, &store.JobEnqueue{Job: successor}); err != nil {
			return job.RetryableFailure("retention.unavailable", err)
		}
	}

	if cp.Failed > 0 {
		return job.PermanentFailure("retention.unavailable", errors.New("some retention expiry records could not be reconciled"))
	}
	document, err := json.Marshal(cp)
	return job.Outcome{Kind: job.OutcomeSucceeded, Result: document, Err: err}
}

type retentionExpiryProposer struct {
	jobs store.JobStore
	now  func() time.Time
}

func (p retentionExpiryProposer) Propose(ctx context.Context, occurrence time.Time) error {
	at := model.TimeUTC(p.now())
	for _, kind := range []struct {
		value   model.RetentionExpiryKind
		cleanup bool
		suffix  string
	}{
		{model.RetentionExpiryAudit, false, "audit"},
		{model.RetentionExpiryReceipt, false, "receipt"},
		{model.RetentionExpiryAudit, true, "cleanup_audit"},
	} {
		document, err := json.Marshal(RetentionExpiryCommand{Kind: kind.value, CleanupAudit: kind.cleanup, BatchSize: retentionJobMaximumBatch})
		if err != nil {
			return err
		}

		job, err := model.NewJobWithDedupePolicy(
			model.NewJobID(),
			model.JobTypeRetentionExpire,
			document,
			"retention.expire:"+kind.suffix+":"+model.TimeUTC(occurrence).Format("2006-01-02T15"),
			model.JobDedupePermanent,
			at,
			at,
			5,
		)
		if err != nil {
			return err
		}
		if _, _, err = p.jobs.Enqueue(ctx, &store.JobEnqueue{Job: job}); err != nil {
			return err
		}
	}

	return nil
}

func (h retentionExpiryHandler) cleanupAuditBatch(
	ctx context.Context,
	e job.Execution,
	command RetentionExpiryCommand,
	cp RetentionExpiryCheckpoint,
	institution model.InstitutionID,
	limit int,
) job.Outcome {
	reserved, err := e.ReserveWork(ctx, limit, command.BatchSize)
	if err != nil {
		return job.RetryableFailure("retention.unavailable", err)
	}
	if !reserved {
		return h.finish(ctx, e.Job, command, cp)
	}

	prepared, err := h.audit.PrepareRetentionCleanupAudit(ctx, institution)
	if err != nil {
		return job.RetryableFailure("retention.unavailable", err)
	}

	result, err := h.records.ReconcileCleanupAuditExpiry(ctx, &store.RetentionCleanupAuditReconciliation{
		AfterID:    model.AuditEventID(cp.AfterID),
		Before:     cp.Before,
		Limit:      limit,
		AuditEvent: prepared,
	})
	if err != nil {
		return job.RetryableFailure("retention.unavailable", err)
	}

	if result == nil ||
		result.Examined < 0 ||
		result.Examined > limit ||
		result.Changed < 0 ||
		result.Changed > result.Examined ||
		result.Scheduled < 0 ||
		result.Scheduled > result.Changed ||
		result.Canceled < 0 ||
		result.Canceled > result.Changed ||
		result.Expired < 0 ||
		result.Expired > result.Changed ||
		!result.Before.Equal(cp.Before) ||
		result.AfterID.String() < cp.AfterID ||
		(result.AfterID != "" && !result.AfterID.IsValid()) ||
		(result.HasMore && result.Examined == 0) {
		return job.PermanentFailure("job.invariant_failed", errors.New("invalid cleanup audit batch result"))
	}

	cp.Examined += result.Examined
	cp.Changed += result.Changed
	cp.AfterID = result.AfterID.String()
	cp.Done = !result.HasMore
	document, err := json.Marshal(cp)
	if err != nil {
		return job.PermanentFailure("job.invariant_failed", err)
	}
	if err = e.Checkpoint(ctx, job.CheckpointValue{Document: document}); err != nil {
		return job.RetryableFailure("retention.unavailable", err)
	}

	return h.finish(ctx, e.Job, command, cp)
}

// NewRetentionExpiry registers the hourly expiry of retention records.
func NewRetentionExpiry(
	records store.RetentionStore,
	audit RetentionExpirySystemAuditor,
	jobs store.JobStore,
	now func() time.Time,
) job.Registration {
	handler := retentionExpiryHandler{records: records, audit: audit, jobs: jobs, now: now}
	return job.Registration{
		Descriptor: retentionDescriptor(model.JobTypeRetentionExpire, handler),
		Recurrence: &job.Recurrence{Name: "retention-expire", Interval: time.Hour, Proposer: retentionExpiryProposer{jobs: jobs, now: now}},
	}
}
