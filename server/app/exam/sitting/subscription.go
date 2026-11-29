// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sitting

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
)

var subscriptionFailures = apperror.Concealment{
	Unavailable: "exam.sitting.unavailable",
	Concealed:   []apperror.Code{"exam.sitting.not_found"},
}

// Subscriptions applies the reading use cases' authority to Sitting updates.
func (s *Service) Subscriptions() []access.SubscriptionRule {
	submissionView := func(ctx context.Context, inv invocation.Invocation, id model.ExamSittingID) error {
		return subscriptionFailures.Conceal(s.AuthorizeSittingSubmissionView(ctx, inv, id))
	}

	return []access.SubscriptionRule{
		access.NewSubscriptionRule(model.ActionExamSittingView, model.ResourceExamSitting, model.ParseExamSittingID, func(
			ctx context.Context, inv invocation.Invocation, id model.ExamSittingID,
		) error {
			return subscriptionFailures.Conceal(s.AuthorizeSittingView(ctx, inv, id))
		}),
		access.NewSubscriptionRule(model.ActionSubmissionView, model.ResourceExamSitting, model.ParseExamSittingID, submissionView),
		access.NewSubscriptionRule(model.ActionExamSittingManage, model.ResourceExamSitting, model.ParseExamSittingID, func(
			ctx context.Context, inv invocation.Invocation, id model.ExamSittingID,
		) error {
			// Clip and evidence updates need both of the permissions required
			// by the reads they announce.
			if _, err := s.AuthorizeSittingManage(ctx, inv, id); err != nil {
				return subscriptionFailures.Conceal(err)
			}
			return submissionView(ctx, inv, id)
		}),
	}
}
