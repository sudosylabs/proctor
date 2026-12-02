// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const JobMaximumDocumentBytes = 64 << 10

type JobID string
type JobAttemptID string
type JobClaimToken string
type JobType string
type JobStatus string
type JobAttemptStatus string
type JobDedupePolicy string

const (
	JobTypeProfilePictureGenerateDefault JobType = "profile_picture.generate_default"
	JobTypeProfilePictureReconcile       JobType = "profile_picture.reconcile_defaults"
	JobTypeFilePurgeExpiredContent       JobType = "file.purge_expired_content"
	JobTypeCleanup                       JobType = "job.cleanup"
	JobTypeRetentionReconcile            JobType = "retention.reconcile"
	JobTypeRetentionPurge                JobType = "retention.purge"
	JobTypeRetentionNotices              JobType = "retention.notices"
	JobTypeRetentionExpire               JobType = "retention.expire"
	JobTypeCommandOutcomeCleanup         JobType = "command_outcome.cleanup"
	JobTypeAuditAttemptSweep             JobType = "audit.attempt_sweep"
	JobTypeSessionPurgeRetired           JobType = "session.purge_retired"
	JobTypeExamSittingLifecycle          JobType = "exam_sitting.lifecycle"
	JobTypeExamSittingLifecycleRecovery  JobType = "exam_sitting.lifecycle_recovery"
	JobTypeExamSittingSealing            JobType = "exam_sitting.sealing"
	JobTypeMailDeliver                   JobType = "mail.deliver"
	JobTypeMailDeliverCredential         JobType = "mail.deliver_credential" //nolint:gosec // G101: a Job type name, not a credential.
	JobTypeMailCleanup                   JobType = "mail.cleanup"
	JobTypeSettingsApply                 JobType = "settings.apply"
	JobTypeMailRekey                     JobType = "mail.rekey"
	JobTypeMFARekey                      JobType = "mfa.rekey"
	JobTypeMailExpandSitting             JobType = "mail.expand_sitting"
	JobTypeInvitationMaintenance         JobType = "invitation.maintenance"
	JobTypeOnboardingImportParse         JobType = "onboarding_import.parse"
	JobTypeOnboardingImportExecute       JobType = "onboarding_import.execute"
	JobTypeStudentProgressionPreview     JobType = "student_progression.preview"
	// JobTypeAcademicAdministrationPreviewResolve resolves the users an
	// academic administration filter matches into a frozen preview.
	JobTypeAcademicAdministrationPreviewResolve JobType = "academic_administration_preview.resolve"
	// JobTypeDomainEventDispatch delivers one committed domain event from the
	// outbox to the plugin event handlers.
	JobTypeDomainEventDispatch JobType = "domain_event.dispatch"

	JobStatusQueued          JobStatus = "queued"
	JobStatusRunning         JobStatus = "running"
	JobStatusCancelRequested JobStatus = "cancel_requested"
	JobStatusSucceeded       JobStatus = "succeeded"
	JobStatusFailed          JobStatus = "failed"
	JobStatusCanceled        JobStatus = "canceled"

	JobAttemptStatusRunning      JobAttemptStatus = "running"
	JobAttemptStatusSucceeded    JobAttemptStatus = "succeeded"
	JobAttemptStatusFailed       JobAttemptStatus = "failed"
	JobAttemptStatusCanceled     JobAttemptStatus = "canceled"
	JobAttemptStatusLeaseExpired JobAttemptStatus = "lease_expired"
	JobAttemptStatusIncompatible JobAttemptStatus = "incompatible"

	// JobDedupeActive allows a new occurrence once the prior job is final.
	// JobDedupePermanent reserves the key in every state.
	JobDedupeActive    JobDedupePolicy = "active"
	JobDedupePermanent JobDedupePolicy = "permanent"
)

type JobProgress struct {
	Current int64
	Total   int64
	Stage   string
}

type Job struct {
	ID              JobID
	Type            JobType
	Status          JobStatus
	CreatedAt       time.Time
	UpdatedAt       time.Time
	AvailableAt     time.Time
	StartedAt       OptionalTime
	CompletedAt     OptionalTime
	Command         json.RawMessage
	Checkpoint      json.RawMessage
	Result          json.RawMessage
	PublicErrorCode string
	DedupeKey       string
	DedupePolicy    JobDedupePolicy
	AttemptCount    int
	MaximumAttempts int
	WorkReserved    int
	Progress        *JobProgress
	Revision        int64
	// CreatedByUserID is the operator whose request started the job; zero for
	// recurring and system work.
	CreatedByUserID UserID
}

// JobHistoryCleanupCheckpoint records the result of one bounded deletion.
type JobHistoryCleanupCheckpoint struct {
	AfterCompletedAt time.Time `json:"after_completed_at,omitempty"`
	AfterJobID       JobID     `json:"after_job_id,omitempty"`
	Deleted          int64     `json:"deleted"`
	Done             bool      `json:"done"`
}

// Valid checks the deletion count and cursor.
func (c JobHistoryCleanupCheckpoint) Valid() bool {
	return c.Deleted >= 0 && c.AfterCompletedAt.IsZero() == c.AfterJobID.IsZero() &&
		(c.AfterJobID.IsZero() || c.AfterJobID.IsValid())
}

type JobAttempt struct {
	ID              JobAttemptID
	JobID           JobID
	Number          int
	Status          JobAttemptStatus
	NodeID          string
	ClaimToken      JobClaimToken
	StartedAt       time.Time
	HeartbeatAt     time.Time
	LeaseExpiresAt  time.Time
	CompletedAt     OptionalTime
	PublicErrorCode string
}

func NewJob(
	id JobID,
	jobType JobType,
	command json.RawMessage,
	dedupeKey string,
	createdAt, availableAt time.Time,
	maximumAttempts int,
) (*Job, error) {
	return NewJobWithDedupePolicy(id, jobType, command, dedupeKey, JobDedupeActive, createdAt, availableAt, maximumAttempts)
}

func NewJobWithDedupePolicy(
	id JobID,
	jobType JobType,
	command json.RawMessage,
	dedupeKey string,
	dedupePolicy JobDedupePolicy,
	createdAt, availableAt time.Time,
	maximumAttempts int,
) (*Job, error) {
	job := &Job{
		ID:              id,
		Type:            jobType,
		Status:          JobStatusQueued,
		CreatedAt:       TimeUTC(createdAt),
		UpdatedAt:       TimeUTC(createdAt),
		AvailableAt:     TimeUTC(availableAt),
		Command:         cloneJSON(command),
		DedupeKey:       strings.TrimSpace(dedupeKey),
		DedupePolicy:    dedupePolicy,
		MaximumAttempts: maximumAttempts,
		Revision:        1,
	}
	if err := job.Validate(); err != nil {
		return nil, err
	}

	return job, nil
}

func (j *Job) Validate() error {
	if j == nil ||
		!j.ID.IsValid() ||
		!j.Type.IsValid() ||
		!j.Status.IsValid() ||
		j.CreatedAt.IsZero() ||
		j.UpdatedAt.Before(j.CreatedAt) ||
		j.AvailableAt.IsZero() ||
		!validJobDocument(j.Command, false) ||
		len(j.DedupeKey) == 0 ||
		len(j.DedupeKey) > 255 ||
		!validJobDedupePolicy(j.DedupePolicy) ||
		j.AttemptCount < 0 ||
		j.MaximumAttempts <= 0 ||
		j.AttemptCount > j.MaximumAttempts ||
		j.WorkReserved < 0 ||
		j.Revision <= 0 {
		return invalidModelError("Job.Validate", "job", "", "invalid job", "")
	}

	if !validJobDocument(j.Checkpoint, true) ||
		!validJobDocument(j.Result, true) ||
		!validPublicJobCode(j.PublicErrorCode) ||
		!validJobProgress(j.Progress) {
		return invalidModelError("Job.Validate", "job", "", "invalid job result state", "")
	}

	if !j.CreatedByUserID.IsZero() && !j.CreatedByUserID.IsValid() {
		return invalidModelError("Job.Validate", "job", "", "invalid job initiator", "")
	}

	terminal := j.Status == JobStatusSucceeded || j.Status == JobStatusFailed || j.Status == JobStatusCanceled
	if terminal != j.CompletedAt.Valid || (j.Status == JobStatusRunning && j.AttemptCount == 0) {
		return invalidModelError("Job.Validate", "job", "", "invalid job lifecycle", "")
	}

	return nil
}

func validJobDedupePolicy(policy JobDedupePolicy) bool {
	return policy == JobDedupeActive || policy == JobDedupePermanent
}

func (j *Job) Start(at time.Time) (*Job, error) {
	if j == nil || j.Status != JobStatusQueued || j.AttemptCount >= j.MaximumAttempts || TimeUTC(at).Before(j.AvailableAt) {
		return nil, invalidModelError("Job.Start", "job", "", "job cannot start", "")
	}
	result := *j
	result.Status = JobStatusRunning
	result.UpdatedAt = TimeUTC(at)
	if !result.StartedAt.Valid {
		result.StartedAt = OptionalTimeFrom(at)
	}
	result.AttemptCount++
	result.Revision++
	return &result, result.Validate()
}

func (j *Job) UpdateProgress(progress *JobProgress, checkpoint json.RawMessage, at time.Time) (*Job, error) {
	if j == nil ||
		(j.Status != JobStatusRunning && j.Status != JobStatusCancelRequested) ||
		!validJobProgress(progress) ||
		!validJobDocument(checkpoint, true) ||
		TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.UpdateProgress", "job", "", "job progress cannot be updated", "")
	}

	result := *j
	if progress != nil {
		copyProgress := *progress
		result.Progress = &copyProgress
	} else {
		result.Progress = nil
	}

	result.Checkpoint = cloneJSON(checkpoint)
	result.UpdatedAt = TimeUTC(at)
	result.Revision++
	return &result, result.Validate()
}

func (j *Job) Succeed(document json.RawMessage, at time.Time) (*Job, error) {
	if j == nil ||
		(j.Status != JobStatusRunning && j.Status != JobStatusCancelRequested) ||
		!validJobDocument(document, false) ||
		TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.Succeed", "job", "", "job cannot succeed", "")
	}

	result := *j
	result.Status = JobStatusSucceeded
	result.Result = cloneJSON(document)
	result.PublicErrorCode = ""
	result.CompletedAt = OptionalTimeFrom(at)
	result.UpdatedAt = TimeUTC(at)
	result.Revision++
	return &result, result.Validate()
}

func (j *Job) Retry(publicErrorCode string, availableAt, at time.Time) (*Job, error) {
	if j == nil ||
		j.Status != JobStatusRunning ||
		j.AttemptCount >= j.MaximumAttempts ||
		!validPublicJobCode(publicErrorCode) ||
		!TimeUTC(availableAt).After(TimeUTC(at)) ||
		TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.Retry", "job", "", "job cannot retry", "")
	}

	result := *j
	result.Status = JobStatusQueued
	result.AvailableAt = TimeUTC(availableAt)
	result.UpdatedAt = TimeUTC(at)
	result.PublicErrorCode = strings.TrimSpace(publicErrorCode)
	result.Revision++
	return &result, result.Validate()
}

// Relinquish requeues a command this node cannot run and gives back the claim.
// The attempt history still records the incompatible worker, but the failure
// budget stays available to capable workers.
func (j *Job) Relinquish(publicErrorCode string, availableAt, at time.Time) (*Job, error) {
	if j == nil ||
		!validPublicJobCode(publicErrorCode) ||
		publicErrorCode == "" ||
		!TimeUTC(availableAt).After(TimeUTC(at)) {
		return nil, invalidModelError("Job.Relinquish", "job", "", "job cannot be relinquished", "")
	}
	return j.requeueWithoutSpendingAttempt(strings.TrimSpace(publicErrorCode), availableAt, at)
}

// Release returns an attempt interrupted by worker shutdown to the queue.
func (j *Job) Release(at time.Time) (*Job, error) {
	if j == nil {
		return nil, invalidModelError("Job.Release", "job", "", "job cannot be released", "")
	}
	return j.requeueWithoutSpendingAttempt(j.PublicErrorCode, at, at)
}

func (j *Job) requeueWithoutSpendingAttempt(publicErrorCode string, availableAt, at time.Time) (*Job, error) {
	if j.Status != JobStatusRunning || j.MaximumAttempts == int(^uint(0)>>1) || TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.Release", "job", "", "job cannot be requeued without spending an attempt", "")
	}
	result := *j
	result.Status = JobStatusQueued
	result.AvailableAt = TimeUTC(availableAt)
	result.UpdatedAt = TimeUTC(at)
	result.PublicErrorCode = strings.TrimSpace(publicErrorCode)
	result.MaximumAttempts++
	result.Revision++
	return &result, result.Validate()
}

func (j *Job) Fail(publicErrorCode string, at time.Time) (*Job, error) {
	if j == nil ||
		(j.Status != JobStatusRunning && j.Status != JobStatusCancelRequested) ||
		!validPublicJobCode(publicErrorCode) ||
		publicErrorCode == "" ||
		TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.Fail", "job", "", "job cannot fail", "")
	}

	result := *j
	result.Status = JobStatusFailed
	result.UpdatedAt = TimeUTC(at)
	result.CompletedAt = OptionalTimeFrom(at)
	result.PublicErrorCode = strings.TrimSpace(publicErrorCode)
	result.Revision++
	return &result, result.Validate()
}

func (j *Job) Cancel(publicErrorCode string, at time.Time) (*Job, error) {
	if j == nil ||
		(j.Status != JobStatusRunning && j.Status != JobStatusCancelRequested && j.Status != JobStatusQueued) ||
		!validPublicJobCode(publicErrorCode) ||
		TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.Cancel", "job", "", "job cannot cancel", "")
	}

	result := *j
	result.Status = JobStatusCanceled
	result.UpdatedAt = TimeUTC(at)
	result.CompletedAt = OptionalTimeFrom(at)
	result.PublicErrorCode = strings.TrimSpace(publicErrorCode)
	result.Revision++
	return &result, result.Validate()
}

// RequestCancellation cancels queued work at once and marks running work for
// cooperative cancellation by its fenced worker.
func (j *Job) RequestCancellation(at time.Time) (*Job, error) {
	if j == nil || (j.Status != JobStatusQueued && j.Status != JobStatusRunning) || TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.RequestCancellation", "job", "", "job cancellation cannot be requested", "")
	}
	if j.Status == JobStatusQueued {
		return j.Cancel("job.canceled", at)
	}
	result := *j
	result.Status = JobStatusCancelRequested
	result.UpdatedAt = TimeUTC(at)
	result.Revision++
	return &result, result.Validate()
}

// ExplicitRetry requeues a failed job without altering its prior attempts and
// allows one more claim. Policy decides which final jobs may be retried.
func (j *Job) ExplicitRetry(at time.Time) (*Job, error) {
	if j == nil || (j.Status != JobStatusFailed && j.Status != JobStatusCanceled) || TimeUTC(at).Before(j.UpdatedAt) {
		return nil, invalidModelError("Job.ExplicitRetry", "job", "", "job cannot be explicitly retried", "")
	}
	result := *j
	result.Status = JobStatusQueued
	result.AvailableAt = TimeUTC(at)
	result.UpdatedAt = TimeUTC(at)
	result.CompletedAt = OptionalTime{}
	result.MaximumAttempts = result.AttemptCount + 1
	result.Revision++
	return &result, result.Validate()
}

func NewJobAttempt(
	id JobAttemptID,
	jobID JobID,
	number int,
	nodeID string,
	token JobClaimToken,
	startedAt, leaseExpiresAt time.Time,
) (*JobAttempt, error) {
	attempt := &JobAttempt{
		ID:             id,
		JobID:          jobID,
		Number:         number,
		Status:         JobAttemptStatusRunning,
		NodeID:         strings.TrimSpace(nodeID),
		ClaimToken:     token,
		StartedAt:      TimeUTC(startedAt),
		HeartbeatAt:    TimeUTC(startedAt),
		LeaseExpiresAt: TimeUTC(leaseExpiresAt),
	}
	if err := attempt.Validate(); err != nil {
		return nil, err
	}

	return attempt, nil
}

func (a *JobAttempt) Validate() error {
	if a == nil ||
		!a.ID.IsValid() ||
		!a.JobID.IsValid() ||
		a.Number <= 0 ||
		!validJobAttemptStatus(a.Status) ||
		a.NodeID == "" ||
		len(a.NodeID) > 255 ||
		!a.ClaimToken.IsValid() ||
		a.StartedAt.IsZero() ||
		a.HeartbeatAt.Before(a.StartedAt) ||
		!a.LeaseExpiresAt.After(a.HeartbeatAt) ||
		!validPublicJobCode(a.PublicErrorCode) {
		return invalidModelError("JobAttempt.Validate", "job_attempt", "", "invalid job attempt", "")
	}

	if (a.Status == JobAttemptStatusRunning) == a.CompletedAt.Valid {
		return invalidModelError("JobAttempt.Validate", "job_attempt", "", "invalid job attempt lifecycle", "")
	}

	return nil
}

func (a *JobAttempt) Heartbeat(at, leaseExpiresAt time.Time) (*JobAttempt, error) {
	if a == nil || a.Status != JobAttemptStatusRunning || TimeUTC(at).Before(a.HeartbeatAt) || !TimeUTC(leaseExpiresAt).After(TimeUTC(at)) {
		return nil, invalidModelError("JobAttempt.Heartbeat", "job_attempt", "", "job attempt cannot heartbeat", "")
	}
	result := *a
	result.HeartbeatAt = TimeUTC(at)
	result.LeaseExpiresAt = TimeUTC(leaseExpiresAt)
	return &result, result.Validate()
}

func (a *JobAttempt) Complete(status JobAttemptStatus, publicErrorCode string, at time.Time) (*JobAttempt, error) {
	if a == nil ||
		a.Status != JobAttemptStatusRunning ||
		status == JobAttemptStatusRunning ||
		!validJobAttemptStatus(status) ||
		TimeUTC(at).Before(a.HeartbeatAt) {
		return nil, invalidModelError("JobAttempt.Complete", "job_attempt", "", "job attempt cannot complete", "")
	}

	result := *a
	result.Status = status
	result.PublicErrorCode = strings.TrimSpace(publicErrorCode)
	result.CompletedAt = OptionalTimeFrom(at)
	return &result, result.Validate()
}

func NewJobClaimToken() (JobClaimToken, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate job claim token: %w", err)
	}
	return JobClaimToken(hex.EncodeToString(value)), nil
}

func NewJobID() JobID                  { return JobID(NewID()) }
func NewJobAttemptID() JobAttemptID    { return JobAttemptID(NewID()) }
func (id JobID) IsZero() bool          { return id == "" }
func (id JobAttemptID) IsZero() bool   { return id == "" }
func (id JobID) IsValid() bool         { return IsValidOpaqueID(string(id)) }
func (id JobAttemptID) IsValid() bool  { return IsValidOpaqueID(string(id)) }
func (id JobID) String() string        { return string(id) }
func (id JobAttemptID) String() string { return string(id) }
func (t JobClaimToken) IsValid() bool {
	if len(t) != 64 {
		return false
	}
	_, err := hex.DecodeString(string(t))
	return err == nil
}

var jobSafeCode = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,127}$`)
var jobSafeStage = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// jobTypes is in declaration order.
var jobTypes = []JobType{
	JobTypeProfilePictureGenerateDefault,
	JobTypeProfilePictureReconcile,
	JobTypeFilePurgeExpiredContent,
	JobTypeCleanup,
	JobTypeRetentionReconcile,
	JobTypeRetentionPurge,
	JobTypeRetentionNotices,
	JobTypeRetentionExpire,
	JobTypeCommandOutcomeCleanup,
	JobTypeAuditAttemptSweep,
	JobTypeSessionPurgeRetired,
	JobTypeExamSittingLifecycle,
	JobTypeExamSittingLifecycleRecovery,
	JobTypeExamSittingSealing,
	JobTypeMailDeliver,
	JobTypeMailDeliverCredential,
	JobTypeMailCleanup,
	JobTypeSettingsApply,
	JobTypeMailRekey,
	JobTypeMFARekey,
	JobTypeMailExpandSitting,
	JobTypeInvitationMaintenance,
	JobTypeOnboardingImportParse,
	JobTypeOnboardingImportExecute,
	JobTypeStudentProgressionPreview,
	JobTypeAcademicAdministrationPreviewResolve,
	JobTypeExamExportBuild,
	JobTypeExamExportCleanup,
	JobTypeAuditExportBuild,
	JobTypeAuditExportCleanup,
	JobTypeDomainEventDispatch,
}

// jobStatuses is in lifecycle order.
var jobStatuses = []JobStatus{
	JobStatusQueued,
	JobStatusRunning,
	JobStatusCancelRequested,
	JobStatusSucceeded,
	JobStatusFailed,
	JobStatusCanceled,
}

// JobTypes returns every job type, including those no operator surface shows,
// for host inspection.
func JobTypes() []JobType { return slices.Clone(jobTypes) }

// JobStatuses returns every job status in lifecycle order.
func JobStatuses() []JobStatus { return slices.Clone(jobStatuses) }

// IsValid reports whether t is a known job type.
func (t JobType) IsValid() bool { return slices.Contains(jobTypes, t) }

// IsValid reports whether s is a known job status.
func (s JobStatus) IsValid() bool { return slices.Contains(jobStatuses, s) }

func validJobAttemptStatus(value JobAttemptStatus) bool {
	return value == JobAttemptStatusRunning ||
		value == JobAttemptStatusSucceeded ||
		value == JobAttemptStatusFailed ||
		value == JobAttemptStatusCanceled ||
		value == JobAttemptStatusLeaseExpired ||
		value == JobAttemptStatusIncompatible
}
func validJobDocument(value json.RawMessage, optional bool) bool {
	if len(value) == 0 {
		return optional
	}
	return len(value) <= JobMaximumDocumentBytes && json.Valid(value)
}
func validPublicJobCode(value string) bool {
	return value == "" || jobSafeCode.MatchString(value)
}
func validJobProgress(value *JobProgress) bool {
	return value == nil || (value.Current >= 0 && value.Total > 0 && value.Current <= value.Total && jobSafeStage.MatchString(value.Stage))
}
func cloneJSON(value json.RawMessage) json.RawMessage {
	return append(json.RawMessage(nil), value...)
}
