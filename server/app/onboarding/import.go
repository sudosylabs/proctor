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
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/paging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const onboardingImportRetention = 7 * 24 * time.Hour

type UploadOnboardingImportCommand struct {
	Mode      model.OnboardingImportMode
	ScopeType model.RoleScopeType
	ScopeID   string
	RoleID    model.RoleID
	// FileName is optional; it must be a base name of 1 to 255 runes.
	FileName *string
	Body     io.Reader
}

// OnboardingImportView summarizes an import or student progression. It
// carries no uploaded row content and nothing of the frozen actor principal.
type OnboardingImportView struct {
	ID                  model.OnboardingImportID
	Mode                model.OnboardingImportMode
	State               model.OnboardingImportState
	ScopeType           model.RoleScopeType
	ScopeID             string
	RoleID              model.RoleID
	SourcePeriodID      model.AcademicPeriodID
	SourceClassID       model.ClassID
	DestinationPeriodID model.AcademicPeriodID
	DestinationClassID  model.ClassID
	// SourceClassName and DestinationClassName are set only for student
	// progressions.
	SourceClassName      string
	DestinationClassName string
	EffectiveAt          time.Time
	PreviewDigest        string
	IgnoredHeaders       []string
	TotalRows            int
	ValidRows            int
	InvalidRows          int
	SucceededRows        int
	NoOpRows             int
	FailedRows           int
	SkippedRows          int
	ToProcessRows        int
	ProcessedRows        int
	CommitPolicy         model.OnboardingImportCommitPolicy
	ParseJobID           model.JobID
	ExecutionJobID       model.JobID
	CreatedAt            time.Time
	UpdatedAt            time.Time
	ExpiresAt            time.Time
	Revision             int64
	FailureCode          string
	FileName             string
	// CreatedByUserID is who uploaded the import or started the progression.
	CreatedByUserID model.UserID
	CommittedAt     model.OptionalTime
	FinishedAt      model.OptionalTime
}

// OnboardingImportRowView shows the person a row names only as the file
// gave them: a display name and a masked address, never the address itself.
// UserID is the account the row was matched to, when there is one.
type OnboardingImportRowView struct {
	RowNumber         int
	Reference         string
	Operation         string
	Status            model.OnboardingImportRowStatus
	PreviewCode       string
	PublicCode        string
	InvitationID      model.InvitationID
	ResourceID        string
	PersonDisplayName string
	PersonEmailMasked string
	UserID            model.UserID
}

// ListOnboardingImportsQuery selects one page of administrative imports.
// BeforeCreatedAt and BeforeID are both set or both zero.
type ListOnboardingImportsQuery struct {
	States          []model.OnboardingImportState
	Ascending       bool
	BeforeCreatedAt time.Time
	BeforeID        model.OnboardingImportID
	Limit           int
}

func (s *Service) requireImports() error {
	if s.imports == nil {
		return apperror.New("onboarding_import.unavailable")
	}
	return nil
}

// UploadOnboardingImport stages an import file and queues its parse job.
func (s *Service) UploadOnboardingImport(
	ctx context.Context,
	inv invocation.Invocation,
	command UploadOnboardingImportCommand,
) (OnboardingImportView, error) {
	command.ScopeID = strings.TrimSpace(command.ScopeID)
	command.RoleID = model.RoleID(strings.TrimSpace(command.RoleID.String()))
	if command.Body == nil ||
		command.Mode == model.OnboardingImportStudentProgression ||
		model.ValidateOnboardingImportScope(command.Mode, command.ScopeType, command.ScopeID) != nil ||
		(command.Mode == model.OnboardingImportTeacherAcademicUnit && !command.RoleID.IsValid()) ||
		(command.Mode != model.OnboardingImportTeacherAcademicUnit && command.RoleID != "") {
		return OnboardingImportView{}, apperror.New("request.invalid")
	}

	fileName := ""
	if command.FileName != nil {
		var valid bool
		if fileName, valid = model.NormalizeOnboardingImportFileName(*command.FileName); !valid {
			return OnboardingImportView{}, apperror.Invalid("request.invalid", "file_name")
		}
	}

	if err := s.requireImports(); err != nil {
		return OnboardingImportView{}, err
	}

	resource := onboardingImportResource(command.ScopeType, command.ScopeID)
	if err := s.authorize(ctx, inv, model.ActionOnboardingBatchManage, resource); err != nil {
		return OnboardingImportView{}, err
	}
	if err := s.validatePrincipal(ctx, inv.Principal()); err != nil {
		return OnboardingImportView{}, err
	}
	if err := s.validateExternalTarget(ctx, inv, command.Mode, command.ScopeID, command.RoleID.String(), true); err != nil {
		return OnboardingImportView{}, err
	}

	at := model.TimeUTC(s.now())
	created, err := access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     model.ActionOnboardingBatchManage,
			Resource:   resource,
			ScopeType:  command.ScopeType,
			ScopeID:    command.ScopeID,
			Operation:  "onboarding_import.upload",
			Value:      map[string]any{"mode": command.Mode, "scope_type": command.ScopeType, "scope_id": command.ScopeID},
			At:         at,
		},
		func(ctx context.Context, reference access.MutationReference) (*store.OnboardingImport, error) {
			id := model.NewOnboardingImportID()
			job, jobErr := newOnboardingImportJob(model.JobTypeOnboardingImportParse, id, at)
			if jobErr != nil {
				return nil, jobErr
			}
			upload := store.OnboardingUpload{ID: id, ParseJobID: job.ID}
			if err := s.imports.ReserveOnboardingUpload(ctx, upload); err != nil {
				return nil, err
			}
			if _, _, stageErr := s.content.StageOnboardingImport(ctx, id, command.Body, store.OnboardingImportMaximumBytes); stageErr != nil {
				if s.content.IsOnboardingImportTooLarge(stageErr) {
					return s.resolveUpload(ctx, upload, apperror.New("onboarding_import.file_invalid").Wrap(stageErr))
				}
				return s.resolveUpload(ctx, upload, apperror.New("onboarding_import.unavailable").Wrap(stageErr))
			}

			value := &store.OnboardingImport{
				ID:          id,
				Mode:        command.Mode,
				State:       model.OnboardingImportParsing,
				ScopeType:   command.ScopeType,
				ScopeID:     command.ScopeID,
				ActorUserID: inv.Principal().UserID,
				Principal:   inv.Principal(),
				ParseJobID:  job.ID,
				CreatedAt:   at,
				UpdatedAt:   at,
				ExpiresAt:   at.Add(onboardingImportRetention),
				Revision:    1,
				FileName:    fileName,
			}
			if command.RoleID != "" {
				value.RoleID = command.RoleID
			}

			saved, createErr := s.imports.CreateOnboardingImport(ctx, &store.OnboardingImportCreation{
				Import:       value,
				ParseJob:     job,
				AuditEventID: reference.ID,
				AuditAt:      reference.MutationAt,
			})
			if createErr != nil {
				return s.resolveUpload(ctx, upload, createErr)
			}
			return saved, nil
		},
		onboardingImportStoreErrors.Translate,
	)
	if err != nil {
		return OnboardingImportView{}, err
	}
	if s.wake != nil {
		s.wake()
	}

	return onboardingImportView(created), nil
}

// resolveUpload never infers a rollback from a failed commit or read.
// Maintenance retries any cleanup not confirmed here.
func (s *Service) resolveUpload(ctx context.Context, upload store.OnboardingUpload, cause error) (*store.OnboardingImport, error) {
	outcome, err := s.imports.ResolveOnboardingUpload(ctx, upload)
	if err != nil {
		return nil, cause
	}
	if outcome.Committed != nil {
		return outcome.Committed, nil
	}
	if outcome.CleanupPending && s.content.RemoveOnboardingImport(ctx, upload.ID) == nil {
		_ = s.imports.ConfirmOnboardingUploadCleanup(ctx, upload)
	}
	return nil, cause
}

func newOnboardingImportJob(kind model.JobType, id model.OnboardingImportID, at time.Time) (*model.Job, error) {
	command, err := json.Marshal(onboardingImportJobCommand{ImportID: id.String()})
	if err != nil {
		return nil, err
	}
	return model.NewJob(model.NewJobID(), kind, command, string(kind)+":"+id.String(), at, at, 8)
}

// GetOnboardingImport reads one import with its rows; a filter preview
// reads as absent here.
func (s *Service) GetOnboardingImport(
	ctx context.Context,
	inv invocation.Invocation,
	id model.OnboardingImportID,
) (OnboardingImportView, []OnboardingImportRowView, error) {
	return s.getImport(ctx, inv, id, "")
}

// countOpenOnboardingImports authorizes like GetOnboardingImport and stops at
// maximum. Student progressions are authorized per class pair and are not
// counted.
func (s *Service) countOpenOnboardingImports(ctx context.Context, inv invocation.Invocation, maximum int) (int, error) {
	if err := s.requireImports(); err != nil {
		return 0, err
	}
	scope, err := s.visibility(ctx, inv, model.ActionOnboardingBatchView)
	if err != nil {
		return 0, err
	}
	total, err := s.imports.CountOpenOnboardingImports(ctx, store.OnboardingImportVisibilityScope(scope), maximum)
	if err != nil {
		return 0, onboardingImportStoreErrors.Translate(err)
	}
	return total, nil
}

func (s *Service) getImport(
	ctx context.Context,
	inv invocation.Invocation,
	id model.OnboardingImportID,
	expectedMode model.OnboardingImportMode,
) (OnboardingImportView, []OnboardingImportRowView, error) {
	if err := s.requireImports(); err != nil {
		return OnboardingImportView{}, nil, err
	}

	value, err := s.getStoredOnboardingImport(ctx, id)
	if err != nil {
		return OnboardingImportView{}, nil, onboardingImportStoreErrors.Translate(err)
	}
	if err = s.authorizeImport(ctx, inv, value, false); err != nil {
		return OnboardingImportView{}, nil, err
	}
	if err = requireImportMode(value, expectedMode); err != nil {
		return OnboardingImportView{}, nil, err
	}

	rows := make([]OnboardingImportRowView, 0, value.TotalRows)
	for after := 0; ; {
		page, pageErr := s.imports.ListOnboardingImportRows(ctx, id, after, store.OnboardingImportPageSize)
		if pageErr != nil {
			return OnboardingImportView{}, nil, onboardingImportStoreErrors.Translate(pageErr)
		}

		for _, row := range page.Rows {
			rows = append(rows, safeOnboardingImportRow(row))
			after = row.RowNumber
		}

		if !page.More {
			break
		}
	}

	return onboardingImportView(value), rows, nil
}

// ListOnboardingImports lists the unexpired administrative imports the caller
// could read one by one, recorded as one authorization decision. Student
// progressions authorize per class and are never listed here.
func (s *Service) ListOnboardingImports(
	ctx context.Context,
	inv invocation.Invocation,
	query ListOnboardingImportsQuery,
) (paging.Page[OnboardingImportView], error) {
	limit, probe, err := paging.ResolveLimit(query.Limit, "limit")
	if err != nil {
		return paging.Page[OnboardingImportView]{}, err
	}
	if len(query.States) > 8 {
		return paging.Page[OnboardingImportView]{}, apperror.Invalid("request.invalid", "state")
	}

	if validationErr := (store.OnboardingImportListOptions{States: query.States}).Validate(); validationErr != nil {
		return paging.Page[OnboardingImportView]{}, apperror.Invalid("request.invalid", "state")
	}
	states := make([]model.OnboardingImportState, 0, len(query.States))
	for _, state := range query.States {
		if !slices.Contains(states, state) {
			states = append(states, state)
		}
	}

	if (!query.BeforeID.IsZero() || !query.BeforeCreatedAt.IsZero()) && (!query.BeforeID.IsValid() || query.BeforeCreatedAt.IsZero()) {
		return paging.Page[OnboardingImportView]{}, apperror.Invalid("request.invalid", "cursor")
	}
	if err = s.requireImports(); err != nil {
		return paging.Page[OnboardingImportView]{}, err
	}

	scope, err := s.visibility(ctx, inv, model.ActionOnboardingBatchView)
	if err != nil {
		return paging.Page[OnboardingImportView]{}, err
	}

	options := store.OnboardingImportListOptions{
		Visibility: store.OnboardingImportVisibilityScope(scope),
		States:     states,
		Ascending:  query.Ascending,
		Limit:      probe,
	}
	if query.BeforeID.IsValid() {
		options.BeforeCreatedAt, options.BeforeID = model.TimeUTC(query.BeforeCreatedAt), query.BeforeID
	}

	values, err := s.imports.ListOnboardingImports(ctx, options)
	if err != nil {
		return paging.Page[OnboardingImportView]{}, onboardingImportStoreErrors.Translate(err)
	}
	if len(values) > probe {
		return paging.Page[OnboardingImportView]{}, apperror.New("onboarding_import.unavailable")
	}

	items := make([]OnboardingImportView, 0, len(values))
	for _, value := range values {
		items = append(items, onboardingImportView(value))
	}

	return paging.New(items, limit), nil
}

func (s *Service) authorizeImport(
	ctx context.Context,
	inv invocation.Invocation,
	value *store.OnboardingImport,
	mutation bool,
) error {
	if value == nil {
		return apperror.New("request.invalid")
	}

	if value.Mode != model.OnboardingImportStudentProgression {
		action := model.ActionOnboardingBatchView
		if mutation {
			action = model.ActionOnboardingBatchManage
		}

		return s.authorize(ctx, inv, action, onboardingImportResource(value.ScopeType, value.ScopeID))
	}

	for _, classID := range []model.ClassID{value.SourceClassID, value.DestinationClassID} {
		resource := model.Resource{Type: model.ResourceClass, ID: classID.String()}
		if err := s.authorize(ctx, inv, model.ActionAcademicProgressionManage, resource); err != nil {
			return err
		}

		if mutation {
			if err := s.authorize(ctx, inv, model.ActionClassMembersManage, resource); err != nil {
				return err
			}
		}
	}

	return nil
}

// requireImportMode reads an import of another mode as absent. The general
// surface (expected "") never serves filter previews, whose rows name users
// and are shown only through their own visibility-filtered surface.
func requireImportMode(value *store.OnboardingImport, expected model.OnboardingImportMode) error {
	if value == nil {
		return apperror.New("request.invalid")
	}
	if value.Mode == expected || (expected == "" && value.Mode != model.OnboardingImportAcademicAdministrationFilter) {
		return nil
	}

	resource := "student_progression"
	switch expected {
	case "":
		resource = "onboarding_import"
	case model.OnboardingImportAcademicAdministrationFilter:
		resource = "academic_administration_preview"
	}
	return apperror.New("resource.not_found").WithField("resource", resource)
}

func onboardingImportView(value *store.OnboardingImport) OnboardingImportView {
	if value == nil {
		return OnboardingImportView{}
	}
	return OnboardingImportView{
		ID:                  value.ID,
		Mode:                value.Mode,
		State:               value.State,
		ScopeType:           value.ScopeType,
		ScopeID:             value.ScopeID,
		RoleID:              value.RoleID,
		SourcePeriodID:      value.SourcePeriodID,
		SourceClassID:       value.SourceClassID,
		DestinationPeriodID: value.DestinationPeriodID,
		DestinationClassID:  value.DestinationClassID,
		EffectiveAt:         value.EffectiveAt,
		PreviewDigest:       value.PreviewDigest,
		IgnoredHeaders:      append([]string(nil), value.IgnoredHeaders...),
		TotalRows:           value.TotalRows,
		ValidRows:           value.ValidRows,
		InvalidRows:         value.InvalidRows,
		SucceededRows:       value.SucceededRows,
		NoOpRows:            value.NoOpRows,
		FailedRows:          value.FailedRows,
		SkippedRows:         value.SkippedRows,
		ToProcessRows:       value.ToProcessRows,
		ProcessedRows:       value.ProcessedRows,
		CommitPolicy:        value.CommitPolicy,
		ParseJobID:          value.ParseJobID,
		ExecutionJobID:      value.ExecutionJobID,
		CreatedAt:           value.CreatedAt,
		UpdatedAt:           value.UpdatedAt,
		ExpiresAt:           value.ExpiresAt,
		Revision:            value.Revision,
		FailureCode:         value.FailureCode,
		FileName:            value.FileName,
		CreatedByUserID:     value.ActorUserID,
		CommittedAt:         value.CommittedAt,
		FinishedAt:          value.FinishedAt,
	}
}

func safeOnboardingImportRow(row store.OnboardingImportRow) OnboardingImportRowView {
	view := OnboardingImportRowView{
		RowNumber:         row.RowNumber,
		Reference:         row.Reference,
		Operation:         row.Operation,
		Status:            row.Status,
		PreviewCode:       row.PreviewCode,
		PublicCode:        row.PublicCode,
		InvitationID:      row.InvitationID,
		ResourceID:        row.ResourceID,
		PersonDisplayName: row.DisplayName,
		UserID:            row.UserID,
	}
	if view.PersonDisplayName == "" {
		view.PersonDisplayName = strings.TrimSpace(row.FirstName + " " + row.LastName)
	}
	// Other onboarding_batch.view holders can open the import, so the address
	// is masked exactly as a mail delivery masks its recipient.
	if row.Email != "" {
		view.PersonEmailMasked = mail.MaskAddress(row.Email)
	}
	return view
}

func onboardingImportResource(scope model.RoleScopeType, id string) model.Resource {
	resourceType := model.ResourceInstitution
	if scope == model.RoleScopeAcademicUnit {
		resourceType = model.ResourceAcademicUnit
	}
	if scope == model.RoleScopeClass {
		resourceType = model.ResourceClass
	}
	return model.Resource{Type: resourceType, ID: id}
}

var onboardingImportStoreErrors = apperror.StoreTable{
	NotFound:    "resource.not_found",
	Conflict:    "onboarding_import.conflict",
	Invalid:     "request.invalid",
	Unavailable: "onboarding_import.unavailable",
}

func (s *Service) getStoredOnboardingImport(ctx context.Context, id model.OnboardingImportID) (*store.OnboardingImport, error) {
	query := store.OnboardingImportLookup{ID: id}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	return s.imports.GetOnboardingImport(ctx, query.ID)
}
