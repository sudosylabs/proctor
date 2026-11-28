// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package workspace

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
)

type fixture struct {
	t            testing.TB
	service      *Service
	inv          invocation.Invocation
	userID       model.UserID
	attemptID    model.ExamAttemptID
	connectionID model.AttemptConnectionID
	at           time.Time
	sitting      *model.ExamSitting
	order        []string
	workspace    *attemptWorkspaceStoreFake
	control      *accesstest.Fixture
	publisher    *realtimetest.Publisher
	content      *contentFake
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, userID: model.NewUserID(), attemptID: model.NewExamAttemptID(), connectionID: model.NewAttemptConnectionID(),
		at: time.Date(2026, time.August, 17, 9, 0, 0, 0, time.UTC)}
	f.sitting = &model.ExamSitting{ID: model.NewExamSittingID(), ExamID: model.NewExamID(), ClassID: model.NewClassID()}
	f.workspace = &attemptWorkspaceStoreFake{f: f}
	f.control = accesstest.New(t, accesstest.Options{Now: func() time.Time { return f.at },
		Observe: func(event string) { f.order = append(f.order, event) }})
	f.publisher = publisherIn(&f.order)
	f.content = &contentFake{f: f}
	f.newService(t)
	f.inv = invocation.New(model.Principal{UserID: f.userID, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
		CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationSingleFactor,
		ClientType: model.SessionClientDesktop, DesktopRegistrationID: model.NewDesktopRegistrationID(),
		DPoPKeyThumbprint: strings.Repeat("A", 43), RegisteredDesktopKey: true,
		DesktopRelease: "1.0.0", DesktopBuildID: "attempt-test", DesktopPlatform: model.DesktopPlatformDarwin,
		DesktopArchitecture: model.DesktopArchitectureARM64, DesktopRealtimeProtocol: 1,
		AuthenticatedAt: f.at}, model.RequestMetadata{RequestID: "attempt-test"})
	return f
}

func (f *fixture) newService(t *testing.T, observers ...func(context.Context, WorkspaceChanged)) {
	t.Helper()
	service, err := New(Dependencies{
		Persistence: f.workspace, Starter: struct{ StarterStore }{},
		Auditor: f.control.Auditor, Publisher: f.publisher, Content: f.content, Now: func() time.Time { return f.at },
		NewEntry:   func() model.AttemptWorkspaceEntryID { return entryIDOrNew(f.workspace) },
		NewObject:  model.NewAttemptWorkspaceObjectID,
		NewVersion: func() model.WorkspaceContentVersion { return workspaceVersionOrNew(f.workspace) },
		Observers:  observers,
	})
	require.NoError(t, err)
	f.service = service
}

func TestWorkspaceFileSelectorPreservesCandidateAccessErrors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	invalidCall := invocation.New(model.Principal{}, model.RequestMetadata{})
	_, err := f.service.OpenCandidateExamWorkspaceFile(t.Context(), invalidCall, OpenWorkspaceFileQuery{
		Access: validWorkspaceMutationAccess(f).CandidateAccess, EntryID: model.NewAttemptWorkspaceEntryID(),
	})
	requireBatchFault(t, err, "authentication.token_invalid", "", "")
	require.Nil(t, f.workspace.readAccess)
}

// auditRecord is a mutation attempt as the real auditor stored it.
type auditRecord struct {
	values     map[string]any
	failedCode string
	actor      model.UserID
	action     model.Action
	resource   model.Resource
	scopeType  model.RoleScopeType
	scopeID    string
	operation  string
}

// audit is the last attempt a Principal began, or the zero record when none
// was begun.
func (f *fixture) audit() auditRecord {
	return f.lastAttempt(func(event *model.AuditEvent) bool { return event.SessionID != "" })
}

// systemAudit is the last attempt trusted core work began without a
// Principal, or the zero record when none was begun.
func (f *fixture) systemAudit() auditRecord {
	return f.lastAttempt(func(event *model.AuditEvent) bool { return event.SessionID == "" })
}

func (f *fixture) lastAttempt(match func(*model.AuditEvent) bool) auditRecord {
	attempts := f.control.Audits.Attempts()
	for index := len(attempts) - 1; index >= 0; index-- {
		event := attempts[index]
		if !match(event) {
			continue
		}
		return decodeAuditRecord(f.t, event)
	}
	return auditRecord{}
}

// decodeAuditRecord reads an event's stored parameters back, so assertions
// see the value exactly as it was persisted.
func decodeAuditRecord(t testing.TB, event *model.AuditEvent) auditRecord {
	t.Helper()
	var parameters struct {
		Operation string         `json:"operation"`
		Value     map[string]any `json:"value"`
	}
	require.NoError(t, json.Unmarshal(event.Parameters, &parameters))
	record := auditRecord{values: parameters.Value, actor: event.ActorID, action: model.Action(event.Action),
		resource: event.Resource, scopeType: event.ScopeType, scopeID: event.ScopeID, operation: parameters.Operation}
	if event.Status == model.AuditStatusFail {
		record.failedCode = event.ErrorCode
	}
	return record
}

type contentFake struct {
	f               *fixture
	starterID       model.StarterWorkspaceObjectID
	attemptObjectID model.AttemptWorkspaceObjectID
	attemptContent  *model.AttemptWorkspaceContent
	openAttemptID   model.AttemptWorkspaceObjectID
	openAttemptBody string
}

func (f *contentFake) StageAttemptWorkspaceObject(_ context.Context, id model.AttemptWorkspaceObjectID, _ io.Reader, _ int64, _ string) (*model.AttemptWorkspaceContent, error) {
	f.f.order = append(f.f.order, "content.stage")
	f.attemptObjectID = id
	return f.attemptContent, nil
}
func (f *contentFake) OpenAttemptWorkspaceObject(_ context.Context, id model.AttemptWorkspaceObjectID) (io.ReadCloser, error) {
	f.openAttemptID = id
	return io.NopCloser(strings.NewReader(f.openAttemptBody)), nil
}

func (f *contentFake) OpenStarterWorkspaceObject(_ context.Context, id model.StarterWorkspaceObjectID) (io.ReadCloser, error) {
	f.starterID = id
	return io.NopCloser(strings.NewReader("workspace")), nil
}

// publisherIn returns a recording Publisher that also places its calls in the
// log a test shares with its other fakes. Consecutive calls collapse into one
// "effects" entry: the shared log proves where the effects of a use case fall
// relative to its Store writes, and the Publisher's own call log proves what
// they are.
func publisherIn(order *[]string) *realtimetest.Publisher {
	return &realtimetest.Publisher{Observe: func(realtimetest.Call) {
		if last := len(*order) - 1; last >= 0 && (*order)[last] == "effects" {
			return
		}
		*order = append(*order, "effects")
	}}
}

// published returns a function that turns a constructed event into the call
// that publishes it, failing the test when the event could not be built.
func published(t *testing.T) func(realtime.Event, error) realtimetest.Call {
	t.Helper()
	return func(event realtime.Event, err error) realtimetest.Call {
		t.Helper()
		require.NoError(t, err)
		return realtimetest.Call{Method: realtimetest.Publish, Event: event}
	}
}

// workspaceChangedCalls is the one call of an Attempt Workspace batch: its
// first and last journal cursors.
func workspaceChangedCalls(t *testing.T, result WorkspaceBatchResult) []realtimetest.Call {
	t.Helper()
	first, last := result.Changes[0], result.Changes[len(result.Changes)-1]
	return []realtimetest.Call{
		published(t)(realtime.NewCandidateExamAttemptWorkspaceChangedEvent(result.ExamID, result.SittingID, result.AttemptID, result.CandidateUserID,
			first.Cursor, last.Cursor, last.ChangedAt)),
	}
}

// requireEventDataOmits fails when any published event's payload contains a
// forbidden word.
func requireEventDataOmits(t *testing.T, calls []realtimetest.Call, forbidden ...string) {
	t.Helper()
	for _, call := range calls {
		encoded := strings.ToLower(string(call.Event.Data))
		for _, word := range forbidden {
			require.NotContains(t, encoded, word, "%s event contains %q: %s", call.Event.Name, word, call.Event.Data)
		}
	}
}
