// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
package model

import (
	"encoding/binary"
	"encoding/json"
	"strings"
	"time"
)

// NativeConditionEvidenceMaxBytes fits a full bounded batch record and its
// server provenance.
const NativeConditionEvidenceMaxBytes = 256*1024 + 2048

// NativeConditionMaximumTransitions bounds the transitions retained for one record.
const NativeConditionMaximumTransitions = 128

// ValidateNativeConditionTransitionCount rejects a record with more transitions
// than evidence can index.
func ValidateNativeConditionTransitionCount(count int) error {
	if count < 0 || count > NativeConditionMaximumTransitions {
		return ErrNativeDeliveryInvalid
	}
	return nil
}

// NativeConditionEvidence keeps one change of a native rule's status as the
// server evaluated it, with the delivery position of the record that caused it
// (batch 0 is the state reported at start). Raw platform identity is left out.
type NativeConditionEvidence struct {
	ID                   IntegrityEvidenceID    `json:"id"`
	AttemptID            ExamAttemptID          `json:"attempt_id"`
	ParticipationID      AttemptParticipationID `json:"participation_id"`
	Generation           int64                  `json:"generation"`
	StreamID             string                 `json:"stream_id"`
	SecuritySessionID    string                 `json:"security_session_id"`
	PolicyRevisionID     ExamRevisionID         `json:"policy_revision_id"`
	PolicyDigest         string                 `json:"policy_digest"`
	ApplicationReleaseID string                 `json:"application_release_id"`
	MatrixID             string                 `json:"matrix_id"`
	BatchSequence        int64                  `json:"batch_sequence"`
	RecordIndex          int                    `json:"record_index"`
	Transition           NativeRuleTransition   `json:"transition"`
	ReceivedAt           time.Time              `json:"received_at"`
	InterpretedAt        time.Time              `json:"interpreted_at"`
}

func (v NativeConditionEvidence) Validate() error {
	if !v.ID.IsValid() ||
		!v.AttemptID.IsValid() ||
		!v.ParticipationID.IsValid() ||
		v.Generation < 1 ||
		!securitySafeInt(v.Generation) ||
		!IsValidAgreementID(v.StreamID) ||
		!IsValidAgreementID(v.SecuritySessionID) ||
		!v.PolicyRevisionID.IsValid() ||
		!IsValidSHA256Fingerprint(v.PolicyDigest) ||
		!IsValidAgreementID(v.ApplicationReleaseID) ||
		!IsValidAgreementID(v.MatrixID) ||
		v.BatchSequence < 0 ||
		v.BatchSequence > NativeParticipationPositionLimit ||
		v.RecordIndex < 0 ||
		v.RecordIndex >= NativeSecurityBatchMaximumRecords ||
		v.Transition.Validate() != nil ||
		!securityInstant(v.ReceivedAt) ||
		!securityInstant(v.InterpretedAt) {
		return ErrNativeDeliveryInvalid
	}

	raw, err := json.Marshal(v)
	if err != nil || len(raw) > NativeConditionEvidenceMaxBytes {
		return ErrNativeDeliveryInvalid
	}

	return nil
}
func (v NativeConditionEvidence) Clone() NativeConditionEvidence {
	if v.Transition.From != nil {
		from := *v.Transition.From
		v.Transition.From = &from
	}
	return v
}

// NativeConditionInventory commits every transition with one fixed digest, so
// finalization does not keep a second unbounded list of IDs.
type NativeConditionInventory struct {
	Records int64  `json:"records"`
	Digest  string `json:"digest"`
}

func NewNativeConditionInventory() NativeConditionInventory {
	return NativeConditionInventory{Digest: SHA256Fingerprint([]byte("proctor.native_conditions"))}
}
func (v NativeConditionInventory) Validate() error {
	if v.Records < 0 ||
		v.Records > DeliveryAttemptRecordLimit ||
		!IsValidSHA256Fingerprint(v.Digest) ||
		(v.Records == 0 && v.Digest != NewNativeConditionInventory().Digest) {
		return ErrNativeDeliveryInvalid
	}

	return nil
}
func (v NativeConditionInventory) Append(record []byte) (NativeConditionInventory, error) {
	if v.Validate() != nil || v.Records == DeliveryAttemptRecordLimit || len(record) == 0 || len(record) > NativeConditionEvidenceMaxBytes {
		return v, ErrNativeDeliveryInvalid
	}
	raw := append([]byte("proctor.native_conditions.append\x00"), []byte(v.Digest)...)
	raw = binary.BigEndian.AppendUint64(raw, uint64(v.Records+1)) //nolint:gosec // G115: Validate bounds Records to 0..DeliveryAttemptRecordLimit.
	raw = append(raw, record...)
	return NativeConditionInventory{Records: v.Records + 1, Digest: SHA256Fingerprint(raw)}, nil
}
func IntegrityReviewNativeDigest(base string, inventory NativeConditionInventory) (string, error) {
	if !validLowerSHA256(base) || inventory.Validate() != nil {
		return "", ErrNativeDeliveryInvalid
	}
	if inventory.Records == 0 {
		return base, nil
	}
	raw := append([]byte("proctor.review.native_conditions\x00"), []byte(base)...)
	raw = append(raw, []byte(inventory.Digest)...)
	raw = binary.BigEndian.AppendUint64(raw, uint64(inventory.Records)) //nolint:gosec // G115: Validate bounds Records to 0..DeliveryAttemptRecordLimit.
	return strings.TrimPrefix(SHA256Fingerprint(raw), "sha256:"), nil
}
