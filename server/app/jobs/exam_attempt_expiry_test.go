// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/delivery"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/effects"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	"github.com/sudosylabs/proctor/server/app/exam/sitting"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/mailtest"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestExamAttemptExpiryPeriodicRunnerUsesBoundedBatchAndPreservesFailure(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("database unavailable")
	stores := &jobAttemptStores{participationErr: wantErr}
	runner := newJobExpiryRunner(t, stores)
	err := runner.Run(context.Background())
	require.ErrorIs(t, err, wantErr, "Run() error")
	require.Equal(t, []int{examAttemptExpiryBatchLimit}, stores.participationLimits, "Run() error")
	// The service refuses an invalid system caller before it reads anything,
	// so the read shows the runner named a valid runtime task.
	require.Empty(t, stores.deliveryLimits, "a failed Participation scan ends the pass")
	require.Equal(t, 2*time.Second, ExamAttemptExpiryScanInterval, "Run() error")
	require.NotEmpty(t, ExamAttemptExpiryTaskName, "Run() error")
}

func TestExpiryRunnerAlsoSettlesAbandonedDeliveries(t *testing.T) {
	stores := &jobAttemptStores{}
	runner := newJobExpiryRunner(t, stores)
	require.NoError(t, runner.Run(context.Background()), "delivery scan bound")
	require.Equal(t, []int{200}, stores.deliveryLimits, "delivery scan bound")
}

func newJobExpiryRunner(t *testing.T, stores *jobAttemptStores) ExamAttemptExpiryRunner {
	t.Helper()
	sittings, control := newLifecycleSittings(t, newSittingLifecycleStore())
	publisher := &realtimetest.Publisher{}
	hints, err := realtime.NewThrottledPublisher(publisher, effects.EvidenceHintWindow, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, hints.Close(context.Background())) })
	participations, err := participation.New(participation.Dependencies{
		Attempts: stores, Supervision: struct {
			store.ExamAttemptSupervisionStore
		}{},
		AttemptViews: stores, Sittings: sealingSittingStore{}, SittingAccess: sittings, Auditor: control.Auditor,
		Publisher: publisher, DesktopBuilds: struct {
			participation.DesktopBuildResolver
		}{},
		EvidenceHints: hints, Now: sealingTestNow,
		EnterLiveControl: func(context.Context, invocation.Invocation) (func(), error) {
			panic("expiry scans do not enter the live control lane")
		},
		NewAttempt: model.NewExamAttemptID, NewWorkspace: model.NewExamAttemptWorkspaceID,
		NewParticipation: model.NewAttemptParticipationID, NewConnection: model.NewAttemptConnectionID,
		NewEvidence: model.NewIntegrityEvidenceID, NewFlag: model.NewIntegrityFlagID, NewSuspension: model.NewAttemptSuspensionID,
	})
	require.NoError(t, err)
	deliveries := delivery.New(delivery.Dependencies{
		Budget: deliveryExpiryStore{stores: stores}, Auditor: control.Auditor, Now: sealingTestNow,
	})
	return ExamAttemptExpiryRunner{Participations: participations, Deliveries: deliveries}
}

// newJobSubmission builds the seal service over the stores the job reaches.
func newJobSubmission(t *testing.T, stores *jobAttemptStores, sittings *sitting.Service) (*submission.Service, *accesstest.Fixture) {
	t.Helper()
	control := accesstest.New(t, accesstest.Options{})
	composer, err := mail.NewComposer(mail.ComposerDependencies{
		Renderer: mailtest.NewRenderer(t),
		Sender:   &mailSenderFake{enabled: true, from: mail.Address{Name: "Proctor", Address: "no-reply@example.test"}},
		Sealer:   mailTestSealer(t),
	})
	require.NoError(t, err)
	sittingStore := sealingSittingStore{sitting: stores.sitting}
	publisher := &realtimetest.Publisher{}
	service, err := submission.New(submission.Dependencies{
		Persistence: sealingSubmissionStore{stores: stores}, Attempts: stores, Sittings: sittingStore,
		Managers: sittings, Auditor: control.Auditor, Bindings: publisher, Publisher: publisher,
		Content: struct{ submission.Content }{},
		Mail: submission.ReceiptMail{Composer: composer, Users: sealingCandidateStore{}, Sittings: sittingStore,
			Revisions: sittingMailRevisionStoreFake{summary: &store.ExamRevisionSummary{Title: "Algorithms"}}},
		NewSubmission: model.NewSubmissionID, NewReceiptCode: model.NewSubmissionReceiptCode,
		NewDomainEvent: model.NewDomainEventID, NewJob: model.NewJobID,
	})
	require.NoError(t, err)
	return service, control
}

// jobAttemptStores records what the Attempt Jobs ask of persistence: the
// expiry scans' bounds and the automatic seals the sealing Job commits.
type jobAttemptStores struct {
	store.ExamAttemptParticipationStore
	store.ExamAttemptViewStore
	mu                  sync.Mutex
	participationErr    error
	participationLimits []int
	deliveryLimits      []int
	sitting             *model.ExamSitting
	targets             []store.ExamSubmissionAutomaticSealTarget
	seals               []*store.ExamSubmissionAutomaticSeal
	// sealErrs fails the seal of the named Attempts.
	sealErrs map[model.ExamAttemptID]error
}

func (s *jobAttemptStores) ListExpiredParticipations(_ context.Context, limit int) ([]store.ExamAttemptParticipationExpiryDue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.participationLimits = append(s.participationLimits, limit)
	return nil, s.participationErr
}

// sealed returns the Attempts the sealing Job sealed, in order.
func (s *jobAttemptStores) sealed() []model.ExamAttemptID {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]model.ExamAttemptID, 0, len(s.seals))
	for _, seal := range s.seals {
		ids = append(ids, seal.Target.AttemptID)
	}
	return ids
}

type deliveryExpiryStore struct {
	store.DeliveryBudgetStore
	stores *jobAttemptStores
}

func (s deliveryExpiryStore) ListExpiredDeliveries(_ context.Context, limit int) ([]store.DeliveryExpiryDue, error) {
	s.stores.mu.Lock()
	defer s.stores.mu.Unlock()
	s.stores.deliveryLimits = append(s.stores.deliveryLimits, limit)
	return nil, nil
}

// sealingSubmissionStore pages the targets by Attempt ID and seals each one
// fresh, as a Closing Sitting's first sealing pass finds them.
type sealingSubmissionStore struct {
	store.ExamSubmissionStore
	stores *jobAttemptStores
}

func (s sealingSubmissionStore) ListAutomaticSealTargets(_ context.Context, options store.ExamSubmissionAutomaticSealListOptions) ([]store.ExamSubmissionAutomaticSealTarget, error) {
	start := 0
	if !options.AfterAttemptID.IsZero() {
		for index := range s.stores.targets {
			if s.stores.targets[index].AttemptID == options.AfterAttemptID {
				start = index + 1
				break
			}
		}
	}
	end := min(start+options.Limit, len(s.stores.targets))
	return append([]store.ExamSubmissionAutomaticSealTarget(nil), s.stores.targets[start:end]...), nil
}

func (sealingSubmissionStore) PrepareAutomaticSeal(context.Context, store.ExamSubmissionAutomaticSealTarget) (*store.ExamSubmissionAutomaticSealPreparation, error) {
	return &store.ExamSubmissionAutomaticSealPreparation{SealAt: sealingTestNow()}, nil
}

func (s sealingSubmissionStore) SealForSittingClose(_ context.Context, seal *store.ExamSubmissionAutomaticSeal) (*store.ExamSubmissionAutomaticSealResult, error) {
	s.stores.mu.Lock()
	defer s.stores.mu.Unlock()
	if err := s.stores.sealErrs[seal.Target.AttemptID]; err != nil {
		return nil, err
	}
	s.stores.seals = append(s.stores.seals, seal)
	target := seal.Target
	return &store.ExamSubmissionAutomaticSealResult{ExamSubmissionSealResult: store.ExamSubmissionSealResult{
		Receipt: store.ExamSubmissionReceipt{AssistantTranscriptDigest: model.NewAssistantInventory().Digest, SubmissionID: seal.SubmissionID, ReceiptCode: seal.ReceiptCode, AttemptID: target.AttemptID,
			ExamRevisionID: target.CurrentRevisionID, State: model.ExamAttemptSubmitted,
			ManifestDigest: "0000000000000000000000000000000000000000000000000000000000000000", SubmittedAt: seal.AuditAt},
		ExamID: target.ExamID, SittingID: target.SittingID, ClassID: target.ClassID, CandidateUserID: target.CandidateUserID,
		ParticipationID: target.ParticipationID, Generation: target.Generation, ConnectionID: target.ConnectionID,
	}, ConnectionClosed: true}, nil
}

// sealingSittingStore answers the Sitting a receipt names.
type sealingSittingStore struct {
	store.ExamSittingStore
	sitting *model.ExamSitting
}

func (s sealingSittingStore) Get(_ context.Context, _ model.ExamID, id model.ExamSittingID) (*store.ExamSittingSnapshot, error) {
	if s.sitting == nil || s.sitting.ID != id {
		return nil, store.NewErrNotFound("exam_sitting", id.String())
	}
	copy := *s.sitting
	return &store.ExamSittingSnapshot{Sitting: &copy}, nil
}

// sealingCandidateStore answers every candidate as a verified User a
// receipt can be addressed to.
type sealingCandidateStore struct{ store.UserStore }

func (sealingCandidateStore) Get(_ context.Context, id model.UserID) (*model.User, error) {
	user := &model.User{Email: "candidate@example.test", DisplayName: "Candidate", EmailVerified: true, Locale: "en", Timezone: "UTC"}
	user.PrepareCreate(id, sealingTestNow().Add(-time.Hour))
	return user, nil
}
