// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// PreviewUsage is the sealed, descriptive usage of one guest port.
type PreviewUsage struct {
	Port        int
	Connections int64
	BytesIn     int64
	BytesOut    int64
	FirstUsedAt time.Time
	LastUsedAt  time.Time
}

// AttemptEnvironmentDesired is what the attempt's facts ask of its environment.
type AttemptEnvironmentDesired string

const (
	// AttemptEnvironmentDesiredRunning asks for a running machine: the
	// candidate's participation is active and the sitting is not paused.
	AttemptEnvironmentDesiredRunning AttemptEnvironmentDesired = "running"
	// AttemptEnvironmentDesiredFrozen asks for a machine whose processes are
	// stopped but kept: the candidate is away or the sitting is paused.
	AttemptEnvironmentDesiredFrozen AttemptEnvironmentDesired = "frozen"
	// AttemptEnvironmentDesiredEnded asks for no machine: the attempt is
	// sealed. Ended is final.
	AttemptEnvironmentDesiredEnded AttemptEnvironmentDesired = "ended"
)

func (d AttemptEnvironmentDesired) IsValid() bool {
	return d == AttemptEnvironmentDesiredRunning || d == AttemptEnvironmentDesiredFrozen || d == AttemptEnvironmentDesiredEnded
}

// AttemptEnvironmentState is what the owner last made of an environment.
type AttemptEnvironmentState string

const (
	// AttemptEnvironmentPending has no machine yet.
	AttemptEnvironmentPending AttemptEnvironmentState = "pending"
	// AttemptEnvironmentCreating has a machine being restored and projected.
	AttemptEnvironmentCreating AttemptEnvironmentState = "creating"
	// AttemptEnvironmentRunning has a running machine.
	AttemptEnvironmentRunning AttemptEnvironmentState = "running"
	// AttemptEnvironmentFrozen has a machine whose processes are stopped.
	AttemptEnvironmentFrozen AttemptEnvironmentState = "frozen"
	// AttemptEnvironmentSuspended has a machine saved to disk after a long
	// freeze.
	AttemptEnvironmentSuspended AttemptEnvironmentState = "suspended"
	// AttemptEnvironmentWaitingCapacity has no machine because no host can
	// take one now.
	AttemptEnvironmentWaitingCapacity AttemptEnvironmentState = "waiting_capacity"
	// AttemptEnvironmentLost had its machine lost; a new incarnation follows.
	AttemptEnvironmentLost AttemptEnvironmentState = "lost"
	// AttemptEnvironmentEnded has had its machine revoked. Ended is final.
	AttemptEnvironmentEnded AttemptEnvironmentState = "ended"
)

func (s AttemptEnvironmentState) IsValid() bool {
	switch s {
	case AttemptEnvironmentPending, AttemptEnvironmentCreating, AttemptEnvironmentRunning, AttemptEnvironmentFrozen,
		AttemptEnvironmentSuspended, AttemptEnvironmentWaitingCapacity, AttemptEnvironmentLost, AttemptEnvironmentEnded:
		return true
	default:
		return false
	}
}

// AttemptEnvironment is the execution environment of one attempt whose exam
// revision enables execution. It belongs to the attempt, not a participation:
// a disconnect freezes it and a reconnect thaws it. Its profile is copied in,
// so retiring the profile later changes nothing. One owner node acts on it at
// a time, under a fenced runtime lease.
type AttemptEnvironment struct {
	AttemptID ExamAttemptID
	SittingID ExamSittingID
	ProfileID EnvironmentProfileID
	Image     string
	Resources EnvironmentResources
	Network   EnvironmentNetwork
	// IdleWindow is how long the environment may stay frozen before it is
	// suspended.
	IdleWindow time.Duration
	// Terminals is the most terminals the candidate may open at once.
	Terminals   int
	RecordInput bool
	Preview     PreviewPolicy

	Desired AttemptEnvironmentDesired
	// Generation is the newest participation generation the environment has
	// heard of; a fact from an older one changes nothing.
	Generation int64
	// SettleRequested counts the settles asked of the environment before a
	// seal. A settle is pending while SettleCompleted is behind it.
	// SettleRequestedAt is when the last of them was asked: its budget
	// counts from then.
	SettleRequested        int64
	SettleRequestedAt      time.Time
	ClosingSettleRequested bool
	// ReplaceBefore is the incarnation a manager's replacement asked for:
	// while Incarnation is below it, the owner replaces the machine.
	ReplaceBefore int64

	AttemptEnvironmentProgress

	// Revision fences the owner's writes.
	Revision  int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// AttemptEnvironmentProgress is the part of an environment its owner writes:
// the machine it runs and how far it has brought it. The rest of the row is
// what the attempt asks of the owner, which others write while it works.
type AttemptEnvironmentProgress struct {
	State AttemptEnvironmentState
	// Incarnation counts machines: each replacement of a lost one raises it.
	Incarnation int64

	// Host, GrantID and Epoch name the current machine, all empty while
	// there is none.
	HostRevision int64
	Host         string
	GrantID      string
	Epoch        string
	// Seed is the digest of the execution seed the current machine was
	// created from, or empty when it started without one. Every Ensure of
	// the machine names the same seed.
	Seed string
	// ControlFence is the execution host's fence revision the owner last
	// applied to the machine.
	ControlFence int64
	// ProjectionCursor is the workspace cursor the machine holds.
	ProjectionCursor int64
	// ObservationCursor and ProcessCursor are the machine's observation and
	// process log positions the owner acknowledged.
	ObservationCursor int64
	ProcessCursor     int64
	// ProjectedVersions is the content version of every file the machine
	// holds at ProjectionCursor, so another owner can continue projecting
	// the journal where this one stopped.
	ProjectedVersions map[AttemptWorkspaceEntryID]WorkspaceContentVersion
	// EvidenceSequence is the last sequence the current incarnation gave one
	// of its own evidence records: gaps, overwritten and refused changes.
	EvidenceSequence int64
	// WaitingSince is when the current wait for capacity began, or zero.
	WaitingSince time.Time
	// SettleCompleted is the last settle the owner finished. The store also
	// raises it, for a settle that outlasted its budget.
	SettleCompleted int64
	// SyncPaths is the latest sync status of each guest path the owner did not
	// store, oldest first, at most AttemptEnvironmentSyncPathsMaximum. A path the
	// workspace holds is synced and not listed. It is derived from harvests and
	// is not authoritative.
	SyncPaths []AttemptEnvironmentSyncPath
}

// Clone copies the progress with maps and slices of its own.
func (p AttemptEnvironmentProgress) Clone() AttemptEnvironmentProgress {
	p.ProjectedVersions, p.SyncPaths = maps.Clone(p.ProjectedVersions), slices.Clone(p.SyncPaths)
	return p
}

// Equal reports whether both describe the same progress.
func (p AttemptEnvironmentProgress) Equal(other AttemptEnvironmentProgress) bool {
	return p.State == other.State && p.Incarnation == other.Incarnation &&
		p.HostRevision == other.HostRevision && p.Host == other.Host && p.GrantID == other.GrantID &&
		p.Epoch == other.Epoch && p.Seed == other.Seed && p.ControlFence == other.ControlFence &&
		p.ProjectionCursor == other.ProjectionCursor && p.ObservationCursor == other.ObservationCursor &&
		p.ProcessCursor == other.ProcessCursor && maps.Equal(p.ProjectedVersions, other.ProjectedVersions) &&
		p.EvidenceSequence == other.EvidenceSequence && p.WaitingSince.Equal(other.WaitingSince) &&
		p.SettleCompleted == other.SettleCompleted && slices.Equal(p.SyncPaths, other.SyncPaths)
}

// Validate checks the environment's fields and bounds.
func (e *AttemptEnvironment) Validate() error {
	const where = "AttemptEnvironment.Validate"
	switch {
	case e == nil || !e.AttemptID.IsValid() || !e.SittingID.IsValid() || !e.ProfileID.IsValid():
		return invalidModelError(where, "attempt_environment", "id", "requires an Attempt, Sitting and profile", "")
	case !environmentProfileImagePattern.MatchString(e.Image) || !e.Resources.Valid() || !e.Network.IsValid():
		return invalidModelError(where, "attempt_environment", "profile", "copies a valid profile", "")
	case e.IdleWindow < EnvironmentProfileMinimumIdleWindow || e.IdleWindow > EnvironmentProfileMaximumIdleWindow:
		return invalidModelError(where, "attempt_environment", "idle_window", "is out of bounds", "")
	case e.Terminals < 1 || e.Terminals > EnvironmentProfileMaximumTerminals:
		return invalidModelError(where, "attempt_environment", "terminals", "must be from 1 to 8", "")
	case !e.Desired.IsValid() || !e.State.IsValid():
		return invalidModelError(where, "attempt_environment", "state", "is unknown", "")
	case e.Generation < 1 || e.Incarnation < 0 || e.Revision < 1:
		return invalidModelError(where, "attempt_environment", "counters", "are out of bounds", "")
	case (e.GrantID == "") != (e.Host == "") || (e.GrantID == "") != (e.Epoch == ""):
		return invalidModelError(where, "attempt_environment", "grant", "names a host, grant and epoch together", "")
	case e.GrantID != "" && (!IsValidAttemptEnvironmentGrantID(e.GrantID) || !IsValidAttemptEnvironmentEpoch(e.Epoch)):
		return invalidModelError(where, "attempt_environment", "grant", "is not an opaque grant and epoch", "")
	case e.Seed != "" && (e.GrantID == "" || !validLowerSHA256(e.Seed)):
		return invalidModelError(where, "attempt_environment", "seed", "is a digest named only with a grant", "")
	case e.ControlFence < 0 || e.ProjectionCursor < 0 || e.ObservationCursor < 0 || e.ProcessCursor < 0 ||
		e.EvidenceSequence < 0:
		return invalidModelError(where, "attempt_environment", "cursors", "cannot be negative", "")
	case e.ReplaceBefore < 0 || e.ReplaceBefore > e.Incarnation+1:
		return invalidModelError(where, "attempt_environment", "replace_before", "asks at most for the next incarnation", "")
	case e.SettleCompleted < 0 || e.SettleRequested < e.SettleCompleted || (e.SettleRequested > 0) == e.SettleRequestedAt.IsZero():
		return invalidModelError(where, "attempt_environment", "settle", "completes only what was requested, when it was asked", "")
	case !validSyncPaths(e.SyncPaths):
		return invalidModelError(where, "attempt_environment", "sync_paths", "lists distinct, bounded path statuses", "")
	case !validProjectedVersions(e.ProjectedVersions):
		return invalidModelError(where, "attempt_environment", "projected_versions", "names valid files and versions", "")
	case e.CreatedAt.IsZero() || e.UpdatedAt.Before(e.CreatedAt):
		return invalidModelError(where, "attempt_environment", "times", "are out of order", "")
	}
	return e.Preview.Validate()
}

func validProjectedVersions(versions map[AttemptWorkspaceEntryID]WorkspaceContentVersion) bool {
	if len(versions) > AttemptWorkspaceMaximumEntries {
		return false
	}
	for entryID, version := range versions {
		if !entryID.IsValid() || !version.IsValid() {
			return false
		}
	}
	return true
}

// AttemptEnvironmentSyncStatus says why a guest path is not in the attempt
// workspace.
type AttemptEnvironmentSyncStatus string

const (
	// AttemptEnvironmentPathIgnored stays on the machine: an ignore rule,
	// or the default patterns, keep it there.
	AttemptEnvironmentPathIgnored AttemptEnvironmentSyncStatus = "ignored"
	// AttemptEnvironmentPathRefused was refused by the workspace, for example over
	// a quota, or lost a conflict to a newer workspace version.
	AttemptEnvironmentPathRefused AttemptEnvironmentSyncStatus = "refused"
)

func (s AttemptEnvironmentSyncStatus) IsValid() bool {
	return s == AttemptEnvironmentPathIgnored || s == AttemptEnvironmentPathRefused
}

// What ignored a path, recorded as the reason of an ignored sync path.
const (
	// AttemptEnvironmentIgnoredByDefault means the default patterns applied,
	// because the workspace has no ignore file or it does not parse.
	AttemptEnvironmentIgnoredByDefault = "default"
	// AttemptEnvironmentIgnoredByFile means a pattern in the workspace's
	// .proctorignore matched.
	AttemptEnvironmentIgnoredByFile = ".proctorignore"
	// AttemptEnvironmentIgnoredByParent means the path is under a directory the
	// workspace does not hold.
	AttemptEnvironmentIgnoredByParent = "parent_not_synced"
)

const (
	// AttemptEnvironmentSyncPathsMaximum bounds the paths an environment
	// keeps a status for; the oldest go first.
	AttemptEnvironmentSyncPathsMaximum = 256
	// AttemptEnvironmentSyncReasonMaximumBytes bounds one reason, in bytes.
	AttemptEnvironmentSyncReasonMaximumBytes = 128
)

// AttemptEnvironmentSyncPath is the sync status of one guest path: ignored
// with what ignored it, or refused with the workspace's public code.
type AttemptEnvironmentSyncPath struct {
	Path   string
	Status AttemptEnvironmentSyncStatus
	Reason string
}

// Valid reports whether the path is a bounded relative path with a known
// status and a reason token.
func (p AttemptEnvironmentSyncPath) Valid() bool {
	return validSyncPathName(p.Path) && p.Status.IsValid() && validSyncReason(p.Reason)
}

func validSyncPathName(name string) bool {
	return name != "" && len(name) <= AttemptWorkspaceMaximumPathBytes && utf8.ValidString(name) &&
		!strings.ContainsRune(name, 0) && !strings.HasPrefix(name, "/")
}

func validSyncReason(reason string) bool {
	if reason == "" || len(reason) > AttemptEnvironmentSyncReasonMaximumBytes {
		return false
	}
	for index := 0; index < len(reason); index++ {
		c := reason[index]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validSyncPaths(paths []AttemptEnvironmentSyncPath) bool {
	if len(paths) > AttemptEnvironmentSyncPathsMaximum {
		return false
	}
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		if !path.Valid() || seen[path.Path] {
			return false
		}
		seen[path.Path] = true
	}
	return true
}

// NoteSyncPath records the latest status of a guest path the owner did not
// store, dropping the oldest past the bound. A path too long for the
// workspace keeps no status.
func (e *AttemptEnvironment) NoteSyncPath(path AttemptEnvironmentSyncPath) {
	if !path.Valid() {
		return
	}
	e.clearSyncPath(path.Path, false)
	e.SyncPaths = append(e.SyncPaths, path)
	if excess := len(e.SyncPaths) - AttemptEnvironmentSyncPathsMaximum; excess > 0 {
		e.SyncPaths = append([]AttemptEnvironmentSyncPath(nil), e.SyncPaths[excess:]...)
	}
}

// ClearSyncPath forgets the status of name, which is stored or gone, and of
// every path under it.
func (e *AttemptEnvironment) ClearSyncPath(name string) {
	e.clearSyncPath(name, true)
}

func (e *AttemptEnvironment) clearSyncPath(name string, descendants bool) {
	kept := e.SyncPaths[:0:0]
	for _, path := range e.SyncPaths {
		if path.Path == name || (descendants && strings.HasPrefix(path.Path, name+"/")) {
			continue
		}
		kept = append(kept, path)
	}
	if len(kept) == 0 {
		kept = nil
	}
	e.SyncPaths = kept
}

// Usable reports whether the candidate may reach the environment now: the
// attempt still wants it running and the owner observed it running. Callers
// that hold an earlier sighting also compare its grant, epoch or generation.
func (e *AttemptEnvironment) Usable() bool {
	return e.Desired == AttemptEnvironmentDesiredRunning && e.State == AttemptEnvironmentRunning
}

// Done reports whether nothing is left to do: the attempt is sealed and its
// machine revoked.
func (e *AttemptEnvironment) Done() bool {
	return e.Desired == AttemptEnvironmentDesiredEnded && e.State == AttemptEnvironmentEnded
}

// AttemptEnvironmentFactKind names an attempt or sitting fact that changes
// what an environment should be.
type AttemptEnvironmentFactKind string

const (
	AttemptEnvironmentFactParticipationStarted AttemptEnvironmentFactKind = "participation_started"
	AttemptEnvironmentFactParticipationEnded   AttemptEnvironmentFactKind = "participation_ended"
	AttemptEnvironmentFactSittingPaused        AttemptEnvironmentFactKind = "sitting_paused"
	AttemptEnvironmentFactSittingResumed       AttemptEnvironmentFactKind = "sitting_resumed"
	AttemptEnvironmentFactSittingClosing       AttemptEnvironmentFactKind = "sitting_closing"
	AttemptEnvironmentFactSubmitted            AttemptEnvironmentFactKind = "submitted"
)

// AttemptEnvironmentFact is one committed fact for environments. Attempt
// facts name the attempt; sitting facts name only the sitting.
type AttemptEnvironmentFact struct {
	Kind       AttemptEnvironmentFactKind
	AttemptID  ExamAttemptID
	SittingID  ExamSittingID
	RevisionID ExamRevisionID
	Generation int64
	Reason     AttemptParticipationEndReason
	OccurredAt time.Time
}

// AttemptEnvironmentFact returns the environment fact a domain event
// carries for an environment subscription.
func (e *DomainEvent) AttemptEnvironmentFact() (AttemptEnvironmentFact, error) {
	if err := e.Validate(); err != nil {
		return AttemptEnvironmentFact{}, err
	}
	fact := AttemptEnvironmentFact{OccurredAt: e.OccurredAt}
	switch e.Topic {
	case DomainEventTopicExamAttemptSubmitted:
		var data examAttemptSubmittedData
		decodeStrictDomainEventData(e.Data, &data)
		fact.Kind, fact.AttemptID, fact.SittingID = AttemptEnvironmentFactSubmitted, data.AttemptID, data.SittingID
	case DomainEventTopicExamAttemptParticipationStarted:
		var data AttemptParticipationEventData
		decodeStrictDomainEventData(e.Data, &data)
		fact.Kind, fact.AttemptID, fact.SittingID = AttemptEnvironmentFactParticipationStarted, data.AttemptID, data.SittingID
		fact.RevisionID, fact.Generation = data.ExamRevisionID, data.Generation
	case DomainEventTopicExamAttemptParticipationEnded:
		var data examAttemptParticipationEndedData
		decodeStrictDomainEventData(e.Data, &data)
		fact.Kind, fact.AttemptID, fact.SittingID = AttemptEnvironmentFactParticipationEnded, data.AttemptID, data.SittingID
		fact.RevisionID, fact.Generation, fact.Reason = data.ExamRevisionID, data.Generation, data.Reason
	case DomainEventTopicExamSittingPaused, DomainEventTopicExamSittingResumed, DomainEventTopicExamSittingClosing:
		var data examSittingData
		decodeStrictDomainEventData(e.Data, &data)
		fact.SittingID = data.SittingID
		fact.Kind = map[DomainEventTopic]AttemptEnvironmentFactKind{
			DomainEventTopicExamSittingPaused:  AttemptEnvironmentFactSittingPaused,
			DomainEventTopicExamSittingResumed: AttemptEnvironmentFactSittingResumed,
			DomainEventTopicExamSittingClosing: AttemptEnvironmentFactSittingClosing,
		}[e.Topic]
	default:
		return AttemptEnvironmentFact{}, invalidModelError(
			"DomainEvent.AttemptEnvironmentFact", "domain_event", "topic", "topic does not carry an environment fact", "",
		)
	}
	return fact, nil
}

// SealsTheAttempt reports whether a participation that ended for this reason
// ended with the attempt's submission.
func (r AttemptParticipationEndReason) SealsTheAttempt() bool {
	return r == AttemptParticipationEndSubmitted || r == AttemptParticipationEndManagerEnded ||
		r == AttemptParticipationEndSittingClosed
}

// AttemptEnvironmentAuthority is the committed lifecycle of the Attempt
// served by an environment. Generation names its latest Participation.
type AttemptEnvironmentAuthority struct {
	Attempt       ExamAttemptState
	Participation AttemptParticipationState
	Generation    int64
	Sitting       ExamSittingState
}

func (a AttemptEnvironmentAuthority) Desired() AttemptEnvironmentDesired {
	if a.Attempt.IsTerminal() {
		return AttemptEnvironmentDesiredEnded
	}
	if a.Participation != AttemptParticipationActive || a.Sitting != ExamSittingOpen {
		return AttemptEnvironmentDesiredFrozen
	}
	return AttemptEnvironmentDesiredRunning
}

// Reconcile records what is desired and requests one settle as the Sitting
// enters closing. An ended environment cannot be reopened.
func (e *AttemptEnvironment) Reconcile(authority AttemptEnvironmentAuthority, at time.Time) bool {
	if e.Desired == AttemptEnvironmentDesiredEnded {
		return false
	}
	desired := authority.Desired()
	settle := authority.Sitting == ExamSittingClosing &&
		desired != AttemptEnvironmentDesiredEnded && !e.ClosingSettleRequested
	if e.Desired == desired && e.Generation == authority.Generation && !settle {
		return false
	}
	e.Desired, e.Generation = desired, authority.Generation
	e.touch(at)
	if settle {
		e.ClosingSettleRequested = true
		e.SettleRequested++
		e.SettleRequestedAt = e.UpdatedAt
	}
	return true
}

// ReplacePending reports whether a manager asked to replace the current
// machine and the owner has not yet.
func (e *AttemptEnvironment) ReplacePending() bool {
	return e.Incarnation < e.ReplaceBefore
}

// SettlePending reports whether a settle was asked and not yet finished.
func (e *AttemptEnvironment) SettlePending() bool {
	return e.SettleCompleted < e.SettleRequested
}

// RequestSettle asks for one more settle and returns its number. An ended
// environment has nothing left to settle and returns zero.
func (e *AttemptEnvironment) RequestSettle(at time.Time) int64 {
	if e.Desired == AttemptEnvironmentDesiredEnded {
		return 0
	}
	e.SettleRequested++
	e.touch(at)
	e.SettleRequestedAt = e.UpdatedAt
	return e.SettleRequested
}

func (e *AttemptEnvironment) touch(at time.Time) {
	e.Revision++
	e.UpdatedAt = TimeUTC(at)
	if e.UpdatedAt.Before(e.CreatedAt) {
		e.UpdatedAt = e.CreatedAt
	}
}

const (
	// AttemptEnvironmentGrantIDMaximumBytes bounds the opaque execution
	// environment grant identity.
	AttemptEnvironmentGrantIDMaximumBytes = 64
	// AttemptEnvironmentEpochMaximumBytes bounds the opaque grant epoch.
	AttemptEnvironmentEpochMaximumBytes = 128
)

// AttemptEnvironmentGrantID is the stable identity used on every placement retry.
func AttemptEnvironmentGrantID(id ExamAttemptID, incarnation int64) string {
	return id.String() + "." + strconv.FormatInt(incarnation, 10)
}

// ParseAttemptEnvironmentGrantID accepts only canonical identities that
// placement could have issued. Other host workloads can use opaque IDs.
func ParseAttemptEnvironmentGrantID(value string) (ExamAttemptID, int64, bool) {
	raw, generation, found := strings.Cut(value, ".")
	id := ExamAttemptID(raw)
	if !found || !id.IsValid() || len(value) > AttemptEnvironmentGrantIDMaximumBytes {
		return "", 0, false
	}
	incarnation, err := strconv.ParseInt(generation, 10, 64)
	if err != nil || incarnation < 0 || AttemptEnvironmentGrantID(id, incarnation) != value {
		return "", 0, false
	}
	return id, incarnation, true
}

// IsValidAttemptEnvironmentGrantID reports whether value is a grant identity
// of 1..64 bytes drawn from [A-Za-z0-9._:-].
func IsValidAttemptEnvironmentGrantID(value string) bool {
	return validEnvironmentToken(value, AttemptEnvironmentGrantIDMaximumBytes)
}

// IsValidAttemptEnvironmentEpoch reports whether value is a grant epoch of
// 1..128 bytes drawn from [A-Za-z0-9._:-].
func IsValidAttemptEnvironmentEpoch(value string) bool {
	return validEnvironmentToken(value, AttemptEnvironmentEpochMaximumBytes)
}

func validEnvironmentToken(value string, maximum int) bool {
	if len(value) == 0 || len(value) > maximum {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}
