// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	MailRenderedPayloadMaximumBytes       = 1 << 20
	MailEncryptedPayloadMaximumBytes      = 2 << 20
	MailEncryptedFanoutBundleMaximumBytes = 4 << 20
	MailMaskedRecipientMaximumBytes       = 254
	MailMessageIDMaximumBytes             = 900
	MailMaximumAttempts                   = 8
)

type MailTemplateKey string
type MailOccurrenceKind string
type MailDeliveryState string

func (key MailTemplateKey) IsValid() bool {
	_, ok := validMailTemplateKeys[key]
	return ok
}

// OccurrenceKind returns the one occurrence kind the template key allows;
// false means the key is unknown.
func (key MailTemplateKey) OccurrenceKind() (MailOccurrenceKind, bool) {
	switch key {
	case MailTemplateSystemTest:
		return MailOccurrenceOperatorTest, true
	case MailTemplateIdentityVerifyEmail,
		MailTemplateIdentityPasswordReset,
		MailTemplateIdentityEmailChangeVerifyNew,
		MailTemplateIdentityEmailChangeWarningOld:
		return MailOccurrenceAccountToken, true
	case MailTemplateSystemSettingsChanged,
		MailTemplateIdentityPasswordChanged,
		MailTemplateIdentityEmailVerifiedByAdmin,
		MailTemplateIdentityAccountDisabled,
		MailTemplateIdentityAccountEnabled,
		MailTemplateIdentitySessionsRevokedByAdmin,
		MailTemplateIdentityMFAReset,
		MailTemplateIdentityMFAEnabled,
		MailTemplateIdentityMFADisabled,
		MailTemplateIdentityMFARecoveryCodesRegenerated,
		MailTemplateIdentityPersonalAccessTokenCreated,
		MailTemplateIdentityPersonalAccessTokenEnabled,
		MailTemplateIdentityPersonalAccessTokenDisabled,
		MailTemplateIdentityPersonalAccessTokenRevoked:
		return MailOccurrenceSecurityNotice, true
	case MailTemplateAccessStudentClassInvitation,
		MailTemplateAccessTeacherAcademicUnitInvitation,
		MailTemplateAccessAcademicUnitRoleInvitation,
		MailTemplateAccessInstitutionRoleInvitation,
		MailTemplateAccessInvitationAccepted,
		MailTemplateAccessInvitationRevoked:
		return MailOccurrenceInvitation, true
	case MailTemplateAcademicClassEnrolled,
		MailTemplateAcademicClassEnrollmentEnded,
		MailTemplateAcademicClassTransferred,
		MailTemplateAcademicUnitAssigned,
		MailTemplateAcademicUnitAssignmentEnded,
		MailTemplateAuthorizationScopedRoleAssigned,
		MailTemplateAuthorizationScopedRoleEnded,
		MailTemplateAuthorizationInstitutionRoleAssigned,
		MailTemplateAuthorizationInstitutionRoleEnded:
		return MailOccurrenceAcademicAdministration, true
	case MailTemplateExamSittingScheduled,
		MailTemplateExamSittingRescheduled,
		MailTemplateExamSittingCanceled,
		MailTemplateExamSittingAssignmentRemoved:
		return MailOccurrenceSittingSchedule, true
	case MailTemplateExamManagerAdded,
		MailTemplateExamManagerRemoved,
		MailTemplateExamOwnershipTransferredToYou,
		MailTemplateExamOwnershipTransferredFromYou,
		MailTemplateExamRetentionScheduled:
		return MailOccurrenceExamManagement, true
	case MailTemplateExamSubmissionReceived, MailTemplateExamSubmissionManagerEnded, MailTemplateExamSubmissionAutomaticallySealed:
		return MailOccurrenceSubmissionReceipt, true
	case MailTemplateExamResultReleased:
		return MailOccurrenceResultRelease, true
	default:
		return "", false
	}
}
func (s MailDeliveryState) IsValid() bool { return validMailDeliveryState(s) }

const (
	MailTemplateSystemTest                           MailTemplateKey = "system.mail_test"
	MailTemplateIdentityVerifyEmail                  MailTemplateKey = "identity.verify_email"
	MailTemplateIdentityPasswordReset                MailTemplateKey = "identity.password_reset"
	MailTemplateSystemSettingsChanged                MailTemplateKey = "system.settings_changed"
	MailTemplateIdentityPasswordChanged              MailTemplateKey = "identity.password_changed"
	MailTemplateIdentityEmailChangeWarningOld        MailTemplateKey = "identity.email_change_warning_old"
	MailTemplateIdentityEmailChangeVerifyNew         MailTemplateKey = "identity.email_change_verify_new"
	MailTemplateIdentityEmailVerifiedByAdmin         MailTemplateKey = "identity.email_verified_by_admin"
	MailTemplateIdentityAccountDisabled              MailTemplateKey = "identity.account_disabled"
	MailTemplateIdentityAccountEnabled               MailTemplateKey = "identity.account_enabled"
	MailTemplateIdentitySessionsRevokedByAdmin       MailTemplateKey = "identity.sessions_revoked_by_admin"
	MailTemplateIdentityMFAReset                     MailTemplateKey = "identity.mfa_reset"
	MailTemplateExamRetentionScheduled               MailTemplateKey = "exam.retention_scheduled"
	MailTemplateIdentityMFAEnabled                   MailTemplateKey = "identity.mfa_enabled"
	MailTemplateIdentityMFADisabled                  MailTemplateKey = "identity.mfa_disabled"
	MailTemplateIdentityMFARecoveryCodesRegenerated  MailTemplateKey = "identity.mfa_recovery_codes_regenerated"
	MailTemplateIdentityPersonalAccessTokenCreated   MailTemplateKey = "identity.personal_access_token_created"
	MailTemplateIdentityPersonalAccessTokenEnabled   MailTemplateKey = "identity.personal_access_token_enabled"
	MailTemplateIdentityPersonalAccessTokenDisabled  MailTemplateKey = "identity.personal_access_token_disabled"
	MailTemplateIdentityPersonalAccessTokenRevoked   MailTemplateKey = "identity.personal_access_token_revoked"
	MailTemplateAccessStudentClassInvitation         MailTemplateKey = "access.student_class_invitation"
	MailTemplateAccessTeacherAcademicUnitInvitation  MailTemplateKey = "access.teacher_academic_unit_invitation"
	MailTemplateAccessAcademicUnitRoleInvitation     MailTemplateKey = "access.academic_unit_role_invitation"
	MailTemplateAccessInstitutionRoleInvitation      MailTemplateKey = "access.institution_role_invitation"
	MailTemplateAccessInvitationAccepted             MailTemplateKey = "access.invitation_accepted"
	MailTemplateAccessInvitationRevoked              MailTemplateKey = "access.invitation_revoked"
	MailTemplateAcademicClassEnrolled                MailTemplateKey = "academic.class_enrolled"
	MailTemplateAcademicClassEnrollmentEnded         MailTemplateKey = "academic.class_enrollment_ended"
	MailTemplateAcademicClassTransferred             MailTemplateKey = "academic.class_transferred"
	MailTemplateAcademicUnitAssigned                 MailTemplateKey = "academic.academic_unit_assigned"
	MailTemplateAcademicUnitAssignmentEnded          MailTemplateKey = "academic.academic_unit_assignment_ended"
	MailTemplateAuthorizationScopedRoleAssigned      MailTemplateKey = "authorization.scoped_role_assigned"
	MailTemplateAuthorizationScopedRoleEnded         MailTemplateKey = "authorization.scoped_role_ended"
	MailTemplateAuthorizationInstitutionRoleAssigned MailTemplateKey = "authorization.institution_role_assigned"
	MailTemplateAuthorizationInstitutionRoleEnded    MailTemplateKey = "authorization.institution_role_ended"
	MailTemplateExamSittingScheduled                 MailTemplateKey = "exam.sitting_scheduled"
	MailTemplateExamSittingRescheduled               MailTemplateKey = "exam.sitting_rescheduled"
	MailTemplateExamSittingCanceled                  MailTemplateKey = "exam.sitting_canceled"
	MailTemplateExamSittingAssignmentRemoved         MailTemplateKey = "exam.sitting_assignment_removed"
	MailTemplateExamManagerAdded                     MailTemplateKey = "exam.manager_added"
	MailTemplateExamManagerRemoved                   MailTemplateKey = "exam.manager_removed"
	MailTemplateExamOwnershipTransferredToYou        MailTemplateKey = "exam.ownership_transferred_to_you"
	MailTemplateExamOwnershipTransferredFromYou      MailTemplateKey = "exam.ownership_transferred_from_you"
	MailTemplateExamSubmissionReceived               MailTemplateKey = "exam.submission_received"
	MailTemplateExamSubmissionManagerEnded           MailTemplateKey = "exam.submission_manager_ended"
	MailTemplateExamSubmissionAutomaticallySealed    MailTemplateKey = "exam.submission_automatically_sealed"
	MailTemplateExamResultReleased                   MailTemplateKey = "exam.result_released"

	MailOccurrenceOperatorTest           MailOccurrenceKind = "operator_test"
	MailOccurrenceAccountToken           MailOccurrenceKind = "account_token"
	MailOccurrenceSecurityNotice         MailOccurrenceKind = "security_notice"
	MailOccurrenceInvitation             MailOccurrenceKind = "invitation"
	MailOccurrenceAcademicAdministration MailOccurrenceKind = "academic_administration"
	MailOccurrenceSittingSchedule        MailOccurrenceKind = "sitting_schedule"
	MailOccurrenceExamManagement         MailOccurrenceKind = "exam_management"
	MailOccurrenceSubmissionReceipt      MailOccurrenceKind = "submission_receipt"
	MailOccurrenceResultRelease          MailOccurrenceKind = "result_release"

	MailDeliveryQueued     MailDeliveryState = "queued"
	MailDeliverySending    MailDeliveryState = "sending"
	MailDeliveryAccepted   MailDeliveryState = "accepted"
	MailDeliveryFailed     MailDeliveryState = "failed"
	MailDeliverySuppressed MailDeliveryState = "suppressed"
	MailDeliveryCanceled   MailDeliveryState = "canceled"

	MailDeliveryExpiredCode             = "mail.delivery.expired"
	MailDeliveryDisabledCode            = "mail.delivery.suppressed_disabled"
	MailDeliveryRecipientIneligibleCode = "mail.delivery.recipient_ineligible"
	MailDeliveryObsoleteCode            = "mail.delivery.obsolete"
	// MailRekeyMaximumAttempts is the initial budget and the limit on
	// claims a mismatched worker can return during one rekey operation.
	MailRekeyMaximumAttempts = 10

	MailDeliveryUnavailableCode   = "mail.delivery.unavailable"
	MailDeliveryCanceledCode      = "mail.delivery.canceled"
	MailDeliveryOperatorRetryCode = "mail.operator.retry"

	MailTransportPermanentCode           = "mail.transport.permanent"
	MailTransportAcceptanceUncertainCode = "mail.transport.acceptance_uncertain"
	MailTransportTemporaryCode           = "mail.transport.temporary"
	MailTransportUnknownCode             = "mail.transport.unknown"
	MailMessageInvalidCode               = "mail.message.invalid"
	MailPayloadUnavailableCode           = "mail.payload.unavailable"
)

// MailPublicFailureCodes returns the closed, sorted list of safe failure codes
// a delivery may record; any other code makes it invalid.
func MailPublicFailureCodes() []string {
	return []string{
		MailDeliveryCanceledCode,
		MailDeliveryExpiredCode,
		MailDeliveryObsoleteCode,
		MailDeliveryRecipientIneligibleCode,
		MailDeliveryDisabledCode,
		MailDeliveryUnavailableCode,
		MailMessageInvalidCode,
		MailDeliveryOperatorRetryCode,
		MailPayloadUnavailableCode,
		MailTransportAcceptanceUncertainCode,
		MailTransportPermanentCode,
		MailTransportTemporaryCode,
		MailTransportUnknownCode,
	}
}

var mailTemplateKeys = []MailTemplateKey{
	MailTemplateSystemTest,
	MailTemplateIdentityVerifyEmail,
	MailTemplateIdentityPasswordReset,
	MailTemplateIdentityPasswordChanged,
	MailTemplateSystemSettingsChanged,
	MailTemplateIdentityEmailChangeWarningOld,
	MailTemplateIdentityEmailChangeVerifyNew,
	MailTemplateIdentityEmailVerifiedByAdmin,
	MailTemplateIdentityAccountDisabled,
	MailTemplateIdentityAccountEnabled,
	MailTemplateIdentitySessionsRevokedByAdmin,
	MailTemplateIdentityMFAReset,
	MailTemplateExamRetentionScheduled,
	MailTemplateIdentityMFAEnabled,
	MailTemplateIdentityMFADisabled,
	MailTemplateIdentityMFARecoveryCodesRegenerated,
	MailTemplateIdentityPersonalAccessTokenCreated,
	MailTemplateIdentityPersonalAccessTokenEnabled,
	MailTemplateIdentityPersonalAccessTokenDisabled,
	MailTemplateIdentityPersonalAccessTokenRevoked,
	MailTemplateAccessStudentClassInvitation,
	MailTemplateAccessTeacherAcademicUnitInvitation,
	MailTemplateAccessAcademicUnitRoleInvitation,
	MailTemplateAccessInstitutionRoleInvitation,
	MailTemplateAccessInvitationAccepted,
	MailTemplateAccessInvitationRevoked,
	MailTemplateAcademicClassEnrolled,
	MailTemplateAcademicClassEnrollmentEnded,
	MailTemplateAcademicClassTransferred,
	MailTemplateAcademicUnitAssigned,
	MailTemplateAcademicUnitAssignmentEnded,
	MailTemplateAuthorizationScopedRoleAssigned,
	MailTemplateAuthorizationScopedRoleEnded,
	MailTemplateAuthorizationInstitutionRoleAssigned,
	MailTemplateAuthorizationInstitutionRoleEnded,
	MailTemplateExamSittingScheduled,
	MailTemplateExamSittingRescheduled,
	MailTemplateExamSittingCanceled,
	MailTemplateExamSittingAssignmentRemoved,
	MailTemplateExamManagerAdded,
	MailTemplateExamManagerRemoved,
	MailTemplateExamOwnershipTransferredToYou,
	MailTemplateExamOwnershipTransferredFromYou,
	MailTemplateExamSubmissionReceived,
	MailTemplateExamSubmissionManagerEnded,
	MailTemplateExamSubmissionAutomaticallySealed,
	MailTemplateExamResultReleased,
}

var validMailTemplateKeys = func() map[MailTemplateKey]struct{} {
	keys := make(map[MailTemplateKey]struct{}, len(mailTemplateKeys))
	for _, key := range mailTemplateKeys {
		keys[key] = struct{}{}
	}
	return keys
}()

// AllMailTemplateKeys returns the closed mail catalog in lexical order.
func AllMailTemplateKeys() []MailTemplateKey {
	keys := append([]MailTemplateKey(nil), mailTemplateKeys...)
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

var (
	mailDigestPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	mailMessageIDPattern = regexp.MustCompile(`^<[A-Za-z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[A-Za-z0-9.-]+>$`)
	mailMaskedPattern    = regexp.MustCompile(`^(?:\*{3}|[^*@\s]\*{1,3})@[^*@\s]+$`)
)

// MailOccurrence is the immutable identity of one logical notification.
type MailOccurrence struct {
	ID          MailOccurrenceID
	Kind        MailOccurrenceKind
	TemplateKey MailTemplateKey
	ActorUserID UserID
	CreatedAt   time.Time
}

func (o *MailOccurrence) Validate() error {
	if o == nil ||
		!o.ID.IsValid() ||
		!o.ActorUserID.IsValid() ||
		o.CreatedAt.IsZero() ||
		!validMailOccurrenceMeaning(o.Kind, o.TemplateKey) {
		return invalidModelError("MailOccurrence.Validate", "mail_occurrence", "", "invalid mail occurrence", "")
	}

	return nil
}

func validMailOccurrenceMeaning(kind MailOccurrenceKind, key MailTemplateKey) bool {
	want, ok := key.OccurrenceKind()
	return ok && kind == want
}

// MailDelivery holds bounded routing metadata and an opaque encrypted frozen
// payload. The ciphertext must never reach logs, audit or APIs.
type MailDelivery struct {
	ID                 MailDeliveryID
	OccurrenceID       MailOccurrenceID
	JobID              JobID
	TargetUserID       UserID
	TargetInvitationID InvitationID
	TemplateKey        MailTemplateKey
	TemplateDigest     string
	MaskedRecipient    string
	State              MailDeliveryState
	CreatedAt          time.Time
	UpdatedAt          time.Time
	MessageDate        time.Time
	Deadline           time.Time
	MessageID          string
	AttemptCount       int
	AcceptedAt         OptionalTime
	FailedAt           OptionalTime
	PublicFailureCode  string
	EncryptedPayload   json.RawMessage
	Revision           int64
}

// MailFanoutBundle is one encrypted, release-frozen render set shared by every
// recipient of a bounded fan-out occurrence. Its ID equals the occurrence's so
// it cannot be attached to another fact.
type MailFanoutBundle struct {
	ID               MailOccurrenceID
	EncryptedPayload json.RawMessage
	CreatedAt        time.Time
	Revision         int64
}

func (b *MailFanoutBundle) Validate() error {
	if b == nil ||
		!b.ID.IsValid() ||
		b.CreatedAt.IsZero() ||
		b.Revision != 1 ||
		len(b.EncryptedPayload) == 0 ||
		len(b.EncryptedPayload) > MailEncryptedFanoutBundleMaximumBytes ||
		!json.Valid(b.EncryptedPayload) {
		return invalidModelError("MailFanoutBundle.Validate", "mail_fanout_bundle", "", "invalid mail fan-out bundle", "")
	}

	return nil
}

func (d *MailDelivery) Validate() error {
	if d == nil ||
		!d.ID.IsValid() ||
		!d.OccurrenceID.IsValid() ||
		!d.JobID.IsValid() ||
		(d.TargetUserID.IsValid() == d.TargetInvitationID.IsValid()) ||
		!d.TemplateKey.IsValid() ||
		!mailDigestPattern.MatchString(d.TemplateDigest) ||
		d.MaskedRecipient == "" ||
		!validMaskedMailRecipient(d.MaskedRecipient) ||
		len(d.MaskedRecipient) > MailMaskedRecipientMaximumBytes ||
		!validMailDeliveryState(d.State) ||
		d.CreatedAt.IsZero() ||
		d.UpdatedAt.Before(d.CreatedAt) ||
		d.MessageDate.IsZero() ||
		!d.MessageDate.Equal(d.CreatedAt) ||
		!d.Deadline.After(d.CreatedAt) ||
		!mailMessageIDPattern.MatchString(d.MessageID) ||
		len(d.MessageID) > MailMessageIDMaximumBytes ||
		d.AttemptCount < 0 ||
		d.AttemptCount > MailMaximumAttempts ||
		d.Revision <= 0 ||
		!validMailPublicCode(d.PublicFailureCode) {
		return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid mail delivery", "")
	}

	if len(d.EncryptedPayload) > MailEncryptedPayloadMaximumBytes ||
		(len(d.EncryptedPayload) > 0 && !json.Valid(d.EncryptedPayload)) {
		return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid encrypted mail payload", "")
	}

	terminalWithoutPayload := d.State == MailDeliveryAccepted || d.State == MailDeliverySuppressed || d.State == MailDeliveryCanceled
	if terminalWithoutPayload != (len(d.EncryptedPayload) == 0) {
		return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid mail payload lifecycle", "")
	}

	if (d.State == MailDeliveryAccepted) != d.AcceptedAt.Valid ||
		(d.State == MailDeliveryFailed) != d.FailedAt.Valid ||
		(d.AcceptedAt.Valid && d.AcceptedAt.Time.Before(d.CreatedAt)) ||
		(d.FailedAt.Valid && d.FailedAt.Time.Before(d.CreatedAt)) {
		return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid mail delivery lifecycle", "")
	}

	switch d.State {
	case MailDeliveryQueued:
		if (d.AttemptCount == 0) != (d.PublicFailureCode == "") {
			return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid queued mail delivery", "")
		}
	case MailDeliverySending:
		if d.AttemptCount == 0 || d.PublicFailureCode != "" {
			return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid sending mail delivery", "")
		}
	case MailDeliveryAccepted:
		if d.AttemptCount == 0 || d.PublicFailureCode != "" || !d.AcceptedAt.Time.Equal(d.UpdatedAt) {
			return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid accepted mail delivery", "")
		}
	case MailDeliveryFailed:
		if (d.AttemptCount == 0 && d.PublicFailureCode != MailDeliveryUnavailableCode) || d.PublicFailureCode == "" || !d.FailedAt.Time.Equal(d.UpdatedAt) {
			return invalidModelError("MailDelivery.Validate", "mail_delivery", "", "invalid failed mail delivery", "")
		}
	}

	return nil
}

func (d *MailDelivery) Start(at time.Time) (*MailDelivery, error) {
	if d == nil ||
		d.State != MailDeliveryQueued ||
		d.AttemptCount >= MailMaximumAttempts ||
		TimeUTC(at).Before(d.UpdatedAt) ||
		!TimeUTC(at).Before(d.Deadline) {
		return nil, invalidModelError("MailDelivery.Start", "mail_delivery", "", "mail delivery cannot start", "")
	}

	result := d.Clone()
	result.State = MailDeliverySending
	result.UpdatedAt = TimeUTC(at)
	result.AttemptCount++
	result.PublicFailureCode = ""
	result.Revision++
	return result, result.Validate()
}

func (d *MailDelivery) Retry(publicCode string, at time.Time) (*MailDelivery, error) {
	if d == nil ||
		d.State != MailDeliverySending ||
		!validRequiredMailPublicCode(publicCode) ||
		TimeUTC(at).Before(d.UpdatedAt) ||
		!TimeUTC(at).Before(d.Deadline) {
		return nil, invalidModelError("MailDelivery.Retry", "mail_delivery", "", "mail delivery cannot retry", "")
	}

	result := d.Clone()
	result.State = MailDeliveryQueued
	result.UpdatedAt = TimeUTC(at)
	result.PublicFailureCode = strings.TrimSpace(publicCode)
	result.Revision++
	return result, result.Validate()
}

func (d *MailDelivery) Fail(publicCode string, at time.Time) (*MailDelivery, error) {
	if d == nil || (d.State != MailDeliveryQueued && d.State != MailDeliverySending) ||
		!validRequiredMailPublicCode(publicCode) || TimeUTC(at).Before(d.UpdatedAt) {
		return nil, invalidModelError("MailDelivery.Fail", "mail_delivery", "", "mail delivery cannot fail", "")
	}
	result := d.Clone()
	result.State = MailDeliveryFailed
	result.UpdatedAt = TimeUTC(at)
	result.FailedAt = OptionalTimeFrom(at)
	result.PublicFailureCode = strings.TrimSpace(publicCode)
	result.Revision++
	return result, result.Validate()
}

func (d *MailDelivery) Accept(at time.Time) (*MailDelivery, error) {
	if d == nil || d.State != MailDeliverySending || TimeUTC(at).Before(d.UpdatedAt) {
		return nil, invalidModelError("MailDelivery.Accept", "mail_delivery", "", "mail delivery cannot be accepted", "")
	}
	result := d.Clone()
	result.State = MailDeliveryAccepted
	result.UpdatedAt = TimeUTC(at)
	result.AcceptedAt = OptionalTimeFrom(at)
	result.PublicFailureCode = ""
	result.EncryptedPayload = nil
	result.Revision++
	return result, result.Validate()
}

// Expire ends unsent or retryable work at its fixed deadline and destroys the
// recoverable payload in the same change.
func (d *MailDelivery) Expire(at time.Time) (*MailDelivery, error) {
	at = TimeUTC(at)
	if d == nil ||
		(d.State != MailDeliveryQueued && d.State != MailDeliverySending) ||
		at.Before(d.UpdatedAt) ||
		at.Before(d.Deadline) {
		return nil, invalidModelError("MailDelivery.Expire", "mail_delivery", "", "mail delivery cannot expire", "")
	}

	result := d.Clone()
	result.State = MailDeliverySuppressed
	result.UpdatedAt = at
	result.PublicFailureCode = MailDeliveryExpiredCode
	result.EncryptedPayload = nil
	result.Revision++
	return result, result.Validate()
}

// Suppress ends work that must no longer be sent: queued, claimed, or failed
// but still recoverable. It destroys the encrypted payload in the same change.
func (d *MailDelivery) Suppress(publicCode string, at time.Time) (*MailDelivery, error) {
	at = TimeUTC(at)
	if d == nil ||
		(d.State != MailDeliveryQueued && d.State != MailDeliverySending && d.State != MailDeliveryFailed) ||
		(publicCode != MailDeliveryDisabledCode &&
			publicCode != MailDeliveryRecipientIneligibleCode &&
			publicCode != MailDeliveryObsoleteCode &&
			publicCode != MailDeliveryExpiredCode) ||
		at.Before(d.UpdatedAt) {
		return nil, invalidModelError("MailDelivery.Suppress", "mail_delivery", "", "mail delivery cannot be suppressed", "")
	}

	result := d.Clone()
	result.State = MailDeliverySuppressed
	result.UpdatedAt = at
	result.AcceptedAt = OptionalTime{}
	result.FailedAt = OptionalTime{}
	result.PublicFailureCode = publicCode
	result.EncryptedPayload = nil
	result.Revision++
	return result, result.Validate()
}

// Cancel ends queued work and destroys the recoverable payload, keeping the
// delivery ID and Message-ID for operator history.
func (d *MailDelivery) Cancel(at time.Time) (*MailDelivery, error) {
	at = TimeUTC(at)
	if d == nil || d.State != MailDeliveryQueued || at.Before(d.UpdatedAt) {
		return nil, invalidModelError("MailDelivery.Cancel", "mail_delivery", "", "mail delivery cannot be canceled", "")
	}
	result := d.Clone()
	result.State = MailDeliveryCanceled
	result.UpdatedAt = at
	result.PublicFailureCode = MailDeliveryCanceledCode
	result.EncryptedPayload = nil
	result.Revision++
	return result, result.Validate()
}

// OperatorRetry requeues a failed delivery in place, or a queued or sending one
// whose job already failed (the caller proves that). Recipient, payload and
// Message-ID stay frozen; the earlier failure stays in the job's attempt
// history, and a delivery that was attempted records an operator-retry marker.
func (d *MailDelivery) OperatorRetry(at time.Time) (*MailDelivery, error) {
	at = TimeUTC(at)
	if d == nil ||
		(d.State != MailDeliveryFailed && d.State != MailDeliveryQueued && d.State != MailDeliverySending) ||
		d.AttemptCount >= MailMaximumAttempts ||
		at.Before(d.UpdatedAt) ||
		!at.Before(d.Deadline) ||
		len(d.EncryptedPayload) == 0 {
		return nil, invalidModelError("MailDelivery.OperatorRetry", "mail_delivery", "", "mail delivery cannot be retried by an operator", "")
	}

	result := d.Clone()
	result.State = MailDeliveryQueued
	result.UpdatedAt = at
	result.FailedAt = OptionalTime{}
	result.PublicFailureCode = ""
	if result.AttemptCount > 0 {
		result.PublicFailureCode = MailDeliveryOperatorRetryCode
	}

	result.Revision++
	return result, result.Validate()
}

func (d *MailDelivery) Clone() *MailDelivery {
	if d == nil {
		return nil
	}
	copy := *d
	copy.EncryptedPayload = append(json.RawMessage(nil), d.EncryptedPayload...)
	return &copy
}

// Auditable returns the fields safe to audit, with no payload or recipient.
func (d *MailDelivery) Auditable() map[string]any {
	if d == nil {
		return map[string]any{}
	}
	return map[string]any{
		"id":            d.ID.String(),
		"occurrence_id": d.OccurrenceID.String(),
		"template_key":  string(d.TemplateKey),
		"state":         string(d.State),
	}
}

func validMailDeliveryState(state MailDeliveryState) bool {
	switch state {
	case MailDeliveryQueued, MailDeliverySending, MailDeliveryAccepted, MailDeliveryFailed, MailDeliverySuppressed, MailDeliveryCanceled:
		return true
	default:
		return false
	}
}

func validMailPublicCode(code string) bool {
	return code == "" || slices.Contains(MailPublicFailureCodes(), code)
}
func validRequiredMailPublicCode(code string) bool { return code != "" && validMailPublicCode(code) }

func validMaskedMailRecipient(value string) bool {
	return mailMaskedPattern.MatchString(value)
}
