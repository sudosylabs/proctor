// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

const (
	ExamAttemptHelpRequestOperation = "exam.attempt.help.request"
	ExamAttemptHelpAnswerOperation  = "exam.attempt.help.answer"
)

// ExamAttemptHelpRequestCreation is a candidate asking for help through the
// live participation the proof names. The store reads the limit from the attempt's revision,
// never from the caller. AuditEvent is a prepared attempt the store inserts
// in the same transaction.
type ExamAttemptHelpRequestCreation struct {
	Access     CandidateAttemptProof
	RequestID  model.HelpRequestID
	AuditEvent *model.AuditEvent
}

// ExamAttemptHelpRequestResult is a committed or replayed request, with how
// many of the attempt's requests are used and the limit.
type ExamAttemptHelpRequestResult struct {
	ExamID               model.ExamID
	SittingID            model.ExamSittingID
	ClassID              model.ClassID
	CandidateUserID      model.UserID
	Request              model.HelpRequest
	Limit                int
	MutationAuditEventID model.AuditEventID
	Replayed             bool
}

// ConsistentWith reports whether the result is a valid waiting-or-answered
// request of the given attempt that fits its limit.
func (r *ExamAttemptHelpRequestResult) ConsistentWith(attemptID model.ExamAttemptID) bool {
	return r != nil &&
		r.ExamID.IsValid() && r.SittingID.IsValid() && r.ClassID.IsValid() && r.CandidateUserID.IsValid() &&
		r.Request.AttemptID == attemptID &&
		r.Request.Validate() == nil &&
		r.Limit >= r.Request.Sequence
}

// ExamAttemptHelpAnswer is a manager acknowledging or disregarding a waiting
// request. AuditEventID is an attempt the store completes.
type ExamAttemptHelpAnswer struct {
	ExamID          model.ExamID
	SittingID       model.ExamSittingID
	AttemptID       model.ExamAttemptID
	RequestID       model.HelpRequestID
	State           model.HelpRequestState
	ActorUserID     model.UserID
	ManagerOverride bool
	AuditEventID    model.AuditEventID
	AuditAt         time.Time
}

// ExamAttemptHelpAnswerResult is a committed or replayed answer.
type ExamAttemptHelpAnswerResult struct {
	ExamID          model.ExamID
	SittingID       model.ExamSittingID
	ClassID         model.ClassID
	CandidateUserID model.UserID
	Request         model.HelpRequest
	Replayed        bool
}

// ConsistentWith reports whether the result is the commanded request,
// answered as commanded by the actor.
func (r *ExamAttemptHelpAnswerResult) ConsistentWith(input *ExamAttemptHelpAnswer) bool {
	return r != nil && input != nil &&
		r.ExamID == input.ExamID && r.SittingID == input.SittingID && r.ClassID.IsValid() && r.CandidateUserID.IsValid() &&
		r.Request.ID == input.RequestID && r.Request.AttemptID == input.AttemptID &&
		r.Request.State == input.State && r.Request.AnsweredByUserID == input.ActorUserID &&
		r.Request.Validate() == nil
}

// ExamAttemptHelpSummary is how an attempt has used its help requests against
// the limit its admission revision set. Waiting is set only while the attempt
// is not yet submitted; LastAnswer is the most recent answered request.
type ExamAttemptHelpSummary struct {
	Limit      int
	Used       int
	Waiting    *model.HelpRequest
	LastAnswer *model.HelpRequest
}
