// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integrity

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

// PublishFocusLossEvaluated publishes only the recorded discrepancy and a
// sitting board invalidation for a late report against a sealed submission.
func (s *Service) PublishFocusLossEvaluated(ctx context.Context, result FocusLossEvaluation) error {
	if result.DiscrepancyRecorded {
		event, err := realtime.NewExamIntegrityDiscrepancyRecordedEvent(
			result.SubmissionID,
			result.SittingID,
			result.AttemptID,
			result.CandidateUserID,
			result.DiscrepancyID,
			result.ReceivedAt,
		)
		if err != nil {
			return err
		}

		return errors.Join(s.publisher.Publish(ctx, event),
			examnotify.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID))
	}

	effects := attempteffects.Outcome{
		ExamID:          result.ExamID,
		SittingID:       result.SittingID,
		AttemptID:       result.AttemptID,
		CandidateUserID: result.CandidateUserID,
		At:              result.ReceivedAt,
		Warning:         result.CandidateWarningCreated,
		EvidenceChanged: result.FlagCreated || result.ManagerNotificationRequired || result.GapDetected,
		Invalidate: func() error {
			var joined error
			if result.GapDetected || result.FlagCreated || result.SuspensionCreated {
				joined = examnotify.PublishSittingBoardChanged(ctx, s.publisher, result.ExamID, result.SittingID)
			}
			if result.SuspensionCreated {
				joined = errors.Join(joined, attempteffects.PublishCandidateActivityChanged(ctx, s.publisher, result.CandidateUserID))
			}
			return joined
		},
	}
	if result.ConnectionClosed {
		effects.ClosedConnection = &result.Connection
	}
	if result.ManagerNotificationRequired {
		effects.Flagged = &attempteffects.FlagNotice{
			FlagID:           result.Flag.ID,
			Kind:             model.IntegrityPolicyFocusLoss,
			Outcome:          result.PolicyOutcome,
			RetainedEvidence: result.RetainedEvidenceCount,
			EvidenceOverflow: result.EvidenceOverflowCount,
		}
	}
	if result.SuspensionCreated {
		effects.Suspension = &attempteffects.SuspensionNotice{
			ConnectionID:    result.Connection.ID,
			FlagID:          result.Flag.ID,
			Suspension:      result.Suspension,
			AttemptRevision: result.Attempt.Revision,
		}
	}

	return s.effects.Publish(ctx, effects)
}
