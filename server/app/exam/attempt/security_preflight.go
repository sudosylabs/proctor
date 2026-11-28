// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/safemarkdown"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type PrepareSecurityPreflightCommand struct {
	SittingID                        model.ExamSittingID
	AttemptID                        model.ExamAttemptID
	NativeRegistryDigest             string
	ConfigurationManifestFingerprint string
	IdempotencyKey                   string
}
type ReportSecurityPreflightCommand struct {
	PreflightID    string
	Report         model.SecurityPreflightReport
	IdempotencyKey string
}

func (s *Service) securityPreflightAccess(
	ctx context.Context,
	inv invocation.Invocation,
	sittingID model.ExamSittingID,
) (store.SecurityPreflightAccess, error) {
	principal := inv.Principal()
	if principal.Validate() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return store.SecurityPreflightAccess{}, apperror.New("authentication.token_invalid")
	}
	if !principal.HasRegisteredDesktopKey() {
		return store.SecurityPreflightAccess{}, apperror.New("exam.attempt.registered_desktop_required")
	}

	build, err := s.desktopBuilds.ResolveAttemptDesktopBuild(ctx, principal)
	if err != nil || build.Build.Validate() != nil || build.Build.NativeAgreement == nil || build.CompatibilityPolicyRevision < 1 {
		return store.SecurityPreflightAccess{}, apperror.New("exam.attempt.desktop_incompatible").Wrap(err)
	}

	return store.SecurityPreflightAccess{
		SittingID:                          sittingID,
		CandidateUserID:                    principal.UserID,
		SessionID:                          principal.SessionID,
		DesktopRegistrationID:              principal.DesktopRegistrationID,
		DPoPKeyThumbprint:                  principal.DPoPKeyThumbprint,
		DesktopBuild:                       build.Build,
		DesktopCompatibilityPolicyRevision: build.CompatibilityPolicyRevision,
	}, nil
}
func (s *Service) beginPreflightAudit(
	ctx context.Context,
	inv invocation.Invocation,
	sittingID model.ExamSittingID,
	operation string,
) (model.AuditEventID, error) {
	snapshot, err := s.sittings.Resolve(ctx, sittingID)
	if err != nil {
		return "", storeError(storeErrors, err)
	}

	return s.auditor.Begin(ctx, access.Mutation{
		Invocation: inv,
		Action:     model.ActionExamSittingParticipate,
		Resource:   model.Resource{Type: model.ResourceExamSitting, ID: sittingID.String()},
		ScopeType:  model.RoleScopeClass,
		ScopeID:    snapshot.Sitting.ClassID.String(),
		Operation:  operation,
		Value:      map[string]any{"exam_sitting_id": sittingID.String()},
	})
}

// PrepareExamSecurityPreflight idempotently returns a fresh challenge bound to
// the reported registry, source manifest and configuration digests.
func (s *Service) PrepareExamSecurityPreflight(
	ctx context.Context,
	inv invocation.Invocation,
	command PrepareSecurityPreflightCommand,
) (_ *store.SecurityPreflightPrepared, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv, false)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	if !command.SittingID.IsValid() ||
		command.AttemptID != "" && !command.AttemptID.IsValid() ||
		!model.IsValidSHA256Fingerprint(command.NativeRegistryDigest) ||
		!model.IsValidSHA256Fingerprint(command.ConfigurationManifestFingerprint) {
		return nil, apperror.Invalid("exam.attempt.invalid", "security_preflight")
	}

	preflightAccess, err := s.securityPreflightAccess(ctx, inv, command.SittingID)
	if err != nil {
		return nil, err
	}

	commandIdempotency, err := idempotency.Require(
		inv,
		store.SecurityPreflightPrepareOperation,
		command.IdempotencyKey,
		struct {
			SittingID     model.ExamSittingID `json:"sitting_id"`
			AttemptID     model.ExamAttemptID `json:"attempt_id,omitempty"`
			Registry      string              `json:"native_registry_digest"`
			Configuration string              `json:"configuration_manifest_fingerprint"`
		}{
			command.SittingID,
			command.AttemptID,
			command.NativeRegistryDigest,
			command.ConfigurationManifestFingerprint,
		},
	)
	if err != nil {
		return nil, err
	}

	audit, err := s.beginPreflightAudit(ctx, inv, command.SittingID, store.SecurityPreflightPrepareOperation)
	if err != nil {
		return nil, err
	}

	result, err := s.securityPreflight.PrepareSecurityPreflight(
		ctx,
		&store.SecurityPreflightPrepare{
			Access:                           preflightAccess,
			AttemptID:                        command.AttemptID,
			PreflightID:                      model.NewID(),
			Challenge:                        model.NewCredentialToken(),
			NativeRegistryDigest:             command.NativeRegistryDigest,
			ConfigurationManifestFingerprint: command.ConfigurationManifestFingerprint,
			AuditEventID:                     audit,
			AuditAt:                          s.now(),
		},
		commandIdempotency,
	)
	if err != nil {
		return nil, s.failAudit(ctx, audit, storeError(securityPreflightStoreErrors, err))
	}

	return result, nil
}

// ReportExamSecurityPreflight idempotently records the report; the server's
// own evaluation always decides. The preflight is resolved only for the
// caller's own user and session.
func (s *Service) ReportExamSecurityPreflight(
	ctx context.Context,
	inv invocation.Invocation,
	command ReportSecurityPreflightCommand,
) (_ *model.SecurityPreflightResult, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv, false)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	if !model.IsValidAgreementID(command.PreflightID) || command.Report.Validate() != nil {
		return nil, apperror.Invalid("exam.attempt.invalid", "security_preflight_report")
	}

	principal := inv.Principal()
	// Authenticate before looking up a resource selector or beginning an audit.
	preflightAccess, err := s.securityPreflightAccess(ctx, inv, "")
	if err != nil {
		return nil, err
	}

	sittingID, err := s.securityPreflight.ResolveSecurityPreflightSitting(ctx, command.PreflightID, principal.UserID, principal.SessionID)
	if err != nil {
		return nil, storeError(securityPreflightStoreErrors, err)
	}

	preflightAccess.SittingID = sittingID
	commandIdempotency, err := idempotency.Require(inv, store.SecurityPreflightReportOperation, command.IdempotencyKey, struct {
		PreflightID string                        `json:"preflight_id"`
		Report      model.SecurityPreflightReport `json:"report"`
	}{command.PreflightID, command.Report})
	if err != nil {
		return nil, err
	}

	audit, err := s.beginPreflightAudit(ctx, inv, sittingID, store.SecurityPreflightReportOperation)
	if err != nil {
		return nil, err
	}

	result, err := s.securityPreflight.ReportSecurityPreflight(
		ctx,
		&store.SecurityPreflightReport{
			Access:       preflightAccess,
			PreflightID:  command.PreflightID,
			Report:       command.Report,
			AuditEventID: audit,
			AuditAt:      s.now(),
		},
		commandIdempotency,
	)
	if err != nil {
		return nil, s.failAudit(ctx, audit, storeError(securityPreflightStoreErrors, err))
	}

	if result == nil ||
		result.PreflightID != command.PreflightID ||
		!model.IsValidSHA256Fingerprint(result.ReportDigest) ||
		(result.Admission != "eligible" && result.Admission != "blocked") {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(errors.New("preflight Store returned an invalid report receipt"))
	}

	s.recordStatusDiscrepancies(preflightStatusDiscrepancies(command.Report.Rules, result.Rules))
	return result, nil
}

var securityPreflightStoreErrors = storeErrors.With(
	apperror.StoreRule{Kind: apperror.StoreSentinel, Sentinel: model.ErrNativeCatalogUnavailable, Code: "exam.security.catalog_missing"},
	apperror.StoreRule{
		Kind:     apperror.StoreSentinel,
		Sentinel: model.ErrNativeCoverageUnsupported,
		Code:     "exam.security.unsupported_capability",
	},
)

// RecoverExamSecurityPolicy returns the frozen policy, coverage and source
// state of the caller's active attempt. It does not grant or renew a lease.
func (s *Service) RecoverExamSecurityPolicy(
	ctx context.Context,
	inv invocation.Invocation,
	attemptID model.ExamAttemptID,
) (_ *store.SecurityPolicyRecovery, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv, false)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	if !attemptID.IsValid() {
		return nil, apperror.Invalid("exam.attempt.invalid", "attempt_id")
	}

	preflightAccess, err := s.securityPreflightAccess(ctx, inv, "")
	if err != nil {
		return nil, err
	}

	result, err := s.securityPreflight.RecoverSecurityPolicy(ctx, preflightAccess, attemptID)
	if err != nil {
		return nil, storeError(securityPreflightStoreErrors, err)
	}

	return result, nil
}

// UpdateExamSecurityCommand is fenced by its participation generation.
type UpdateExamSecurityCommand struct {
	Access          CandidateAccess
	ParticipationID model.AttemptParticipationID
	Generation      int64
	Control         model.SecurityControl
}

// UpdateExamSecurity applies the reported sequence, binding and delivery
// watermarks, checked against the caller's desktop build.
func (s *Service) UpdateExamSecurity(
	ctx context.Context,
	inv invocation.Invocation,
	command UpdateExamSecurityCommand,
) (_ model.SecurityControlResult, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	// Malformed updates are refused before they can occupy the live lane.
	selector, err := attemptaccess.Candidate(inv, command.Access)
	if err != nil {
		return model.SecurityControlResult{}, err
	}
	if !command.ParticipationID.IsValid() || command.Generation < 1 || command.Control.Validate() != nil {
		return model.SecurityControlResult{}, apperror.Invalid("exam.attempt.invalid", "security_control")
	}

	release, admissionErr := s.enterControl(ctx, inv, true)
	if admissionErr != nil {
		return model.SecurityControlResult{}, admissionErr
	}
	defer release()

	build, err := s.desktopBuilds.ResolveAttemptDesktopBuild(ctx, inv.Principal())
	if err != nil || build.Build.Validate() != nil || build.Build.NativeAgreement == nil || build.CompatibilityPolicyRevision < 1 {
		return model.SecurityControlResult{}, apperror.New("exam.attempt.desktop_incompatible").Wrap(err)
	}

	result, err := s.attempts.UpdateSecurity(ctx, &store.ExamAttemptSecurityUpdate{
		Access:                             selector,
		ParticipationID:                    command.ParticipationID,
		Generation:                         command.Generation,
		DesktopBuild:                       build.Build,
		DesktopCompatibilityPolicyRevision: build.CompatibilityPolicyRevision,
		Control:                            command.Control,
	})
	if err != nil {
		return model.SecurityControlResult{}, storeError(securityPreflightStoreErrors, err)
	}
	if result.Validate() != nil {
		return model.SecurityControlResult{}, apperror.New("exam.attempt.unavailable").Wrap(errors.New("inconsistent security control result"))
	}

	return result, nil
}

// SecurityPolicyOverview applies preparation's eligibility checks but records
// and grants nothing: the preflight prepared at start is still the binding
// check.
func (s *Service) SecurityPolicyOverview(
	ctx context.Context,
	inv invocation.Invocation,
	sittingID model.ExamSittingID,
) (_ *store.SecurityPolicyOverview, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	if !sittingID.IsValid() {
		return nil, apperror.Invalid("exam.attempt.invalid", "exam_sitting_id")
	}
	preflightAccess, err := s.securityPreflightAccess(ctx, inv, sittingID)
	if err != nil {
		return nil, err
	}
	overview, err := s.securityPreflight.ReadSecurityPolicyOverview(ctx, preflightAccess)
	if err != nil {
		return nil, storeError(securityPreflightStoreErrors, err)
	}
	if overview != nil {
		overview.InstructionsMarkdown = safemarkdown.Sanitize(overview.InstructionsMarkdown)
	}
	return overview, nil
}

func preflightStatusDiscrepancies(desktop, server []model.NativeRuleReport) int64 {
	decided := make(map[string]model.NativeRuleReport, len(server))
	for _, status := range server {
		decided[status.RuleID] = status
	}
	var disagreed int64
	for _, status := range desktop {
		if own, known := decided[status.RuleID]; known && own != status {
			disagreed++
		}
	}
	return disagreed
}
