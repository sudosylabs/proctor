// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package review

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
)

var subscriptionFailures = apperror.Concealment{
	Unavailable: "exam.integrity_review.unavailable",
	Concealed:   []apperror.Code{"exam.integrity_review.not_found"},
}

// Subscription uses the protected review read to admit Submission updates.
func (a SittingManagerAuthorizer) Subscription() access.SubscriptionRule {
	return access.NewSubscriptionRule(model.ActionSubmissionView, model.ResourceSubmission, model.ParseSubmissionID, func(
		ctx context.Context, inv invocation.Invocation, id model.SubmissionID,
	) error {
		return subscriptionFailures.Conceal(a.AuthorizeSubmissionView(ctx, inv, id))
	})
}
