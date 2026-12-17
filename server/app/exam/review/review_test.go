// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package review

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/mailtest"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

type reviewFixture struct {
	service     *Service
	inv         invocation.Invocation
	persistence *reviewStoreFake
	// control is the real authorizer and auditor. The caller manages the
	// Exam and holds the Submission actions at its Academic Unit, so the real
	// Sitting service decides for them as it does for a current manager.
	control   *accesstest.Fixture
	publisher *realtimetest.Publisher
	// renders records the result-release notices the real mail composer
	// rendered.
	renders *mailtest.Renders
	userID  model.UserID
	// unrelated leaves the caller without a part in managing the Exam.
	unrelated bool
	// candidateID made the Submission; the caller is another User, so the
	// real authorizer does not deny them as its candidate.
	candidateID  model.UserID
	submissionID model.SubmissionID
	reviewID     model.SubmissionReviewID
	flagID       model.IntegrityFlagID
	attemptID    model.ExamAttemptID
	examID       model.ExamID
	sittingID    model.ExamSittingID
	revisionID   model.ExamRevisionID
	unitID       model.AcademicUnitID
	at           time.Time
}

// reviewCandidateRevision is the candidate's User revision, which a prepared
// release notice is fenced on.
const reviewCandidateRevision = 2

func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	return newReviewFixtureWith(t, model.ActionSubmissionView, model.ActionSubmissionReview, model.ActionSubmissionRelease)
}

// newReviewFixtureWith grants the caller actions in the Exam's unit instead.
func newReviewFixtureWith(t *testing.T, actions ...model.Action) *reviewFixture {
	t.Helper()
	f := &reviewFixture{userID: model.NewUserID(), candidateID: model.NewUserID(), submissionID: model.NewSubmissionID(), reviewID: model.NewSubmissionReviewID(),
		flagID: model.NewIntegrityFlagID(), attemptID: model.NewExamAttemptID(), at: time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)}
	f.examID, f.sittingID, f.revisionID, f.unitID = model.NewExamID(), model.NewExamSittingID(), model.NewExamRevisionID(), model.NewAcademicUnitID()
	f.persistence = &reviewStoreFake{f: f}
	f.control = accesstest.New(t, accesstest.Options{
		Grants: []accesstest.Grant{{UserID: f.userID, ScopeType: model.RoleScopeAcademicUnit, ScopeID: f.unitID.String(),
			Actions: actions}},
		Submissions: reviewSubmissionsFake{f: f},
		Sittings:    reviewSittingStoreFake{f: f},
		Exams:       reviewExamAccessFake{f: f},
		Now:         func() time.Time { return f.at },
	})
	f.publisher = &realtimetest.Publisher{}
	sittings := reviewSittingStoreFake{f: f}
	var renderer *mail.TemplateRenderer
	renderer, f.renders = mailtest.NewRecordingRenderer(t, nil)
	composer, err := mail.NewComposer(mail.ComposerDependencies{Renderer: renderer, Sender: &reviewMailSenderFake{enabled: true}, Sealer: reviewMailSealer(t)})
	require.NoError(t, err)
	scheduleComposer, err := mail.NewSittingComposer(mail.SittingComposerDependencies{Renderer: mailtest.NewRenderer(t),
		Sender: &reviewMailSenderFake{}, Now: func() time.Time { return f.at }})
	require.NoError(t, err)
	sittingService, err := sitting.New(sitting.Dependencies{
		Persistence: sittings, Access: reviewExamAccessFake{f: f}, Memberships: reviewMembershipsFake{f: f},
		Authorizer: f.control.Authorizer, Auditor: f.control.Auditor, Publisher: &realtimetest.Publisher{},
		Jobs: reviewLifecycleJobsFake{},
		Mail: sitting.ScheduleMail{Composer: scheduleComposer, Revisions: reviewRevisionsFake{f: f}, Classes: reviewClassesFake{}},
		Now:  func() time.Time { return f.at }, NewID: model.NewExamSittingID,
	})
	require.NoError(t, err)
	service, err := New(Dependencies{Persistence: f.persistence,
		Authorizer: SittingManagerAuthorizer{Reviews: f.persistence, Sittings: sittingService, Audit: f.control.Auditor},
		Auditor:    f.control.Auditor,
		Publisher:  f.publisher,
		Mail: ResultReleaseMail{Composer: composer, Users: reviewUsersFake{f: f}, Sittings: sittings,
			Revisions: reviewRevisionsFake{f: f}},
		Now:         func() time.Time { return f.at },
		NewReviewID: model.NewSubmissionReviewID, NewDecisionID: model.NewIntegrityReviewDecisionID})
	require.NoError(t, err)
	f.service = service
	f.inv = invocation.New(model.Principal{UserID: f.userID, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
		ClientType: model.SessionClientWeb, AuthenticatedAt: f.at}, model.RequestMetadata{})
	return f
}

type reviewStoreFake struct {
	f                *reviewFixture
	lists            []store.SubmissionListOptions
	listed           []store.SubmissionListItem
	releases         []*store.ExamIntegrityReviewRelease
	liveReads        int
	decision         *store.ExamIntegrityReviewDecisionMutation
	replayed         bool
	mode             string
	student          *model.StudentResult
	release          *store.ExamIntegrityReviewRelease
	reopen           *store.ExamIntegrityReviewReopen
	reopenErr        error
	draft            *store.ExamIntegrityReviewDraftMutation
	idempotency      *store.CommandIdempotency
	prepareErr       error
	beforeRelease    func()
	listErr          error
	completeBatchErr error
	batchCompletions []*store.ExamResultReleaseBatchCompletion
	batchAuditID     model.AuditEventID
	batches          map[[32]byte]reviewBatchFake
}

type reviewBatchFake struct {
	fingerprint [32]byte
	items       []store.ExamResultReleaseBatchItem
}

func (f *reviewStoreFake) ClaimResultReleaseBatch(ctx context.Context, start *store.ExamResultReleaseBatchStart, command *store.CommandIdempotency) (*store.ExamResultReleaseBatchClaim, error) {
	if saved, ok := f.batches[command.KeyDigest]; ok {
		if saved.fingerprint != command.Fingerprint {
			return nil, &store.ErrIdempotencyConflict{}
		}
		return &store.ExamResultReleaseBatchClaim{Items: saved.items}, nil
	}
	audit, err := f.f.control.Audits.Save(ctx, start.Audit)
	if err != nil {
		return nil, err
	}
	f.batchAuditID = audit.ID
	ids := start.SubmissionIDs
	if start.AllFinalized {
		for _, row := range f.listed {
			if row.Review != nil && row.Review.State == model.SubmissionReviewFinalized &&
				row.Review.ReleaseState == model.SubmissionReviewWithheld {
				ids = append(ids, row.SubmissionID)
			}
		}
	}
	return &store.ExamResultReleaseBatchClaim{Token: model.NewID(), SubmissionIDs: ids}, nil
}

func (f *reviewStoreFake) CompleteResultReleaseBatch(ctx context.Context, completion *store.ExamResultReleaseBatchCompletion, command *store.CommandIdempotency) error {
	f.batchCompletions = append(f.batchCompletions, completion)
	if f.completeBatchErr != nil && len(f.batchCompletions) == 1 {
		return f.completeBatchErr
	}
	if completion.Failed {
		_, err := f.f.control.Audits.Complete(ctx, &store.AuditCompletion{
			ID: f.batchAuditID, Status: model.AuditStatusFail, ErrorCode: "exam.integrity_review.unavailable", UpdateAt: f.f.at,
		})
		return err
	}
	if f.batches == nil {
		f.batches = make(map[[32]byte]reviewBatchFake)
	}
	f.batches[command.KeyDigest] = reviewBatchFake{fingerprint: command.Fingerprint, items: slices.Clone(completion.Items)}
	return nil
}

func (f *reviewStoreFake) PrepareRelease(ctx context.Context, input *store.ExamIntegrityReviewReleasePrepare) (*store.ExamIntegrityReviewReleasePreparation, error) {
	if f.beforeRelease != nil {
		f.beforeRelease()
	}
	if f.prepareErr != nil {
		return nil, f.prepareErr
	}
	return &store.ExamIntegrityReviewReleasePreparation{Replayed: f.replayed, ReleaseAt: f.f.at.Add(time.Minute)}, nil
}

func (f *reviewStoreFake) Resolve(_ context.Context, id model.SubmissionID) (*store.ExamIntegrityReviewAuthorization, error) {
	if id != f.f.submissionID {
		return nil, store.NewErrNotFound("submission", id.String())
	}
	return &store.ExamIntegrityReviewAuthorization{SubmissionID: f.f.submissionID, ExamID: f.f.examID, SittingID: f.f.sittingID, AttemptID: f.f.attemptID, CandidateUserID: f.f.candidateID, AcademicUnitID: f.f.unitID}, nil
}
func (f *reviewStoreFake) Get(context.Context, model.SubmissionID) (*store.ExamSubmissionReviewSnapshot, error) {
	return nil, errors.New("unused")
}
func (f *reviewStoreFake) ListFlags(_ context.Context, options store.ExamIntegrityFlagListOptions) (*store.ExamIntegrityFlagPage, error) {
	if options.Scope.AttemptID.IsZero() {
		return nil, errors.New("unused")
	}
	f.liveReads++
	return &store.ExamIntegrityFlagPage{Items: []store.ExamIntegrityFlagSummary{}}, nil
}
func (f *reviewStoreFake) ListEvidence(_ context.Context, options store.ExamIntegrityEvidenceListOptions) (*store.ExamIntegrityEvidencePage, error) {
	if options.Scope.AttemptID.IsZero() {
		return nil, errors.New("unused")
	}
	f.liveReads++
	return &store.ExamIntegrityEvidencePage{Items: []model.IntegrityEvidence{}}, nil
}
func (f *reviewStoreFake) ListDiscrepancies(context.Context, store.ExamIntegrityDiscrepancyListOptions) (*store.ExamIntegrityDiscrepancyPage, error) {
	return nil, errors.New("unused")
}
func (f *reviewStoreFake) SaveDecision(_ context.Context, input *store.ExamIntegrityReviewDecisionMutation, command *store.CommandIdempotency) (*store.ExamIntegrityReviewMutationResult, error) {
	f.decision, f.idempotency = input, command
	review, _ := model.NewSubmissionReview(input.ReviewID, f.f.submissionID, f.f.userID, f.f.at)
	decision, _ := model.NewIntegrityReviewDecision(input.DecisionID, review.ID, f.f.flagID,
		model.IntegrityReviewConfirmed, f.f.userID, "The retained continuity evidence was verified.", f.f.at)
	return &store.ExamIntegrityReviewMutationResult{Authorization: *mustReviewAuthorization(f), Review: review, Decision: decision, Replayed: f.replayed}, nil
}
func (f *reviewStoreFake) UpdateDraft(_ context.Context, input *store.ExamIntegrityReviewDraftMutation, command *store.CommandIdempotency) (*store.ExamIntegrityReviewMutationResult, error) {
	f.draft, f.idempotency = input, command
	review, _ := model.NewSubmissionReview(f.f.reviewID, f.f.submissionID, f.f.userID, f.f.at.Add(-time.Minute))
	_ = review.UpdateDraft(input.ExpectedRevision, input.ManagerNotes, input.StudentRemarksMarkdown, f.f.at)
	return &store.ExamIntegrityReviewMutationResult{Authorization: *mustReviewAuthorization(f), Review: review}, nil
}
func (f *reviewStoreFake) Finalize(_ context.Context, _ *store.ExamIntegrityReviewFinalize, command *store.CommandIdempotency) (*store.ExamIntegrityReviewMutationResult, error) {
	if command != nil {
		f.idempotency = command
	}
	review, _ := model.NewSubmissionReview(f.f.reviewID, f.f.submissionID, f.f.userID, f.f.at.Add(-time.Minute))
	_ = review.UpdateDraft(1, "", "", f.f.at.Add(-30*time.Second))
	_ = review.Finalize(2, f.f.userID, 0, 0, 0, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", f.f.at)
	return &store.ExamIntegrityReviewMutationResult{Authorization: *mustReviewAuthorization(f), Review: review}, nil
}
func (f *reviewStoreFake) ListSubmissions(_ context.Context, options store.SubmissionListOptions) (*store.SubmissionListPage, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.lists = append(f.lists, options)
	page := &store.SubmissionListPage{Items: []store.SubmissionListItem{}}
	for _, item := range f.listed {
		if len(options.SubmissionIDs) == 0 || slices.Contains(options.SubmissionIDs, item.SubmissionID) {
			page.Items = append(page.Items, item)
		}
	}
	if options.IncludeCounts {
		page.Counts = &store.SubmissionListCounts{Total: int64(len(f.listed))}
	}
	return page, nil
}
func (f *reviewStoreFake) ResolveLiveEvidence(_ context.Context, attemptID model.ExamAttemptID) (*store.LiveEvidenceScope, error) {
	if attemptID != f.f.attemptID {
		return nil, store.NewErrNotFound("exam_attempt", attemptID.String())
	}
	return &store.LiveEvidenceScope{AttemptID: attemptID, ExamID: f.f.examID, SittingID: f.f.sittingID,
		CandidateUserID: f.f.candidateID, AsOf: f.f.at}, nil
}
func (f *reviewStoreFake) ListLiveTimeline(context.Context, store.LiveTimelineListOptions) (*store.LiveTimelinePage, error) {
	f.liveReads++
	return &store.LiveTimelinePage{Items: []store.LiveTimelineItem{}}, nil
}
func (f *reviewStoreFake) Release(_ context.Context, input *store.ExamIntegrityReviewRelease, command *store.CommandIdempotency) (*store.ExamIntegrityReviewMutationResult, error) {
	f.release, f.idempotency = input, command
	f.releases = append(f.releases, input)
	result, _ := f.Finalize(context.Background(), nil, nil)
	_ = result.Review.Release(3, f.f.userID, f.f.at.Add(time.Minute))
	result.Replayed = f.replayed
	return result, nil
}
func (f *reviewStoreFake) GetReleasedStudentResult(_ context.Context, attemptID model.ExamAttemptID, candidateID model.UserID) (*model.StudentResult, error) {
	if f.student == nil || f.student.AttemptID != attemptID || f.student.CandidateUserID != candidateID {
		return nil, store.NewErrNotFound("student_result", attemptID.String())
	}
	clone := *f.student
	return &clone, nil
}

func mustReviewAuthorization(fake *reviewStoreFake) *store.ExamIntegrityReviewAuthorization {
	authorization, _ := fake.Resolve(context.Background(), fake.f.submissionID)
	return authorization
}

// reviewSubmissionsFake resolves the fixture's Submission to its Exam,
// Sitting and Academic Unit for the real authorizer.
type reviewSubmissionsFake struct {
	store.ExamSubmissionStore
	f *reviewFixture
}

func (s reviewSubmissionsFake) Resolve(_ context.Context, id model.SubmissionID) (*store.ExamSubmissionAuthorization, error) {
	if id != s.f.submissionID {
		return nil, store.NewErrNotFound("submission", id.String())
	}
	return &store.ExamSubmissionAuthorization{SubmissionID: id, ExamID: s.f.examID, SittingID: s.f.sittingID,
		AttemptID: s.f.attemptID, CandidateUserID: s.f.candidateID, AcademicUnitID: s.f.unitID}, nil
}

// reviewExamAccessFake reports the fixture's Exam in its Academic Unit, which
// the caller manages and nobody else does.
type reviewExamAccessFake struct {
	store.ExamAuthoringStore
	f *reviewFixture
}

func (s reviewExamAccessFake) Resolve(_ context.Context, examID model.ExamID) (*model.Exam, error) {
	if examID != s.f.examID {
		return nil, store.NewErrNotFound("exam", examID.String())
	}
	return &model.Exam{ID: examID, AcademicUnitID: s.f.unitID}, nil
}

func (s reviewExamAccessFake) Access(_ context.Context, examID model.ExamID, userID model.UserID) (*store.ExamAccessSnapshot, error) {
	if examID != s.f.examID {
		return nil, store.NewErrNotFound("exam", examID.String())
	}
	return &store.ExamAccessSnapshot{Exam: &model.Exam{ID: examID, AcademicUnitID: s.f.unitID}, ActorIsManager: userID == s.f.userID && !s.f.unrelated}, nil
}

// reviewMembershipsFake makes the caller a current member of the Exam's
// Academic Unit, so a manager decision rests on the ordinary Action.
type reviewMembershipsFake struct {
	store.AcademicUnitMemberStore
	f *reviewFixture
}

func (s reviewMembershipsFake) ListActiveByUser(_ context.Context, userID model.UserID, _ time.Time) ([]*model.AcademicUnitMember, error) {
	if userID != s.f.userID {
		return nil, nil
	}
	return []*model.AcademicUnitMember{{AcademicUnitID: s.f.unitID, UserID: userID}}, nil
}

// reviewSittingStoreFake is the fixture's Sitting, read by the result-release
// notice for its published revision.
type reviewSittingStoreFake struct {
	store.ExamSittingStore
	f *reviewFixture
}

func (s reviewSittingStoreFake) Resolve(_ context.Context, sittingID model.ExamSittingID) (*store.ExamSittingSnapshot, error) {
	return s.Get(context.Background(), s.f.examID, sittingID)
}

func (s reviewSittingStoreFake) Get(_ context.Context, examID model.ExamID, sittingID model.ExamSittingID) (*store.ExamSittingSnapshot, error) {
	if examID != s.f.examID || sittingID != s.f.sittingID {
		return nil, store.NewErrNotFound("exam_sitting", sittingID.String())
	}
	return &store.ExamSittingSnapshot{Sitting: &model.ExamSitting{ID: sittingID, ExamID: examID, ExamRevisionID: s.f.revisionID},
		AcademicUnitID: s.f.unitID}, nil
}

// reviewRevisionsFake publishes the fixture's Exam revision under
// reviewExamTitle.
type reviewRevisionsFake struct {
	store.ExamRevisionStore
	f *reviewFixture
}

const reviewExamTitle = "Algorithms final"

func (s reviewRevisionsFake) GetSummary(_ context.Context, examID model.ExamID, revisionID model.ExamRevisionID) (*store.ExamRevisionSummary, error) {
	if examID != s.f.examID || revisionID != s.f.revisionID {
		return nil, store.NewErrNotFound("exam_revision", revisionID.String())
	}
	return &store.ExamRevisionSummary{ID: revisionID, ExamID: examID, Title: reviewExamTitle}, nil
}

// reviewUsersFake holds the candidate the release notice is addressed to.
type reviewUsersFake struct {
	store.UserStore
	f *reviewFixture
}

func (s reviewUsersFake) Get(_ context.Context, id model.UserID) (*model.User, error) {
	if id != s.f.candidateID {
		return nil, store.NewErrNotFound("user", id.String())
	}
	user := &model.User{Username: "candidate", Email: "candidate@example.edu", DisplayName: "Candidate", EmailVerified: true, Locale: "en", Timezone: "UTC"}
	user.PrepareCreate(id, time.UnixMilli(1))
	user.Revision = reviewCandidateRevision
	return user, nil
}

// reviewClassesFake and reviewLifecycleJobsFake complete the Sitting service;
// no Review use case schedules a Sitting.
type reviewClassesFake struct{ store.ClassStore }

type reviewLifecycleJobsFake struct{ sitting.LifecycleJobFactory }

// reviewMailSenderFake is the mail transport port.
type reviewMailSenderFake struct{ enabled bool }

func (s *reviewMailSenderFake) Enabled() bool { return s.enabled }
func (*reviewMailSenderFake) From() mail.Address {
	return mail.Address{Name: "Proctor", Address: "no-reply@example.test"}
}
func (*reviewMailSenderFake) Send(context.Context, mail.Outbound) (mail.TransportOutcome, error) {
	return mail.TransportUnknown, errors.New("review tests send no mail")
}

func reviewMailSealer(t *testing.T) *secretseal.Sealer {
	t.Helper()
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	sealer, err := secretseal.New(secretseal.Settings{EncryptionKey: key, MaximumPlaintext: secretseal.MaximumPlaintextBytes})
	require.NoError(t, err)
	return sealer
}

// decisions are the recorded authorization decisions for action, as
// "<status>" in order.
func (f *reviewFixture) decisions(action model.Action) []string {
	var statuses []string
	for _, decision := range f.control.Audits.Decisions() {
		if decision.Action == string(action) {
			statuses = append(statuses, string(decision.Status))
		}
	}
	return statuses
}

// auditedValue is the value of the one mutation attempt the real auditor
// kept, as it was stored.
func (f *reviewFixture) auditedValue(t *testing.T) map[string]any {
	t.Helper()
	attempts := f.control.Audits.Attempts()
	require.Len(t, attempts, 1, "mutation attempts")
	var parameters struct {
		Value map[string]any `json:"value"`
	}
	require.NoError(t, json.Unmarshal(attempts[0].Parameters, &parameters))
	return parameters.Value
}

// reviewFact is the bounded fact a Review event carries for result.
func reviewFact(result Result) realtime.ExamIntegrityReviewEventFact {
	return realtime.ExamIntegrityReviewEventFact{
		ExamID:       result.Authorization.ExamID,
		SittingID:    result.Authorization.SittingID,
		SubmissionID: result.Authorization.SubmissionID,
		AttemptID:    result.Authorization.AttemptID,
		CandidateID:  result.Authorization.CandidateUserID,
		ReviewID:     result.Review.ID,
		State:        result.Review.State,
		Revision:     result.Review.Revision,
		ReleaseState: result.Review.ReleaseState,
		ChangedAt:    result.Review.UpdatedAt,
	}
}

// reviewCalls are the calls of a Review change that is announced to managers
// with one event built by newEvent, followed by the Sitting board
// invalidation.
func reviewCalls(
	t *testing.T,
	newEvent func(realtime.ExamIntegrityReviewEventFact) (realtime.Event, error),
	result Result,
) []realtimetest.Call {
	t.Helper()
	event, err := newEvent(reviewFact(result))
	require.NoError(t, err)
	board, err := realtime.NewManagerSittingBoardChangedEvent(result.Authorization.ExamID, result.Authorization.SittingID)
	require.NoError(t, err)
	submissions, err := realtime.NewSittingSubmissionsChangedEvent(result.Authorization.ExamID, result.Authorization.SittingID)
	require.NoError(t, err)
	return []realtimetest.Call{
		{Method: realtimetest.Publish, Event: event},
		{Method: realtimetest.Publish, Event: board},
		{Method: realtimetest.Publish, Event: submissions},
	}
}

func (f *reviewStoreFake) ListNativeConditions(_ context.Context, options store.NativeConditionListOptions) (*store.NativeConditionPage, error) {
	if !options.Scope.AttemptID.IsZero() {
		f.liveReads++
	}
	return &store.NativeConditionPage{Items: []model.NativeConditionEvidence{}}, nil
}

func (f *reviewStoreFake) ListAttemptEvidence(context.Context, store.AttemptEvidenceListOptions) (*store.AttemptEvidencePage, error) {
	return &store.AttemptEvidencePage{Items: []model.AttemptEvidence{}}, nil
}
