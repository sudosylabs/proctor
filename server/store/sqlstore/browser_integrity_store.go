// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
package sqlstore

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// Interpretation runs once per source/sequence under the attempt fence. Its
// state transition, copy, budget and overflow count commit in one transaction.
func retainBrowserIntegrity(
	ctx context.Context,
	tx *sqlxTxWrapper,
	source model.BrowserSourceSessionID,
	attempt model.ExamAttemptID,
	event model.BrowserActivityEvent,
	policy model.BrowserPolicy,
	receivedAt time.Time,
) error {
	rule := model.BrowserIntegrityRule(event, policy)
	if rule == nil {
		return nil
	}

	var retired bool
	if err := tx.Get(
		ctx,
		&retired,
		`SELECT EXISTS(
			SELECT 1
			FROM exam_submissions
			WHERE exam_attempt_id = ?
				AND integrity_retired_at IS NOT NULL
		)`,
		attempt.String(),
	); err != nil {
		return err
	}

	if retired {
		return nil
	}

	var owner struct {
		Part       string `db:"participation_id"`
		Generation int64  `db:"generation"`
	}
	if err := tx.Get(
		ctx,
		&owner,
		`SELECT participation_id, generation
		FROM browser_activity_sources
		WHERE id = ?::uuid
			AND exam_attempt_id = ?`,
		string(source),
		attempt.String(),
	); err != nil {
		return err
	}

	var budget struct {
		Groups  int64 `db:"browser_flag_groups"`
		Records int64 `db:"browser_evidence_records"`
		Bytes   int64 `db:"browser_evidence_bytes"`
	}
	if err := tx.Get(
		ctx,
		&budget,
		`SELECT browser_flag_groups, browser_evidence_records, browser_evidence_bytes
		FROM exam_attempt_delivery_budgets
		WHERE exam_attempt_id = ?
		FOR UPDATE`,
		attempt.String(),
	); err != nil {
		return err
	}

	// The budget is locked and the group snapshot acquires no new locks.
	var group struct {
		Flag    string    `db:"integrity_flag_id"`
		Details int64     `db:"retained_details"`
		Now     time.Time `db:"now"`
	}
	err := tx.Get(
		ctx,
		&group,
		`SELECT COALESCE(g.integrity_flag_id, '') AS integrity_flag_id,
			COALESCE(g.retained_details, 0) AS retained_details, `+sqlClockNow+` AS now
		FROM (VALUES (1)) AS anchor(dummy)
		LEFT JOIN browser_integrity_groups g ON g.exam_attempt_id = ?
			AND g.participation_id = ? AND g.policy_revision_id = ? AND g.rule_id = ?`,
		tx.clock().offsetMicroseconds(), attempt.String(),
		owner.Part,
		event.PolicyRevisionID.String(),
		rule.RuleID,
	)
	if err != nil {
		return err
	}
	if group.Flag == "" {
		if budget.Groups >= model.BrowserFlagGroupLimit {
			_, err = tx.Exec(
				ctx,
				`INSERT INTO browser_integrity_overflow(
					exam_attempt_id, validated_event_count, first_received_at, last_received_at,
					reason
				)
				VALUES(?, 1, ?, ?, 'group_capacity')
				ON CONFLICT(exam_attempt_id)
				DO UPDATE SET validated_event_count = browser_integrity_overflow.validated_event_count + 1,
					first_received_at = LEAST(
						browser_integrity_overflow.first_received_at, EXCLUDED.first_received_at
					),
					last_received_at = GREATEST(
						browser_integrity_overflow.last_received_at, EXCLUDED.last_received_at
					)`,
				attempt.String(),
				receivedAt,
				receivedAt,
			)
			if err != nil {
				return err
			}

			return invalidateDeliveryReviewInventory(ctx, tx, attempt)
		}

		flag, flagErr := model.NewIntegrityFlag(
			model.NewIntegrityFlagID(),
			attempt,
			owner.Generation,
			model.IntegrityPolicyBrowserNavigation,
			group.Now,
		)
		if flagErr != nil {
			return flagErr
		}
		if _, err = insertIntegrityFlag(ctx, tx, flag); err != nil {
			return err
		}
		group.Flag = flag.ID.String()

		if _, err = tx.Exec(
			ctx,
			`INSERT INTO browser_integrity_groups(
				integrity_flag_id, exam_attempt_id, participation_id, policy_revision_id, rule_id
			)
			VALUES(?, ?, ?, ?, ?)`,
			group.Flag,
			attempt.String(),
			owner.Part,
			event.PolicyRevisionID.String(),
			rule.RuleID,
		); err != nil {
			return err
		}

		if _, err = tx.Exec(
			ctx,
			`UPDATE exam_attempt_delivery_budgets
			SET browser_flag_groups = browser_flag_groups + 1
			WHERE exam_attempt_id = ?`,
			attempt.String(),
		); err != nil {
			return err
		}
	}

	digest, err := model.BrowserPolicyDigest(policy)
	if err != nil {
		return err
	}

	detail := model.BrowserIntegrityEvidence{
		SourceSessionID:  source,
		PolicyRevisionID: event.PolicyRevisionID,
		PolicyDigest:     digest,
		RuleID:           rule.RuleID,
		Event:            event,
	}
	raw, err := canonicalBrowserIntegrityEvidence(detail)
	if err != nil {
		return err
	}

	if model.ValidBrowserFlagEvidenceCount(group.Details+1) &&
		budget.Records < model.BrowserEvidenceRecordLimit &&
		budget.Bytes+int64(len(raw)) <= model.BrowserEvidenceByteLimit {
		evidence, evidenceErr := browserIntegrityEvidence(attempt, owner.Part, group.Flag, owner.Generation, detail, receivedAt, group.Now)
		if evidenceErr != nil {
			return evidenceErr
		}
		if err = insertIntegrityEvidence(ctx, tx, evidence); err != nil {
			return err
		}

		if _, err = tx.Exec(
			ctx,
			`UPDATE browser_integrity_groups
			SET retained_details = retained_details + 1
			WHERE integrity_flag_id = ?`,
			group.Flag,
		); err != nil {
			return err
		}

		_, err = tx.Exec(
			ctx,
			`UPDATE exam_attempt_delivery_budgets
			SET browser_evidence_records = browser_evidence_records + 1,
				browser_evidence_bytes = browser_evidence_bytes + ?
			WHERE exam_attempt_id = ?`,
			len(raw),
			attempt.String(),
		)
	} else {
		_, err = tx.Exec(
			ctx,
			`UPDATE browser_integrity_groups
			SET overflow_count = overflow_count + 1,
				overflow_first_received_at = LEAST(overflow_first_received_at, ?),
				overflow_last_received_at = GREATEST(overflow_last_received_at, ?)
			WHERE integrity_flag_id = ?`,
			receivedAt,
			receivedAt,
			group.Flag,
		)
	}

	if err != nil {
		return err
	}

	return staleBrowserGroupDecision(ctx, tx, attempt, group.Flag)
}

// browserIntegrityEvidence is one retained Browser navigation as evidence for
// its group's flag.
func browserIntegrityEvidence(
	attempt model.ExamAttemptID,
	participation, flag string,
	generation int64,
	detail model.BrowserIntegrityEvidence,
	receivedAt, recordedAt time.Time,
) (*model.IntegrityEvidence, error) {
	participationID, err := model.ParseAttemptParticipationID(participation)
	if err != nil {
		return nil, invalidPersistedState("browser_activity_source", "participation_id", err)
	}
	flagID, err := model.ParseIntegrityFlagID(flag)
	if err != nil {
		return nil, invalidPersistedState("browser_integrity_group", "integrity_flag_id", err)
	}

	return &model.IntegrityEvidence{
		Browser:         &detail,
		ID:              model.NewIntegrityEvidenceID(),
		AttemptID:       attempt,
		ParticipationID: participationID,
		FlagID:          flagID,
		Generation:      generation,
		Kind:            model.IntegrityPolicyBrowserNavigation,
		ObservedAt:      model.TimeUTC(receivedAt),
		RecordedAt:      model.TimeUTC(recordedAt),
	}, nil
}
