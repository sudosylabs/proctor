// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package examnotify sends refetch hints for exam views.
package examnotify

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
)

const examCountsWindow = 5 * time.Second

// Publisher is used by exam views whose changes also affect the exam counts.
type Publisher interface {
	realtime.Publisher
	PublishExamChange(context.Context, realtime.Event, model.ExamID) error
}

// Changes delivers immediate hints and coalesces count refreshes per exam.
type Changes struct {
	realtime.Publisher
	counts *realtime.ThrottledPublisher
}

// NewChanges constructs the shared throttle for one node's exam changes.
func NewChanges(publisher realtime.Publisher) (*Changes, error) {
	counts, err := realtime.NewThrottledPublisher(publisher, examCountsWindow, nil, nil)
	if err != nil {
		return nil, err
	}
	return &Changes{Publisher: publisher, counts: counts}, nil
}

// Close drains pending count hints.
func (s *Changes) Close(ctx context.Context) error { return s.counts.Close(ctx) }

// PublishExamChange follows a board or submissions hint with coalesced counts.
func (s *Changes) PublishExamChange(ctx context.Context, event realtime.Event, examID model.ExamID) error {
	if err := s.Publish(ctx, event); err != nil {
		return err
	}
	if examID.IsZero() {
		return nil
	}
	counts, err := realtime.NewExamCountsChangedEvent(examID)
	if err == nil {
		err = s.counts.Publish(ctx, examID.String(), counts.Name, counts)
	}
	if err != nil {
		s.Report(ctx, "exam_counts_changed", err)
	}
	return nil
}
