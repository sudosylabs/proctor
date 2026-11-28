// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package submission

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attempteffects"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

// publishAttemptSubmitted unbinds the submitting connection last, after the
// submission facts and invalidations.
func (s *Service) publishAttemptSubmitted(ctx context.Context, result SubmissionResult) error {
	publishErr, constructionErr := s.publishSubmittedFacts(ctx, result)
	if constructionErr != nil {
		return constructionErr
	}

	return errors.Join(publishErr, attempteffects.PublishOperationalInvalidations(
		ctx, s.publisher,
		result.ExamID,
		result.SittingID,
		result.CandidateUserID,
	), s.bindings.Unbind(ctx, attempteffects.ConnectionBindingKey, result.ConnectionID.String()))
}

// publishSubmittedFacts publishes to managers first. constructionErr reports
// an event that could not be built, in which case nothing was published.
func (s *Service) publishSubmittedFacts(ctx context.Context,
	result SubmissionResult,
) (publishErr, constructionErr error) {
	managerEvent, err := realtime.NewExamAttemptSubmittedEvent(
		result.ExamID,
		result.SittingID,
		result.Receipt.AttemptID,
		result.CandidateUserID,
		result.Receipt.SubmissionID,
		result.Receipt.WorkspaceCursor,
		result.Receipt.ManifestDigest,
		result.Receipt.AssistantTranscriptDigest,
		result.Provenance,
		result.Receipt.SubmittedAt,
	)
	if err != nil {
		return nil, err
	}

	candidateEvent, err := realtime.NewCandidateExamAttemptSubmittedEvent(
		result.ExamID,
		result.SittingID,
		result.Receipt.AttemptID,
		result.CandidateUserID,
		result.Receipt.SubmissionID,
		result.Receipt.WorkspaceCursor,
		result.Receipt.ManifestDigest,
		result.Receipt.AssistantTranscriptDigest,
		result.Provenance,
		result.Receipt.SubmittedAt,
	)
	if err != nil {
		return nil, err
	}

	submissionsEvent, err := realtime.NewSittingSubmissionsChangedEvent(result.ExamID, result.SittingID)
	if err != nil {
		return nil, err
	}

	return errors.Join(s.publisher.Publish(ctx, managerEvent), s.publisher.Publish(ctx, candidateEvent),
		s.publisher.PublishExamChange(ctx, submissionsEvent, result.ExamID)), nil
}

// publishAttemptSealedForSittingClose unbinds the connection the seal closed
// last, after every fact and invalidation.
func (s *Service) publishAttemptSealedForSittingClose(ctx context.Context, result AutomaticSubmissionResult) error {
	publishErr, constructionErr := s.publishSubmittedFacts(ctx, result.SubmissionResult)
	if constructionErr != nil {
		return constructionErr
	}

	if result.ConnectionClosed {
		connectionEvent, eventErr := realtime.NewExamAttemptConnectionClosedEvent(
			result.ExamID,
			result.SittingID,
			result.Receipt.AttemptID,
			result.CandidateUserID,
			result.ConnectionID,
			model.AttemptConnectionCloseSittingClosed,
			result.Receipt.SubmittedAt,
		)
		if eventErr != nil {
			return eventErr
		}

		publishErr = errors.Join(publishErr, s.publisher.Publish(ctx, connectionEvent))
	}

	return errors.Join(publishErr, attempteffects.PublishOperationalInvalidations(
		ctx, s.publisher,
		result.ExamID,
		result.SittingID,
		result.CandidateUserID,
	), s.bindings.Unbind(ctx, attempteffects.ConnectionBindingKey, result.ConnectionID.String()))
}
