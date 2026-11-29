// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/model"
)

const (
	ExamIntegrityReviewDecisionOperation      = "exam.integrity_review.decision"
	ExamIntegrityReviewDraftOperation         = "exam.integrity_review.draft"
	ExamIntegrityReviewFinalizeOperation      = "exam.integrity_review.finalize"
	ExamIntegrityReviewReleaseOperation       = "exam.integrity_review.release"
	ExamIntegrityReviewReopenOperation        = "exam.integrity_review.reopen"
	ExamIntegrityReviewEvidenceReadMaximum    = 100
	ExamIntegrityReviewDiscrepancyReadMaximum = 100
	ExamIntegrityReviewFlagReadMaximum        = 200
)

// ExamIntegrityReviewAuthorization is a submission's ownership, used to
// authorize review and release and to conceal nested routes.
type ExamIntegrityReviewAuthorization struct {
	SubmissionID    model.SubmissionID
	ExamID          model.ExamID
	SittingID       model.ExamSittingID
	AttemptID       model.ExamAttemptID
	CandidateUserID model.UserID
	AcademicUnitID  model.AcademicUnitID
}

// ConsistentWith reports whether the projection is for the submission asked
// for and names every owner.
func (a *ExamIntegrityReviewAuthorization) ConsistentWith(submissionID model.SubmissionID) bool {
	return !(a == nil ||
		a.SubmissionID != submissionID ||
		!a.ExamID.IsValid() ||
		!a.SittingID.IsValid() ||
		!a.AttemptID.IsValid() ||
		!a.CandidateUserID.IsValid() ||
		!a.AcademicUnitID.IsValid())
}

// ExamIntegrityFlagSummary is a manager's view of one flag. It holds no
// evidence detail or private candidate-authored material.
type ExamIntegrityFlagSummary struct {
	Browser                *model.BrowserIntegrityGroup
	BrowserRuleLabel       string
	Flag                   model.IntegrityFlag
	EvidenceCount          int
	OverflowCount          int64
	UnresolvedMissingCount int64
}

// EvidenceScope identifies a read by its attempt or its sealed submission.
// Supply exactly one ID. Attempt reads support a time window and continue
// to work after sealing. Both scopes conceal retired evidence.
type EvidenceScope struct {
	AttemptID    model.ExamAttemptID
	SubmissionID model.SubmissionID
}

type ExamIntegrityFlagListOptions struct {
	Scope       EvidenceScope
	Window      LiveEvidenceWindow
	AfterFlagID model.IntegrityFlagID
	Limit       int
}

type ExamIntegrityFlagPage struct {
	Items   []ExamIntegrityFlagSummary
	HasMore bool
}

type ExamIntegrityEvidenceListOptions struct {
	Scope           EvidenceScope
	Window          LiveEvidenceWindow
	FlagID          model.IntegrityFlagID
	AfterEvidenceID model.IntegrityEvidenceID
	Limit           int
}

type ExamIntegrityEvidencePage struct {
	Items   []model.IntegrityEvidence
	HasMore bool
}

type ExamIntegrityDiscrepancyListOptions struct {
	SubmissionID       model.SubmissionID
	AfterDiscrepancyID model.IntegrityDiscrepancyID
	Limit              int
}

type ExamIntegrityDiscrepancyPage struct {
	Items   []model.IntegrityDiscrepancy
	HasMore bool
}

// ExamSubmissionReviewSnapshot is the manager's view of a review. It is the
// only place decision rationale and manager notes appear; candidate reads use
// a separate projection.
type ExamSubmissionReviewSnapshot struct {
	NativeConditions model.NativeConditionInventory
	// AttemptEvidence is the inventory the submission seal fixed.
	AttemptEvidence           model.AttemptEvidenceInventory
	DeliveryInventoryRevision int64
	BrowserEvidenceOverflow   *model.BrowserIntegrityOverflow
	Authorization             ExamIntegrityReviewAuthorization
	Submission                *model.ExamSubmission
	Review                    *model.SubmissionReview
	// LatestReopeningReason is private to managers of the sitting.
	LatestReopeningReason string
	Decisions             []model.IntegrityReviewDecision
}

type ExamIntegrityReviewDecisionMutation struct {
	SubmissionID           model.SubmissionID
	ReviewID               model.SubmissionReviewID
	DecisionID             model.IntegrityReviewDecisionID
	FlagID                 model.IntegrityFlagID
	ActorUserID            model.UserID
	ManagerOverride        bool
	ExpectedReviewRevision int64
	ExpectedRevision       int64
	Outcome                model.IntegrityReviewOutcome
	PrivateRationale       string
	ChangedAt              time.Time
	AuditEventID           model.AuditEventID
	AuditAt                time.Time
}

// Validate checks an unsaved decision independently of the stored review.
func (v ExamIntegrityReviewDecisionMutation) Validate() error {
	_, err := model.NewIntegrityReviewDecision(v.DecisionID, v.ReviewID, v.FlagID, v.Outcome, v.ActorUserID, v.PrivateRationale, v.ChangedAt)
	return err
}

type ExamIntegrityReviewDraftMutation struct {
	SubmissionID           model.SubmissionID
	ReviewID               model.SubmissionReviewID
	ActorUserID            model.UserID
	ManagerOverride        bool
	ExpectedRevision       int64
	ManagerNotes           string
	StudentRemarksMarkdown string
	ChangedAt              time.Time
	AuditEventID           model.AuditEventID
	AuditAt                time.Time
}

// Validate checks the proposed draft without applying its stored revision fence.
func (v ExamIntegrityReviewDraftMutation) Validate() error {
	review, err := model.NewSubmissionReview(v.ReviewID, v.SubmissionID, v.ActorUserID, v.ChangedAt)
	if err != nil {
		return err
	}
	return review.UpdateDraft(1, v.ManagerNotes, v.StudentRemarksMarkdown, v.ChangedAt)
}

type ExamIntegrityReviewFinalize struct {
	SubmissionID     model.SubmissionID
	ReviewID         model.SubmissionReviewID
	ActorUserID      model.UserID
	ManagerOverride  bool
	ExpectedRevision int64
	ChangedAt        time.Time
	AuditEventID     model.AuditEventID
	AuditAt          time.Time
}

// ExamIntegrityReviewReopen returns a finalized, unreleased review to draft.
// Reason is the manager's private explanation, kept with the review and never
// shown to the candidate.
type ExamIntegrityReviewReopen struct {
	SubmissionID     model.SubmissionID
	ReviewID         model.SubmissionReviewID
	ActorUserID      model.UserID
	ManagerOverride  bool
	ExpectedRevision int64
	Reason           string
	ChangedAt        time.Time
	AuditEventID     model.AuditEventID
	AuditAt          time.Time
}

// Validate checks the normalized manager reason.
func (v ExamIntegrityReviewReopen) Validate() error {
	if strings.TrimSpace(v.Reason) != v.Reason || v.Reason == "" || utf8.RuneCountInString(v.Reason) > model.SubmissionReviewReopenReasonMaxRunes {
		return NewErrInvalidInput("submission_review", "reason", nil)
	}
	return nil
}

type ExamIntegrityReviewRelease struct {
	SubmissionID     model.SubmissionID
	ReviewID         model.SubmissionReviewID
	ActorUserID      model.UserID
	ManagerOverride  bool
	ExpectedRevision int64
	ChangedAt        time.Time
	AuditEventID     model.AuditEventID
	AuditAt          time.Time
	CandidateUserID  model.UserID
	Notice           *PreparedMail
	// Recipient is the User the Notice was written for; the write refuses it
	// if anything the mail was written from has changed since.
	Recipient *model.User
}

// ExamIntegrityReviewReleasePreparation is the reserved release time.
// Replayed is true when the release already happened, so the application must
// not prepare another candidate notice.
type ExamIntegrityReviewReleasePreparation struct {
	Replayed  bool
	ReleaseAt time.Time
}

type ExamIntegrityReviewMutationResult struct {
	Authorization ExamIntegrityReviewAuthorization
	Review        *model.SubmissionReview
	Decision      *model.IntegrityReviewDecision
	Replayed      bool
}

// ConsistentWith reports whether the result has a consistent authorization
// and a valid review for the submission, and a nil or valid decision of that
// review.
func (r *ExamIntegrityReviewMutationResult) ConsistentWith(submissionID model.SubmissionID) bool {
	return !(r == nil ||
		!r.Authorization.ConsistentWith(submissionID) ||
		r.Review == nil ||
		r.Review.Validate() != nil ||
		r.Review.SubmissionID != submissionID ||
		(r.Decision != nil && (r.Decision.Validate() != nil || r.Decision.ReviewID != r.Review.ID)))
}

// ExamIntegrityReviewStore persists the one review of a sealed submission.
// Each mutation rechecks, in one transaction, the submission and attempt
// lineage, the current manager or an explicit override, revisions, the audit
// attempt and command replay.
//
// SaveDecision and UpdateDraft create the draft when the expected review
// revision is zero and otherwise change only the current draft. Finalize locks
// the submission, the full flag and evidence inventory, the review and its
// decisions; requires one decision per flag; rejects a missing, changed or
// over-limit inventory; snapshots the inventory with a digest that also binds
// the native-condition and attempt evidence inventories; and freezes the
// review. ListAttemptEvidence pages in ID order, at most
// AttemptEvidenceReviewMaximum per page, and conceals evidence once integrity
// retention has ended.
//
// PrepareRelease reserves a millisecond release time on the database clock
// without changing the review. Release is one-way and consumes that
// preparation. A fresh release locks the candidate and recipient revision
// first, then the hierarchy, submission, attempt and review, and commits the
// released review, audit, candidate notice and its delivery Job atomically;
// encrypted mail holds the primary-key fence through commit. A replay
// rechecks authorization and returns the retained result without a notice.
// GetReleasedStudentResult conceals everything before release.
type ExamIntegrityReviewStore interface {
	ListNativeConditions(context.Context, NativeConditionListOptions) (*NativeConditionPage, error)
	ListAttemptEvidence(context.Context, AttemptEvidenceListOptions) (*AttemptEvidencePage, error)
	Resolve(context.Context, model.SubmissionID) (*ExamIntegrityReviewAuthorization, error)
	Get(context.Context, model.SubmissionID) (*ExamSubmissionReviewSnapshot, error)
	ListFlags(context.Context, ExamIntegrityFlagListOptions) (*ExamIntegrityFlagPage, error)
	ListEvidence(context.Context, ExamIntegrityEvidenceListOptions) (*ExamIntegrityEvidencePage, error)
	ListDiscrepancies(context.Context, ExamIntegrityDiscrepancyListOptions) (*ExamIntegrityDiscrepancyPage, error)
	SaveDecision(context.Context, *ExamIntegrityReviewDecisionMutation, *CommandIdempotency) (*ExamIntegrityReviewMutationResult, error)
	UpdateDraft(context.Context, *ExamIntegrityReviewDraftMutation, *CommandIdempotency) (*ExamIntegrityReviewMutationResult, error)
	Finalize(context.Context, *ExamIntegrityReviewFinalize, *CommandIdempotency) (*ExamIntegrityReviewMutationResult, error)
	PrepareRelease(context.Context, *ExamIntegrityReviewReleasePrepare) (*ExamIntegrityReviewReleasePreparation, error)
	Release(context.Context, *ExamIntegrityReviewRelease, *CommandIdempotency) (*ExamIntegrityReviewMutationResult, error)
	// ClaimResultReleaseBatch replays the retained outcome or reserves the
	// original selection; CompleteResultReleaseBatch keeps the item outcomes
	// and completes the batch's audit together.
	ClaimResultReleaseBatch(context.Context, *ExamResultReleaseBatchStart, *CommandIdempotency) (*ExamResultReleaseBatchClaim, error)
	CompleteResultReleaseBatch(context.Context, *ExamResultReleaseBatchCompletion, *CommandIdempotency) error
	// Reopen returns a finalized review to draft, keeping its decisions, and
	// refuses one whose result is released (integrity_review_released). It
	// reopens the sitting's records completion like late evidence does.
	Reopen(context.Context, *ExamIntegrityReviewReopen, *CommandIdempotency) (*ExamIntegrityReviewMutationResult, error)
	GetReleasedStudentResult(context.Context, model.ExamAttemptID, model.UserID) (*model.StudentResult, error)
	// ListSubmissions returns one page of sealed submissions with their
	// candidates, flag counts and reviews.
	ListSubmissions(context.Context, SubmissionListOptions) (*SubmissionListPage, error)
	// ResolveLiveEvidence names an attempt for the live evidence reads, which
	// page its flags, evidence and native conditions while it runs.
	ResolveLiveEvidence(context.Context, model.ExamAttemptID) (*LiveEvidenceScope, error)
	ListLiveTimeline(context.Context, LiveTimelineListOptions) (*LiveTimelinePage, error)
}

// NativeConditionListOptions pages native condition records, which are
// reviewable without a flag or a decision.
type NativeConditionListOptions struct {
	Scope   EvidenceScope
	Window  LiveEvidenceWindow
	AfterID model.IntegrityEvidenceID
	Limit   int
}
type NativeConditionPage struct {
	Items   []model.NativeConditionEvidence
	HasMore bool
}

// ExamIntegrityReviewReleasePrepare names the finalized review to prepare for
// release.
type ExamIntegrityReviewReleasePrepare struct {
	SubmissionID     model.SubmissionID
	ReviewID         model.SubmissionReviewID
	ExpectedRevision int64
}
