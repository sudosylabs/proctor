// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/sudosylabs/proctor/server/internal/canonicaljson"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// The binding and latest report occupy closed, separately reserved slots. New
// reset edges and detail receipts must obtain their own capacity before writing.
type admittedSecurityBinding struct {
	Security               model.AdmittedSecurity         `json:"security"`
	CatalogBindings        []model.SecurityCatalogBinding `json:"catalog_bindings"`
	CapabilityMatrixDigest string                         `json:"capability_matrix_digest"`
}
type connectSecurityAllocation struct {
	binding admittedSecurityBinding
	now     time.Time
	// registry and capabilities start the server's evaluation of the native
	// rules from the facts Desktop reported at Start.
	registry     *model.NativeCapabilityRegistry
	capabilities []model.NativeCapabilityReadiness
}

func (s *SQLExamAttemptParticipationStore) prepareConnectSecurity(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	guard examAttemptAdmissionGuard,
	attemptID model.ExamAttemptID,
	generation int64,
	first bool,
) (connectSecurityAllocation, error) {
	var zero connectSecurityAllocation
	if input.Security.Kind != "preflight" {
		return zero, preflightConflict("preflight_required")
	}

	access := store.SecurityPreflightAccess{
		SittingID:                          input.SittingID,
		CandidateUserID:                    input.CandidateUserID,
		SessionID:                          input.SessionID,
		DesktopRegistrationID:              input.DesktopRegistrationID,
		DPoPKeyThumbprint:                  input.DPoPKeyThumbprint,
		DesktopBuild:                       input.DesktopBuild,
		DesktopCompatibilityPolicyRevision: input.DesktopCompatibilityPolicyRevision,
	}
	row, err := lockCurrentSecurityPreflight(ctx, tx, access, input.Security.PreflightID)
	if err != nil {
		return zero, err
	}

	if row.RevisionID != guard.RevisionID ||
		first && row.AttemptID.Valid ||
		!first && (!row.AttemptID.Valid || row.AttemptID.String != attemptID.String()) {
		return zero, preflightConflict("policy_changed")
	}

	if !row.ReportedAt.Valid ||
		row.DatabaseNow.Before(row.ReportedAt.Time) ||
		row.DatabaseNow.Sub(row.ReportedAt.Time) > model.SecurityPreflightAdmissionFreshness {
		return zero, preflightConflict("preflight_expired")
	}

	prepared, err := decodePreparedSecurityPreflight(row.Prepared, input.DesktopBuild.NativeAgreement)
	if err != nil {
		return zero, err
	}
	if prepared.Challenge.PreflightID != row.PreflightID || !prepared.Challenge.ExpiresAt.Equal(row.ExpiresAt) {
		return zero, invalidPersistedState("security_preflight", "prepared", model.ErrSecurityPreflightInvalid)
	}

	var report model.SecurityPreflightReport
	if unmarshalErr := json.Unmarshal(row.Report, &report); unmarshalErr != nil {
		return zero, invalidPersistedState("security_preflight", "report", unmarshalErr)
	}
	if model.SHA256Fingerprint(row.Report) != input.Security.ReportDigest {
		return zero, preflightConflict("preflight_report_changed")
	}

	policy := prepared.Resolved.Policy
	examID, err := model.ParseExamID(guard.ExamID)
	if err != nil {
		return zero, err
	}

	revisionID, err := model.ParseExamRevisionID(guard.RevisionID)
	if err != nil {
		return zero, err
	}

	revision, err := getExamRevisionSnapshot(ctx, tx, examID, revisionID)
	if err != nil {
		return zero, err
	}

	selections, err := model.DecodeExamPolicySet(revision.Policy.Bytes)
	if err != nil {
		return zero, err
	}

	// Re-resolve the exact policy identity against current immutable catalogs and
	// the locked current Revision. A prior accepted report cannot authorize drift.
	current, err := model.ResolveNativePolicy(model.NativePolicyResolution{
		PolicyID:       policy.PolicyID,
		Revision:       policy.Revision,
		Ordinal:        generation,
		InstitutionID:  policy.InstitutionID,
		ExamRevisionID: revisionID,
		SittingID:      input.SittingID,
		Scope:          policy.Scope,
		IssuedAt:       policy.IssuedAt,
		ActiveFrom:     policy.ActiveFrom,
		ActivationTime: row.DatabaseNow,
		Selections:     selections,
		Build:          input.DesktopBuild,
	})
	if err != nil {
		return zero, err
	}

	before, err := canonicalPreflightValue(prepared.Resolved)
	if err != nil {
		return zero, err
	}

	after, err := canonicalPreflightValue(current)
	if err != nil {
		return zero, err
	}
	if !bytes.Equal(before, after) {
		return zero, preflightConflict("policy_changed")
	}

	evaluated, err := model.EvaluateSecurityPreflight(prepared.Challenge, current, input.DesktopBuild.NativeAgreement, report, row.DatabaseNow)
	if err != nil {
		return zero, err
	}
	if evaluated.Admission != "eligible" {
		return zero, preflightConflict("readiness_unmet")
	}

	if first {
		policy, err = policy.RebindAttempt(attemptID, row.DatabaseNow)
		if err != nil {
			return zero, err
		}
	} else if policy.Scope.Kind != "attempt" || policy.Scope.AttemptID != attemptID {
		return zero, preflightConflict("policy_changed")
	}

	content, err := policy.ContentDigest(current.CatalogBindings, current.CapabilityMatrixDigest)
	if err != nil || content != current.PolicyContentDigest {
		return zero, preflightConflict("policy_changed")
	}

	var used int64
	if !first {
		if getErr := tx.Get(
			ctx,
			&used,
			`SELECT control_metadata_bytes
			FROM exam_attempt_delivery_budgets
			WHERE exam_attempt_id = ?
			FOR UPDATE`,
			attemptID.String(),
		); getErr != nil {
			return zero, getErr
		}
	}

	if _, reserveErr := model.ReserveDeliveryMetadata(used, model.NativeOwnerReservationBytes); reserveErr != nil {
		return zero, reserveErr
	}

	binding := admittedSecurityBinding{
		Security: model.AdmittedSecurity{
			Policy:                 policy,
			PolicyContentDigest:    content,
			PreflightID:            row.PreflightID,
			PreflightReportDigest:  evaluated.ReportDigest,
			PreflightPolicyDigest:  current.Policy.Digest,
			ParticipationID:        input.ParticipationID,
			Generation:             generation,
			SecuritySessionID:      report.SecuritySessionID,
			DeliveryStreamID:       model.NewID(),
			RenewalIntervalSeconds: int64(model.AttemptParticipationRenewalInterval / time.Second),
		},
		CatalogBindings:        current.CatalogBindings,
		CapabilityMatrixDigest: current.CapabilityMatrixDigest,
	}
	encoded, err := canonicalPreflightValue(binding)
	if err != nil || len(encoded) > model.SecurityPolicyResponseMaxBytes {
		return zero, store.NewErrInvalidInput("security", "binding_size", nil)
	}

	return connectSecurityAllocation{
		binding: binding, now: row.DatabaseNow,
		registry: input.DesktopBuild.NativeAgreement.CapabilityRegistry(), capabilities: report.Capabilities,
	}, nil
}

func persistConnectSecurity(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	allocation connectSecurityAllocation,
) error {
	security := allocation.binding.Security
	attemptID := security.Policy.Scope.AttemptID.String()
	// Recheck clock fences after all admission locks and workspace creation.
	// A slow transaction cannot spend a report or issue a lease after its deadline.
	var timing struct {
		Now         time.Time `db:"now"`
		Expires     time.Time `db:"expires_at"`
		Reported    time.Time `db:"reported_at"`
		Lease       time.Time `db:"lease_expires_at"`
		End         time.Time `db:"scheduled_end_at"`
		SessionIdle time.Time `db:"idle_expires_at"`
		SessionEnd  time.Time `db:"session_expires_at"`
	}
	// Admission already holds the rows and this snapshot acquires no new lock.
	if err := tx.Get(
		ctx,
		&timing,
		`SELECT `+sqlClockNow+` AS now, f.expires_at, f.reported_at, p.lease_expires_at,
			s.scheduled_end_at, se.idle_expires_at, se.expires_at AS session_expires_at
		FROM exam_security_preflights f
		JOIN exam_sittings s ON s.id = f.sitting_id
		JOIN sessions se ON se.id = f.session_id
		JOIN exam_attempt_participations p ON p.id = ?
		WHERE f.preflight_id = ?
			AND f.session_id = ?`,
		tx.clock().offsetMicroseconds(), security.ParticipationID.String(),
		input.Security.PreflightID,
		input.SessionID.String(),
	); err != nil {
		return err
	}

	if !timing.Now.Before(timing.Expires) ||
		timing.Now.Sub(timing.Reported) > model.SecurityPreflightAdmissionFreshness ||
		!timing.Now.Before(timing.Lease) ||
		!timing.Now.Before(timing.End) ||
		!timing.Now.Before(timing.SessionIdle) ||
		!timing.Now.Before(timing.SessionEnd) {
		return preflightConflict("preflight_expired")
	}

	allocation.now = timing.Now.UTC().Truncate(time.Millisecond)

	// The attempt row is locked by Connect. Other delivery owners must acquire
	// the same budget row before reserving; no reservation is ever refunded.
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO exam_attempt_delivery_budgets(
			exam_attempt_id, control_metadata_bytes, native_condition_digest, browser_state,
			browser_rate_tokens, native_rate_tokens
		)
		VALUES(?, 0, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`,
		attemptID,
		model.NewNativeConditionInventory().Digest,
		model.BrowserSubmissionNotApplicable,
		model.DeliveryRateBucketCapacity,
		model.DeliveryRateBucketCapacity,
	); err != nil {
		return err
	}

	var used int64
	if err := tx.Get(
		ctx,
		&used,
		`SELECT control_metadata_bytes
		FROM exam_attempt_delivery_budgets
		WHERE exam_attempt_id = ?
		FOR UPDATE`,
		attemptID,
	); err != nil {
		return err
	}

	next, err := model.ReserveDeliveryMetadata(used, model.NativeOwnerReservationBytes)
	if err != nil {
		return err
	}

	ledger, err := canonicalPreflightValue(newNativeControlLedger())
	if err != nil {
		return err
	}

	binding, err := canonicalPreflightValue(allocation.binding)
	if err != nil {
		return err
	}

	if _, execErr := tx.Exec(
		ctx,
		`INSERT INTO exam_attempt_security_owners(
			participation_id, exam_attempt_id, delivery_stream_id, security_session_id, session_id,
			registration_id, key_thumbprint, binding_canonical,
			control_ledger_canonical, reserved_bytes, created_at, security_interaction_allowed
		)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, TRUE)`,
		security.ParticipationID.String(),
		attemptID,
		security.DeliveryStreamID,
		security.SecuritySessionID,
		input.SessionID.String(),
		input.DesktopRegistrationID.String(),
		input.DPoPKeyThumbprint,
		binding,
		ledger,
		model.NativeOwnerReservationBytes,
		allocation.now,
	); execErr != nil {
		return execErr
	}

	if _, execErr := tx.Exec(
		ctx,
		`UPDATE exam_attempt_delivery_budgets SET control_metadata_bytes = ? WHERE exam_attempt_id = ?`,
		next,
		attemptID,
	); execErr != nil {
		return execErr
	}

	if err = startNativeInterpretation(ctx, tx, allocation); err != nil {
		return err
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE exam_security_preflights
		SET consumed_at = ?
		WHERE session_id = ?
			AND sitting_id = ?
			AND preflight_id = ?
			AND consumed_at IS NULL`,
		allocation.now,
		input.SessionID.String(),
		input.SittingID.String(),
		input.Security.PreflightID,
	)
	if err != nil {
		return err
	}

	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return preflightConflict("preflight_consumed")
	}

	return nil
}

func loadAdmittedSecurity(ctx context.Context, executor sqlxExecutor, participationID string) (model.AdmittedSecurity, error) {
	raw, readErr := getOne[[]byte](
		ctx, executor, "security_owner", participationID,
		`SELECT binding_canonical FROM exam_attempt_security_owners WHERE participation_id = ?`, participationID)
	if readErr != nil {
		return model.AdmittedSecurity{}, readErr
	}

	var binding admittedSecurityBinding
	if err := json.Unmarshal(raw, &binding); err != nil {
		return model.AdmittedSecurity{}, invalidPersistedState("security_owner", "binding", err)
	}

	security := binding.Security
	content, err := security.Policy.ContentDigest(binding.CatalogBindings, binding.CapabilityMatrixDigest)
	if err != nil ||
		security.Validate() != nil ||
		content != security.PolicyContentDigest ||
		security.ParticipationID.String() != participationID {
		return model.AdmittedSecurity{}, invalidPersistedState("security_owner", "binding", model.ErrSecurityPolicyInvalid)
	}

	return security, nil
}

func validateSecurityResume(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.ExamAttemptConnect,
	participationID string,
	generation int64,
) error {
	if input.Security.Kind != "resume" ||
		input.Security.ParticipationID.String() != participationID ||
		input.Security.Generation != generation {
		return preflightConflict("resume_required")
	}

	var owner struct {
		SessionID      string `db:"session_id"`
		RegistrationID string `db:"registration_id"`
		Key            string `db:"key_thumbprint"`
	}
	if err := tx.Get(
		ctx,
		&owner,
		`SELECT session_id, registration_id, key_thumbprint
		FROM exam_attempt_security_owners
		WHERE participation_id = ?
		FOR SHARE`,
		participationID,
	); err != nil {
		return err
	}

	if owner.SessionID != input.SessionID.String() ||
		owner.RegistrationID != input.DesktopRegistrationID.String() ||
		owner.Key != input.DPoPKeyThumbprint {
		return preflightConflict("session_changed")
	}

	security, err := loadAdmittedSecurity(ctx, tx, participationID)
	if err != nil {
		return err
	}
	if security.Policy.Digest != input.Security.PolicyDigest {
		return preflightConflict("policy_changed")
	}

	return nil
}

// RecoverSecurityPolicy returns the admitted security policy, frozen attempt
// configuration, and native control state for the candidate's active
// participation, so a desktop can recover after losing a Connect response. It
// needs no open connection, but an expired participation lease is a conflict.
func (s *SQLSecurityPreflightStore) RecoverSecurityPolicy(
	ctx context.Context,
	access store.SecurityPreflightAccess,
	attemptID model.ExamAttemptID,
) (*store.SecurityPolicyRecovery, error) {
	if !attemptID.IsValid() ||
		!access.CandidateUserID.IsValid() ||
		!access.SessionID.IsValid() ||
		!access.DesktopRegistrationID.IsValid() ||
		!model.IsValidDPoPKeyThumbprint(access.DPoPKeyThumbprint) ||
		access.DesktopBuild.Validate() != nil ||
		access.DesktopBuild.NativeAgreement == nil ||
		access.DesktopCompatibilityPolicyRevision < 1 {
		return nil, store.NewErrInvalidInput("security_owner", "recovery", nil)
	}

	return runSQLTransaction(ctx, s.GetMaster().Begin, "recover security policy", func(
		ctx context.Context,
		tx *sqlxTxWrapper,
	) (*store.SecurityPolicyRecovery, error) {
		if err := requireDesktopCompatibilityPolicyRevision(ctx, tx, access.DesktopCompatibilityPolicyRevision); err != nil {
			return nil, err
		}

		var row struct {
			SittingID           string    `db:"exam_sitting_id"`
			ParticipationID     string    `db:"participation_id"`
			Configuration       []byte    `db:"attempt_configuration_canonical"`
			ConfigurationDigest string    `db:"attempt_configuration_digest"`
			LeaseExpiresAt      time.Time `db:"lease_expires_at"`
		}
		// Recovery works after a lost Connect response even if the transport has
		// closed. It does not require an open connection or expose ended generations.
		readOwner := func() error {
			return tx.Get(
				ctx,
				&row,
				`SELECT a.exam_sitting_id, p.id AS participation_id,
					a.attempt_configuration_canonical, a.attempt_configuration_digest,
					p.lease_expires_at
				FROM exam_attempts a
				JOIN exam_attempt_participations p ON p.exam_attempt_id = a.id
					AND p.state = 'active'
				JOIN exam_attempt_security_owners o ON o.participation_id = p.id
				WHERE a.id = ?
					AND a.candidate_user_id = ?
					AND a.state = 'active'
					AND p.session_id = ?
					AND o.session_id = p.session_id
					AND o.registration_id = ?
					AND o.key_thumbprint = ?
				FOR SHARE OF a, p, o`,
				attemptID.String(),
				access.CandidateUserID.String(),
				access.SessionID.String(),
				access.DesktopRegistrationID.String(),
				access.DPoPKeyThumbprint,
			)
		}
		sittingSelector, readErr := getOne[string](
			ctx, tx, "security_owner", attemptID.String(),
			`SELECT exam_sitting_id FROM exam_attempts WHERE id = ? AND candidate_user_id = ?`, attemptID.String(), access.CandidateUserID.String())
		if readErr != nil {
			return nil, readErr
		}

		sittingID, err := model.ParseExamSittingID(sittingSelector)
		if err != nil {
			return nil, err
		}

		access.SittingID = sittingID
		guard, err := lockExamAttemptEligibility(ctx, tx, preflightConnectSelector(access), admitReplay)
		if err != nil {
			return nil, err
		}
		if readOwnerErr := readOwner(); readOwnerErr != nil {
			return nil, translateError("security_owner", attemptID.String(), readOwnerErr)
		}
		if !guard.DatabaseNow.Before(row.LeaseExpiresAt) {
			return nil, store.NewErrConflict("attempt_participation", "attempt_participation_expired", nil)
		}

		configuration, err := validateExistingAttemptConfiguration(row.Configuration, row.ConfigurationDigest, preflightConnectSelector(access))
		if err != nil {
			return nil, err
		}

		security, err := loadAdmittedSecurity(ctx, tx, row.ParticipationID)
		if err != nil {
			return nil, err
		}

		participationID, err := model.ParseAttemptParticipationID(row.ParticipationID)
		if err != nil {
			return nil, err
		}

		recovery, err := recoverNativeControl(
			ctx,
			tx,
			participationID,
			security.DeliveryStreamID,
			guard.State == string(model.ExamSittingOpen),
		)
		if err != nil {
			return nil, err
		}

		recovery.ServerTime = guard.DatabaseNow.UTC().Truncate(time.Millisecond)
		recovery.Security = security
		recovery.FrozenAttemptConfiguration = configuration
		return recovery, nil
	})
}

// startNativeInterpretation evaluates the participation rules on the facts
// Desktop reported at Start and keeps the result as batch 0. A policy that
// activates nothing has no interpretation.
func startNativeInterpretation(ctx context.Context, tx *sqlxTxWrapper, allocation connectSecurityAllocation) error {
	security := allocation.binding.Security
	if len(security.Policy.Activations) == 0 {
		return nil
	}
	state, opening, err := model.StartNativeInterpretation(allocation.registry, security.Policy, allocation.capabilities, allocation.now)
	if err != nil {
		return preflightConflict("readiness_unmet")
	}
	raw, err := json.Marshal(state)
	if err == nil {
		raw, err = canonicaljson.Canonicalize(raw, model.NativeInterpretationMaxBytes)
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(
		ctx,
		`UPDATE exam_attempt_security_owners SET native_interpretation_canonical = ? WHERE participation_id = ?`,
		raw,
		security.ParticipationID.String(),
	); err != nil {
		return err
	}
	owner := nativeDeliveryOwner{ParticipationID: security.ParticipationID.String(), Now: allocation.now}
	if err = retainNativeTransitions(ctx, tx, owner, allocation.binding, 0, 0, opening); err != nil {
		return err
	}
	flags := nativeFlagRaiser{owner: owner, binding: allocation.binding}
	return flags.raise(ctx, tx, opening)
}
