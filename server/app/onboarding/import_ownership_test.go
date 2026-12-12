// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package onboarding

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type uncertainImportCreation struct {
	store.OnboardingImportStore
	OnboardingImportFiles
	AccountOperations
	reserved, confirmed              store.OnboardingUpload
	created                          *store.OnboardingImport
	staged                           model.OnboardingImportID
	reserveErr, lookupErr, removeErr error
	rollback                         bool
}

func (*uncertainImportCreation) ValidatePrincipal(context.Context, model.Principal) error { return nil }

func (f *uncertainImportCreation) ReserveOnboardingUpload(_ context.Context, upload store.OnboardingUpload) error {
	f.reserved = upload
	return f.reserveErr
}

func (f *uncertainImportCreation) ResolveOnboardingUpload(_ context.Context, upload store.OnboardingUpload) (store.OnboardingUploadResolution, error) {
	if f.lookupErr != nil || upload != f.reserved {
		return store.OnboardingUploadResolution{}, f.lookupErr
	}
	if f.rollback {
		return store.OnboardingUploadResolution{CleanupPending: true}, nil
	}
	return store.OnboardingUploadResolution{Committed: f.created}, nil
}

func (f *uncertainImportCreation) ConfirmOnboardingUploadCleanup(_ context.Context, upload store.OnboardingUpload) error {
	f.confirmed = upload
	return nil
}

func (f *uncertainImportCreation) StageOnboardingImport(_ context.Context, id model.OnboardingImportID, _ io.Reader, _ int64) (string, int64, error) {
	f.staged = id
	return "", 6, nil
}

func (f *uncertainImportCreation) RemoveOnboardingImport(context.Context, model.OnboardingImportID) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.staged = ""
	return nil
}

func (f *uncertainImportCreation) CreateOnboardingImport(_ context.Context, input *store.OnboardingImportCreation) (*store.OnboardingImport, error) {
	f.created = input.Import
	return nil, errors.New("commit acknowledgement lost")
}

func (fixture *uncertainImportCreation) upload(t *testing.T) (OnboardingImportView, error) {
	t.Helper()
	caller := sessionCaller(model.NewUserID(), time.Now())
	classID, periodID := model.NewClassID(), model.NewAcademicPeriodID()
	auth := classAccess(t, classID, grantAll(caller.Principal().UserID)...)

	service := &Service{imports: fixture, identity: fixture, content: fixture, now: time.Now,
		authorizer: auth.Authorizer, auditor: auth.Auditor.MutationAudit(),
		classes: testClassStore{classes: map[model.ClassID]*model.Class{classID: {ID: classID, AcademicPeriodID: periodID}}},
		periods: testPeriodStore{period: &model.AcademicPeriod{ID: periodID}}}
	return service.UploadOnboardingImport(t.Context(), caller, UploadOnboardingImportCommand{
		Mode: model.OnboardingImportStudentClass, ScopeType: model.RoleScopeClass, ScopeID: classID.String(),
		Body: strings.NewReader("email\n"),
	})
}

func TestUploadPreservesCSVAfterUncertainCommit(t *testing.T) {
	t.Parallel()
	fixture := &uncertainImportCreation{lookupErr: errors.New("ownership lookup unavailable")}
	_, err := fixture.upload(t)
	require.Error(t, err)
	require.NotNil(t, fixture.created)
	require.Equal(t, fixture.created.ID, fixture.staged)
	require.Equal(t, fixture.created.ParseJobID, fixture.reserved.ParseJobID)
	require.Zero(t, fixture.confirmed)
}

func TestUploadResolvesCSVCommitBeforeRemovingBytes(t *testing.T) {
	t.Parallel()
	t.Run("reservation failed", func(t *testing.T) {
		fixture := &uncertainImportCreation{reserveErr: errors.New("reservation refused")}
		_, err := fixture.upload(t)
		require.Error(t, err)
		require.Empty(t, fixture.staged)
		require.Nil(t, fixture.created)
	})
	t.Run("committed", func(t *testing.T) {
		fixture := &uncertainImportCreation{}
		view, err := fixture.upload(t)
		require.NoError(t, err)
		require.Equal(t, fixture.reserved.ID, view.ID)
		require.Equal(t, view.ID, fixture.staged)
		require.Zero(t, fixture.confirmed)
	})
	t.Run("rolled back", func(t *testing.T) {
		fixture := &uncertainImportCreation{rollback: true}
		_, err := fixture.upload(t)
		require.Error(t, err)
		require.Empty(t, fixture.staged)
		require.Equal(t, fixture.reserved, fixture.confirmed)
	})
	t.Run("cleanup pending", func(t *testing.T) {
		fixture := &uncertainImportCreation{rollback: true, removeErr: errors.New("VFS unavailable")}
		_, err := fixture.upload(t)
		require.Error(t, err)
		require.Equal(t, fixture.reserved.ID, fixture.staged)
		require.Zero(t, fixture.confirmed)
	})
}
