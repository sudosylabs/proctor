// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package onboarding

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// importTransitionStoreFake answers every state transition with value, or
// fails it with err, and records the order of its calls.
type importTransitionStoreFake struct {
	store.OnboardingImportStore
	events *[]string
	value  *store.OnboardingImport
	err    error
}

func (f importTransitionStoreFake) transition(name string) (*store.OnboardingImport, error) {
	*f.events = append(*f.events, name)
	if f.err != nil {
		return nil, f.err
	}
	return f.value, nil
}

func (f importTransitionStoreFake) CreateOnboardingImport(context.Context, *store.OnboardingImportCreation) (*store.OnboardingImport, error) {
	return f.transition("create")
}

func (f importTransitionStoreFake) ResolveOnboardingUpload(context.Context, store.OnboardingUpload) (store.OnboardingUploadResolution, error) {
	value, err := f.transition("resolve upload")
	return store.OnboardingUploadResolution{Committed: value}, err
}

func (f importTransitionStoreFake) CompleteOnboardingImportPreview(context.Context, *store.OnboardingImportPreviewCompletion) (*store.OnboardingImport, error) {
	return f.transition("complete preview")
}

func (f importTransitionStoreFake) CommitOnboardingImport(context.Context, *store.OnboardingImportCommit) (*store.OnboardingImport, error) {
	return f.transition("commit")
}

func (f importTransitionStoreFake) CompleteOnboardingImportRow(context.Context, *store.OnboardingImportRowCompletion) (*store.OnboardingImport, error) {
	return f.transition("complete row")
}

func (f importTransitionStoreFake) FinishOnboardingImport(context.Context, *store.OnboardingImportFinish) (*store.OnboardingImport, error) {
	return f.transition("finish")
}

func (f importTransitionStoreFake) CancelOnboardingImport(context.Context, *store.OnboardingImportCancellation) (*store.OnboardingImport, error) {
	return f.transition("cancel")
}

func (f importTransitionStoreFake) FailOnboardingImport(context.Context, *store.OnboardingImportFailure) (*store.OnboardingImport, error) {
	return f.transition("fail")
}

type importScopeClassesFake struct {
	store.ClassStore
	unitID model.AcademicUnitID
}

func (f importScopeClassesFake) GetAcademicUnitID(context.Context, model.ClassID) (model.AcademicUnitID, error) {
	return f.unitID, nil
}

type importScopeUnitsFake struct {
	store.AcademicUnitStore
	ancestors []*model.AcademicUnit
	err       error
}

func (f importScopeUnitsFake) ListAncestors(context.Context, model.AcademicUnitID) ([]*model.AcademicUnit, error) {
	return f.ancestors, f.err
}

// importEffectsFixture is a Class in an Academic Unit under a root unit, and
// a sibling unit beside it whose subscribers must hear nothing.
type importEffectsFixture struct {
	institutionID model.InstitutionID
	rootID        model.AcademicUnitID
	unitID        model.AcademicUnitID
	siblingID     model.AcademicUnitID
	classID       model.ClassID
	events        []string
	publisher     *realtimetest.Publisher
	service       *Service
}

func newImportEffectsFixture() *importEffectsFixture {
	f := &importEffectsFixture{
		institutionID: model.NewInstitutionID(), rootID: model.NewAcademicUnitID(), unitID: model.NewAcademicUnitID(),
		siblingID: model.NewAcademicUnitID(), classID: model.NewClassID(),
	}
	f.publisher = &realtimetest.Publisher{Observe: func(call realtimetest.Call) {
		f.events = append(f.events, string(call.Method)+" "+call.Event.Name)
	}}
	f.service = &Service{
		classes: importScopeClassesFake{unitID: f.unitID},
		academicUnits: importScopeUnitsFake{ancestors: []*model.AcademicUnit{
			{ID: f.unitID, InstitutionID: f.institutionID, ParentID: f.rootID},
			{ID: f.rootID, InstitutionID: f.institutionID},
		}},
		authorization: f.publisher, publisher: f.publisher,
	}
	return f
}

func (f *importEffectsFixture) imports(value *store.OnboardingImport, err error) announcingImports {
	return announcingImports{
		OnboardingImportStore: importTransitionStoreFake{events: &f.events, value: value, err: err},
		service:               f.service,
	}
}

func importChanged(t *testing.T, value *store.OnboardingImport, scope model.Resource) realtimetest.Call {
	t.Helper()
	event, err := realtime.NewOnboardingImportChangedEvent(value.ID, value.State, scope)
	require.NoError(t, err)
	return realtimetest.Call{Method: realtimetest.Publish, Event: event}
}

func TestImportTransitionsAnnounceToTheImportScopeAndEveryEnclosingScope(t *testing.T) {
	t.Parallel()

	f := newImportEffectsFixture()
	value := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportStudentClass,
		State: model.OnboardingImportExecuting, ScopeType: model.RoleScopeClass, ScopeID: f.classID.String()}

	committed, err := f.imports(value, nil).CommitOnboardingImport(context.Background(), &store.OnboardingImportCommit{})

	require.NoError(t, err)
	require.Same(t, value, committed)
	// The sibling unit is in no published scope, so its subscribers hear
	// nothing of this import.
	require.Equal(t, []realtimetest.Call{
		importChanged(t, value, model.Resource{Type: model.ResourceClass, ID: f.classID.String()}),
		importChanged(t, value, model.Resource{Type: model.ResourceAcademicUnit, ID: f.unitID.String()}),
		importChanged(t, value, model.Resource{Type: model.ResourceAcademicUnit, ID: f.rootID.String()}),
		importChanged(t, value, model.Resource{Type: model.ResourceInstitution, ID: f.institutionID.String()}),
	}, f.publisher.Calls())
	require.Equal(t, "commit", f.events[0], "the event follows the committed transition")
}

func TestEveryImportTransitionAnnouncesOnceAfterItCommits(t *testing.T) {
	t.Parallel()

	transitions := map[string]func(context.Context, announcingImports) (*store.OnboardingImport, error){
		"create": func(ctx context.Context, imports announcingImports) (*store.OnboardingImport, error) {
			return imports.CreateOnboardingImport(ctx, &store.OnboardingImportCreation{})
		},
		"resolve upload": func(ctx context.Context, imports announcingImports) (*store.OnboardingImport, error) {
			outcome, err := imports.ResolveOnboardingUpload(ctx, store.OnboardingUpload{})
			return outcome.Committed, err
		},
		"complete preview": func(ctx context.Context, imports announcingImports) (*store.OnboardingImport, error) {
			return imports.CompleteOnboardingImportPreview(ctx, &store.OnboardingImportPreviewCompletion{})
		},
		"commit": func(ctx context.Context, imports announcingImports) (*store.OnboardingImport, error) {
			return imports.CommitOnboardingImport(ctx, &store.OnboardingImportCommit{})
		},
		"finish": func(ctx context.Context, imports announcingImports) (*store.OnboardingImport, error) {
			return imports.FinishOnboardingImport(ctx, &store.OnboardingImportFinish{})
		},
		"cancel": func(ctx context.Context, imports announcingImports) (*store.OnboardingImport, error) {
			return imports.CancelOnboardingImport(ctx, &store.OnboardingImportCancellation{})
		},
		"fail": func(ctx context.Context, imports announcingImports) (*store.OnboardingImport, error) {
			return imports.FailOnboardingImport(ctx, &store.OnboardingImportFailure{})
		},
	}
	for name, transition := range transitions {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newImportEffectsFixture()
			value := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportInstitution,
				State: model.OnboardingImportCompleted, ScopeType: model.RoleScopeInstitution, ScopeID: f.institutionID.String()}

			_, err := transition(context.Background(), f.imports(value, nil))
			require.NoError(t, err)
			require.Equal(t, []string{name, "Publish onboarding_import.changed"}, f.events)
			require.Equal(t, []realtimetest.Call{
				importChanged(t, value, model.Resource{Type: model.ResourceInstitution, ID: f.institutionID.String()}),
			}, f.publisher.Calls())

			failed := newImportEffectsFixture()
			refused := errors.New("revision conflict")
			_, err = transition(context.Background(), failed.imports(value, refused))
			require.ErrorIs(t, err, refused)
			require.Equal(t, []string{name}, failed.events, "a refused transition announces nothing")
		})
	}
}

func TestImportEffectsAnnounceNeitherRowsNorStudentProgressions(t *testing.T) {
	t.Parallel()

	f := newImportEffectsFixture()
	value := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportStudentClass,
		State: model.OnboardingImportExecuting, ScopeType: model.RoleScopeClass, ScopeID: f.classID.String()}
	_, err := f.imports(value, nil).CompleteOnboardingImportRow(context.Background(), &store.OnboardingImportRowCompletion{})
	require.NoError(t, err)

	progression := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportStudentProgression,
		State: model.OnboardingImportPreviewReady, ScopeType: model.RoleScopeClass, ScopeID: f.classID.String()}
	_, err = f.imports(progression, nil).CompleteOnboardingImportPreview(context.Background(), &store.OnboardingImportPreviewCompletion{})
	require.NoError(t, err)

	require.Equal(t, []string{"complete row", "complete preview"}, f.events)
}

// A filter preview is readable by its creator alone, so its transitions reach
// only the creator's connections and never an onboarding_batch.view
// subscription at its scope.
func TestFilterPreviewTransitionsTellOnlyTheirCreator(t *testing.T) {
	t.Parallel()

	f := newImportEffectsFixture()
	creatorID := model.NewUserID()
	value := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportAcademicAdministrationFilter,
		State: model.OnboardingImportPreviewReady, ScopeType: model.RoleScopeClass, ScopeID: f.classID.String(),
		ActorUserID: creatorID, Revision: 2}

	_, err := f.imports(value, nil).CompleteOnboardingImportPreview(context.Background(), &store.OnboardingImportPreviewCompletion{})

	require.NoError(t, err)
	event, err := realtime.NewCreatorOnboardingImportChangedEvent(creatorID, value.ID, value.State, realtime.OnboardingImportProgress{Revision: 2})
	require.NoError(t, err)
	require.Equal(t, []realtimetest.Call{{Method: realtimetest.Publish, Event: event}}, f.publisher.Calls())
	require.Equal(t, creatorID, f.publisher.Calls()[0].Event.UserID)
	require.Empty(t, f.publisher.Calls()[0].Event.Action, "no scoped subscription receives a filter preview")
	require.Equal(t, []string{"complete preview", "Publish onboarding_import.changed"}, f.events,
		"the creator hears of the preview after its transition commits")
}

func TestImportEffectsStillTellTheOwnScopeWhenEnclosingScopesCannotBeRead(t *testing.T) {
	t.Parallel()

	f := newImportEffectsFixture()
	unavailable := errors.New("database unavailable")
	f.service.academicUnits = importScopeUnitsFake{err: unavailable}
	value := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportTeacherAcademicUnit,
		State: model.OnboardingImportParsing, ScopeType: model.RoleScopeAcademicUnit, ScopeID: f.unitID.String()}

	_, err := f.imports(value, nil).CreateOnboardingImport(context.Background(), &store.OnboardingImportCreation{})

	require.NoError(t, err, "a failed effect never fails the committed transition")
	require.Equal(t, []realtimetest.Call{
		importChanged(t, value, model.Resource{Type: model.ResourceAcademicUnit, ID: f.unitID.String()}),
		{Method: realtimetest.Report, Operation: "onboarding_import.changed", Err: unavailable},
	}, f.publisher.Calls())
}

func TestScopedRoleAcceptanceTellsInvitationAndRoleViewers(t *testing.T) {
	t.Parallel()

	now := model.TimeFromMillis(1_800_000_000_000)
	unitID, parentID, inviterID, userID := model.NewAcademicUnitID(), model.NewAcademicUnitID(), model.NewUserID(), model.NewUserID()
	raw := model.NewCredentialToken()
	invitation, err := model.NewScopedRoleInvitation(model.ScopedRoleInvitationInput{
		ID: model.NewInvitationID(), Purpose: model.InvitationPurposeAcademicUnitRole, TargetEmail: "invited@example.edu",
		AcademicUnitID: unitID, RoleID: model.NewRoleID(), RoleActions: []string{string(model.ActionAcademicUnitView)},
		IntendedStartsAt: now, InviterUserID: inviterID, ScopeType: model.RoleScopeAcademicUnit, ScopeID: unitID.String(),
		ClaimHash: model.HashInvitationClaim(raw), IssuedAt: now,
	})
	require.NoError(t, err)
	accept := func(persistence store.InvitationStore) (*realtimetest.Publisher, error) {
		service := newInvitationServiceForTest(t, persistence, invitationAcademicUnitStoreFake{unit: &model.AcademicUnit{ID: unitID, ParentID: parentID}}, invitationRoleStoreFake{},
			permissiveAccess(t, accesstest.Options{}, nil), newTestComposer(t), now.Add(time.Minute))
		publisher := &realtimetest.Publisher{}
		service.publisher, service.authorization = publisher, publisher
		principal := model.Principal{UserID: userID, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
			CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password",
			AuthenticationStrength: model.AuthenticationSingleFactor, ClientType: model.SessionClientWeb, AuthenticatedAt: now}
		_, acceptErr := service.AcceptAcademicUnitRoleInvitation(context.Background(), invocation.New(principal, model.RequestMetadata{}),
			AcceptAcademicUnitRoleInvitationCommand{Claim: raw, Source: "127.0.0.1"})
		return publisher, acceptErr
	}

	publisher, err := accept(&invitationStoreFake{invitation: invitation})
	require.NoError(t, err)
	changed, err := realtime.NewInvitationChangedEvent(invitation.ID, model.InvitationAccepted,
		invitation.ScopeType, invitation.ScopeID, model.Resource{Type: model.ResourceAcademicUnit, ID: unitID.String()})
	require.NoError(t, err)
	calls := publisher.Calls()
	require.Len(t, calls, 5, "the invitation audience, accepting User's authority, then viewers of the User, binding and unit")
	require.Equal(t, []realtimetest.Call{
		{Method: realtimetest.Publish, Event: changed},
		{Method: realtimetest.InvalidateAuthorization, UserID: userID},
	}, calls[:2], "the invitation audience hears once, and the accepting User only of their new authority")
	userChanged, err := realtime.NewUserChangedEvent(userID)
	require.NoError(t, err)
	require.Equal(t, realtimetest.Call{Method: realtimetest.Publish, Event: userChanged}, calls[2], "the User's viewers refetch them")
	require.Equal(t, "role_binding.changed", calls[3].Event.Name)
	require.Equal(t, model.Resource{Type: model.ResourceAcademicUnit, ID: unitID.String()}, calls[3].Event.Resource,
		"only role_binding.view holders at the Invitation's unit hear of the grant")

	unitUpdated, err := realtime.NewAcademicUnitUpdatedEvent(unitID, parentID)
	require.NoError(t, err)
	require.Equal(t, realtimetest.Call{Method: realtimetest.Publish, Event: unitUpdated}, calls[4],
		"academic_unit.view subscribers refetch the unit after an administrator grant")

	publisher, err = accept(&replayedScopedRoleStoreFake{invitationStoreFake: &invitationStoreFake{invitation: invitation}})
	require.NoError(t, err)
	require.Empty(t, publisher.Calls(), "a replayed acceptance announces nothing again")

	publisher, err = accept(&invitationStoreFake{invitation: invitation,
		scopedAcceptErr: store.NewErrConflict("invitation", "invitation_role_binding_conflict", nil)})
	require.Error(t, err)
	require.Empty(t, publisher.Calls(), "a refused acceptance announces nothing")
}

type replayedScopedRoleStoreFake struct {
	*invitationStoreFake
}

func (f *replayedScopedRoleStoreFake) AcceptScopedRole(
	ctx context.Context,
	input *store.ScopedRoleInvitationAcceptance,
) (*store.ScopedRoleInvitationAcceptanceResult, error) {
	result, err := f.invitationStoreFake.AcceptScopedRole(ctx, input)
	if err != nil {
		return nil, err
	}
	result.Replayed = true
	return result, nil
}

type progressReadFake struct {
	store.OnboardingImportStore
	value *store.OnboardingImport
}

func (f *progressReadFake) GetOnboardingImport(context.Context, model.OnboardingImportID) (*store.OnboardingImport, error) {
	copied := *f.value
	return &copied, nil
}

// A running filter preview tells its creator how far it has come at most
// once a second, with counts only, whatever the row rate.
func TestRunningFilterPreviewAnnouncesProgressAtMostOnceASecond(t *testing.T) {
	t.Parallel()

	f := newImportEffectsFixture()
	creatorID := model.NewUserID()
	value := &store.OnboardingImport{ID: model.NewOnboardingImportID(), Mode: model.OnboardingImportAcademicAdministrationFilter,
		State: model.OnboardingImportExecuting, ActorUserID: creatorID, ToProcessRows: 1269, Revision: 10}
	f.service.imports = &progressReadFake{value: value}
	start := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	now := start
	f.service.now = func() time.Time { return now }

	var announcedAt time.Time
	for row := 1; row <= 25; row++ {
		value.ProcessedRows, value.Revision = row, int64(10+row)
		now = start.Add(time.Duration(row) * 100 * time.Millisecond)
		announcedAt = f.service.announceCreatorProgress(context.Background(), value.ID, announcedAt)
	}

	calls := f.publisher.Calls()
	require.Len(t, calls, 3, "rows at 0.1 s, 1.1 s and 2.1 s are announced; the other 22 are not")
	var data struct {
		ProcessedRows int    `json:"processed_rows"`
		ToProcess     int    `json:"to_process"`
		Revision      int64  `json:"revision"`
		State         string `json:"state"`
	}
	require.NoError(t, json.Unmarshal(calls[2].Event.Data, &data))
	require.Equal(t, 21, data.ProcessedRows)
	require.Equal(t, 1269, data.ToProcess)
	require.Equal(t, int64(31), data.Revision)
	for _, call := range calls {
		require.Equal(t, creatorID, call.Event.UserID, "only the creator hears progress")
		require.Empty(t, call.Event.Action, "no scoped subscription receives it")
		require.NotContains(t, string(call.Event.Data), "user", "the payload names no one")
	}
}
