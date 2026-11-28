// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sitting

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/exam/examnotify"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const desktopBoardPage = 200

// DesktopSetupObserver refreshes the boards that list the affected user.
type DesktopSetupObserver struct {
	sittings  store.ExamSittingStore
	publisher examnotify.Publisher
}

// NewDesktopSetupObserver builds the sitting area's post-commit observer.
func NewDesktopSetupObserver(sittings store.ExamSittingStore, publisher examnotify.Publisher) *DesktopSetupObserver {
	if sittings == nil || publisher == nil {
		return nil
	}
	return &DesktopSetupObserver{sittings: sittings, publisher: publisher}
}

// DesktopSetupChanged publishes board refetch hints for a user's Desktop setup.
func (s *DesktopSetupObserver) DesktopSetupChanged(ctx context.Context, change model.DesktopSetupChanged) {
	if s == nil {
		return
	}
	if err := publishCandidateSittingBoardsChanged(ctx, s.publisher, s.sittings, change.UserID); err != nil {
		s.publisher.Report(ctx, "manager.sitting_board.changed", err)
	}
}

// publishCandidateSittingBoardsChanged tells the managers of every sitting
// whose board lists the user that it changed, as when the user's Desktop
// registration changes. Failures are returned joined; a failed read ends the
// loop and its error comes last.
func publishCandidateSittingBoardsChanged(
	ctx context.Context,
	publisher examnotify.Publisher,
	sittings store.ExamSittingStore,
	userID model.UserID,
) error {
	var after model.ExamSittingID
	var errs []error
	for {
		targets, err := sittings.ListCandidateBoardTargets(ctx, userID, after, desktopBoardPage)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		for _, target := range targets {
			errs = append(errs, examnotify.PublishSittingBoardChanged(ctx, publisher, target.ExamID, target.SittingID))
		}
		if len(targets) < desktopBoardPage {
			return errors.Join(errs...)
		}
		after = targets[len(targets)-1].SittingID
	}
}
