// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package resource

import (
	"context"
	"errors"
	"io"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Opened is a resource with an open stream of its selected rendition. The
// caller closes Body.
type Opened struct {
	Record store.ExamResourceRecord
	Body   io.ReadCloser
}

// ListExamResources requires permission to view the exam, not manage it.
func (s *Service) ListExamResources(
	ctx context.Context,
	inv invocation.Invocation,
	examID model.ExamID,
) (_ []store.ExamResourceRecord, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !examID.IsValid() {
		return nil, apperror.Invalid("exam.resource.invalid", "exam_id")
	}
	if _, err := s.authorizeExam(ctx, inv, examID, false); err != nil {
		return nil, err
	}

	items, err := s.resources.List(ctx, examID)
	if err != nil {
		return nil, storeErrors.Translate(err)
	}

	return items, nil
}

// OpenExamResource requires permission to view the exam. The caller closes
// Opened.Body.
func (s *Service) OpenExamResource(
	ctx context.Context,
	inv invocation.Invocation,
	examID model.ExamID,
	resourceID model.ExamResourceID,
) (_ Opened, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !examID.IsValid() || !resourceID.IsValid() {
		return Opened{}, apperror.Invalid("exam.resource.invalid", "identity")
	}
	if _, err := s.authorizeExam(ctx, inv, examID, false); err != nil {
		return Opened{}, err
	}
	record, err := s.resources.Get(ctx, examID, resourceID)
	if err != nil {
		return Opened{}, storeErrors.Translate(err)
	}
	body, err := s.content.OpenExamResource(ctx, record.Resource.SelectedFileRevisionID, record.Rendition.ID)
	if err != nil {
		return Opened{}, apperror.New("exam.resource.unavailable").Wrap(err)
	}
	return Opened{Record: *record, Body: body}, nil
}

// Archive is every draft resource, read once to send as a single download.
// Records are in position order.
type Archive struct {
	Records []store.ExamResourceRecord
	content FileContent
}

// Open opens a listed resource's selected content. The archive was authorized
// when it was read, so Open checks nothing again; file revisions are never
// purged while a draft or revision can select them.
func (a Archive) Open(ctx context.Context, record store.ExamResourceRecord) (io.ReadCloser, error) {
	if record.Resource == nil || record.Rendition == nil {
		return nil, errors.New("Exam Resource archive record has no content")
	}
	return a.content.OpenExamResource(ctx, record.Resource.SelectedFileRevisionID, record.Rendition.ID)
}

// ArchiveExamResources reads every draft resource for one download, with the
// permission that reading each resource needs.
func (s *Service) ArchiveExamResources(
	ctx context.Context,
	inv invocation.Invocation,
	examID model.ExamID,
) (_ Archive, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	records, err := s.ListExamResources(ctx, inv, examID)
	if err != nil {
		return Archive{}, err
	}
	for _, record := range records {
		if record.Resource == nil || record.Rendition == nil {
			return Archive{}, apperror.New("exam.resource.unavailable").Wrap(errors.New("Exam Resource Store listed a resource without content"))
		}
	}
	return Archive{Records: records, content: s.content}, nil
}
