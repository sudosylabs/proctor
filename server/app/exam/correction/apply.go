// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package correction

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// OptionalInstructions replaces the exam instructions only when Present.
// Markdown must be empty otherwise.
type OptionalInstructions struct {
	Present  bool
	Markdown string
}

// OptionalBrowserPolicy replaces the browser policy only when Present. Policy
// must be the zero value otherwise.
type OptionalBrowserPolicy struct {
	Present bool
	Policy  model.BrowserPolicy
}

// ResourceManifestItem is one resource of the corrected revision, in manifest
// order. A zero StageID keeps the resource's current content.
type ResourceManifestItem struct {
	ResourceID          model.ExamResourceID
	DisplayName         string
	DescriptionMarkdown string
	StageID             model.ExamCorrectionResourceStageID
}

type ApplyCommand struct {
	ExamID                    model.ExamID
	SittingID                 model.ExamSittingID
	ExpectedSittingRevision   int64
	ExpectedCurrentRevisionID model.ExamRevisionID
	Instructions              OptionalInstructions
	BrowserPolicy             OptionalBrowserPolicy
	Resources                 []ResourceManifestItem
	CandidateSummary          string
	AcknowledgementRequired   bool
	AffectedCapabilities      []model.CandidateCapability
	PrivateReason             string
	IdempotencyKey            string
}

// Result is AppliedCorrection plus the acknowledgement and replay facts that
// only the after-commit effects use.
type Result struct {
	ExamID                  model.ExamID
	SittingID               model.ExamSittingID
	PreviousRevisionID      model.ExamRevisionID
	RevisionID              model.ExamRevisionID
	RevisionNumber          int64
	SittingState            model.ExamSittingState
	SittingRevision         int64
	EffectiveAt             time.Time
	AcknowledgementRequired bool
	AffectedCapabilities    []model.CandidateCapability
	Replayed                bool
}

// AppliedCorrection is what callers get back; it deliberately leaves out the
// replay and acknowledgement facts.
type AppliedCorrection struct {
	ExamID               model.ExamID
	SittingID            model.ExamSittingID
	PreviousRevisionID   model.ExamRevisionID
	RevisionID           model.ExamRevisionID
	RevisionNumber       int64
	SittingState         model.ExamSittingState
	SittingRevision      int64
	EffectiveAt          time.Time
	AffectedCapabilities []model.CandidateCapability
}

func (r Result) applied() AppliedCorrection {
	return AppliedCorrection{
		ExamID:               r.ExamID,
		SittingID:            r.SittingID,
		PreviousRevisionID:   r.PreviousRevisionID,
		RevisionID:           r.RevisionID,
		RevisionNumber:       r.RevisionNumber,
		SittingState:         r.SittingState,
		SittingRevision:      r.SittingRevision,
		EffectiveAt:          r.EffectiveAt,
		AffectedCapabilities: slices.Clone(r.AffectedCapabilities),
	}
}

// ApplyExamSittingCorrection publishes a new exam revision for the sitting,
// fenced by ExpectedSittingRevision and ExpectedCurrentRevisionID. A replayed
// outcome sends no events.
func (s *Service) ApplyExamSittingCorrection(
	ctx context.Context,
	inv invocation.Invocation,
	c ApplyCommand,
) (_ AppliedCorrection, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	manifest := make([]ResourceManifestItem, len(c.Resources))
	copy(manifest, c.Resources)
	c.Resources = manifest
	c.AffectedCapabilities = slices.Clone(c.AffectedCapabilities)
	if err := validateApply(c); err != nil {
		return AppliedCorrection{}, err
	}

	c.Resources = append([]ResourceManifestItem(nil), c.Resources...)
	var instructions *string
	if c.Instructions.Present {
		v := c.Instructions.Markdown
		instructions = &v
	}

	var browserPolicy *model.BrowserPolicy
	if c.BrowserPolicy.Present {
		value := c.BrowserPolicy.Policy.Clone()
		browserPolicy = &value
	}

	resources := make([]store.ExamCorrectionResourceManifestItem, len(c.Resources))
	for i, r := range c.Resources {
		resources[i] = store.ExamCorrectionResourceManifestItem{
			ResourceID:          r.ResourceID,
			DisplayName:         r.DisplayName,
			DescriptionMarkdown: r.DescriptionMarkdown,
			StageID:             r.StageID,
		}
	}

	input := &store.ExamCorrectionApplication{
		InstitutionOrigin:       s.institutionOrigin,
		ExamID:                  c.ExamID,
		SittingID:               c.SittingID,
		CurrentRevisionID:       c.ExpectedCurrentRevisionID,
		ExpectedSittingRevision: c.ExpectedSittingRevision,
		ActorUserID:             inv.Principal().UserID,
		InstructionsMarkdown:    instructions,
		BrowserPolicy:           browserPolicy,
		Resources:               resources,
		CandidateSummary:        c.CandidateSummary,
		AcknowledgementRequired: c.AcknowledgementRequired,
		AffectedCapabilities:    append([]model.CandidateCapability{}, c.AffectedCapabilities...),
		PrivateReason:           c.PrivateReason,
	}
	if err := input.Validate(); err != nil {
		var invalid *store.ErrInvalidInput
		if errors.As(err, &invalid) {
			switch invalid.Field {
			case "resource_manifest", "resource_stage_id":
				return AppliedCorrection{}, apperror.Invalid("exam.sitting.correction.invalid", "resources")
			default:
				return AppliedCorrection{}, apperror.Invalid("exam.sitting.correction.invalid", invalid.Field)
			}
		}
		return AppliedCorrection{}, err
	}

	commandIdempotency, err := prepareApplyIdempotency(inv, c)
	if err != nil {
		return AppliedCorrection{}, err
	}

	auth, err := s.authorizeSitting(ctx, inv, c.ExamID, c.SittingID)
	if err != nil {
		return AppliedCorrection{}, err
	}

	at := model.TimeUTC(s.now())
	value := map[string]any{
		"exam_id":                      c.ExamID.String(),
		"exam_sitting_id":              c.SittingID.String(),
		"expected_sitting_revision":    c.ExpectedSittingRevision,
		"expected_current_revision_id": c.ExpectedCurrentRevisionID.String(),
		"instructions_present":         c.Instructions.Present,
		"browser_policy_present":       c.BrowserPolicy.Present,
		"resource_count":               len(c.Resources),
		"acknowledgement_required":     c.AcknowledgementRequired,
	}
	auditID, err := s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     auth.action,
		Resource:   model.Resource{Type: model.ResourceExamSitting, ID: c.SittingID.String()},
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    auth.academicUnitID.String(),
		Operation:  "exam_sitting_content_correct",
		Value:      value,
	})
	if err != nil {
		return AppliedCorrection{}, err
	}

	input.RevisionID = s.newExamRevisionID()
	input.ManagerOverride = auth.override
	input.AppliedAt = at
	input.AuditEventID = auditID
	input.AuditAt = at
	stored, err := s.corrections.Apply(ctx, input, commandIdempotency)
	if err != nil {
		return AppliedCorrection{}, s.failAudit(ctx, auditID, err)
	}

	result, err := projectResult(stored, c)
	if err != nil {
		return AppliedCorrection{}, err
	}

	if !result.Replayed {
		if effectErr := s.publishCorrected(ctx, result); effectErr != nil {
			s.publisher.Report(ctx, "exam_sitting_content_corrected", effectErr)
		}
	}

	return result.applied(), nil
}

func validateApply(c ApplyCommand) error {
	if !c.ExamID.IsValid() ||
		!c.SittingID.IsValid() ||
		!c.ExpectedCurrentRevisionID.IsValid() ||
		c.ExpectedSittingRevision < 1 ||
		len(c.Resources) > model.ExamResourceMaximumCount ||
		!utf8.ValidString(c.PrivateReason) ||
		strings.TrimSpace(c.PrivateReason) == "" ||
		strings.TrimSpace(c.PrivateReason) != c.PrivateReason ||
		utf8.RuneCountInString(c.PrivateReason) > 1000 ||
		len(c.PrivateReason) > 4000 {
		return apperror.Invalid("exam.sitting.correction.invalid", "command")
	}

	if !c.Instructions.Present && c.Instructions.Markdown != "" {
		return apperror.Invalid("exam.sitting.correction.invalid", "instructions_markdown")
	}

	if !c.BrowserPolicy.Present &&
		(c.BrowserPolicy.Policy.Enabled || c.BrowserPolicy.Policy.StartRuleID != "" || len(c.BrowserPolicy.Policy.Rules) != 0) {
		return apperror.Invalid("exam.sitting.correction.invalid", "browser_policy")
	}

	resourceIDs := map[model.ExamResourceID]struct{}{}
	stageIDs := map[model.ExamCorrectionResourceStageID]struct{}{}
	for _, r := range c.Resources {
		if _, ok := resourceIDs[r.ResourceID]; ok {
			return apperror.Invalid("exam.sitting.correction.invalid", "resources")
		}

		resourceIDs[r.ResourceID] = struct{}{}
		if r.StageID.IsValid() {
			if _, ok := stageIDs[r.StageID]; ok {
				return apperror.Invalid("exam.sitting.correction.invalid", "resources")
			}

			stageIDs[r.StageID] = struct{}{}
		}
	}

	return nil
}

func projectResult(stored *store.ExamCorrectionResult, c ApplyCommand) (Result, error) {
	s := stored.Sitting.Sitting
	if !stored.Applied(c.ExpectedCurrentRevisionID, c.ExpectedSittingRevision) {
		return Result{}, apperror.New("exam.sitting.correction.unavailable").Wrap(errors.New("inconsistent correction outcome"))
	}

	return Result{
		ExamID:                  c.ExamID,
		SittingID:               c.SittingID,
		PreviousRevisionID:      stored.PreviousRevisionID,
		RevisionID:              stored.Revision.ID,
		RevisionNumber:          stored.Revision.Number,
		SittingState:            s.State,
		SittingRevision:         s.Revision,
		EffectiveAt:             model.TimeUTC(stored.EffectiveAt),
		AcknowledgementRequired: c.AcknowledgementRequired,
		AffectedCapabilities:    append([]model.CandidateCapability{}, c.AffectedCapabilities...),
		Replayed:                stored.Replayed,
	}, nil
}
