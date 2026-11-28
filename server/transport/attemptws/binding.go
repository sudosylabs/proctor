// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attemptws

import (
	"context"
	"sync/atomic"

	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/websocket"
)

type examAttemptBindingData struct {
	access          attempt.CandidateConnectionAccess
	attemptID       model.ExamAttemptID
	sittingID       model.ExamSittingID
	classID         model.ClassID
	connectionID    model.AttemptConnectionID
	participationID model.AttemptParticipationID
	generation      int64
	requestHash     [32]byte
}

const examAttemptBindingKey = "exam_attempt"

type examAttemptBinding struct {
	examAttemptBindingData
	attempts *attempt.Service
	inv      invocation.Invocation
	logger   *logging.Logger
	closed   atomic.Bool
}

func attemptBinding(c *websocket.Conn) *examAttemptBinding {
	binding, _ := c.Binding().(*examAttemptBinding)
	return binding
}

func (cmd commandSet) newBinding(c *websocket.Conn, data examAttemptBindingData) *examAttemptBinding {
	return &examAttemptBinding{
		examAttemptBindingData: data,
		attempts:               cmd.attempts,
		inv:                    c.Invocation("attempt-close"),
		logger:                 c.Logger(),
	}
}

func (*examAttemptBinding) Key() string { return examAttemptBindingKey }

func (b *examAttemptBinding) Pinned() []websocket.Subscription {
	return []websocket.Subscription{{Action: model.ActionExamSittingParticipate,
		Resource: websocket.Resource{Type: model.ResourceExamSitting, ID: b.sittingID.String()}}}
}

func (b *examAttemptBinding) Recheck(ctx context.Context) bool {
	// A disconnected socket can never transfer candidate authority to a replay.
	if b.closed.Load() || b.attempts == nil {
		return false
	}
	current, err := b.attempts.RecheckCandidateConnection(ctx, b.access)
	return err == nil && current.ParticipationID == b.participationID &&
		current.Generation == b.generation && current.SittingID == b.sittingID
}

func (b *examAttemptBinding) Close(ctx context.Context) {
	b.closed.Store(true)
	if b.attempts == nil {
		return
	}
	_, err := b.attempts.CloseExamAttemptConnection(ctx, b.inv, attempt.CloseConnectionCommand{
		AttemptID:    b.attemptID,
		SittingID:    b.sittingID,
		ClassID:      b.classID,
		ConnectionID: b.connectionID,
		Reason:       model.AttemptConnectionCloseTransport,
	})
	if err != nil && b.logger != nil {
		b.logger.WarnContext(ctx, "Exam Attempt connection close failed", logging.Err(err))
	}
}
