// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestPublicationPublishesAfterCurrentManagerAuthorizationAndSuppressesReplayEffect(t *testing.T) {
	t.Parallel()
	f := newAuthoringFixture(t)
	f.persistence.actorIsManager = true
	f.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: f.unitID}}
	revisions := &revisionStoreFake{}
	publisher := &realtimetest.Publisher{}
	service, err := NewPublication(PublicationDependencies{
		Persistence:       revisions,
		Access:            f.persistence,
		Memberships:       f.memberships,
		Content:           &revisionContentFake{},
		Authorizer:        f.access.Authorizer,
		Auditor:           f.access.Auditor,
		Publisher:         publisher,
		Now:               fixedPublicationTime,
		NewID:             model.NewExamRevisionID,
		InstitutionOrigin: "https://institution.example",
	})
	require.NoError(t, err)
	command := PublishRevisionCommand{ExamID: f.examID, ExpectedDraftRevision: 3, IdempotencyKey: "test-key"}
	got, err := service.PublishExamRevision(context.Background(), f.inv, command)
	require.NoError(t, err)
	require.Equal(t, []string{decided(model.ActionExamPublish, f.examResource(), model.AuditStatusSuccess)}, f.decisions(), "publication input=%#v result=%#v", revisions.input, got)
	require.NotNil(t, revisions.input, "publication input=%#v result=%#v effects", revisions.input, got)
	require.Equal(t, store.ExamAuthority{Principal: f.inv.Principal(), Action: model.ActionExamPublish}, revisions.input.Authority)
	require.Equal(t, revisions.summary.ID, got.ID, "publication input=%#v result=%#v effects", revisions.input, got)
	published, eventErr := realtime.NewExamRevisionPublishedEvent(got.ID, f.examID, got.Number, got.PolicyDigest, got.Kind, got.PublishedAt)
	require.NoError(t, eventErr)
	// Contract: a fresh publication publishes exactly the Revision's published
	// fact, and the replay below adds nothing to it.
	require.Equal(t, []realtimetest.Call{{Method: realtimetest.Publish, Event: published}}, publisher.Calls())
	assertStoreIdempotency(t, revisions.idempotency, f.userID, idempotencyOperationPublishRevision, "test-key",
		fmt.Sprintf(`{"exam_id":%q,"expected_draft_revision":3}`, f.examID))
	revisions.replayed = true
	_, err = service.PublishExamRevision(context.Background(), f.inv, command)
	require.NoError(t, err)
	require.Equal(t, []realtimetest.Call{{Method: realtimetest.Publish, Event: published}}, publisher.Calls(), "replay republished effect")
}

func TestPublicationUsesOverrideForNonManager(t *testing.T) {
	t.Parallel()
	f := newAuthoringFixture(t)
	revisions := &revisionStoreFake{}
	service, err := NewPublication(PublicationDependencies{
		Persistence:       revisions,
		Access:            f.persistence,
		Memberships:       f.memberships,
		Content:           &revisionContentFake{},
		Authorizer:        f.access.Authorizer,
		Auditor:           f.access.Auditor,
		Publisher:         &realtimetest.Publisher{},
		Now:               fixedPublicationTime,
		NewID:             model.NewExamRevisionID,
		InstitutionOrigin: "https://institution.example",
	})
	require.NoError(t, err)
	_, err = service.PublishExamRevision(context.Background(), f.inv, PublishRevisionCommand{ExamID: f.examID, ExpectedDraftRevision: 1, IdempotencyKey: "test-key"})
	require.NoError(t, err)
	require.Equal(t, []string{decided(model.ActionExamPublishOverride, f.examResource(), model.AuditStatusSuccess)}, f.decisions(), "override input=%#v", revisions.input)
	require.Equal(t, model.ActionExamPublishOverride, revisions.input.Authority.Action)
}

func TestPublicationMapsCapacityConflict(t *testing.T) {
	t.Parallel()
	f := newAuthoringFixture(t)
	f.persistence.actorIsManager = true
	f.memberships.items = []*model.AcademicUnitMember{{AcademicUnitID: f.unitID}}
	revisions := &revisionStoreFake{err: store.NewErrConflict("exam_revision", "exam_revision_capacity", nil)}
	service, err := NewPublication(PublicationDependencies{
		Persistence:       revisions,
		Access:            f.persistence,
		Memberships:       f.memberships,
		Content:           &revisionContentFake{},
		Authorizer:        f.access.Authorizer,
		Auditor:           f.access.Auditor,
		Publisher:         &realtimetest.Publisher{},
		Now:               fixedPublicationTime,
		NewID:             model.NewExamRevisionID,
		InstitutionOrigin: "https://institution.example",
	})
	require.NoError(t, err)
	_, err = service.PublishExamRevision(context.Background(), f.inv,
		PublishRevisionCommand{ExamID: f.examID, ExpectedDraftRevision: 3, IdempotencyKey: "test-key"})
	var fault *apperror.Error
	require.ErrorAs(t, err, &fault)
	require.Equal(t, "exam.revision.capacity_exceeded", fault.Code())
}

func fixedPublicationTime() time.Time { return time.Date(2026, 8, 15, 8, 0, 0, 0, time.UTC) }

type revisionStoreFake struct {
	store.ExamRevisionStore
	input       *store.ExamRevisionPublication
	idempotency *store.CommandIdempotency
	replayed    bool
	summary     store.ExamRevisionSummary
	err         error
	check       *store.ExamPublicationCheckResult
	checkInput  *store.ExamPublicationCheck
	// snapshot is the Revision GetSnapshot serves; snapshotRead records
	// that it was asked.
	snapshot     *model.ExamRevision
	snapshotRead bool
}

func (f *revisionStoreFake) Publish(_ context.Context, input *store.ExamRevisionPublication, command *store.CommandIdempotency) (*store.ExamRevisionPublicationResult, error) {
	f.input, f.idempotency = input, command
	if f.err != nil {
		return nil, f.err
	}
	if !f.summary.ID.IsValid() {
		f.summary = store.ExamRevisionSummary{ID: input.RevisionID, ExamID: input.ExamID, Number: 1, SourceDraftRevision: input.ExpectedDraftRevision,
			Title: "Exam", PolicySchemaVersion: 1, PolicyDigest: string(make([]byte, 64)), StarterWorkspaceDigest: string(make([]byte, 64)),
			ContentDigest: string(make([]byte, 64)), PublishedByUserID: input.Authority.UserID(), PublishedAt: fixedPublicationTime(), Kind: model.ExamRevisionPublicationStandard}
	}
	return &store.ExamRevisionPublicationResult{Revision: &f.summary, ExamRevision: 2, DraftRevision: input.ExpectedDraftRevision + 1, Replayed: f.replayed}, nil
}
