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
	"io"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ResourceContent opens the exact resource selected by the attempt Store.
type ResourceContent interface {
	OpenExamResource(context.Context, model.FileRevisionID, model.FileRenditionID) (io.ReadCloser, error)
}

// DesktopBuildAssessment reports whether builds on the attempt board would be admitted now.
type DesktopBuildAssessment interface {
	AssessDesktopBuilds(context.Context, []model.DesktopBuildTuple) ([]bool, error)
}

// Dependencies supplies the stores and authorization used by attempt views.
type Dependencies struct {
	Persistence   store.ExamAttemptViewStore
	Sittings      store.ExamSittingStore
	Managers      *sitting.Service
	Auditor       *access.Auditor
	Content       ResourceContent
	DesktopBuilds DesktopBuildAssessment
	Now           func() time.Time
}

// Service serves candidate presentation and manager views and owns the node's
// shared attempt control lanes.
type Service struct {
	attempts      store.ExamAttemptViewStore
	sittings      store.ExamSittingStore
	managers      *sitting.Service
	auditor       access.MutationAuditAdapter
	content       ResourceContent
	desktopBuilds DesktopBuildAssessment
	now           func() time.Time

	liveControls     controlAdmission
	deliveryControls controlAdmission
}

// New builds the attempt read service and its node-local control lanes.
func New(deps Dependencies) (*Service, error) {
	if deps.Persistence == nil || deps.Sittings == nil || deps.Managers == nil || deps.Auditor == nil ||
		deps.Content == nil || deps.DesktopBuilds == nil || deps.Now == nil {
		return nil, errors.New("Exam Attempt view dependencies are required")
	}
	return &Service{
		attempts: deps.Persistence, sittings: deps.Sittings, managers: deps.Managers,
		auditor: deps.Auditor.MutationAudit(), content: deps.Content, desktopBuilds: deps.DesktopBuilds, now: deps.Now,
		liveControls: controlAdmission{lane: liveControlLane}, deliveryControls: controlAdmission{lane: deliveryControlLane},
	}, nil
}
