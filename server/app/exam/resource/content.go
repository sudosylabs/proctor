// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package resource

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type CreateCommand struct {
	ExamID                           model.ExamID
	ExpectedDraftRevision            int64
	DisplayName, DescriptionMarkdown string
	MediaType                        model.ExamResourceMediaType
	Body                             io.Reader
	Size                             int64
	ExpectedSHA256                   string
	IdempotencyKey                   string
}

type ReplaceContentCommand struct {
	ExamID                model.ExamID
	ResourceID            model.ExamResourceID
	ExpectedDraftRevision int64
	MediaType             model.ExamResourceMediaType
	Body                  io.Reader
	Size                  int64
	ExpectedSHA256        string
	IdempotencyKey        string
}

// CreateExamResource stores the upload, rejects it if its SHA-256 differs from
// ExpectedSHA256, and adds it to the draft, fenced by ExpectedDraftRevision.
func (s *Service) CreateExamResource(
	ctx context.Context,
	inv invocation.Invocation,
	command CreateCommand,
) (_ store.ExamResourceReceipt, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !command.ExamID.IsValid() ||
		command.ExpectedDraftRevision < 1 ||
		command.Body == nil ||
		command.Size < 0 ||
		command.Size > model.ExamResourceMaximumBytes ||
		!command.MediaType.IsValid() ||
		!validSHA256(command.ExpectedSHA256) {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "upload")
	}

	command.DisplayName = strings.TrimSpace(command.DisplayName)
	commandIdempotency, err := prepareResourceIdempotency(
		inv,
		idempotencyOperationAddResource,
		command.IdempotencyKey,
		command.ExamID,
		command.ExpectedDraftRevision,
		"",
		command.DisplayName,
		command.DescriptionMarkdown,
		command.MediaType,
		command.Size,
		command.ExpectedSHA256,
		nil,
	)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}

	authorization, err := s.authorizeExam(ctx, inv, command.ExamID, true)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}
	receipt, replayed, err := s.replayUpload(ctx, inv, authorization, command.ExamID, command.ExpectedDraftRevision, commandIdempotency, "add")
	if replayed || err != nil {
		return receipt, err
	}

	items, err := s.resources.List(ctx, command.ExamID)
	if err != nil {
		return store.ExamResourceReceipt{}, storeErrors.Translate(err)
	}

	position := min(len(items), model.ExamResourceMaximumCount-1)
	at := model.TimeUTC(s.now())
	principal := inv.Principal()
	resourceID, entryID, revisionID, leaseID := s.newResourceID(), s.newEntryID(), s.newRevisionID(), s.newLeaseID()
	entry, err := model.NewFileEntryForPurpose(entryID, model.FilePurposeExamResource, model.FileIndexingNone, at)
	if err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "file_entry").Wrap(err)
	}

	revision, err := model.NewFileRevision(revisionID, entryID, model.FileAvailabilityPending, model.FileIndexingNotRequired, at)
	if err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "file_revision").Wrap(err)
	}

	lease, err := model.NewUploadLease(leaseID, revisionID, principal.UserID, at, at.Add(time.Hour))
	if err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "upload_lease").Wrap(err)
	}

	resource, err := model.NewExamResource(
		resourceID,
		command.ExamID,
		entryID,
		revisionID,
		command.DisplayName,
		command.DescriptionMarkdown,
		position,
		at,
	)
	if err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "metadata").Wrap(err)
	}

	if _, err = s.resources.ReserveUpload(ctx, &store.ExamResourceUploadReservation{
		ActorUserID: principal.UserID,
		Entry:       entry,
		Revision:    revision,
		Lease:       lease,
	}); err != nil {
		return store.ExamResourceReceipt{}, storeErrors.Translate(err)
	}

	rendition, err := s.content.StoreExamResource(ctx, revisionID, command.MediaType, command.Body, command.Size, at)
	if err != nil {
		return store.ExamResourceReceipt{}, mapContentError(err)
	}

	if subtle.ConstantTimeCompare([]byte(rendition.SHA256), []byte(command.ExpectedSHA256)) != 1 {
		_ = s.content.RemoveExamResource(ctx, rendition.RevisionID, rendition.ID)
		return store.ExamResourceReceipt{}, apperror.New("exam.resource.content_invalid").Wrap(errors.New("content checksum mismatch"))
	}

	return s.finalizeUpload(ctx, inv, authorization, resource, leaseID, &rendition, command.ExpectedDraftRevision, commandIdempotency, "add")
}

// ReplaceExamResourceContent selects a new upload for an existing resource
// under the same checks and fence as CreateExamResource.
func (s *Service) ReplaceExamResourceContent(
	ctx context.Context,
	inv invocation.Invocation,
	command ReplaceContentCommand,
) (_ store.ExamResourceReceipt, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !command.ExamID.IsValid() ||
		!command.ResourceID.IsValid() ||
		command.ExpectedDraftRevision < 1 ||
		command.Body == nil ||
		command.Size < 0 ||
		command.Size > model.ExamResourceMaximumBytes ||
		!command.MediaType.IsValid() ||
		!validSHA256(command.ExpectedSHA256) {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "upload")
	}

	commandIdempotency, err := prepareResourceIdempotency(
		inv,
		idempotencyOperationReplaceResourceContent,
		command.IdempotencyKey,
		command.ExamID,
		command.ExpectedDraftRevision,
		command.ResourceID.String(),
		"",
		"",
		command.MediaType,
		command.Size,
		command.ExpectedSHA256,
		nil,
	)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}

	authorization, err := s.authorizeExam(ctx, inv, command.ExamID, true)
	if err != nil {
		return store.ExamResourceReceipt{}, err
	}
	receipt, replayed, err := s.replayUpload(ctx, inv, authorization, command.ExamID, command.ExpectedDraftRevision, commandIdempotency, "replace_content")
	if replayed || err != nil {
		return receipt, err
	}

	current, err := s.resources.Get(ctx, command.ExamID, command.ResourceID)
	if err != nil {
		return store.ExamResourceReceipt{}, storeErrors.Translate(err)
	}

	at := model.TimeUTC(s.now())
	principal := inv.Principal()
	revisionID, leaseID := s.newRevisionID(), s.newLeaseID()
	revision, err := model.NewFileRevision(
		revisionID,
		current.Resource.FileEntryID,
		model.FileAvailabilityPending,
		model.FileIndexingNotRequired,
		at,
	)
	if err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "file_revision").Wrap(err)
	}

	lease, err := model.NewUploadLease(leaseID, revisionID, principal.UserID, at, at.Add(time.Hour))
	if err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "upload_lease").Wrap(err)
	}

	if _, err = s.resources.ReserveUpload(ctx, &store.ExamResourceUploadReservation{
		ActorUserID: principal.UserID,
		EntryID:     current.Resource.FileEntryID,
		Revision:    revision,
		Lease:       lease,
		Replacement: true,
	}); err != nil {
		return store.ExamResourceReceipt{}, storeErrors.Translate(err)
	}

	rendition, err := s.content.StoreExamResource(ctx, revisionID, command.MediaType, command.Body, command.Size, at)
	if err != nil {
		return store.ExamResourceReceipt{}, mapContentError(err)
	}

	if subtle.ConstantTimeCompare([]byte(rendition.SHA256), []byte(command.ExpectedSHA256)) != 1 {
		_ = s.content.RemoveExamResource(ctx, rendition.RevisionID, rendition.ID)
		return store.ExamResourceReceipt{}, apperror.New("exam.resource.content_invalid").Wrap(errors.New("content checksum mismatch"))
	}

	updated := *current.Resource
	if _, err = updated.ReplaceContent(revisionID, at); err != nil {
		return store.ExamResourceReceipt{}, apperror.Invalid("exam.resource.invalid", "content").Wrap(err)
	}

	return s.finalizeUpload(
		ctx,
		inv,
		authorization,
		&updated,
		leaseID,
		&rendition,
		command.ExpectedDraftRevision,
		commandIdempotency,
		"replace_content",
	)
}

// replayUpload answers a submission whose key already has an outcome: with
// the committed receipt, or with the refusal when the key was used for another
// request. Its bool reports that it answered; with nothing committed under the
// key it answers nothing, and the upload goes ahead. It runs before anything is reserved or stored, so a retry
// whose reply was lost depends neither on the resource as it is now (another
// editor may have removed it since) nor on storing the bytes again. The caller
// has already authorized this submission to change the exam's resources.
func (s *Service) replayUpload(
	ctx context.Context,
	inv invocation.Invocation,
	authorization authorizationDecision,
	examID model.ExamID,
	expected int64,
	commandIdempotency *store.CommandIdempotency,
	operation string,
) (store.ExamResourceReceipt, bool, error) {
	committed, lookupErr := s.resources.Committed(ctx, commandIdempotency)
	if lookupErr == nil && !committed {
		return store.ExamResourceReceipt{}, false, nil
	}
	// A replay, and a refusal such as a key reused for another request, is
	// audited like the command itself.
	change, err := s.beginChange(ctx, inv, authorization, examID, expected, operation, map[string]any{})
	if err != nil {
		return store.ExamResourceReceipt{}, false, err
	}
	var receipt *store.ExamResourceReceipt
	if err = lookupErr; err == nil {
		receipt, err = s.resources.Replay(ctx, change, commandIdempotency)
	}
	result, err := s.finishChange(ctx, change, receipt, err)
	return result, true, err
}

func (s *Service) finalizeUpload(
	ctx context.Context,
	inv invocation.Invocation,
	authorization authorizationDecision,
	resource *model.ExamResource,
	leaseID model.UploadLeaseID,
	rendition *model.FileRendition,
	expected int64,
	commandIdempotency *store.CommandIdempotency,
	operation string,
) (store.ExamResourceReceipt, error) {
	change, err := s.beginChange(ctx, inv, authorization, resource.ExamID, expected, operation, map[string]any{
		"exam_resource_id": resource.ID.String(),
		"file_revision_id": resource.SelectedFileRevisionID.String(),
	})
	if err != nil {
		_ = s.content.RemoveExamResource(ctx, rendition.RevisionID, rendition.ID)
		return store.ExamResourceReceipt{}, err
	}
	result, err := s.resources.FinalizeUpload(ctx, &store.ExamResourceUploadFinalization{
		ExamDraftContentChange: change,
		Resource:               resource,
		LeaseID:                leaseID,
		Rendition:              rendition,
	}, commandIdempotency)
	if err == nil && result != nil && result.Replayed {
		// A submission of the same command committed while this one was
		// uploading; these bytes never became visible.
		_ = s.content.RemoveExamResource(ctx, rendition.RevisionID, rendition.ID)
	}
	return s.finishChange(ctx, change, result, err)
}

func validSHA256(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}
