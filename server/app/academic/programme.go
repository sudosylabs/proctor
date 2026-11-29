// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package academic

import (
	"context"
	"strings"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/paging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ListProgrammesQuery is the input of ListProgrammes.
type ListProgrammesQuery struct {
	AcademicUnitID model.AcademicUnitID
	Query          string
	paging.NameQuery
}

// CreateProgrammeCommand is the input of CreateProgramme.
type CreateProgrammeCommand struct {
	AcademicUnitID model.AcademicUnitID
	Kind           model.ProgrammeKind
	Name           string
	DisplayName    string
	Description    string
}

// UpdateProgrammeCommand is the input of UpdateProgramme.
type UpdateProgrammeCommand struct {
	ExpectedRevision *int64
	ID               model.ProgrammeID
	Kind             *model.ProgrammeKind
	Name             *string
	DisplayName      *string
	Description      *string
}

// ArchiveProgrammeCommand is the input of ArchiveProgramme.
type ArchiveProgrammeCommand struct {
	ExpectedRevision *int64
	ID               model.ProgrammeID
}

// GetProgramme needs programme.view.
func (s *Service) GetProgramme(ctx context.Context, inv invocation.Invocation, id model.ProgrammeID) (*ProgrammeView, error) {
	if !id.IsValid() {
		return nil, apperror.New("request.invalid").WithField("field", "programme_id")
	}
	resource := model.Resource{Type: model.ResourceProgramme, ID: id.String()}
	if err := s.authorizer.Authorize(ctx, inv, model.ActionProgrammeView, resource); err != nil {
		return nil, err
	}
	programme, err := s.programmes.Get(ctx, id)
	if err != nil {
		return nil, programmeStoreErrors.Translate(err)
	}
	counts, err := s.programmeCounts(ctx, inv, programme.AcademicUnitID, []*model.Programme{programme})
	if err != nil {
		return nil, err
	}
	return &ProgrammeView{Programme: programme, StructureCounts: counts}, nil
}

// ListProgrammes lists a unit's programmes; it needs programme.view on the
// unit.
func (s *Service) ListProgrammes(
	ctx context.Context,
	inv invocation.Invocation,
	query ListProgrammesQuery,
) (ProgrammePage, error) {
	unitID := query.AcademicUnitID
	if !unitID.IsValid() {
		return ProgrammePage{}, apperror.New("request.invalid").WithField("field", "academic_unit_id")
	}

	limit, probe, err := paging.ResolveLimit(query.Limit, "limit")
	if err != nil {
		return ProgrammePage{}, err
	}

	if err = s.authorizer.Authorize(
		ctx,
		inv,
		model.ActionProgrammeView,
		model.Resource{Type: model.ResourceAcademicUnit, ID: unitID.String()},
	); err != nil {
		return ProgrammePage{}, err
	}

	options := store.AcademicNameListOptions{
		Term:      strings.TrimSpace(query.Query),
		AfterName: query.AfterName,
		AfterID:   query.AfterID,
		Limit:     probe,
	}
	programmes, err := s.programmes.SearchByAcademicUnit(ctx, unitID, options)
	if err != nil {
		return ProgrammePage{}, programmeStoreErrors.Translate(err)
	}

	page := paging.Counted[*model.Programme]{Page: paging.New(programmes, limit)}
	total, consistent, err := paging.CountFirst(query.AfterID == "", len(page.Items), func(maximum int) (int, error) {
		return s.programmes.CountByAcademicUnit(ctx, unitID, options, maximum)
	})
	if err != nil {
		return ProgrammePage{}, programmeStoreErrors.Translate(err)
	}
	if !consistent {
		return ProgrammePage{}, apperror.New("administration.unavailable").WithField("resource", "programme")
	}

	page.Total = total
	counts, err := s.programmeCounts(ctx, inv, unitID, page.Items)
	if err != nil {
		return ProgrammePage{}, err
	}
	return ProgrammePage{Counted: page, StructureCounts: counts}, nil
}

// CreateProgramme needs programme.manage.
func (s *Service) CreateProgramme(
	ctx context.Context,
	inv invocation.Invocation,
	command CreateProgrammeCommand,
) (*model.Programme, error) {
	unitID := command.AcademicUnitID
	if !unitID.IsValid() {
		return nil, apperror.New("request.invalid").WithField("field", "academic_unit_id")
	}

	resource := model.Resource{Type: model.ResourceAcademicUnit, ID: unitID.String()}
	scope, err := s.authorizer.AuthorizeWithScope(ctx, inv, model.ActionProgrammeManage, resource)
	scopeType, scopeID := scope.ScopeType, scope.ScopeID
	if err != nil {
		return nil, err
	}

	programmeID, err := model.ParseProgrammeID(s.newID())
	if err != nil {
		return nil, apperror.New("request.invalid").WithField("field", "programme_id").Wrap(err)
	}

	academicUnitID := unitID
	candidate := &model.Programme{
		Kind:           command.Kind,
		AcademicUnitID: academicUnitID,
		Name:           command.Name,
		DisplayName:    command.DisplayName,
		Description:    command.Description,
	}
	candidate.PrepareCreate(programmeID, s.now())
	input := &store.ProgrammeCreation{Programme: candidate}
	if err := input.Validate(); err != nil {
		return nil, apperror.DomainInvalid("programme.invalid", err)
	}

	return access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     model.ActionProgrammeManage,
			Resource:   resource,
			ScopeType:  scopeType,
			ScopeID:    scopeID,
			Operation:  "create",
			Value:      candidate.Auditable(),
			At:         s.now(),
		},
		func(ctx context.Context, reference access.MutationReference) (*model.Programme, error) {
			input.AuditEventID, input.AuditAt = reference.ID, reference.MutationAt
			return s.programmes.Create(ctx, input)
		},
		programmeStoreErrors.Translate,
	)
}

// UpdateProgramme needs programme.manage.
func (s *Service) UpdateProgramme(
	ctx context.Context,
	inv invocation.Invocation,
	command UpdateProgrammeCommand,
) (*model.Programme, error) {
	current, scopeType, scopeID, err := s.getForMutation(ctx, inv, command.ID)
	if err != nil {
		return nil, err
	}
	if err := checkAcademicRevision(command.ExpectedRevision, current.Revision, "programme.conflict"); err != nil {
		return nil, err
	}

	candidate := *current
	if command.Kind != nil {
		candidate.Kind = *command.Kind
	}
	if command.Name != nil {
		candidate.Name = *command.Name
	}
	if command.DisplayName != nil {
		candidate.DisplayName = *command.DisplayName
	}
	if command.Description != nil {
		candidate.Description = *command.Description
	}

	candidate.PrepareUpdate(s.now())
	input := &store.ProgrammeUpdate{Programme: &candidate}
	if err := input.Validate(); err != nil {
		return nil, apperror.DomainInvalid("programme.invalid", err)
	}

	resource := model.Resource{Type: model.ResourceProgramme, ID: current.ID.String()}
	return access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     model.ActionProgrammeManage,
			Resource:   resource,
			ScopeType:  scopeType,
			ScopeID:    scopeID,
			Operation:  "patch",
			Value:      candidate.Auditable(),
			Prior:      current.Auditable(),
			At:         s.now(),
		},
		func(ctx context.Context, reference access.MutationReference) (*model.Programme, error) {
			input.AuditEventID, input.AuditAt = reference.ID, reference.MutationAt
			return s.programmes.Update(ctx, input)
		},
		programmeStoreErrors.Translate,
	)
}

// ArchiveProgramme needs programme.manage.
func (s *Service) ArchiveProgramme(ctx context.Context, inv invocation.Invocation, command ArchiveProgrammeCommand) error {
	current, scopeType, scopeID, err := s.getForMutation(ctx, inv, command.ID)
	if err != nil {
		return err
	}
	if revisionErr := checkAcademicRevision(command.ExpectedRevision, current.Revision, "programme.conflict"); revisionErr != nil {
		return revisionErr
	}

	resource := model.Resource{Type: model.ResourceProgramme, ID: current.ID.String()}
	_, err = access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     model.ActionProgrammeManage,
			Resource:   resource,
			ScopeType:  scopeType,
			ScopeID:    scopeID,
			Operation:  "archive",
			Prior:      current.Auditable(),
			At:         s.now(),
		},
		func(ctx context.Context, reference access.MutationReference) (*model.Programme, error) {
			return s.programmes.Archive(ctx, &store.ProgrammeArchive{
				ExpectedRevision: current.Revision,
				ID:               current.ID,
				ArchiveAt:        reference.MutationAt,
				AuditEventID:     reference.ID,
				AuditAt:          reference.MutationAt,
			})
		},
		programmeStoreErrors.Translate,
	)
	return err
}

func (s *Service) getForMutation(
	ctx context.Context,
	inv invocation.Invocation,
	id model.ProgrammeID,
) (*model.Programme, model.RoleScopeType, string, error) {
	if !id.IsValid() {
		return nil, "", "", apperror.New("request.invalid").WithField("field", "programme_id")
	}

	scope, err := s.authorizer.AuthorizeWithScope(
		ctx,
		inv,
		model.ActionProgrammeManage,
		model.Resource{Type: model.ResourceProgramme, ID: id.String()},
	)
	scopeType, scopeID := scope.ScopeType, scope.ScopeID
	if err != nil {
		return nil, "", "", err
	}

	programme, err := s.programmes.Get(ctx, id)
	if err != nil {
		return nil, "", "", programmeStoreErrors.Translate(err)
	}

	return programme, scopeType, scopeID, nil
}

var programmeStoreErrors = apperror.AdministrationStoreTable("programme", "programme.conflict", "programme.invalid", nil)
