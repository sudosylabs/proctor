// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
)

var subscriptionFailures = apperror.Concealment{
	Unavailable: "exam.unavailable",
	Concealed:   []apperror.Code{"exam.not_found"},
}

// Subscription authorizes subscriptions to an Exam using the same view
// decision as the corresponding read.
func (a *Authoring) Subscription() access.SubscriptionRule {
	return access.NewSubscriptionRule(model.ActionExamView, model.ResourceExam, model.ParseExamID, func(
		ctx context.Context, inv invocation.Invocation, id model.ExamID,
	) error {
		return subscriptionFailures.Conceal(a.AuthorizeExamView(ctx, inv, id))
	})
}
