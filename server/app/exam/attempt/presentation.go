// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"io"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/safemarkdown"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// OpenedContent is an open stream of protected bytes. The caller closes Body.
type OpenedContent struct {
	Body           io.ReadCloser
	MediaType      string
	SizeBytes      int64
	SHA256         string
	ContentVersion model.WorkspaceContentVersion
}

// Presentation is what the candidate's live attempt displays; its
// instructions are already sanitized.
type Presentation struct {
	AttemptID            model.ExamAttemptID
	SittingID            model.ExamSittingID
	ClassID              model.ClassID
	Title                string
	InstructionsMarkdown string
	Capacity             model.ExamCapacityPolicy
	RuntimeCapabilities  store.CandidateRuntimeCapabilities
	BrowserPolicy        *store.CandidateBrowserPolicy
	LiveCorrections      []model.CandidateLiveCorrection
	Resources            []Resource
}

// Resource is the candidate-visible metadata of one published exam resource.
type Resource struct {
	ResourceID          model.ExamResourceID
	DisplayName         string
	DescriptionMarkdown string
	Position            int
	MediaType           model.ExamResourceMediaType
	SizeBytes           int64
	SHA256              string
}

// GetCandidateExamPresentation requires a live attempt.
func (s *Service) GetCandidateExamPresentation(
	ctx context.Context,
	inv invocation.Invocation,
	candidateAccess participation.CandidateAccess,
) (_ Presentation, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	selector, err := attemptaccess.Candidate(inv, candidateAccess)
	if err != nil {
		return Presentation{}, err
	}

	stored, err := s.attempts.GetCandidatePresentation(ctx, selector)
	if err != nil {
		return Presentation{}, storeError(storeErrors, err)
	}

	result := Presentation{
		AttemptID:            stored.AttemptID,
		SittingID:            stored.SittingID,
		ClassID:              stored.ClassID,
		Title:                stored.Title,
		InstructionsMarkdown: safemarkdown.Sanitize(stored.InstructionsMarkdown),
		Capacity:             stored.Capacity,
		RuntimeCapabilities:  stored.RuntimeCapabilities,
		BrowserPolicy:        attemptaccess.CloneCandidateBrowserPolicy(stored.BrowserPolicy),
		LiveCorrections:      model.CloneCandidateLiveCorrections(stored.LiveCorrections),
		Resources:            make([]Resource, len(stored.Resources)),
	}
	for index, item := range stored.Resources {
		result.Resources[index] = Resource{
			ResourceID:          item.ResourceID,
			DisplayName:         item.DisplayName,
			DescriptionMarkdown: safemarkdown.Sanitize(item.DescriptionMarkdown),
			Position:            item.Position,
			MediaType:           item.MediaType,
			SizeBytes:           item.SizeBytes,
			SHA256:              item.SHA256,
		}
	}

	return result, nil
}

// OpenResourceQuery names one published resource through the candidate's
// access.
type OpenResourceQuery struct {
	Access     participation.CandidateAccess
	ResourceID model.ExamResourceID
}

// OpenCandidateExamResource opens only a resource presented to the
// candidate's live attempt.
func (s *Service) OpenCandidateExamResource(
	ctx context.Context,
	inv invocation.Invocation,
	query OpenResourceQuery,
) (_ OpenedContent, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	selector, err := attemptaccess.Candidate(inv, query.Access)
	if err != nil {
		return OpenedContent{}, err
	}
	if !query.ResourceID.IsValid() {
		return OpenedContent{}, apperror.Invalid("exam.attempt.invalid", "exam_resource_id")
	}

	resolved, err := s.attempts.ResolveCandidateResource(ctx, selector, query.ResourceID)
	if err != nil {
		return OpenedContent{}, storeError(storeErrors, err)
	}

	body, err := s.content.OpenExamResource(ctx, resolved.FileRevisionID, resolved.RenditionID)
	if err != nil {
		return OpenedContent{}, apperror.New("exam.attempt.unavailable").Wrap(err)
	}

	return OpenedContent{
		Body:      body,
		MediaType: string(resolved.Resource.MediaType),
		SizeBytes: resolved.Resource.SizeBytes,
		SHA256:    resolved.Resource.SHA256,
	}, nil
}

// GetCandidateCorrectionPresentation resolves current capabilities after an acknowledgement commits.
func (s *Service) GetCandidateCorrectionPresentation(
	ctx context.Context, inv invocation.Invocation, access participation.CandidateAccess,
) (participation.CorrectionPresentation, error) {
	presentation, err := s.GetCandidateExamPresentation(ctx, inv, access)
	return participation.CorrectionPresentation{
		AttemptID: presentation.AttemptID, SittingID: presentation.SittingID, RuntimeCapabilities: presentation.RuntimeCapabilities,
	}, err
}
