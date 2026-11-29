// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package effects

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// PublishAssistantSessionEnded delivers a session closure the environment owner committed.
func PublishAssistantSessionEnded(ctx context.Context, sittings store.ExamSittingStore, publisher realtime.Publisher,
	sittingID model.ExamSittingID, attemptID model.ExamAttemptID, candidate model.UserID, result *store.AssistantSessionEndResult,
) error {
	snapshot, err := sittings.Resolve(ctx, sittingID)
	if err != nil {
		return err
	}
	call := result.Record.Call
	event, err := realtime.NewAssistantSessionEndedEvent(snapshot.Sitting.ExamID, sittingID, attemptID, candidate,
		call.ProcessTag, call.Outcome, result.EndedAt)
	if err != nil {
		return err
	}
	return publisher.Publish(ctx, event)
}
