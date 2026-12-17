// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// ExamCopyReservation reserves a copy of an exam before its bytes are
// written: the new exam with its draft and owner as manager, invisible to
// every exam read until CommitCopy, and a staged Starter Workspace object for
// each file to copy. Nothing is reserved for the Resources here; their
// uploads are reserved through ExamResourceStore.ReserveUpload. A reservation
// never committed lapses at CopyingUntil, and the file purge job removes its
// objects and then the exam.
type ExamCopyReservation struct {
	Exam           *model.Exam
	Draft          *model.ExamDraft
	Manager        *model.ExamManager
	CopyingUntil   time.Time
	StarterObjects []*model.StarterWorkspaceObject
}

// ExamCopyResource is one Resource of the copy, with the upload its bytes
// were written to.
type ExamCopyResource struct {
	Resource  *model.ExamResource
	LeaseID   model.UploadLeaseID
	Rendition *model.FileRendition
}

// ExamCopyStarterEntry is one Starter Workspace entry of the copy. A file
// names the staged object its bytes were written to and their content.
type ExamCopyStarterEntry struct {
	Entry          *model.StarterWorkspaceEntry
	ContentVersion model.WorkspaceContentVersion
	MediaType      string
	SizeBytes      int64
	SHA256         string
}

// ExamCopyCommit makes a reserved copy real, if the source's draft is still at
// the revision whose bytes were copied. It takes the authority to manage the
// source and to create an exam in the copy's unit, both held by one principal,
// and completes an audit for each.
type ExamCopyCommit struct {
	SourceExamID                model.ExamID
	SourceAuthority             ExamAuthority
	ExpectedSourceDraftRevision int64
	ExamID                      model.ExamID
	CreationAction              model.Action
	Resources                   []ExamCopyResource
	StarterEntries              []ExamCopyStarterEntry
	CreateAuditEventID          model.AuditEventID
	SourceAuditEventID          model.AuditEventID
}

// CreationAuthority is the authority to create the copy in its unit.
func (c *ExamCopyCommit) CreationAuthority() ExamCreationAuthority {
	return ExamCreationAuthority{Principal: c.SourceAuthority.Principal, Action: c.CreationAction}
}

// ExamCopyReplay names the two audit attempts of an authorized replay.
type ExamCopyReplay struct {
	SourceExamID       model.ExamID
	CreateAuditEventID model.AuditEventID
	SourceAuditEventID model.AuditEventID
}
