// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"

	"github.com/sudosylabs/proctor/server/model"
)

// ExamResourceRecord is one draft resource with its selected rendition.
// Storage keys and upload leases never leave persistence.
type ExamResourceRecord struct {
	Resource      *model.ExamResource
	Rendition     *model.FileRendition
	DraftRevision int64
}

// Consistent reports whether both Resource and Rendition are present.
func (r *ExamResourceRecord) Consistent() bool {
	return !(r == nil ||
		r.Resource == nil ||
		r.Rendition == nil)
}

// ExamResourceUploadReservation stages the file of an upload, before anything
// is known about whether the exam will accept it.
type ExamResourceUploadReservation struct {
	ActorUserID model.UserID
	Entry       *model.FileEntry
	EntryID     model.FileEntryID
	Revision    *model.FileRevision
	Lease       *model.UploadLease
	Replacement bool
}

// ExamResourceUploadFinalization selects an uploaded file for Resource. It adds
// the resource to the draft if the draft does not have it.
type ExamResourceUploadFinalization struct {
	ExamDraftContentChange
	Resource  *model.ExamResource
	LeaseID   model.UploadLeaseID
	Rendition *model.FileRendition
}

// ExamResourceMetadataUpdate leaves a nil field as it is.
type ExamResourceMetadataUpdate struct {
	ExamDraftContentChange
	ResourceID          model.ExamResourceID
	DisplayName         *string
	DescriptionMarkdown *string
}

// ExamResourceContentRestore selects again the file a published revision
// froze for an active resource.
type ExamResourceContentRestore struct {
	ExamDraftContentChange
	ResourceID     model.ExamResourceID
	FromRevisionID model.ExamRevisionID
}

type ExamResourceReorder struct {
	ExamDraftContentChange
	ResourceIDs []model.ExamResourceID
}

type ExamResourceRemoval struct {
	ExamDraftContentChange
	ResourceID model.ExamResourceID
}

// ExamResourceReceipt is what one resource command did to the draft: the
// resource it was about, the draft revision it left and whether it changed
// anything. Changed is false when the draft already said what was submitted,
// and then the revision is the one the command expected.
//
// A replay returns the receipt of the submission that committed first,
// whatever has happened to the draft since. A receipt describes no resource
// content: reading that needs the authority to view the exam, which changing
// it does not imply, and current content beside a past revision would describe
// a draft that never existed.
type ExamResourceReceipt struct {
	// ResourceID is zero for Reorder, which is about all of them.
	ResourceID    model.ExamResourceID
	DraftRevision int64
	Changed       bool
	Replayed      bool
}

// ExamResourceStore persists draft resources, uploaded in two phases.
// ReserveUpload stores only pending file metadata and deliberately ignores the
// exam and draft. FinalizeUpload rechecks the active exam, draft
// revision, the caller's authority, lease, purpose and rendition, then
// atomically publishes the file revision, selects it, advances the draft and
// completes the audit. The other mutations recheck the same things.
// RestoreContent selects the file revision a published revision froze for
// the resource; it refuses a resource that revision lacks.
//
// Committed and Replay let an upload find its committed outcome before it
// reserves or stores anything, so a retry depends neither on the resource as
// it is now (it may have been removed since) nor on storing the bytes again.
// Committed waits for a submission of the same command that is committing,
// and refuses a key reused for a different request. A submission still
// uploading holds nothing, so two submitted together both upload; the second
// to finalize finds the first's outcome there and replays it. Replay returns the committed
// receipt and completes this submission's audit as its replay; with nothing
// committed under the key it is a conflict.
type ExamResourceStore interface {
	Committed(context.Context, *CommandIdempotency) (bool, error)
	Replay(context.Context, ExamDraftContentChange, *CommandIdempotency) (*ExamResourceReceipt, error)
	ReserveUpload(context.Context, *ExamResourceUploadReservation) (*FileUpload, error)
	FinalizeUpload(context.Context, *ExamResourceUploadFinalization, *CommandIdempotency) (*ExamResourceReceipt, error)
	List(context.Context, model.ExamID) ([]ExamResourceRecord, error)
	Get(context.Context, model.ExamID, model.ExamResourceID) (*ExamResourceRecord, error)
	UpdateMetadata(context.Context, *ExamResourceMetadataUpdate, *CommandIdempotency) (*ExamResourceReceipt, error)
	RestoreContent(context.Context, *ExamResourceContentRestore, *CommandIdempotency) (*ExamResourceReceipt, error)
	Reorder(context.Context, *ExamResourceReorder, *CommandIdempotency) (*ExamResourceReceipt, error)
	Remove(context.Context, *ExamResourceRemoval, *CommandIdempotency) (*ExamResourceReceipt, error)
}

// Validate checks the IDs in the proposed resource order.
func (in ExamResourceReorder) Validate() error {
	seen := map[model.ExamResourceID]bool{}
	for _, id := range in.ResourceIDs {
		if !id.IsValid() || seen[id] {
			return NewErrInvalidInput("exam_resource", "resource_ids", nil)
		}

		seen[id] = true
	}

	return nil
}
