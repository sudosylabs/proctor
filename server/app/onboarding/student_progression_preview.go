// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package onboarding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func (s *Service) previewProgression(ctx context.Context, id model.OnboardingImportID) error {
	current, err := s.getStoredOnboardingImport(ctx, id)
	if err != nil {
		return err
	}

	if current.Mode == model.OnboardingImportStudentProgression &&
		(current.State == model.OnboardingImportPreviewReady ||
			current.State == model.OnboardingImportCanceled ||
			current.State == model.OnboardingImportFailed) {
		return nil
	}

	if current.Mode != model.OnboardingImportStudentProgression || current.State != model.OnboardingImportParsing {
		return store.NewErrConflict("student_progression", "state", nil)
	}

	inv := invocation.New(current.Principal, model.RequestMetadata{})
	if err = s.validatePrincipal(ctx, current.Principal); err != nil {
		return err
	}

	for _, classID := range []model.ClassID{current.SourceClassID, current.DestinationClassID} {
		resource := model.Resource{Type: model.ResourceClass, ID: classID.String()}
		for _, action := range []model.Action{model.ActionAcademicProgressionManage, model.ActionClassMembersManage} {
			if err = s.authorize(ctx, inv, action, resource); err != nil {
				return err
			}
		}
	}

	sourcePeriod, err := s.periods.Get(ctx, current.SourcePeriodID)
	if err != nil {
		return err
	}
	if sourcePeriod.Revision != current.SourcePeriodRevision {
		return apperror.New("student_progression.target_conflict")
	}

	destinationPeriod, err := s.periods.Get(ctx, current.DestinationPeriodID)
	if err != nil {
		return err
	}
	if destinationPeriod.Revision != current.DestinationPeriodRevision {
		return apperror.New("student_progression.target_conflict")
	}

	sourceClass, err := s.classes.Get(ctx, current.SourceClassID)
	if err != nil {
		return err
	}
	if sourceClass.Revision != current.SourceClassRevision {
		return apperror.New("student_progression.target_conflict")
	}

	destinationClass, err := s.classes.Get(ctx, current.DestinationClassID)
	if err != nil {
		return err
	}
	if destinationClass.Revision != current.DestinationClassRevision {
		return apperror.New("student_progression.target_conflict")
	}

	rosterAt := studentProgressionRosterInstant(current, sourcePeriod)
	members, err := s.imports.ListStudentProgressionRoster(ctx, store.StudentProgressionRosterQuery{
		ClassID: sourceClass.ID, RosterAt: rosterAt, EffectiveAt: current.EffectiveAt,
		DestinationPeriodID: current.DestinationPeriodID, Limit: store.OnboardingImportMaximumRows + 1,
	})
	if err != nil {
		return err
	}
	if len(members) > store.OnboardingImportMaximumRows {
		return apperror.New("student_progression.roster_too_large")
	}

	rows := make([]store.OnboardingImportRow, 0, len(members))
	for index, member := range members {
		rows = append(rows, previewProgressionRow(id, current, destinationClass, index, member))
	}

	document, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	if err = requireOnboardingImportPreviewCodes(rows); err != nil {
		return err
	}

	digest := sha256.Sum256(document)
	_, err = s.imports.CompleteOnboardingImportPreview(ctx, &store.OnboardingImportPreviewCompletion{
		ID:               id,
		ExpectedRevision: current.Revision,
		Digest:           hex.EncodeToString(digest[:]),
		Rows:             rows,
		At:               model.TimeUTC(s.now()),
	})
	return err
}

func previewProgressionRow(
	id model.OnboardingImportID,
	current *store.OnboardingImport,
	destinationClass *model.Class,
	index int,
	entry store.StudentProgressionMember,
) store.OnboardingImportRow {
	member := entry.Member
	row := store.OnboardingImportRow{
		ImportID:             id,
		RowNumber:            index + 1,
		Reference:            member.ID.String(),
		ScopeType:            model.RoleScopeClass,
		ScopeID:              destinationClass.ID.String(),
		TargetRevision:       destinationClass.Revision,
		UserID:               member.UserID,
		RelationshipID:       member.ID.String(),
		RelationshipRevision: member.Revision,
		StartsAt:             model.OptionalTimeFrom(current.EffectiveAt),
		PreviewStatus:        model.OnboardingImportRowValid,
		Status:               model.OnboardingImportRowValid,
		UpdatedAt:            current.CreatedAt,
	}
	if current.SourcePeriodID == current.DestinationPeriodID {
		row.Operation = string(AcademicAdministrationClassTransfer)
		if progressionTransferDateConflict(member, current.EffectiveAt) {
			row.PreviewStatus, row.Status, row.PreviewCode =
				model.OnboardingImportRowInvalid,
				model.OnboardingImportRowInvalid,
				"student_progression.effective_date_conflict"
			return row
		}
	} else {
		row.Operation = string(AcademicAdministrationClassEnroll)
	}

	if !entry.UserActive || !entry.OpenStudentAffiliation {
		row.PreviewStatus, row.Status, row.PreviewCode =
			model.OnboardingImportRowInvalid,
			model.OnboardingImportRowInvalid,
			"student_progression.ineligible_target"
		return row
	}

	if !entry.DestinationID.IsZero() {
		if entry.DestinationClassID == current.DestinationClassID {
			row.Operation = string(AcademicAdministrationClassEnroll)
			row.PreviewCode = "student_progression.destination_exists"
			row.DestinationRelationshipID = entry.DestinationID.String()
			row.DestinationRelationshipRevision = entry.DestinationRevision
		} else if entry.DestinationID != member.ID {
			row.PreviewStatus, row.Status, row.PreviewCode =
				model.OnboardingImportRowInvalid,
				model.OnboardingImportRowInvalid,
				"student_progression.destination_conflict"
		}
	}

	return row
}

func progressionTransferDateConflict(member *model.ClassMember, effectiveAt time.Time) bool {
	return member == nil || member.EndsAt.Valid || !effectiveAt.After(member.StartsAt)
}

func studentProgressionRosterInstant(value *store.OnboardingImport, sourcePeriod *model.AcademicPeriod) time.Time {
	if value != nil && sourcePeriod != nil && value.SourcePeriodID == value.DestinationPeriodID {
		return value.EffectiveAt
	}
	if sourcePeriod == nil {
		return time.Time{}
	}
	return sourcePeriod.EndsAt.Add(-time.Millisecond)
}
