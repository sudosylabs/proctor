// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AccessChangeObserver refreshes attempt projections after committed security
// changes.
type AccessChangeObserver struct {
	sittings  store.ExamSittingStore
	publisher examnotify.Publisher
}

// NewAccessChangeObserver wires the attempt area's security view hints.
func NewAccessChangeObserver(sittings store.ExamSittingStore, publisher examnotify.Publisher) *AccessChangeObserver {
	return &AccessChangeObserver{sittings: sittings, publisher: publisher}
}

// ObserveRevokedSessions finds the affected sitting boards. A revocation can
// affect a still-active suspension from a participation that already ended,
// so there may be no fresh participation-ended fact for this change.
func (s *AccessChangeObserver) ObserveRevokedSessions(ctx context.Context, change model.SessionsRevoked) {
	const operation = "session_revocation.attempt_invalidations"
	for _, fenced := range change.FencedAttempts {
		// A disconnected Participation still suspends, but the manager
		// event requires the Connection this operation closed.
		if fenced.ConnectionID.IsZero() {
			continue
		}
		event, err := realtime.NewExamAttemptPolicySuspendedEvent(fenced.ExamID, fenced.SittingID, fenced.AttemptID,
			fenced.CandidateUserID, fenced.ConnectionID, fenced.FlagID, fenced.SuspensionID, fenced.Revision, fenced.At)
		if err == nil {
			err = s.publisher.Publish(ctx, event)
		}
		if err != nil {
			s.publisher.Report(ctx, operation, err)
		}
	}
	targets, err := s.sittings.ListInvalidationTargets(ctx, store.SessionRevocationInvalidationScope{
		UserID: change.UserID, SessionIDs: change.SessionIDs,
	})
	if err != nil {
		s.publisher.Report(ctx, operation, err)
		return
	}
	for _, target := range targets {
		if err := errors.Join(
			s.publishCandidateActivity(ctx, target.CandidateUserID),
			examnotify.PublishSittingBoardChanged(ctx, s.publisher, target.ExamID, target.SittingID),
			realtime.PublishCurrentUserContextChanged(ctx, s.publisher, target.CandidateUserID),
		); err != nil {
			s.publisher.Report(ctx, operation, err)
		}
	}
}

// ObserveAuthorizationChange refreshes the candidate activity view so that
// changes to eligibility and access appear on refetch.
func (s *AccessChangeObserver) ObserveAuthorizationChange(ctx context.Context, change model.AuthorizationChanged) error {
	return s.publishCandidateActivity(ctx, change.UserID)
}

func (s *AccessChangeObserver) publishCandidateActivity(ctx context.Context, userID model.UserID) error {
	event, err := realtime.NewCandidateExamActivityChangedEvent(userID)
	if err != nil {
		return err
	}
	return s.publisher.Publish(ctx, event)
}
