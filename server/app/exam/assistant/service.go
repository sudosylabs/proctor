// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package assistant

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/workspace"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Dependencies are the collaborators New validates once. Terminals is nil
// when the installation runs no execution environments; the assistant then
// offers no terminal or command tool.
// ProviderSettings is an immutable view of the models and limits for new assistant work.
type ProviderSettings struct {
	Gateway   ModelGateway
	Providers []string
	Limits    Limits
}

type Dependencies struct {
	CurrentProviders func() ProviderSettings
	Cluster          cluster.Transport
	Transcripts      store.AssistantTranscriptStore
	Attempts         *attempt.Service
	Participation    *participation.Service
	Workspace        *workspace.Service
	Terminals        *environment.Terminals
	Providers        []string
	Gateway          ModelGateway
	Auditor          *access.Auditor
	Publisher        realtime.Publisher
	Now              func() time.Time

	NewConversationID func() model.AssistantConversationID
	NewTurnID         func() model.AssistantTurnID
	NewCallID         func() model.AssistantCallID
	NewOwnerToken     func() string

	// Limits zero-valued fields take their defaults.
	Limits Limits
}

// Limits bound one turn. They protect the server and the provider; the
// attempt's budgets bound the candidate's spend.
type Limits struct {
	// MaxOutputTokens is asked of the model, and reserved, per call.
	MaxOutputTokens int64
	// MaxCallsPerTurn bounds the tool calls of one turn.
	MaxCallsPerTurn int
	// RenewEvery keeps the turn's run fence; the store's lease is 20 seconds.
	RenewEvery time.Duration
	// ApprovalTimeout declines a request the candidate leaves unanswered.
	ApprovalTimeout time.Duration
	// HistoryBytes bounds the earlier conversation sent with each call.
	HistoryBytes int
}

func (l Limits) withDefaults() Limits {
	if l.MaxOutputTokens <= 0 {
		l.MaxOutputTokens = 2048
	}
	if l.MaxCallsPerTurn <= 0 {
		l.MaxCallsPerTurn = 16
	}
	if l.RenewEvery <= 0 {
		l.RenewEvery = 5 * time.Second
	}
	if l.ApprovalTimeout <= 0 {
		l.ApprovalTimeout = 5 * time.Minute
	}
	if l.HistoryBytes <= 0 {
		l.HistoryBytes = 48 << 10
	}
	return l
}

// Service runs the candidate's conversation with the assistant. A nil
// Service means the installation has the assistant off; every use case then
// answers exam.attempt.assistant_unavailable.
//
// A turn runs in the background on the node that accepted the message. The
// store's run fence makes it the only turn of its attempt; a seal, a cancel
// from any node or the end of the candidate's participation takes the fence
// away, and the turn stops at its next renewal or store call.
type Service struct {
	currentProviders func() ProviderSettings
	cluster          cluster.Transport
	transcripts      store.AssistantTranscriptStore
	attempts         *attempt.Service
	participation    *participation.Service
	workspaces       *workspace.Service
	terminals        *environment.Terminals
	providerNames    []string
	gateway          ModelGateway
	auditor          access.MutationAuditAdapter
	publisher        realtime.Publisher
	now              func() time.Time
	limits           Limits

	newConversationID func() model.AssistantConversationID
	newTurnID         func() model.AssistantTurnID
	newCallID         func() model.AssistantCallID
	newOwnerToken     func() string

	base     context.Context
	shutdown context.CancelFunc
	group    sync.WaitGroup

	mu   sync.Mutex
	runs map[model.ExamAttemptID]*turnRun
}

// New fails when a required collaborator is missing.
func New(deps Dependencies) (*Service, error) {
	if deps.Transcripts == nil || deps.Attempts == nil || deps.Participation == nil ||
		deps.Workspace == nil || (deps.Gateway == nil && deps.CurrentProviders == nil) || deps.Auditor == nil || deps.Publisher == nil ||
		deps.Now == nil || deps.NewConversationID == nil || deps.NewTurnID == nil || deps.NewCallID == nil || deps.NewOwnerToken == nil {
		return nil, errors.New("assistant dependencies are required")
	}
	base, shutdown := context.WithCancel(context.Background())
	service := &Service{currentProviders: deps.CurrentProviders,
		cluster: deps.Cluster, transcripts: deps.Transcripts, attempts: deps.Attempts, participation: deps.Participation,
		workspaces: deps.Workspace, terminals: deps.Terminals, gateway: deps.Gateway, providerNames: deps.Providers,
		auditor: deps.Auditor.MutationAudit(), publisher: deps.Publisher, now: deps.Now, limits: deps.Limits.withDefaults(),
		newConversationID: deps.NewConversationID, newTurnID: deps.NewTurnID, newCallID: deps.NewCallID,
		newOwnerToken: deps.NewOwnerToken, base: base, shutdown: shutdown, runs: map[model.ExamAttemptID]*turnRun{},
	}
	if deps.Cluster != nil {
		if err := deps.Cluster.RegisterHandler(wakeEvent, service.receiveWake); err != nil {
			shutdown()
			return nil, err
		}
	}
	return service, nil
}

// Close stops every turn this node runs and waits for them to record their
// end. A stopped turn ends as canceled; the candidate may ask again.
func (s *Service) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.shutdown()
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.group.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return errors.New("assistant turns did not stop within the shutdown budget")
	}
}

func (s *Service) register(run *turnRun) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base.Err() != nil {
		return false
	}
	if previous := s.runs[run.attemptID()]; previous != nil {
		// The store gave this node the fence, so an older local run has lost it.
		previous.stop(errFenceLost)
	}
	s.runs[run.attemptID()] = run
	s.group.Add(1)
	return true
}

func (s *Service) forget(run *turnRun) {
	s.mu.Lock()
	if s.runs[run.attemptID()] == run {
		delete(s.runs, run.attemptID())
	}
	s.mu.Unlock()
	s.group.Done()
}

func (s *Service) local(attemptID model.ExamAttemptID, turn model.AssistantTurnID) *turnRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.runs[attemptID]
	if run == nil || run.key.TurnID != turn {
		return nil
	}
	return run
}

func (s *Service) publish(ctx context.Context, operation string, event realtime.Event, err error) {
	if err == nil {
		err = s.publisher.Publish(ctx, event)
	}
	if err != nil {
		s.publisher.Report(ctx, operation, err)
	}
}

func (s *Service) providerSettings() ProviderSettings {
	if s.currentProviders != nil {
		settings := s.currentProviders()
		settings.Limits = settings.Limits.withDefaults()
		return settings
	}
	return ProviderSettings{Gateway: s.gateway, Providers: s.providerNames, Limits: s.limits}
}
