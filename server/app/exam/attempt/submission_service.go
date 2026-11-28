// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import "github.com/sudosylabs/proctor/server/app/exam/attempt/submission"

// SubmissionService owns the attempt seal and retained access.
type SubmissionService = submission.Service

type SubmitCommand = submission.SubmitCommand
type SubmissionResult = submission.SubmissionResult
type GetSubmissionQuery = submission.GetSubmissionQuery
type ManagedSubmission = submission.ManagedSubmission
type ListSubmissionManifestQuery = submission.ListSubmissionManifestQuery
type SubmissionManifestPage = submission.SubmissionManifestPage
type OpenSubmissionFileQuery = submission.OpenSubmissionFileQuery
type ManagerEndCommand = submission.ManagerEndCommand
type AutomaticSubmissionResult = submission.AutomaticSubmissionResult
type SubmissionReceiptMail = submission.ReceiptMail
type SubmissionMailPreparation = submission.ReceiptPreparation
type PreparedSubmissionMail = submission.PreparedReceiptMail
type EnvironmentSettler = submission.EnvironmentSettler

func newSubmissionService(deps Dependencies) (*submission.Service, error) {
	return submission.New(submission.Dependencies{
		Persistence: deps.Submissions, Attempts: deps.Persistence, Sittings: deps.Sittings,
		Managers: deps.Managers.Sittings, Auditor: deps.Auditor, Publisher: deps.Publisher,
		Bindings: deps.Bindings, Content: deps.Content, Mail: deps.Mail, Settler: deps.EnvironmentSettler,
		Operational: deps.Operational, NewSubmission: deps.NewSubmission, NewReceiptCode: deps.NewReceiptCode,
		NewDomainEvent: deps.NewDomainEvent, NewJob: deps.NewJob,
	})
}
