// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// ExamAuthoringSnapshot is the authoring view of an exam. Managers are
// counted, never loaded as an unbounded set.
type ExamAuthoringSnapshot struct {
	Exam                *model.Exam
	Draft               *model.ExamDraft
	OwnerUserID         model.UserID
	ManagerCount        int
	ActorIsManager      bool
	Capacity            model.ExamCapacityPolicy
	ResourceCount       int
	HasStarterWorkspace bool
}

// Consistent reports whether both Exam and Draft are present.
func (s *ExamAuthoringSnapshot) Consistent() bool {
	return !(s == nil ||
		s.Exam == nil ||
		s.Draft == nil)
}

// ExamAccessSnapshot is what authorizing an exam operation needs, read before
// any draft content is loaded.
type ExamAccessSnapshot struct {
	Exam           *model.Exam
	ActorIsManager bool
}

// Consistent reports whether Exam is present, without asking which exam.
func (s *ExamAccessSnapshot) Consistent() bool {
	return !(s == nil ||
		s.Exam == nil)
}

// ConsistentWith reports whether Exam is the one asked for, in the given
// academic unit.
func (s *ExamAccessSnapshot) ConsistentWith(examID model.ExamID, academicUnitID model.AcademicUnitID) bool {
	return !(s == nil ||
		s.Exam == nil ||
		s.Exam.ID != examID ||
		s.Exam.AcademicUnitID != academicUnitID)
}

// ConsistentWithOwningUnit reports whether Exam is the one asked for and names
// an owning unit, for a caller with no unit to compare.
func (s *ExamAccessSnapshot) ConsistentWithOwningUnit(examID model.ExamID) bool {
	return !(s == nil ||
		s.Exam == nil ||
		s.Exam.ID != examID ||
		!s.Exam.AcademicUnitID.IsValid())
}

// ConsistentAndValidWith reports whether Exam is the one asked for and passes
// its own validation; it is the only check here that validates it.
func (s *ExamAccessSnapshot) ConsistentAndValidWith(examID model.ExamID) bool {
	return !(s == nil ||
		s.Exam == nil ||
		s.Exam.Validate() != nil ||
		s.Exam.ID != examID)
}

// ExamCreationResult is the exam a creation or a copy made. A replay describes
// the exam as it is now: it may have changed since, and the caller may no longer
// manage it.
type ExamCreationResult struct {
	Value    *ExamAuthoringSnapshot
	Replayed bool
}

type ExamArchiveFilter string

const (
	ExamArchiveActive   ExamArchiveFilter = "active"
	ExamArchiveArchived ExamArchiveFilter = "archived"
	ExamArchiveAll      ExamArchiveFilter = "all"
)

// ExamListVisibility is the result of role authorization for a listing.
// OrdinaryMembershipAt is the instant at which the store requires the actor's
// current unit membership and manager relationship. Override visibility
// requires neither and creates neither.
type ExamListVisibility struct {
	ActorUserID                 model.UserID
	OrdinaryMembershipAt        time.Time
	OrdinaryInstitutionWide     bool
	OrdinaryAcademicUnitRootIDs []model.AcademicUnitID
	OverrideInstitutionWide     bool
	OverrideAcademicUnitRootIDs []model.AcademicUnitID
}

// ExamListSort orders an exam catalog. Every order ends in the exam ID, so
// it is total and a keyset cursor pages through it without gaps or repeats.
type ExamListSort string

const (
	// ExamListByUpdated lists the most recently updated exams first.
	ExamListByUpdated ExamListSort = "updated"
	// ExamListBySitting lists exams by the Sitting the catalog summarizes for
	// each (ExamSummary.SittingSummary), in four groups: running (paused,
	// closing or open) by scheduled end, soonest first; then scheduled by
	// scheduled start, soonest first; then closed or canceled by scheduled
	// end, latest first; then exams with no such Sitting by last update,
	// latest first.
	ExamListBySitting ExamListSort = "sitting"
)

// The groups of ExamListBySitting, in list order.
const (
	ExamSittingOrderRunning   = 1
	ExamSittingOrderScheduled = 2
	ExamSittingOrderEnded     = 3
	ExamSittingOrderNone      = 4
)

// ExamSittingOrder is an exam's position under ExamListBySitting: its group
// and, within the group, a key in microseconds since the Unix epoch of the
// instant the group orders by, negated where the group runs latest first.
// The Store computes it; a cursor carries it back unchanged.
type ExamSittingOrder struct {
	Group int
	Key   int64
}

// ExamListCursor is the keyset of the last exam seen, in the list's sort:
// UpdatedAt under ExamListByUpdated, Sitting under ExamListBySitting.
type ExamListCursor struct {
	UpdatedAt time.Time
	Sitting   ExamSittingOrder
	ExamID    model.ExamID
}

type ExamListOptions struct {
	AcademicUnitID model.AcademicUnitID
	Query          string
	ArchiveFilter  ExamArchiveFilter
	SittingStates  []model.ExamSittingState
	EndsAfter      time.Time
	StartsBefore   time.Time
	// Sort defaults to ExamListByUpdated when empty.
	Sort  ExamListSort
	After *ExamListCursor
	// HasSittings keeps only exams that have, or with false have not, any
	// Sitting. Nil keeps both.
	HasSittings *bool
	Limit       int
	Visibility  ExamListVisibility
}

// EffectiveSort is Sort with its default applied.
func (o ExamListOptions) EffectiveSort() ExamListSort {
	if o.Sort == "" {
		return ExamListByUpdated
	}
	return o.Sort
}

// ExamSummary is the catalog view of an exam; authored text, policy,
// resources and starter workspace are deliberately absent.
type ExamSummary struct {
	ID                      model.ExamID
	AcademicUnitID          model.AcademicUnitID
	AcademicUnitDisplayName string
	CreatorUserID           model.UserID
	OwnerUserID             model.UserID
	Title                   string
	UpdatedAt               time.Time
	ArchivedAt              model.OptionalTime
	Revision                int64
	ManagerCount            int
	SittingCount            int
	MatchingSittingCount    int
	SittingSummary          *ExamCatalogSittingSummary
	// SittingOrder is the exam's position under ExamListBySitting, read only
	// under that sort and zero under any other.
	SittingOrder ExamSittingOrder
}

// ExamActionCountOptions asks for the action counts of one page of exams.
// SittingVisibility is where the viewer holds exam.sitting.view and
// ReviewVisibility and SubmissionVisibility intersect submission.review
// with submission.view. The viewer is never counted as their own candidate.
type ExamActionCountOptions struct {
	ExamIDs              []model.ExamID
	ViewerUserID         model.UserID
	SittingVisibility    ExamListVisibility
	ReviewVisibility     ExamListVisibility
	SubmissionVisibility ExamListVisibility
	Maximum              int
}

// ExamActionCounts is what waits for a manager on one exam. NeedsAttention
// counts candidates of its open and paused sittings who need a manager;
// PendingReview counts its sealed Submissions with no finalized review. Each
// is nil where the viewer's visibility does not reach the exam, and stops at
// the asked maximum.
type ExamActionCounts struct {
	NeedsAttention *int
	PendingReview  *int
}

type ExamCatalogSittingSummary struct {
	ID               model.ExamSittingID
	ExamRevisionID   model.ExamRevisionID
	ClassID          model.ClassID
	ClassDisplayName string
	ScheduledStartAt time.Time
	ScheduledEndAt   time.Time
	State            model.ExamSittingState
	Revision         int64
}

// ExamManagerSummary is who granted a manager relationship and when, never
// the user's profile.
type ExamManagerSummary struct {
	Manager   model.ExamManager
	IsCreator bool
	IsOwner   bool
}

type ExamManagerListOptions struct {
	ExamID          model.ExamID
	BeforeGrantedAt time.Time
	BeforeUserID    model.UserID
	Limit           int
}

// ExamManagerMutation is the input of AddManager, RemoveManager and
// TransferOwner.
type ExamManagerMutation struct {
	ExamID           model.ExamID
	Authority        ExamAuthority
	TargetUserID     model.UserID
	ExpectedRevision int64
	AuditEventID     model.AuditEventID
	Notices          []ExamManagerMail
}

// ExamManagerMail is one notice committed with a manager change. A transfer
// carries exactly two; an addition or removal exactly one.
type ExamManagerMail struct {
	Occurrence *model.MailOccurrence
	Delivery   *model.MailDelivery
	Job        *model.Job
}

type ExamManagerCommandResult struct {
	Exam     *model.Exam
	Manager  *model.ExamManager
	Replayed bool
}

// ExamArchive archives or unarchives an exam that is still at ExpectedRevision.
type ExamArchive struct {
	ExamID           model.ExamID
	Authority        ExamAuthority
	ExpectedRevision int64
	AuditEventID     model.AuditEventID
}

type ExamArchiveCommandResult struct {
	Value    *model.Exam
	Replayed bool
}

// ExamAuthoringCreation is a new exam with its draft and the audit attempt
// the creation completes.
type ExamAuthoringCreation struct {
	Exam         *model.Exam
	Draft        *model.ExamDraft
	Manager      *model.ExamManager
	Authority    ExamCreationAuthority
	AuditEventID model.AuditEventID
}

// ExamDraftEdit is one change to the draft of an active exam, made only if the
// draft is still at ExpectedRevision. AuditEventID is a begun attempt of this
// submission's own, also when the command is a replay.
type ExamDraftEdit struct {
	ExamID           model.ExamID
	Authority        ExamAuthority
	ExpectedRevision int64
	Change           model.ExamDraftChange
	AuditEventID     model.AuditEventID
}

// ExamDraftEditReceipt is where an accepted edit left the draft. Changed is
// false when the draft already said what was submitted: Revision and UpdatedAt
// are then those of the edit before it. Replayed marks the receipt of an
// earlier submission of the same command, whose draft may have moved on since.
type ExamDraftEditReceipt struct {
	Revision  int64
	UpdatedAt time.Time
	Changed   bool
	Replayed  bool
}

// ExamAuthoringStore persists exams and their drafts. Create commits the exam,
// its draft, the creator as manager and the audit together.
type ExamAuthoringStore interface {
	Create(context.Context, *ExamAuthoringCreation, *CommandIdempotency) (*ExamCreationResult, error)
	// ReserveCopy commits an invisible copy reservation; CommitCopy makes it
	// visible with its Resources and Starter Workspace in one transaction. A
	// replay of CommitCopy returns the copy first committed, and the replay's
	// own reservation lapses.
	ReserveCopy(context.Context, *ExamCopyReservation) error
	// FindCopy returns which exam the command made. It returns ErrNotFound
	// before a copy has committed for the command.
	FindCopy(context.Context, *CommandIdempotency) (model.ExamID, error)
	// ReplayCopy returns the copy the command made, and completes both audits.
	ReplayCopy(context.Context, *CommandIdempotency, ExamCopyReplay) (*ExamAuthoringSnapshot, error)
	CommitCopy(context.Context, *ExamCopyCommit, *CommandIdempotency) (*ExamCreationResult, error)
	// EditDraft commits one change to a draft with its audit and its receipt.
	// It first resolves a replay. Otherwise it locks the exam, rechecks the
	// caller's authority, and refuses an archived exam, a stale revision, and a
	// policy that is invalid or names an unusable profile, in that order. A
	// valid change that alters nothing succeeds and leaves the draft, its
	// revision included, as it was.
	EditDraft(context.Context, *ExamDraftEdit, *CommandIdempotency) (*ExamDraftEditReceipt, error)
	// List orders by (UpdatedAt, ExamID) descending. Unit, archive state, role
	// scope, membership and manager checks, manager counts and draft titles all
	// belong in the one bounded query, so no unrestricted set is ever read.
	// Override scope is a separate branch that needs no relationship.
	List(context.Context, ExamListOptions) ([]ExamSummary, error)
	// Count counts what List pages through, ignoring the cursor and limit,
	// stopping at maximum (1..MaximumListCount).
	Count(context.Context, ExamListOptions, int) (int, error)
	// CountExamActions reads the action counts of one page of exams, one
	// grouped query per count.
	CountExamActions(context.Context, ExamActionCountOptions) (map[model.ExamID]ExamActionCounts, error)
	// Archive resolves a replay first. Otherwise it locks the exam, rechecks
	// the caller's authority, rejects archived or stale state, and records the
	// archive time without deleting rows. Of concurrent new commands one
	// commits and the rest get a conflict.
	Archive(context.Context, *ExamArchive, *CommandIdempotency) (*ExamArchiveCommandResult, error)
	// Unarchive is Archive's reverse: it rejects an exam that is not
	// archived, then clears the archive time.
	Unarchive(context.Context, *ExamArchive, *CommandIdempotency) (*ExamArchiveCommandResult, error)
	// ListManagers orders by (GrantedAt, UserID) descending.
	ListManagers(context.Context, ExamManagerListOptions) ([]ExamManagerSummary, error)
	// AddManager, RemoveManager and TransferOwner lock the exam and recheck the
	// actor's authority, the exam's state and revision, and the target's
	// eligibility. A deferred constraint also keeps the owner a
	// manager.
	AddManager(context.Context, *ExamManagerMutation, *CommandIdempotency) (*ExamManagerCommandResult, error)
	RemoveManager(context.Context, *ExamManagerMutation, *CommandIdempotency) (*ExamManagerCommandResult, error)
	TransferOwner(context.Context, *ExamManagerMutation, *CommandIdempotency) (*ExamManagerCommandResult, error)
	Access(context.Context, model.ExamID, model.UserID) (*ExamAccessSnapshot, error)
	Get(context.Context, model.ExamID, model.UserID) (*ExamAuthoringSnapshot, error)
	Resolve(context.Context, model.ExamID) (*model.Exam, error)
}

// Validate checks the exam, draft and manager before they are written.
func (in ExamAuthoringCreation) Validate() error {
	if err := in.Exam.Validate(); err != nil {
		return NewErrInvalidInput("exam", "value", nil).Wrap(err)
	}
	if err := in.Draft.Validate(); err != nil {
		return NewErrInvalidInput("exam", "draft", nil).Wrap(err)
	}
	if err := in.Manager.Validate(); err != nil {
		return NewErrInvalidInput("exam", "manager", nil).Wrap(err)
	}

	return nil
}

// Validate checks filters supplied by a catalog reader.
func (o ExamListOptions) Validate() error {
	switch o.ArchiveFilter {
	case ExamArchiveActive, ExamArchiveArchived, ExamArchiveAll:
	default:
		return NewErrInvalidInput("exam", "archive_filter", nil)
	}

	if !o.AcademicUnitID.IsZero() && !o.AcademicUnitID.IsValid() {
		return NewErrInvalidInput("exam", "academic_unit_id", nil)
	}

	if o.EndsAfter.IsZero() != o.StartsBefore.IsZero() ||
		(!o.EndsAfter.IsZero() && !o.EndsAfter.Before(o.StartsBefore)) {
		return NewErrInvalidInput("exam", "sitting_interval", nil)
	}

	seenStates := make(map[model.ExamSittingState]struct{}, len(o.SittingStates))
	for _, state := range o.SittingStates {
		if !state.IsValid() {
			return NewErrInvalidInput("exam", "sitting_state", nil)
		}
		if _, exists := seenStates[state]; exists {
			return NewErrInvalidInput("exam", "sitting_state", nil)
		}

		seenStates[state] = struct{}{}
	}

	return o.validateOrder()
}

// validateOrder checks the sort and that a cursor holds that sort's keyset.
func (o ExamListOptions) validateOrder() error {
	sort := o.EffectiveSort()
	if sort != ExamListByUpdated && sort != ExamListBySitting {
		return NewErrInvalidInput("exam", "sort", nil)
	}
	if o.After == nil {
		return nil
	}
	after := o.After
	valid := after.ExamID.IsValid()
	switch sort {
	case ExamListByUpdated:
		valid = valid && !after.UpdatedAt.IsZero() && after.Sitting == (ExamSittingOrder{})
	case ExamListBySitting:
		valid = valid && after.UpdatedAt.IsZero() &&
			after.Sitting.Group >= ExamSittingOrderRunning && after.Sitting.Group <= ExamSittingOrderNone
	}
	if !valid {
		return NewErrInvalidInput("exam", "cursor", nil)
	}
	return nil
}
