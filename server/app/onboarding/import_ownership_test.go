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
	committed, staged model.OnboardingImportID
}

func (*uncertainImportCreation) ValidatePrincipal(context.Context, model.Principal) error { return nil }

func (f *uncertainImportCreation) StageOnboardingImport(_ context.Context, id model.OnboardingImportID, _ io.Reader, _ int64) (string, int64, error) {
	f.staged = id
	return "", 6, nil
}

func (f *uncertainImportCreation) RemoveOnboardingImport(context.Context, model.OnboardingImportID) error {
	f.staged = ""
	return nil
}

func (f *uncertainImportCreation) CreateOnboardingImport(_ context.Context, input *store.OnboardingImportCreation) (*store.OnboardingImport, error) {
	f.committed = input.Import.ID
	return nil, errors.New("commit acknowledgement lost")
}

func TestUploadPreservesCSVAfterUncertainCommit(t *testing.T) {
	t.Parallel()
	caller := sessionCaller(model.NewUserID(), time.Now())
	classID, periodID := model.NewClassID(), model.NewAcademicPeriodID()
	auth := classAccess(t, classID, grantAll(caller.Principal().UserID)...)
	fixture := &uncertainImportCreation{}
	service := &Service{imports: fixture, identity: fixture, content: fixture, now: time.Now,
		authorizer: auth.Authorizer, auditor: auth.Auditor.MutationAudit(),
		classes: testClassStore{classes: map[model.ClassID]*model.Class{classID: {ID: classID, AcademicPeriodID: periodID}}},
		periods: testPeriodStore{period: &model.AcademicPeriod{ID: periodID}}}
	_, err := service.UploadOnboardingImport(t.Context(), caller, UploadOnboardingImportCommand{
		Mode: model.OnboardingImportStudentClass, ScopeType: model.RoleScopeClass, ScopeID: classID.String(),
		Body: strings.NewReader("email\n"),
	})
	require.Error(t, err)
	require.NotEmpty(t, fixture.committed)
	require.Equal(t, fixture.committed, fixture.staged)
}
