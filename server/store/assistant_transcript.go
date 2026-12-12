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
	"unicode"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/model"
)

// AssistantMessageOperation is the idempotency and audit operation of a
// candidate's assistant message.
const AssistantMessageOperation = "exam.attempt.assistant.message"

// AssistantRecipe is the immutable admission copy; no credential is stored in it.
type AssistantRecipe struct {
	Policy       model.AssistantPolicy
	Provider     string
	Model        string
	DisplayName  string
	Pseudonymize bool
	Execution    bool
}

// AssistantRunAccess fences background work by both live candidate proof and
// an unguessable owner token. Lease expiry cannot be renewed retroactively.
type AssistantRunAccess struct {
	Editor     ExamAttemptWorkspaceEditorAccess
	TurnID     model.AssistantTurnID
	OwnerToken string
}

type AssistantMessageStart struct {
	AvailableProviders []string
	Access             ExamAttemptWorkspaceEditorAccess
	ConversationID     model.AssistantConversationID
	TurnID             model.AssistantTurnID
	OwnerToken         string
	Text               string
	AuditEventID       model.AuditEventID
	AuditAt            time.Time
}

// Validate checks candidate text before resolving the live attempt.
func (v AssistantMessageStart) Validate() error {
	if v.Text == "" || len(v.Text) > model.AssistantCandidateMessageMaximumBytes || !utf8.ValidString(v.Text) {
		return NewErrInvalidInput("assistant_message", "text", nil)
	}
	for _, r := range v.Text {
		if r != '\n' && r != '\r' && r != '\t' && unicode.IsControl(r) {
			return NewErrInvalidInput("assistant_message", "text", nil)
		}
	}
	return nil
}

type AssistantRunStart struct {
	RemainingInputTokens  int64
	RemainingOutputTokens int64
	Recipe                AssistantRecipe
	ConversationID        model.AssistantConversationID
	TurnID                model.AssistantTurnID
	Replayed              bool
}

// AssistantModelReservation burns allowances before a provider call. Finishing
// reconciles accurate usage; a lost owner is charged its full reservation.
type AssistantModelReservation struct {
	Access       AssistantRunAccess
	InputTokens  int64
	OutputTokens int64
}

type AssistantModelCompletion struct {
	Access AssistantRunAccess
	Usage  model.AssistantUsage
}

// AssistantRunCancel is the candidate stopping a turn. It needs no owner
// token, so any node can stop a turn another node runs: the owner loses its
// fence and stops at its next store call.
type AssistantRunCancel struct {
	AuditEventID model.AuditEventID
	AuditAt      time.Time
	Editor       ExamAttemptWorkspaceEditorAccess
	TurnID       model.AssistantTurnID
}

// AssistantCommandReservation is one run_command charged before it starts.
type AssistantCommandReservation struct {
	CallID         model.AssistantCallID
	TimeoutSeconds int64
	Access         AssistantRunAccess
}

// Validate checks the caller-supplied timeout and call ID.
func (v AssistantCommandReservation) Validate() error {
	if !v.CallID.IsValid() || v.TimeoutSeconds < 1 || v.TimeoutSeconds > 600 {
		return NewErrInvalidInput("assistant_command", "request", nil)
	}
	return nil
}

// AssistantCommandSlot names the process tag a reserved command runs under.
// The sequence is per attempt and never reused.
type AssistantCommandSlot struct {
	Tag            string
	TimeoutSeconds int64
}

type AssistantSessionReservation struct {
	Access         AssistantRunAccess
	CallID         model.AssistantCallID
	TimeoutSeconds int64
}

// Validate checks the caller-supplied timeout and call ID.
func (v AssistantSessionReservation) Validate() error {
	if !v.CallID.IsValid() || v.TimeoutSeconds < 1 || v.TimeoutSeconds > 600 {
		return NewErrInvalidInput("assistant_session", "reservation", nil)
	}
	return nil
}

type AssistantSessionSlot struct {
	Tag            string
	StartedAt      time.Time
	TimeoutSeconds int64
}

// AssistantSessionAccess fences model reads and writes by the running turn.
type AssistantSessionAccess = AssistantRunAccess

// AssistantSessionStop commits a candidate's audited stop request or a
// model's fenced tool request without releasing the process reservation.
type AssistantSessionStop struct {
	Editor       ExamAttemptWorkspaceEditorAccess
	Run          *AssistantRunAccess
	Tag          string
	AuditEventID model.AuditEventID
	AuditAt      time.Time
}

type AssistantSessionEnd struct {
	// EndedAt is the host exit time when known. A zero value uses database time.
	EndedAt              time.Time
	AuditEventID         model.AuditEventID
	AuditAt              time.Time
	EnvironmentOwner     *ExamAttemptWorkspaceEnvironmentAccess
	Editor               ExamAttemptWorkspaceEditorAccess
	Tag                  string
	Outcome              string
	ExitCode             *int
	Signal               string
	DurationMilliseconds int64
}

// AssistantSessionEndResult identifies the caller that committed the end.
type AssistantSessionEndResult struct {
	EndedAt time.Time
	Record  *model.AssistantRecord
	Changed bool
}

type AssistantSessionQuery struct {
	ReviewSubmissionID model.SubmissionID
	Tag                string
	EnvironmentOwner   *ExamAttemptWorkspaceEnvironmentAccess
	Owner              AssistantTranscriptOwnerAccess
}

// AssistantCallDecision is the candidate answering an approval request. Like
// a cancel it needs no owner token: the owner may run on another node and
// reads the decision back.
type AssistantCallDecision struct {
	AuditEventID model.AuditEventID
	AuditAt      time.Time
	Editor       ExamAttemptWorkspaceEditorAccess
	CallID       model.AssistantCallID
	Accept       bool
}

type AssistantTurnAppend struct {
	Access AssistantRunAccess
	// PendingModelUsage retries settlement with the final record if the earlier write failed.
	PendingModelUsage *model.AssistantUsage
	Turn              model.AssistantTurn
	Gap               bool
}

// Validate checks the proposed assistant record.
func (v AssistantTurnAppend) Validate() error {
	if v.Turn.Role != "assistant" || !v.Turn.Valid() ||
		(v.PendingModelUsage != nil && (!v.Turn.Final || !v.PendingModelUsage.Valid())) {
		return NewErrInvalidInput("assistant_turn", "append", nil)
	}
	return nil
}

type AssistantCallAppend struct {
	Access AssistantRunAccess
	Call   model.AssistantCall
	Gap    bool
}

// AssistantTranscriptOwnerAccess reads only the candidate's own history,
// including after submission. The owning application validates the principal.
type AssistantTranscriptOwnerAccess struct {
	AttemptID       model.ExamAttemptID
	CandidateUserID model.UserID
	SessionID       model.SessionID
	SealedOnly      bool
}

type AssistantTranscriptPage struct {
	Records      []model.AssistantRecord
	Inventory    model.AssistantInventory
	NextSequence int64
}
type AssistantTranscriptQuery struct {
	AttemptID          model.ExamAttemptID
	AfterSequence      int64
	Limit              int
	Owner              *AssistantTranscriptOwnerAccess
	ReviewSubmissionID model.SubmissionID
}

// AssistantTranscriptStore owns the append-only history and the durable run
// fence. A submission binds the inventory and records any unfinished turn in
// the same transaction, without waiting for a model or execution host.
type AssistantTranscriptStore interface {
	Start(context.Context, *AssistantMessageStart, *CommandIdempotency) (*AssistantRunStart, error)
	Renew(context.Context, AssistantRunAccess) error
	Cancel(context.Context, AssistantRunCancel) error
	ReserveCommand(context.Context, *AssistantCommandReservation) (*AssistantCommandSlot, error)
	ReserveSession(context.Context, *AssistantSessionReservation) (*AssistantSessionSlot, error)
	AdvanceSessionRead(context.Context, AssistantSessionAccess, string, uint64, bool) error
	RequestSessionStop(context.Context, AssistantSessionStop) error
	EndSession(context.Context, *AssistantSessionEnd) (*AssistantSessionEndResult, error)
	ListSessions(context.Context, AssistantSessionQuery) ([]model.AssistantSession, error)
	Decide(context.Context, AssistantCallDecision) (*model.AssistantRecord, error)
	Decision(context.Context, AssistantRunAccess, model.AssistantCallID) (string, error)
	ReserveModel(context.Context, *AssistantModelReservation) error
	CompleteModel(context.Context, *AssistantModelCompletion) (model.AssistantUsage, error)
	AppendTurn(context.Context, *AssistantTurnAppend) (*model.AssistantRecord, error)
	AppendCall(context.Context, *AssistantCallAppend) (*model.AssistantRecord, error)
	CompleteCall(context.Context, *AssistantCallAppend) (*model.AssistantRecord, error)
	ListForAttempt(context.Context, AssistantTranscriptQuery) (*AssistantTranscriptPage, error)
	Inventory(context.Context, AssistantTranscriptQuery) (model.AssistantInventory, error)
}
