// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package workspace

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/realtime"
)

// publishWorkspaceChanged publishes once per batch. The event carries journal
// cursors only, never a path or content.
func (s *Service) publishWorkspaceChanged(ctx context.Context, result WorkspaceBatchResult) error {
	first, last := result.Changes[0], result.Changes[len(result.Changes)-1]
	event, err := realtime.NewCandidateExamAttemptWorkspaceChangedEvent(
		result.ExamID,
		result.SittingID,
		result.AttemptID,
		result.CandidateUserID,
		first.Cursor,
		last.Cursor,
		last.ChangedAt,
	)
	if err != nil {
		return err
	}

	return s.publisher.Publish(ctx, event)
}
