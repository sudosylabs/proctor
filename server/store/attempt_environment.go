// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// AttemptRuntimeLease is one node's fenced claim to own one attempt's
// runtime. Fence grows with every claim of the attempt, so a write carrying
// an older fence is refused.
type AttemptRuntimeLease struct {
	AttemptID model.ExamAttemptID
	NodeID    string
	Fence     int64
	ExpiresAt time.Time
}

// ErrAttemptRuntimeLeaseLost reports that a lease expired or was taken by
// another node; its holder must stop acting on the attempt.
var ErrAttemptRuntimeLeaseLost = errors.New("attempt runtime lease lost")

// AttemptRuntimeLeaseClaim asks for one attempt's lease for NodeID, held
// for Lifetime from the database's now.
type AttemptRuntimeLeaseClaim struct {
	AttemptID model.ExamAttemptID
	NodeID    string
	Lifetime  time.Duration
}

// AttemptRuntimeLeaseAvailableClaim asks for up to Limit leases of attempts
// whose environment is not done and whose lease is free.
type AttemptRuntimeLeaseAvailableClaim struct {
	NodeID   string
	Lifetime time.Duration
	Limit    int
}

// AttemptRuntimeLeaseRenewal extends Lease, held by its exact node and
// fence, to Lifetime from the database's now.
type AttemptRuntimeLeaseRenewal struct {
	Lease    AttemptRuntimeLease
	Lifetime time.Duration
}

// AttemptRuntimeLeaseRelease gives back Lease, held by its exact node and
// fence.
type AttemptRuntimeLeaseRelease struct {
	Lease AttemptRuntimeLease
}

// AttemptRuntimeLeaseStore holds the runtime leases. Every decision uses
// PostgreSQL's clock.
//
// Claim takes the attempt's lease when nobody holds it unexpired, with the
// next fence, and otherwise returns nil. ClaimAvailable claims up to the
// limit of attempts whose environment is not done and whose lease is free.
// Renew extends the exact node and fence, or fails with
// ErrAttemptRuntimeLeaseLost once the lease was released or taken over. An
// expired lease that no other node has taken renews. Release deletes the exact node and fence; a
// lease already lost releases nothing.
type AttemptRuntimeLeaseStore interface {
	Claim(context.Context, *AttemptRuntimeLeaseClaim) (*AttemptRuntimeLease, error)
	ClaimAvailable(context.Context, *AttemptRuntimeLeaseAvailableClaim) ([]AttemptRuntimeLease, error)
	Renew(context.Context, *AttemptRuntimeLeaseRenewal) (*AttemptRuntimeLease, error)
	Release(context.Context, *AttemptRuntimeLeaseRelease) error
}

// AttemptEnvironmentFactResult is the environment a fact left, and whether
// the fact changed it. Environment is nil when the fact named an attempt
// whose exam revision does not enable execution. Changed lists every
// environment a sitting fact changed. PendingSettles lists unchanged
// environments still waiting for the wake after a closing transaction.
type AttemptEnvironmentFactResult struct {
	Environment    *model.AttemptEnvironment
	Changed        []model.ExamAttemptID
	PendingSettles []model.ExamAttemptID
}

// AttemptEnvironmentOwnerSave is what an owner writes back: the whole owner
// state of the environment it holds, fenced by its lease and by the
// revision it read. Desired, the profile copy and Generation are the facts',
// never the owner's, and are not taken from Environment.
type AttemptEnvironmentOwnerSave struct {
	Lease            AttemptRuntimeLease
	ExpectedRevision int64
	Environment      model.AttemptEnvironment
	// Retiring names the prior grant, including a lost placement that
	// never reached the running state. It commits with the new incarnation.
	Retiring *RetiredExecutionGrant
}

// RetiredExecutionGrant pins a superseded grant to its original host settings
// until a node confirms revocation. No active owner lease is needed to retry.
type RetiredExecutionGrant struct {
	AttemptID    model.ExamAttemptID
	Incarnation  int64
	Host         string
	HostRevision int64
	GrantID      string
}

// MaximumObservedGrants bounds a single inventory reconciliation statement.
const MaximumObservedGrants = 128

// ObservedExecutionGrants is one batch from a configured host. The host
// can report unrelated workloads and grants still being placed.
type ObservedExecutionGrants struct {
	Host         string
	HostRevision int64
	GrantIDs     []string
}

// PreviewUsage is what one preview connection moved between From and To.
// Opened counts the connection itself, once, on its first span.
type PreviewUsage struct {
	AttemptID model.ExamAttemptID
	Port      int
	Opened    bool
	BytesIn   int64
	BytesOut  int64
	From, To  time.Time
}

// Valid reports whether u names a preview port and a forward span.
func (u *PreviewUsage) Valid() bool {
	return u != nil && u.AttemptID.IsValid() && u.Port >= 1024 && u.Port <= 65535 && u.BytesIn >= 0 &&
		u.BytesOut >= 0 && !u.From.IsZero() && !u.To.Before(u.From)
}

// AttemptEnvironmentStore holds attempt environments.
//
// ApplyFact applies one committed attempt or sitting fact, idempotently and
// in any order:
//   - participation started creates the environment at the first admission
//     of a revision whose execution policy is enabled, copying its profile,
//     and asks for running unless the sitting is paused;
//   - participation ended asks for frozen, or for ended when it ended with
//     the submission;
//   - a sitting pause freezes, and a resume asks for running, every
//     environment of the sitting whose participation is active;
//   - a submission asks for ended;
//   - a closing sitting asks every environment of the sitting to settle;
//   - a fact for a generation older than the environment's changes nothing,
//     and nothing moves an ended environment back.
//
// SaveOwner writes an owner's state when its lease is the attempt's current
// unexpired one (otherwise ErrAttemptRuntimeLeaseLost) and the revision is
// the one it read (otherwise the conflict attempt_environment_revision). It
// returns the saved environment with the next revision. An owner completes
// only settles that were asked, and never undoes one.
//
// Replace records a manager's replacement under command idempotency and
// completes its audit: the environment of another incarnation conflicts with
// attempt_environment_incarnation, an ended one with
// attempt_environment_ended, and an attempt without one is not found. Asking
// again for the same incarnation changes nothing.
//
// RequestSettle asks the attempt's environment for one more settle and
// returns its number, or zero when the attempt has no environment or it has
// ended. RecordSettleIncomplete gives up on settle number Settle when the
// owner has not finished it: it records an execution.gap {"gap":
// "settle_incomplete"} by the current incarnation's settle stream and marks
// the settle complete, so the seal goes ahead. It changes nothing when that
// settle is already complete or the attempt has its submission.
type AttemptEnvironmentStore interface {
	// AddPreviewUsage adds what one connection moved over a span. After the
	// seal it adds only a span that began at or before it, until the late
	// window closes, and conflicts on submission_sealed otherwise.
	AddPreviewUsage(ctx context.Context, usage *PreviewUsage) error
	ListPreviewUsage(ctx context.Context, submissionID model.SubmissionID) ([]model.PreviewUsage, error)
	ApplyFact(context.Context, model.AttemptEnvironmentFact) (*AttemptEnvironmentFactResult, error)
	Get(context.Context, model.ExamAttemptID) (*model.AttemptEnvironment, error)
	SaveOwner(context.Context, *AttemptEnvironmentOwnerSave) (*model.AttemptEnvironment, error)
	// QueueSupersededGrants queues older incarnations and copies of the
	// current grant on hosts other than its committed owner. After teardown
	// it queues every reported copy of the current grant.
	QueueSupersededGrants(context.Context, *ObservedExecutionGrants) error
	// ClaimRetiredGrants reserves a bounded batch for one minute. Unconfirmed
	// grants are automatically eligible again after a crash or a failed call.
	ClaimRetiredGrants(context.Context) ([]RetiredExecutionGrant, error)
	ConfirmGrantRevoked(context.Context, RetiredExecutionGrant) error
	RequestSettle(context.Context, model.ExamAttemptID) (int64, error)
	RecordSettleIncomplete(context.Context, *AttemptEnvironmentSettleGap) error
	Replace(context.Context, *AttemptEnvironmentReplacement, *CommandIdempotency) (*AttemptEnvironmentReplacementResult, error)
	// AttemptSeedFiles lists the starter entries of the attempt's admission
	// revision, the files an execution seed for its machines holds.
	AttemptSeedFiles(context.Context, model.ExamAttemptID) ([]ExecutionSeedFile, error)
	// RevisionSeedFiles lists one sealed revision's starter entries.
	RevisionSeedFiles(context.Context, model.ExamRevisionID) ([]ExecutionSeedFile, error)
	// ListSeedRevisions lists the revisions whose seeds hosts keep: those of
	// sittings that can still admit or resume an attempt, and the admission
	// revisions of environments that have not ended.
	ListSeedRevisions(context.Context) ([]model.ExamRevisionID, error)
}

// ExecutionSeedFile is one starter entry of a sealed revision. Entries are
// listed by path in byte order, so a directory precedes what it holds.
// Directories have no object, size or digest.
type ExecutionSeedFile struct {
	Path     string
	Kind     model.StarterWorkspaceEntryKind
	ObjectID model.StarterWorkspaceObjectID
	Size     int64
	SHA256   string
}

// AttemptEnvironmentReplaceOperation is the command operation of a manager's
// environment replacement.
const AttemptEnvironmentReplaceOperation = "exam.attempt.environment.replace"

// AttemptEnvironmentReplacement asks the owner to replace the machine of
// incarnation ExpectedIncarnation with a new one built from the workspace.
// The actor must manage the sitting (or hold its override) and not be the
// candidate, and the sitting must not be closing or closed.
type AttemptEnvironmentReplacement struct {
	ExamID              model.ExamID
	SittingID           model.ExamSittingID
	AttemptID           model.ExamAttemptID
	ActorUserID         model.UserID
	ManagerOverride     bool
	ExpectedIncarnation int64
	AuditEventID        model.AuditEventID
	AuditAt             time.Time
}

// AttemptEnvironmentReplacementResult is the environment after the request.
// ReplaceBefore is the incarnation the owner moves to; Replayed reports an
// exact command replay.
type AttemptEnvironmentReplacementResult struct {
	Environment   *model.AttemptEnvironment
	ReplaceBefore int64
	Replayed      bool
}

// AttemptEnvironmentSettleGap names the settle a seal stopped waiting for.
// EvidenceID is the proposed identity of the gap record.
type AttemptEnvironmentSettleGap struct {
	AttemptID  model.ExamAttemptID
	Settle     int64
	EvidenceID model.IntegrityEvidenceID
	ObservedAt time.Time
}
