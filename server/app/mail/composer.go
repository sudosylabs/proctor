// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package mail

import (
	"errors"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

type directPreparation struct {
	Recipient    *model.User
	OccurrenceID model.MailOccurrenceID
	TemplateKey  model.MailTemplateKey
	ActionURL    string
	At           time.Time
	Deadline     time.Time
	Presentation Presentation
}

// AccountTokenPreparation holds only the token facts a caller owns; mail
// chooses the occurrence meaning, delivery class and template.
type AccountTokenPreparation struct {
	Recipient    *model.User
	OccurrenceID model.MailOccurrenceID
	ActionURL    string
	At           time.Time
	Deadline     time.Time
	// NewAddress is required by the email-change warning and ignored otherwise.
	NewAddress string
}

// NoticePreparation is the recipient and committed action time of an
// ordinary one-recipient notice.
type NoticePreparation struct {
	Recipient *model.User
	At        time.Time
}

// MFANoticeKind selects the template PrepareMFANotice uses.
type MFANoticeKind string

// The MFA changes that send a notice.
const (
	MFANoticeReset                    MFANoticeKind = "reset"
	MFANoticeEnabled                  MFANoticeKind = "enabled"
	MFANoticeDisabled                 MFANoticeKind = "disabled"
	MFANoticeRecoveryCodesRegenerated MFANoticeKind = "recovery_codes_regenerated"
)

// PersonalAccessTokenPreparation is the input of
// PreparePersonalAccessTokenSecurityNotice. TemplateKey must be a personal
// access token template.
type PersonalAccessTokenPreparation struct {
	Recipient          *model.User
	TemplateKey        model.MailTemplateKey
	Description        string
	ExpiresAt          time.Time
	ActionAt           time.Time
	ActionCount        int
	AcademicUnitScoped bool
}

// ClassTransitionPreparation is the input of PrepareClassTransition.
// TemplateKey and Details must agree, so a transfer names its previous class.
type ClassTransitionPreparation struct {
	Recipient    *model.User
	OccurrenceID model.MailOccurrenceID
	TemplateKey  model.MailTemplateKey
	Details      ClassTransitionDetails
	ActionAt     time.Time
}

// SubmissionReceiptPreparation is the input of PrepareSubmissionReceiptMail.
// SubmissionReceiptPreparation is the input of PrepareSubmissionReceiptMail.
// TemplateKey says whether the candidate, a manager or the deadline sealed
// the submission.
type SubmissionReceiptPreparation struct {
	Recipient    *model.User
	OccurrenceID model.MailOccurrenceID
	TemplateKey  model.MailTemplateKey
	Details      SubmissionReceiptDetails
	ActionAt     time.Time
}

// ResultReleasePreparation is the input of PrepareResultReleaseMail;
// ReleasedAt must equal Details.ReleasedAt.
type ResultReleasePreparation struct {
	Recipient    *model.User
	OccurrenceID model.MailOccurrenceID
	Details      ResultReleaseDetails
	ReleasedAt   time.Time
}

// RelationshipTransitionPreparation covers the generic unit membership and
// role binding notices. Their templates deliberately carry no privileged
// scope or role detail.
type RelationshipTransitionPreparation struct {
	Recipient    *model.User
	OccurrenceID model.MailOccurrenceID
	TemplateKey  model.MailTemplateKey
	ActionAt     time.Time
}

// PreparationSettings is the immutable Mail configuration selected for one
// message or fan-out bundle. From includes its configured Message-ID domain.
type PreparationSettings struct {
	Enabled  bool
	From     Address
	Renderer *TemplateRenderer
	Sealer   *secretseal.Sealer
}

// CurrentPreparation selects a single configuration revision. Static
// installations and draft checks use their explicitly supplied dependencies.
type CurrentPreparation func() PreparationSettings

func (current CurrentPreparation) snapshot(sender Origin, renderer *TemplateRenderer, sealer *secretseal.Sealer) PreparationSettings {
	if current != nil {
		return current()
	}
	snapshot := PreparationSettings{Enabled: sender.Enabled(), Renderer: renderer, Sealer: sealer}
	if snapshot.Enabled {
		snapshot.From = sender.From()
	}
	return snapshot
}

// ComposerDependencies are the collaborators of Composer, validated once by
// NewComposer.
type ComposerDependencies struct {
	Current  CurrentPreparation
	Renderer *TemplateRenderer
	Sender   Origin
	Sealer   *secretseal.Sealer
	// Institution is optional; without it copy says "your institution".
	Institution func() string
}

// Composer freezes one-recipient mail: it renders, seals and records each
// message with its delivery job, so the store commits it with the action that
// caused it.
type Composer struct {
	deps ComposerDependencies
}

// NewComposer refuses invalid deps.
func NewComposer(deps ComposerDependencies) (*Composer, error) {
	if deps.Renderer == nil || deps.Sender == nil || deps.Sender.Enabled() && deps.Sealer == nil {
		return nil, errors.New("mail composer dependencies are invalid")
	}
	return &Composer{deps: deps}, nil
}

// Enabled reports whether prepared mail will be queued for sending rather than
// recorded as suppressed. A nil Composer is disabled.
func (p *Composer) Enabled() bool {
	return p != nil && p.deps.Sender != nil && p.deps.Sender.Enabled() && p.deps.Sealer != nil
}

func (p *Composer) prepareDirect(request directPreparation) (*store.PreparedMail, error) {
	user := request.Recipient
	definition, defined := definitionFor(request.TemplateKey)
	if p == nil ||
		p.deps.Sender == nil ||
		user == nil ||
		user.Validate() != nil ||
		!user.IsActive() ||
		!request.OccurrenceID.IsValid() ||
		!defined ||
		request.At.IsZero() ||
		!request.Deadline.After(request.At) ||
		definition.actionRequired != (strings.TrimSpace(request.ActionURL) != "") {
		return nil, errors.New("direct mail input is invalid")
	}

	return p.prepareRecipient(
		user.DisplayName,
		user.Email,
		user.Locale,
		user.Timezone,
		user.ID,
		user.ID,
		"",
		request.OccurrenceID,
		request.TemplateKey,
		request.ActionURL,
		request.At,
		request.Deadline,
		request.Presentation,
	)
}

// PrepareEmailVerification freezes the verify-email message carrying the
// single-use link in request.ActionURL. It fails for an inactive recipient.
func (p *Composer) PrepareEmailVerification(request AccountTokenPreparation) (*store.PreparedMail, error) {
	return p.prepareAccountToken(request, model.MailTemplateIdentityVerifyEmail)
}

// PreparePasswordReset freezes the password-reset message carrying the
// single-use link in request.ActionURL. It fails for an inactive recipient.
func (p *Composer) PreparePasswordReset(request AccountTokenPreparation) (*store.PreparedMail, error) {
	return p.prepareAccountToken(request, model.MailTemplateIdentityPasswordReset)
}

// PrepareEmailChangeVerification freezes the message to an account's new
// address that confirms the change through request.ActionURL.
func (p *Composer) PrepareEmailChangeVerification(request AccountTokenPreparation) (*store.PreparedMail, error) {
	return p.prepareAccountToken(request, model.MailTemplateIdentityEmailChangeVerifyNew)
}

func (p *Composer) prepareAccountToken(request AccountTokenPreparation, key model.MailTemplateKey) (*store.PreparedMail, error) {
	return p.prepareDirect(directPreparation{
		Recipient:    request.Recipient,
		OccurrenceID: request.OccurrenceID,
		TemplateKey:  key,
		ActionURL:    request.ActionURL,
		At:           request.At,
		Deadline:     request.Deadline,
	})
}

// PreparePasswordChanged freezes the notice that an account's password
// changed. It carries no link.
func (p *Composer) PreparePasswordChanged(request NoticePreparation) (*store.PreparedMail, error) {
	return p.prepareNotice(request, model.MailTemplateIdentityPasswordChanged)
}

// PrepareEmailChangeWarning freezes the notice to a changed account's
// previous address. It carries the single-use undo link, so it is a
// credential delivery whose occurrence is the undo token.
func (p *Composer) PrepareEmailChangeWarning(request AccountTokenPreparation) (*store.PreparedMail, error) {
	if !model.IsValidEmail(request.NewAddress) {
		return nil, errors.New("email change warning requires the new address")
	}
	return p.prepareDirect(directPreparation{
		Recipient:    request.Recipient,
		OccurrenceID: request.OccurrenceID,
		TemplateKey:  model.MailTemplateIdentityEmailChangeWarningOld,
		ActionURL:    request.ActionURL,
		At:           request.At,
		Deadline:     request.Deadline,
		Presentation: EmailChangeDetails{NewAddress: request.NewAddress},
	})
}

// PrepareEmailVerifiedByAdministrator freezes the notice that an administrator
// marked the account's address verified.
func (p *Composer) PrepareEmailVerifiedByAdministrator(request NoticePreparation) (*store.PreparedMail, error) {
	return p.prepareNotice(request, model.MailTemplateIdentityEmailVerifiedByAdmin)
}

// PrepareAccountStateChanged freezes the enabled or disabled notice that
// matches enabled. The recipient must still be active when it is prepared.
func (p *Composer) PrepareAccountStateChanged(request NoticePreparation, enabled bool) (*store.PreparedMail, error) {
	key := model.MailTemplateIdentityAccountDisabled
	if enabled {
		key = model.MailTemplateIdentityAccountEnabled
	}
	return p.prepareNotice(request, key)
}

// PrepareSessionsRevokedByAdministrator freezes the notice that an
// administrator signed the account out everywhere.
func (p *Composer) PrepareSessionsRevokedByAdministrator(request NoticePreparation) (*store.PreparedMail, error) {
	return p.prepareNotice(request, model.MailTemplateIdentitySessionsRevokedByAdmin)
}

// PrepareMFANotice freezes the MFA notice for kind and fails for a kind it
// does not know.
func (p *Composer) PrepareMFANotice(request NoticePreparation, kind MFANoticeKind) (*store.PreparedMail, error) {
	var key model.MailTemplateKey
	switch kind {
	case MFANoticeReset:
		key = model.MailTemplateIdentityMFAReset
	case MFANoticeEnabled:
		key = model.MailTemplateIdentityMFAEnabled
	case MFANoticeDisabled:
		key = model.MailTemplateIdentityMFADisabled
	case MFANoticeRecoveryCodesRegenerated:
		key = model.MailTemplateIdentityMFARecoveryCodesRegenerated
	default:
		return nil, errors.New("MFA mail notice kind is invalid")
	}
	return p.prepareNotice(request, key)
}

// PrepareInvitationAccepted freezes the notice to an account that it accepted
// an invitation.
func (p *Composer) PrepareInvitationAccepted(request NoticePreparation) (*store.PreparedMail, error) {
	return p.prepareNotice(request, model.MailTemplateAccessInvitationAccepted)
}

// PrepareOperatorTest freezes the operator's test message, delivered through
// the same queue as real mail.
func (p *Composer) PrepareOperatorTest(request NoticePreparation) (*store.PreparedMail, error) {
	return p.prepareNotice(request, model.MailTemplateSystemTest)
}

// PrepareRetentionScheduled announces a durable grace notice. The body holds
// no private examination facts; categories and dates live in the notice.
// Delivery stops at the earlier of the standard lifetime and the retirement
// date.
func (p *Composer) PrepareRetentionScheduled(request NoticePreparation, retireAfter time.Time) (*store.PreparedMail, error) {
	deadline := request.At.Add(directMailLifetime)
	if retireAfter.Before(deadline) {
		deadline = retireAfter
	}
	if !deadline.After(request.At) {
		return nil, errors.New("retention notice is no longer current")
	}

	return p.prepareDirect(directPreparation{
		Recipient:    request.Recipient,
		OccurrenceID: model.NewMailOccurrenceID(),
		TemplateKey:  model.MailTemplateExamRetentionScheduled,
		At:           request.At,
		Deadline:     deadline,
		Presentation: RetentionDetails{RetireAfter: retireAfter},
	})
}

func (p *Composer) prepareNotice(request NoticePreparation, key model.MailTemplateKey) (*store.PreparedMail, error) {
	definition, ok := definitionFor(key)
	if !ok || definition.defaultLifetime <= 0 || definition.jobType != model.JobTypeMailDeliver || definition.actionRequired {
		return nil, errors.New("mail notice definition is invalid")
	}

	return p.prepareDirect(directPreparation{
		Recipient:    request.Recipient,
		OccurrenceID: model.NewMailOccurrenceID(),
		TemplateKey:  key,
		At:           request.At,
		Deadline:     request.At.Add(definition.defaultLifetime),
	})
}

// PrepareSettingsChange freezes a notice for an administrator after the edit.
func (p *Composer) PrepareSettingsChange(request NoticePreparation, details SettingsChangeDetails) (*store.PreparedMail, error) {
	return p.prepareDirect(directPreparation{
		Recipient: request.Recipient, OccurrenceID: model.NewMailOccurrenceID(),
		TemplateKey: model.MailTemplateSystemSettingsChanged, At: request.At,
		Deadline: request.At.Add(securityNoticeLifetime), Presentation: details,
	})
}

// PrepareInvitation freezes a pending invitation's first message, with
// actionURL as the claim link and the invitation ID as its occurrence.
// Unlike the notices, it fails when sending is disabled.
func (p *Composer) PrepareInvitation(invitation *model.Invitation, actionURL string) (*store.PreparedMail, error) {
	if !p.Enabled() || invitation == nil || invitation.Validate() != nil || invitation.State != model.InvitationPending {
		return nil, errors.New("invitation mail input is invalid")
	}

	key, err := InvitationTemplateKey(invitation.Purpose)
	if err != nil {
		return nil, err
	}

	return p.prepareRecipient(
		invitation.Suggestions.DisplayName,
		invitation.TargetEmail,
		invitation.Suggestions.Locale,
		"",
		invitation.InviterUserID,
		"",
		invitation.ID,
		model.MailOccurrenceID(invitation.ID.String()),
		key,
		actionURL,
		invitation.CreatedAt,
		invitation.ExpiresAt,
		nil,
	)
}

// PrepareInvitationResend freezes another copy of a pending invitation's
// message. Each resend is a new occurrence recorded against actor, and its
// deadline stays the invitation's expiry. It fails when sending is disabled
// or at is not before that expiry.
func (p *Composer) PrepareInvitationResend(
	invitation *model.Invitation,
	actionURL string,
	actor model.UserID,
	at time.Time,
) (*store.PreparedMail, error) {
	if !p.Enabled() ||
		invitation == nil ||
		invitation.Validate() != nil ||
		invitation.State != model.InvitationPending ||
		!actor.IsValid() ||
		at.IsZero() ||
		!model.TimeUTC(at).Before(invitation.ExpiresAt) {
		return nil, errors.New("invitation resend mail input is invalid")
	}

	key, err := InvitationTemplateKey(invitation.Purpose)
	if err != nil {
		return nil, err
	}

	return p.prepareRecipient(
		invitation.Suggestions.DisplayName,
		invitation.TargetEmail,
		invitation.Suggestions.Locale,
		"",
		actor,
		"",
		invitation.ID,
		model.NewMailOccurrenceID(),
		key,
		actionURL,
		at,
		invitation.ExpiresAt,
		nil,
	)
}

// PrepareInvitationRevocation freezes the notice that an invitation was
// revoked; the invitation must still be pending when it is called. When
// sending is disabled it returns a suppressed delivery rather than an error.
func (p *Composer) PrepareInvitationRevocation(
	invitation *model.Invitation,
	actor model.UserID,
	at time.Time,
) (*store.PreparedMail, error) {
	if p == nil ||
		invitation == nil ||
		invitation.Validate() != nil ||
		invitation.State != model.InvitationPending ||
		!actor.IsValid() ||
		at.IsZero() {
		return nil, errors.New("invitation revocation mail input is invalid")
	}

	lifetime, ok := defaultLifetimeFor(model.MailTemplateAccessInvitationRevoked)
	if !ok {
		return nil, errors.New("invitation revocation mail definition is invalid")
	}

	return p.prepareRecipient(
		invitation.Suggestions.DisplayName,
		invitation.TargetEmail,
		invitation.Suggestions.Locale,
		"",
		actor,
		"",
		invitation.ID,
		model.NewMailOccurrenceID(),
		model.MailTemplateAccessInvitationRevoked,
		"",
		at,
		model.TimeUTC(at).Add(lifetime),
		nil,
	)
}

// InvitationTemplateKey fails for an invitation purpose that has no
// template.
func InvitationTemplateKey(purpose model.InvitationPurpose) (model.MailTemplateKey, error) {
	switch purpose {
	case model.InvitationPurposeStudentClass:
		return model.MailTemplateAccessStudentClassInvitation, nil
	case model.InvitationPurposeTeacherAcademicUnit:
		return model.MailTemplateAccessTeacherAcademicUnitInvitation, nil
	case model.InvitationPurposeAcademicUnitRole:
		return model.MailTemplateAccessAcademicUnitRoleInvitation, nil
	case model.InvitationPurposeInstitutionRole:
		return model.MailTemplateAccessInstitutionRoleInvitation, nil
	default:
		return "", errors.New("invitation mail purpose is not implemented")
	}
}

// PreparePersonalAccessTokenSecurityNotice freezes the notice of a personal
// access token change for an active recipient. The message never contains the
// token.
func (p *Composer) PreparePersonalAccessTokenSecurityNotice(request PersonalAccessTokenPreparation) (*store.PreparedMail, error) {
	if request.Recipient == nil ||
		request.Recipient.Validate() != nil ||
		!request.Recipient.IsActive() ||
		!isPATTemplate(request.TemplateKey) {
		return nil, errors.New("personal access token mail template is invalid")
	}

	at := model.TimeUTC(request.ActionAt)
	lifetime, ok := defaultLifetimeFor(request.TemplateKey)
	if !ok {
		return nil, errors.New("personal access token mail definition is invalid")
	}

	return p.prepareRecipient(
		request.Recipient.DisplayName,
		request.Recipient.Email,
		request.Recipient.Locale,
		request.Recipient.Timezone,
		request.Recipient.ID,
		request.Recipient.ID,
		"",
		model.NewMailOccurrenceID(),
		request.TemplateKey,
		"",
		at,
		at.Add(lifetime),
		PersonalAccessTokenDetails{
			Description:        request.Description,
			ExpiresAt:          request.ExpiresAt,
			ActionAt:           at,
			ActionCount:        request.ActionCount,
			AcademicUnitScoped: request.AcademicUnitScoped,
		},
	)
}

func isPATTemplate(key model.MailTemplateKey) bool {
	definition, ok := definitionFor(key)
	return ok && definition.presentation == presentationPersonalAccessToken
}

// PrepareClassTransition freezes an enrollment, transfer or end notice. An
// inactive recipient gets a suppressed delivery rather than an error.
func (p *Composer) PrepareClassTransition(request ClassTransitionPreparation) (*store.PreparedMail, error) {
	if request.Recipient == nil ||
		request.Recipient.Validate() != nil ||
		!request.OccurrenceID.IsValid() ||
		!validClassTransition(request.TemplateKey, request.Details) ||
		request.ActionAt.IsZero() {
		return nil, errors.New("class transition mail input is invalid")
	}

	at := model.TimeUTC(request.ActionAt)
	lifetime, ok := defaultLifetimeFor(request.TemplateKey)
	if !ok {
		return nil, errors.New("class transition mail definition is invalid")
	}

	if !request.Recipient.IsActive() {
		return p.prepareSuppressedRecipient(
			request.Recipient.Email,
			request.Recipient.ID,
			request.Recipient.ID,
			"",
			request.OccurrenceID,
			request.TemplateKey,
			at,
			at.Add(lifetime),
			model.MailDeliveryRecipientIneligibleCode,
		)
	}

	return p.prepareRecipient(
		request.Recipient.DisplayName,
		request.Recipient.Email,
		request.Recipient.Locale,
		request.Recipient.Timezone,
		request.Recipient.ID,
		request.Recipient.ID,
		"",
		request.OccurrenceID,
		request.TemplateKey,
		"",
		at,
		at.Add(lifetime),
		request.Details,
	)
}

func validClassTransition(key model.MailTemplateKey, value ClassTransitionDetails) bool {
	if value.ClassDisplayName == "" || value.StartsAt.IsZero() || !value.EndsAt.IsZero() && !value.StartsAt.Before(value.EndsAt) {
		return false
	}
	switch key {
	case model.MailTemplateAcademicClassEnrolled:
		return value.PreviousClassDisplayName == ""
	case model.MailTemplateAcademicClassEnrollmentEnded:
		return value.PreviousClassDisplayName == "" && !value.EndsAt.IsZero()
	case model.MailTemplateAcademicClassTransferred:
		return value.PreviousClassDisplayName != ""
	default:
		return false
	}
}

// PrepareRelationshipTransition freezes a unit membership or role binding
// notice. An inactive recipient gets a suppressed delivery rather than an
// error.
func (p *Composer) PrepareRelationshipTransition(request RelationshipTransitionPreparation) (*store.PreparedMail, error) {
	if request.Recipient == nil ||
		request.Recipient.Validate() != nil ||
		!request.OccurrenceID.IsValid() ||
		!isRelationshipTemplate(request.TemplateKey) ||
		request.ActionAt.IsZero() {
		return nil, errors.New("relationship transition mail input is invalid")
	}

	at := model.TimeUTC(request.ActionAt)
	lifetime, ok := defaultLifetimeFor(request.TemplateKey)
	if !ok {
		return nil, errors.New("relationship transition mail definition is invalid")
	}

	if !request.Recipient.IsActive() {
		return p.prepareSuppressedRecipient(
			request.Recipient.Email,
			request.Recipient.ID,
			request.Recipient.ID,
			"",
			request.OccurrenceID,
			request.TemplateKey,
			at,
			at.Add(lifetime),
			model.MailDeliveryRecipientIneligibleCode,
		)
	}

	return p.prepareRecipient(
		request.Recipient.DisplayName,
		request.Recipient.Email,
		request.Recipient.Locale,
		request.Recipient.Timezone,
		request.Recipient.ID,
		request.Recipient.ID,
		"",
		request.OccurrenceID,
		request.TemplateKey,
		"",
		at,
		at.Add(lifetime),
		nil,
	)
}

func isRelationshipTemplate(key model.MailTemplateKey) bool {
	switch key {
	case model.MailTemplateAcademicUnitAssigned,
		model.MailTemplateAcademicUnitAssignmentEnded,
		model.MailTemplateAuthorizationScopedRoleAssigned,
		model.MailTemplateAuthorizationScopedRoleEnded,
		model.MailTemplateAuthorizationInstitutionRoleAssigned,
		model.MailTemplateAuthorizationInstitutionRoleEnded:
		return true
	default:
		return false
	}
}

// PrepareManagerMail freezes the notice to one exam manager about a manager
// relationship change.
func (p *Composer) PrepareManagerMail(request exam.ManagerMailPreparation) (*store.ExamManagerMail, error) {
	if request.Recipient == nil ||
		request.Recipient.Validate() != nil ||
		!request.OccurrenceID.IsValid() ||
		!validManagerMeaning(request.TemplateKey, request.Relationship) ||
		request.ActionAt.IsZero() {
		return nil, errors.New("exam manager mail input is invalid")
	}

	lifetime, ok := defaultLifetimeFor(request.TemplateKey)
	if !ok {
		return nil, errors.New("exam manager mail definition is invalid")
	}

	prepared, err := p.prepareRecipient(
		request.Recipient.DisplayName,
		request.Recipient.Email,
		request.Recipient.Locale,
		request.Recipient.Timezone,
		request.Recipient.ID,
		request.Recipient.ID,
		"",
		request.OccurrenceID,
		request.TemplateKey,
		"",
		request.ActionAt,
		request.ActionAt.Add(lifetime),
		ExamManagerDetails{Title: request.ExamTitle, Relationship: string(request.Relationship), ActionAt: request.ActionAt},
	)
	if err != nil {
		return nil, err
	}

	return &store.ExamManagerMail{Occurrence: prepared.Occurrence, Delivery: prepared.Delivery, Job: prepared.Job}, nil
}

func validManagerMeaning(key model.MailTemplateKey, relationship exam.ManagerMailRelationship) bool {
	switch key {
	case model.MailTemplateExamManagerAdded:
		return relationship == exam.ManagerMailRelationshipManager
	case model.MailTemplateExamManagerRemoved:
		return relationship == exam.ManagerMailRelationshipNoLongerManager
	case model.MailTemplateExamOwnershipTransferredToYou:
		return relationship == exam.ManagerMailRelationshipOwner
	case model.MailTemplateExamOwnershipTransferredFromYou:
		return relationship == exam.ManagerMailRelationshipManager
	default:
		return false
	}
}

// PrepareSubmissionReceiptMail freezes the receipt of a sealed submission. An
// inactive recipient gets a suppressed delivery rather than an error.
func (p *Composer) PrepareSubmissionReceiptMail(request SubmissionReceiptPreparation) (*store.PreparedMail, error) {
	if request.Recipient == nil ||
		request.Recipient.Validate() != nil ||
		!request.OccurrenceID.IsValid() ||
		request.Details.ExamTitle == "" ||
		!request.Details.SittingID.IsValid() ||
		!request.Details.SubmissionID.IsValid() ||
		!request.Details.ReceiptCode.IsValid() ||
		request.Details.SealedAt.IsZero() ||
		request.ActionAt.IsZero() ||
		request.TemplateKey != model.MailTemplateExamSubmissionReceived &&
			request.TemplateKey != model.MailTemplateExamSubmissionManagerEnded &&
			request.TemplateKey != model.MailTemplateExamSubmissionAutomaticallySealed {
		return nil, errors.New("submission receipt mail input is invalid")
	}

	at := model.TimeUTC(request.ActionAt)
	lifetime, ok := defaultLifetimeFor(request.TemplateKey)
	if !ok {
		return nil, errors.New("submission receipt mail definition is invalid")
	}

	if !request.Recipient.IsActive() {
		return p.prepareSuppressedRecipient(
			request.Recipient.Email,
			request.Recipient.ID,
			request.Recipient.ID,
			"",
			request.OccurrenceID,
			request.TemplateKey,
			at,
			at.Add(lifetime),
			model.MailDeliveryRecipientIneligibleCode,
		)
	}

	return p.prepareRecipient(
		request.Recipient.DisplayName,
		request.Recipient.Email,
		request.Recipient.Locale,
		request.Recipient.Timezone,
		request.Recipient.ID,
		request.Recipient.ID,
		"",
		request.OccurrenceID,
		request.TemplateKey,
		"",
		at,
		at.Add(lifetime),
		request.Details,
	)
}

// PrepareResultReleaseMail freezes the notice that a result was released. An
// inactive recipient gets a suppressed delivery rather than an error.
func (p *Composer) PrepareResultReleaseMail(request ResultReleasePreparation) (*store.PreparedMail, error) {
	if request.Recipient == nil ||
		request.Recipient.Validate() != nil ||
		!request.OccurrenceID.IsValid() ||
		request.Details.ExamTitle == "" ||
		request.Details.ReleasedAt.IsZero() ||
		request.ReleasedAt.IsZero() ||
		!request.Details.ReleasedAt.Equal(request.ReleasedAt) {
		return nil, errors.New("result release mail input is invalid")
	}

	at := model.TimeUTC(request.ReleasedAt)
	lifetime, ok := defaultLifetimeFor(model.MailTemplateExamResultReleased)
	if !ok {
		return nil, errors.New("result release mail definition is invalid")
	}

	if !request.Recipient.IsActive() {
		return p.prepareSuppressedRecipient(
			request.Recipient.Email,
			request.Recipient.ID,
			request.Recipient.ID,
			"",
			request.OccurrenceID,
			model.MailTemplateExamResultReleased,
			at,
			at.Add(lifetime),
			model.MailDeliveryRecipientIneligibleCode,
		)
	}

	return p.prepareRecipient(
		request.Recipient.DisplayName,
		request.Recipient.Email,
		request.Recipient.Locale,
		request.Recipient.Timezone,
		request.Recipient.ID,
		request.Recipient.ID,
		"",
		request.OccurrenceID,
		model.MailTemplateExamResultReleased,
		"",
		at,
		at.Add(lifetime),
		request.Details,
	)
}

// PreparePublicRegistrationVerification freezes the verify-email message for
// a publicly registered account. Callers pass the verification token's ID as
// occurrenceID and its expiry as deadline.
func (p *Composer) PreparePublicRegistrationVerification(
	recipient *model.User,
	occurrenceID model.MailOccurrenceID,
	actionURL string,
	at,
	deadline time.Time,
) (*store.PreparedMail, error) {
	return p.prepareDirect(directPreparation{
		Recipient:    recipient,
		OccurrenceID: occurrenceID,
		TemplateKey:  model.MailTemplateIdentityVerifyEmail,
		ActionURL:    actionURL,
		At:           at,
		Deadline:     deadline,
	})
}

func (p *Composer) prepareRecipient(
	recipientName,
	recipientAddress,
	locale,
	timezone string,
	actorUserID,
	targetUserID model.UserID,
	targetInvitationID model.InvitationID,
	occurrenceID model.MailOccurrenceID,
	key model.MailTemplateKey,
	actionURL string,
	at,
	deadline time.Time,
	detail Presentation,
) (*store.PreparedMail, error) {
	definition, defined := definitionFor(key)
	if p == nil ||
		p.deps.Sender == nil ||
		p.deps.Renderer == nil ||
		!model.IsValidEmail(recipientAddress) ||
		!actorUserID.IsValid() ||
		!occurrenceID.IsValid() ||
		targetUserID.IsValid() == targetInvitationID.IsValid() ||
		!defined ||
		definition.actionRequired != (strings.TrimSpace(actionURL) != "") ||
		at.IsZero() ||
		!deadline.After(at) {
		return nil, errors.New("direct mail recipient is invalid")
	}

	at, deadline = model.TimeUTC(at), model.TimeUTC(deadline)
	settings := p.deps.Current.snapshot(p.deps.Sender, p.deps.Renderer, p.deps.Sealer)
	if !settings.Enabled {
		return p.prepareSuppressedRecipient(
			recipientAddress,
			actorUserID,
			targetUserID,
			targetInvitationID,
			occurrenceID,
			key,
			at,
			deadline,
			model.MailDeliveryDisabledCode,
		)
	}

	deliveryID, jobID := model.NewMailDeliveryID(), model.NewJobID()
	command, err := model.EncodeMailDeliveryCommand(model.MailDeliveryCommand{DeliveryID: deliveryID})
	if err != nil {
		return nil, err
	}

	job, err := model.NewJob(jobID, definition.jobType, command, deliveryID.String(), at, at, model.MailMaximumAttempts)
	if err != nil {
		return nil, err
	}

	occurrence := &model.MailOccurrence{ID: occurrenceID, Kind: definition.kind, TemplateKey: key, ActorUserID: actorUserID, CreatedAt: at}
	institution := ""
	if p.deps.Institution != nil {
		institution = p.deps.Institution()
	}

	rendered, err := settings.Renderer.Render(RenderRequest{
		Key:               key,
		Locale:            locale,
		ActionURL:         actionURL,
		Presentation:      detail,
		RecipientName:     recipientName,
		RecipientAddress:  recipientAddress,
		RecipientTimezone: timezone,
		Institution:       institution,
		At:                at,
		Deadline:          deadline,
	})
	if err != nil {
		return nil, err
	}

	from := settings.From
	if err = ValidateAddress(from); err != nil {
		return nil, err
	}

	frozen, err := freezeDeliveryPayload(settings.Sealer, deliveryID, from, Address{Name: recipientName, Address: recipientAddress}, rendered)
	if err != nil {
		return nil, err
	}

	delivery := &model.MailDelivery{
		ID:                 deliveryID,
		OccurrenceID:       occurrenceID,
		JobID:              jobID,
		TargetUserID:       targetUserID,
		TargetInvitationID: targetInvitationID,
		TemplateKey:        key,
		TemplateDigest:     frozen.templateDigest,
		MaskedRecipient:    MaskAddress(recipientAddress),
		State:              model.MailDeliveryQueued,
		CreatedAt:          at,
		UpdatedAt:          at,
		MessageDate:        at,
		Deadline:           deadline,
		MessageID:          frozen.messageID,
		EncryptedPayload:   frozen.encrypted,
		Revision:           1,
	}
	if err = occurrence.Validate(); err != nil {
		return nil, err
	}
	if err = delivery.Validate(); err != nil {
		return nil, err
	}

	return &store.PreparedMail{Occurrence: occurrence, Delivery: delivery, Job: job}, nil
}

func (p *Composer) prepareSuppressedRecipient(
	recipientAddress string,
	actorUserID,
	targetUserID model.UserID,
	targetInvitationID model.InvitationID,
	occurrenceID model.MailOccurrenceID,
	key model.MailTemplateKey,
	at,
	deadline time.Time,
	publicCode string,
) (*store.PreparedMail, error) {
	definition, defined := definitionFor(key)
	if p == nil ||
		p.deps.Sender == nil ||
		!model.IsValidEmail(recipientAddress) ||
		!actorUserID.IsValid() ||
		targetUserID.IsValid() == targetInvitationID.IsValid() ||
		!occurrenceID.IsValid() ||
		!defined ||
		at.IsZero() ||
		!deadline.After(at) ||
		publicCode != model.MailDeliveryDisabledCode && publicCode != model.MailDeliveryRecipientIneligibleCode {
		return nil, errors.New("direct mail suppression input is invalid")
	}

	at, deadline = model.TimeUTC(at), model.TimeUTC(deadline)
	deliveryID, jobID := model.NewMailDeliveryID(), model.NewJobID()
	command, err := model.EncodeMailDeliveryCommand(model.MailDeliveryCommand{DeliveryID: deliveryID})
	if err != nil {
		return nil, err
	}

	job, err := model.NewJob(jobID, definition.jobType, command, deliveryID.String(), at, at, model.MailMaximumAttempts)
	if err != nil {
		return nil, err
	}

	job, err = job.RequestCancellation(at)
	if err != nil {
		return nil, err
	}

	occurrence := &model.MailOccurrence{ID: occurrenceID, Kind: definition.kind, TemplateKey: key, ActorUserID: actorUserID, CreatedAt: at}
	delivery := &model.MailDelivery{
		ID:                 deliveryID,
		OccurrenceID:       occurrenceID,
		JobID:              jobID,
		TargetUserID:       targetUserID,
		TargetInvitationID: targetInvitationID,
		TemplateKey:        key,
		TemplateDigest:     Digest("", "", ""),
		MaskedRecipient:    MaskAddress(recipientAddress),
		State:              model.MailDeliverySuppressed,
		CreatedAt:          at,
		UpdatedAt:          at,
		MessageDate:        at,
		Deadline:           deadline,
		MessageID:          StableMessageID(deliveryID, ""),
		PublicFailureCode:  publicCode,
		Revision:           1,
	}
	if err = occurrence.Validate(); err != nil {
		return nil, err
	}
	if err = delivery.Validate(); err != nil {
		return nil, err
	}

	return &store.PreparedMail{Occurrence: occurrence, Delivery: delivery, Job: job}, nil
}
