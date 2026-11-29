// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AcademicArchiveState is the exact lifecycle retained after an academic archive.
type AcademicArchiveState struct {
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ArchivedAt model.OptionalTime
	Revision   int64
}

// AcademicArchiveProbe reads retained state that ordinary active-only Get
// operations deliberately hide. It does not add an archived read to the store.
type AcademicArchiveProbe func(context.Context, model.Resource) (AcademicArchiveState, error)

// TestAcademicArchiveTimestamps checks ordinary and audited archive outcomes
// against retained state, including an archive instant before creation.
func TestAcademicArchiveTimestamps(t *testing.T, ss store.Store, readArchived AcademicArchiveProbe) {
	createdAt := time.Date(2030, time.January, 2, 3, 4, 5, 123456000, time.UTC)
	cases := []struct {
		name string
		at   time.Time
	}{
		{name: "same-instant", at: createdAt},
		{name: "clock-rollback", at: createdAt.Add(-time.Minute)},
		{name: "later", at: createdAt.Add(time.Minute)},
	}
	for _, kind := range []model.ResourceType{
		model.ResourceAcademicUnit, model.ResourceAcademicPeriod, model.ResourceClass,
		model.ResourceProgramme, model.ResourceProgrammeLevel,
	} {
		t.Run(string(kind), func(t *testing.T) {
			for _, audited := range []bool{false, true} {
				operation := "Archive"
				if audited {
					operation = "Archive"
				}
				t.Run(operation, func(t *testing.T) {
					for _, tc := range cases {
						t.Run(tc.name, func(t *testing.T) {
							ctx := context.Background()
							resource, archive := academicArchiveFixture(t, ctx, ss, kind, createdAt)
							var auditID model.AuditEventID
							if audited {
								institution, err := ss.Institution().GetSingleton(ctx)
								require.NoError(t, err)
								action := map[model.ResourceType]model.Action{
									model.ResourceAcademicUnit:   model.ActionAcademicUnitManage,
									model.ResourceAcademicPeriod: model.ActionAcademicPeriodManage,
									model.ResourceClass:          model.ActionClassManage,
									model.ResourceProgramme:      model.ActionProgrammeManage,
									model.ResourceProgrammeLevel: model.ActionProgrammeLevelManage,
								}[kind]
								audit, err := ss.Audit().Save(ctx, &model.AuditEvent{
									Action: string(action), Resource: resource,
									ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID.String(),
									Status: model.AuditStatusAttempt, NodeID: "test-node",
								})
								require.NoError(t, err)
								auditID = audit.ID
							}
							archived, err := archive(tc.at, auditID)
							require.NoError(t, err)
							require.NoError(t, archived.Validate())
							actual := academicArchiveState(archived)
							at := tc.at
							if at.Before(createdAt) {
								at = createdAt
							}
							want := AcademicArchiveState{
								CreatedAt: createdAt, UpdatedAt: at,
								ArchivedAt: model.OptionalTimeFrom(at), Revision: 2,
							}
							require.Equal(t, want, actual, "archive lifecycle")
							stored, err := readArchived(ctx, resource)
							require.NoError(t, err)
							require.Equal(t, actual, stored, "stored lifecycle")
							if audited {
								completed, err := ss.Audit().Get(ctx, auditID)
								require.NoError(t, err)
								require.Equal(t, model.AuditStatusSuccess, completed.Status)
								wantJSON, err := model.EncodeAuditData(archived.Auditable())
								require.NoError(t, err)
								var wantAudit, gotAudit map[string]any
								require.NoError(t, json.Unmarshal(wantJSON, &wantAudit))
								require.NoError(t, json.Unmarshal(completed.Result, &gotAudit))
								require.Equal(t, wantAudit, gotAudit, "archive audit")
							}
						})
					}
				})
			}
		})
	}
}

type academicArchivedModel interface {
	model.Auditable
	Validate() error
}

func academicArchiveFixture(
	t *testing.T,
	ctx context.Context,
	ss store.Store,
	kind model.ResourceType,
	createdAt time.Time,
) (model.Resource, func(time.Time, model.AuditEventID) (academicArchivedModel, error)) {
	t.Helper()
	parents := saveClassFixture(t, ctx, ss)
	audit := saveProgrammeAuditAttempt(t, ctx, ss, parents.programme.AcademicUnitID.String())
	resource := model.Resource{Type: kind}
	switch kind {
	case model.ResourceAcademicUnit:
		candidate := &model.AcademicUnit{
			InstitutionID: parents.institution.ID, Name: "archive-target", DisplayName: "Archive target",
		}
		candidate.PrepareCreate(model.NewAcademicUnitID(), createdAt)
		createdResult, err := ss.AcademicUnit().Create(ctx, &store.AcademicUnitCreation{
			Unit: candidate, AuditEventID: audit.ID, AuditAt: model.NowUTC(),
		}, nil)
		require.NoError(t, err)
		created := createdResult.Value
		resource.ID = created.ID.String()
		return resource, func(at time.Time, auditID model.AuditEventID) (academicArchivedModel, error) {
			if auditID == "" {
				return ArchiveAcademicUnit(ctx, ss, model.AcademicUnitID(resource.ID), at)
			}
			return ss.AcademicUnit().Archive(ctx, &store.AcademicUnitArchive{
				ID: model.AcademicUnitID(resource.ID), ArchiveAt: at, AuditEventID: auditID, AuditAt: model.NowUTC(),
			})
		}
	case model.ResourceAcademicPeriod:
		candidate := &model.AcademicPeriod{
			Owner: model.NewInstitutionAcademicPeriodOwner(parents.institution.ID),
			Name:  "archive-target", DisplayName: "Archive target",
			StartsAt: createdAt, EndsAt: createdAt.AddDate(1, 0, 0),
		}
		candidate.PrepareCreate(model.NewAcademicPeriodID(), createdAt)
		createdResult, err := ss.AcademicPeriod().Create(ctx, &store.AcademicPeriodCreation{
			Period: candidate, AuditEventID: audit.ID, AuditAt: model.NowUTC(),
		}, nil)
		require.NoError(t, err)
		created := createdResult.Value
		resource.ID = created.ID.String()
		return resource, func(at time.Time, auditID model.AuditEventID) (academicArchivedModel, error) {
			if auditID == "" {
				return ArchiveAcademicPeriod(ctx, ss, model.AcademicPeriodID(resource.ID), at)
			}
			return ss.AcademicPeriod().Archive(ctx, &store.AcademicPeriodArchive{
				ID: model.AcademicPeriodID(resource.ID), ArchiveAt: at, AuditEventID: auditID, AuditAt: model.NowUTC(),
			})
		}
	case model.ResourceClass:
		candidate := &model.Class{
			ProgrammeLevelID: parents.level.ID, AcademicPeriodID: parents.period.ID,
			Name: "archive-target", DisplayName: "Archive target",
		}
		candidate.PrepareCreate(model.NewClassID(), createdAt)
		created, err := ss.Class().Create(ctx, &store.ClassCreation{
			Class: candidate, AuditEventID: audit.ID, AuditAt: model.NowUTC(),
		})
		require.NoError(t, err)
		resource.ID = created.ID.String()
		return resource, func(at time.Time, auditID model.AuditEventID) (academicArchivedModel, error) {
			if auditID == "" {
				return ArchiveClass(ctx, ss, model.ClassID(resource.ID), at)
			}
			return ss.Class().Archive(ctx, &store.ClassArchive{
				ID: model.ClassID(resource.ID), ExpectedRevision: created.Revision,
				ExpectedAcademicUnitID: parents.programme.AcademicUnitID,
				ArchiveAt:              at, AuditEventID: auditID, AuditAt: model.NowUTC(),
			})
		}
	case model.ResourceProgramme:
		candidate := &model.Programme{
			AcademicUnitID: parents.programme.AcademicUnitID, Name: "archive-target", DisplayName: "Archive target",
		}
		candidate.PrepareCreate(model.NewProgrammeID(), createdAt)
		created, err := ss.Programme().Create(ctx, &store.ProgrammeCreation{
			Programme: candidate, AuditEventID: audit.ID, AuditAt: model.NowUTC(),
		})
		require.NoError(t, err)
		resource.ID = created.ID.String()
		return resource, func(at time.Time, auditID model.AuditEventID) (academicArchivedModel, error) {
			if auditID == "" {
				return ArchiveProgramme(ctx, ss, model.ProgrammeID(resource.ID), at)
			}
			return ss.Programme().Archive(ctx, &store.ProgrammeArchive{
				ID: model.ProgrammeID(resource.ID), ArchiveAt: at, AuditEventID: auditID, AuditAt: model.NowUTC(),
			})
		}
	case model.ResourceProgrammeLevel:
		candidate := &model.ProgrammeLevel{
			ProgrammeID: parents.programme.ID, Name: "archive-target", DisplayName: "Archive target",
		}
		candidate.PrepareCreate(model.NewProgrammeLevelID(), createdAt)
		created, err := ss.ProgrammeLevel().Create(ctx, &store.ProgrammeLevelCreation{
			Level: candidate, AuditEventID: audit.ID, AuditAt: model.NowUTC(),
		})
		require.NoError(t, err)
		resource.ID = created.ID.String()
		return resource, func(at time.Time, auditID model.AuditEventID) (academicArchivedModel, error) {
			if auditID == "" {
				return ArchiveProgrammeLevel(ctx, ss, model.ProgrammeLevelID(resource.ID), at)
			}
			return ss.ProgrammeLevel().Archive(ctx, &store.ProgrammeLevelArchive{
				ID: model.ProgrammeLevelID(resource.ID), ArchiveAt: at, AuditEventID: auditID, AuditAt: model.NowUTC(),
			})
		}
	default:
		require.FailNow(t, fmt.Sprintf("unsupported academic resource %q", kind))
		return model.Resource{}, nil
	}
}

func academicArchiveState(value academicArchivedModel) AcademicArchiveState {
	switch value := value.(type) {
	case *model.AcademicUnit:
		return AcademicArchiveState{CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt, ArchivedAt: value.ArchivedAt, Revision: value.Revision}
	case *model.AcademicPeriod:
		return AcademicArchiveState{CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt, ArchivedAt: value.ArchivedAt, Revision: value.Revision}
	case *model.Class:
		return AcademicArchiveState{CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt, ArchivedAt: value.ArchivedAt, Revision: value.Revision}
	case *model.Programme:
		return AcademicArchiveState{CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt, ArchivedAt: value.ArchivedAt, Revision: value.Revision}
	case *model.ProgrammeLevel:
		return AcademicArchiveState{CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt, ArchivedAt: value.ArchivedAt, Revision: value.Revision}
	default:
		panic("unsupported academic archive model")
	}
}
