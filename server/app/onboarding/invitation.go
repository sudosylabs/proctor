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
	"errors"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/paging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type IssueStudentClassInvitationCommand struct {
	TargetEmail                                                               string
	ClassID                                                                   model.ClassID
	IntendedStartsAt, IntendedEndsAt                                          int64
	SuggestedUsername, SuggestedDisplayName                                   string
	SuggestedFirstName, SuggestedLastName, SuggestedLocale, SuggestedTimezone string
	// ExpiresInDays is a whole-day lifetime; nil selects model.InvitationLifetime.
	ExpiresInDays             *int
	IdempotencyKey            string
	batchDuplicate            bool
	batchCanonicalKey         string
	onboardingImportID        model.OnboardingImportID
	onboardingImportRowNumber int
}

type AcceptStudentClassInvitationCommand struct {
	Claim, Password, Username, DisplayName, FirstName, LastName, Locale, Timezone, Source string
	browserTransaction                                                                    *store.BrowserInvitationTransactionProof
}

type IssueTeacherAcademicUnitInvitationCommand struct {
	TargetEmail                                                               string
	AcademicUnitID                                                            model.AcademicUnitID
	RoleID                                                                    model.RoleID
	IntendedStartsAt, IntendedEndsAt                                          int64
	SuggestedUsername, SuggestedDisplayName                                   string
	SuggestedFirstName, SuggestedLastName, SuggestedLocale, SuggestedTimezone string
	// ExpiresInDays is a whole-day lifetime; nil selects model.InvitationLifetime.
	ExpiresInDays             *int
	IdempotencyKey            string
	batchDuplicate            bool
	batchCanonicalKey         string
	onboardingImportID        model.OnboardingImportID
	onboardingImportRowNumber int
}

type IssueAcademicUnitRoleInvitationCommand struct {
	TargetEmail                      string
	AcademicUnitID                   model.AcademicUnitID
	RoleID                           model.RoleID
	IntendedStartsAt, IntendedEndsAt int64
	// ExpiresInDays is a whole-day lifetime; nil selects model.InvitationLifetime.
	ExpiresInDays             *int
	IdempotencyKey            string
	batchDuplicate            bool
	batchCanonicalKey         string
	onboardingImportID        model.OnboardingImportID
	onboardingImportRowNumber int
}

type IssueInstitutionRoleInvitationCommand struct {
	TargetEmail                      string
	InstitutionID                    model.InstitutionID
	RoleID                           model.RoleID
	IntendedStartsAt, IntendedEndsAt int64
	// ExpiresInDays is a whole-day lifetime; nil selects model.InvitationLifetime.
	ExpiresInDays             *int
	IdempotencyKey            string
	batchDuplicate            bool
	batchCanonicalKey         string
	onboardingImportID        model.OnboardingImportID
	onboardingImportRowNumber int
}

// authorizedScopedRoleInvitationIssue carries checks already made by the
// scope-specific path; the shared issue path must not infer or repeat them.
type authorizedScopedRoleInvitationIssue struct {
	targetEmail                      string
	purpose                          model.InvitationPurpose
	resource                         model.Resource
	scopeType                        model.RoleScopeType
	scopeID, operation               string
	academicUnitID                   model.AcademicUnitID
	role                             *model.Role
	intendedStartsAt, intendedEndsAt int64
	lifetime                         time.Duration
	idempotency                      *store.CommandIdempotency
	batchDuplicate                   bool
	batchCanonicalKey                string
	onboardingImportID               model.OnboardingImportID
	onboardingImportRowNumber        int
}

type AcceptTeacherAcademicUnitInvitationCommand struct {
	Claim, Password, Username, DisplayName, FirstName, LastName, Locale, Timezone, Source string
	browserTransaction                                                                    *store.BrowserInvitationTransactionProof
}

type AcceptAcademicUnitRoleInvitationCommand struct {
	Claim, Source string
}

type AcceptInstitutionRoleInvitationCommand struct {
	Claim, Source string
}

// InvitationView deliberately omits the mailbox, claim digest and raw claim;
// only delivery may observe the raw claim.
type InvitationView struct {
	ID               model.InvitationID
	Purpose          model.InvitationPurpose
	State            model.InvitationState
	ClassID          model.ClassID
	AcademicPeriodID model.AcademicPeriodID
	AcademicUnitID   model.AcademicUnitID
	RoleID           model.RoleID
	RoleActions      []string
	// ScopeType and ScopeID are where the invitation admits the person: the
	// Class, Academic Unit or Institution.
	ScopeType        model.RoleScopeType
	ScopeID          string
	IntendedStartsAt time.Time
	IntendedEndsAt   model.OptionalTime
	ExpiresAt        time.Time
	Replayed         bool
	NoOp             bool
}

// InvitationAcceptanceView is an accepted invitation's account and grant;
// Replayed is true when an exact retry returned the stored outcome.
type InvitationAcceptanceView struct {
	Invitation         InvitationView
	User               *model.User
	Affiliation        *model.Affiliation
	ClassMember        *model.ClassMember
	AcademicUnitMember *model.AcademicUnitMember
	RoleBinding        *model.RoleBinding
	Replayed           bool
}

// InvitationDeliveryView is the latest mail delivery state; the recipient is
// shown only masked.
type InvitationDeliveryView struct {
	TemplateKey       model.MailTemplateKey
	State             model.MailDeliveryState
	MaskedRecipient   string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	Deadline          time.Time
	AcceptedAt        model.OptionalTime
	PublicFailureCode string
}

// InvitationAdministrationView is for authorized operators: it shows the
// recipient but never claim material, rendered mail or transport internals.
type InvitationAdministrationView struct {
	InvitationView
	TargetEmail    string
	InviterUserID  model.UserID
	AcceptedUserID model.UserID
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Revision       int64
	Delivery       *InvitationDeliveryView
}

// InvitationAdministrationPage is one page of visible invitations; only the
// first page carries the total (see paging.Total).
type InvitationAdministrationPage struct {
	Items []InvitationAdministrationView
	More  bool
	paging.Total
}

// ListInvitationsQuery filters and pages the invitations the caller may view,
// as store.InvitationListOptions describes; the zero Order sorts by creation.
type ListInvitationsQuery struct {
	Purpose        model.InvitationPurpose
	State          model.InvitationState
	TargetEmail    string
	TargetID       string
	Query          string
	DeliveryStates []model.MailDeliveryState
	CreatedAfter   time.Time
	CreatedBefore  time.Time
	ExpiresAfter   time.Time
	ExpiresBefore  time.Time
	Order          store.InvitationOrder
	Descending     bool
	AfterAt        time.Time
	AfterID        model.InvitationID
	Limit          int
}

type ResendInvitationCommand struct {
	ID                        model.InvitationID
	ExpectedRevision          int64
	IdempotencyKey            string
	BatchScopeType            model.RoleScopeType
	BatchScopeID              string
	batchDuplicate            bool
	batchCanonicalKey         string
	batchCanonicalFingerprint [sha256.Size]byte
}

type RevokeInvitationCommand struct {
	ID                        model.InvitationID
	ExpectedRevision          int64
	IdempotencyKey            string
	BatchScopeType            model.RoleScopeType
	BatchScopeID              string
	batchDuplicate            bool
	batchCanonicalKey         string
	batchCanonicalFingerprint [sha256.Size]byte
}

type invitationLifecycleIdempotencySemantic struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

type ReplaceInvitationCommand struct {
	ID                                                                        model.InvitationID
	Purpose, TargetEmail                                                      string
	ClassID                                                                   model.ClassID
	AcademicUnitID                                                            model.AcademicUnitID
	InstitutionID                                                             model.InstitutionID
	RoleID                                                                    model.RoleID
	ExpectedRevision, IntendedStartsAt, IntendedEndsAt                        int64
	SuggestedUsername, SuggestedDisplayName                                   string
	SuggestedFirstName, SuggestedLastName, SuggestedLocale, SuggestedTimezone string
	// ExpiresInDays is a whole-day lifetime; nil keeps the replaced
	// invitation's lifetime.
	ExpiresInDays *int
}

// MaximumInvitationBatchItems bounds one RunInvitationBatch call, which
// authorizes the whole batch once at its scope.
const MaximumInvitationBatchItems = 200

// InvitationBatchOperation is the one operation every row of a batch runs;
// it also fixes the scope type the batch must name.
type InvitationBatchOperation string

// Invitation batch operations.
const (
	InvitationBatchStudentClassCreate        InvitationBatchOperation = "student_class.create"
	InvitationBatchTeacherAcademicUnitCreate InvitationBatchOperation = "teacher_academic_unit.create"
	InvitationBatchAcademicUnitRoleCreate    InvitationBatchOperation = "academic_unit_role.create"
	InvitationBatchInstitutionRoleCreate     InvitationBatchOperation = "institution_role.create"
	InvitationBatchResend                    InvitationBatchOperation = "resend"
	InvitationBatchRevoke                    InvitationBatchOperation = "revoke"
)

// IsValid reports whether o is a supported Invitation batch operation.
func (o InvitationBatchOperation) IsValid() bool {
	switch o {
	case InvitationBatchStudentClassCreate,
		InvitationBatchTeacherAcademicUnitCreate,
		InvitationBatchAcademicUnitRoleCreate,
		InvitationBatchInstitutionRoleCreate,
		InvitationBatchResend,
		InvitationBatchRevoke:
		return true
	default:
		return false
	}
}

// InvitationBatchItemCommand is a union read according to the batch's
// operation; a field that does not apply makes the row invalid.
type InvitationBatchItemCommand struct {
	InvitationID                                                              model.InvitationID
	TargetEmail                                                               string
	RoleID                                                                    model.RoleID
	IdempotencyKey                                                            string
	ExpectedRevision, IntendedStartsAt, IntendedEndsAt                        int64
	SuggestedUsername, SuggestedDisplayName                                   string
	SuggestedFirstName, SuggestedLastName, SuggestedLocale, SuggestedTimezone string
}

// RunInvitationBatchCommand applies one operation to every item.
// ExpiresInDays, given once for the batch and only to an issuing operation,
// is every new invitation's whole-day lifetime; nil selects
// model.InvitationLifetime.
type RunInvitationBatchCommand struct {
	Operation                 InvitationBatchOperation
	ScopeType                 model.RoleScopeType
	ScopeID                   string
	IdempotencyKey            string
	ExpiresInDays             *int
	Items                     []InvitationBatchItemCommand
	onboardingImportID        model.OnboardingImportID
	onboardingImportRowNumber int
}

// InvitationBatchItemStatus is the outcome of one batch row.
type InvitationBatchItemStatus string

// A row is NoOp when it changed nothing, including an exact replay; a Failed
// row carries an ErrorCode and does not stop the rest of the batch.
const (
	InvitationBatchItemSucceeded InvitationBatchItemStatus = "succeeded"
	InvitationBatchItemNoOp      InvitationBatchItemStatus = "no_op"
	InvitationBatchItemFailed    InvitationBatchItemStatus = "failed"
)

// InvitationBatchItemResult is the outcome of the row at Index in the
// command's Items.
type InvitationBatchItemResult struct {
	Index        int
	Status       InvitationBatchItemStatus
	InvitationID model.InvitationID
	ErrorCode    string
}

// InvitationBatchResult lists row outcomes in input order, with per-status
// totals.
type InvitationBatchResult struct {
	Operation InvitationBatchOperation
	Items     []InvitationBatchItemResult
	Succeeded int
	NoOp      int
	Failed    int
}

func (v InvitationView) String() string {
	return fmt.Sprintf("Invitation{%s %s %s %s}", v.ID, v.Purpose, v.State, v.ClassID)
}

func invitationResource(invitation *model.Invitation) model.Resource {
	if invitation == nil {
		return model.Resource{}
	}

	typeByScope := map[model.RoleScopeType]model.ResourceType{
		model.RoleScopeInstitution:  model.ResourceInstitution,
		model.RoleScopeAcademicUnit: model.ResourceAcademicUnit,
		model.RoleScopeClass:        model.ResourceClass,
	}
	return model.Resource{Type: typeByScope[invitation.ScopeType], ID: invitation.ScopeID}
}

func invitationAdministrationView(record *store.InvitationAdministrationRecord) InvitationAdministrationView {
	if record == nil || record.Invitation == nil {
		return InvitationAdministrationView{}
	}

	invitation := record.Invitation
	result := InvitationAdministrationView{
		InvitationView: invitationView(invitation),
		TargetEmail:    invitation.TargetEmail,
		InviterUserID:  invitation.InviterUserID,
		AcceptedUserID: invitation.AcceptedUserID,
		CreatedAt:      invitation.CreatedAt,
		UpdatedAt:      invitation.UpdatedAt,
		Revision:       invitation.Revision,
	}
	if record.Delivery != nil {
		delivery := record.Delivery
		result.Delivery = &InvitationDeliveryView{
			TemplateKey:       delivery.TemplateKey,
			State:             delivery.State,
			MaskedRecipient:   delivery.MaskedRecipient,
			CreatedAt:         delivery.CreatedAt,
			UpdatedAt:         delivery.UpdatedAt,
			Deadline:          delivery.Deadline,
			AcceptedAt:        delivery.AcceptedAt,
			PublicFailureCode: delivery.PublicFailureCode,
		}
	}

	return result
}

func invitationView(invitation *model.Invitation) InvitationView {
	if invitation == nil {
		return InvitationView{}
	}
	return InvitationView{
		ID:               invitation.ID,
		Purpose:          invitation.Purpose,
		State:            invitation.State,
		ClassID:          invitation.ClassID,
		AcademicPeriodID: invitation.AcademicPeriodID,
		AcademicUnitID:   invitation.AcademicUnitID,
		RoleID:           invitation.RoleID,
		RoleActions:      append([]string(nil), invitation.RoleActions...),
		ScopeType:        invitation.ScopeType,
		ScopeID:          invitation.ScopeID,
		IntendedStartsAt: invitation.IntendedStartsAt,
		IntendedEndsAt:   invitation.IntendedEndsAt,
		ExpiresAt:        invitation.ExpiresAt,
	}
}

var invitationStoreErrors = apperror.StoreTable{
	NotFound:    "resource.not_found",
	Conflict:    "invitation.conflict",
	Invalid:     "invitation.invalid",
	Unavailable: "invitation.unavailable",
}

func invalidInvitationError(err error) error { return apperror.New("invitation.invalid").Wrap(err) }

const invitationAcceptanceAttemptQualifier = "claim-accept"

// checkInvitationAttempt limits claim attempts per claim and per source, so
// neither a single claim nor a single source can brute-force claims.
func (s *Service) checkInvitationAttempt(ctx context.Context, claimIdentity, source string) error {
	policy := s.recoveryLimit()
	if s.attempts == nil || policy.Window <= 0 || policy.MaximumAttempts <= 0 || policy.MaximumSourceAttempts <= 0 {
		return identity.RateLimitUnavailableAppError(errors.New("invitation attempt accounting is unavailable"))
	}

	limited, err := s.attempts.Account(
		ctx,
		identity.AttemptPurposeInvitation,
		invitationAcceptanceAttemptQualifier,
		policy.Window,
		identity.IdentityAttemptLimit(claimIdentity, policy.MaximumAttempts),
		identity.SourceAttemptLimit(source, policy.MaximumSourceAttempts),
	)
	if err != nil {
		return identity.RateLimitUnavailableAppError(err)
	}
	if limited {
		return identity.RateLimitedAppError(policy.Window)
	}

	return nil
}
