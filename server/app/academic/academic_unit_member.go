// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package academic

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/internal/batchitem"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/paging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// CreateAcademicUnitMemberCommand is the input of CreateAcademicUnitMember.
type CreateAcademicUnitMemberCommand struct {
	AcademicUnitID model.AcademicUnitID
	UserID         model.UserID
	StartAt        int64
	IdempotencyKey string
	Batch          batchitem.Item
}

// EndAcademicUnitMemberCommand is the input of EndAcademicUnitMember.
type EndAcademicUnitMemberCommand struct {
	ID             model.AcademicUnitMemberID
	IdempotencyKey string
	BatchScopeID   string
	Batch          batchitem.Item
}

// CreateAcademicUnitMember needs academic_unit.members.manage.
func (s *Service) CreateAcademicUnitMember(
	ctx context.Context,
	inv invocation.Invocation,
	command CreateAcademicUnitMemberCommand,
) (*model.AcademicUnitMember, error) {
	resource, err := s.authorizeUnit(ctx, inv, command.AcademicUnitID, model.ActionAcademicUnitMembersManage)
	if err != nil {
		return nil, err
	}

	userID, err := model.ParseUserID(strings.TrimSpace(command.UserID.String()))
	if err != nil {
		return nil, apperror.New("request.invalid").WithField("field", "user_id").Wrap(err)
	}

	memberID, err := model.ParseAcademicUnitMemberID(s.newID())
	if err != nil {
		return nil, apperror.New("request.invalid").WithField("field", "academic_unit_member_id").Wrap(err)
	}

	candidate := &model.AcademicUnitMember{
		AcademicUnitID: command.AcademicUnitID,
		UserID:         userID,
		StartsAt:       model.TimeFromMillis(command.StartAt),
	}
	at := model.TimeUTC(s.now())
	candidate.PrepareCreate(memberID, at)
	// With no start the membership begins when the store decides it, by the
	// database's clock; the start prepared here only satisfies validation.
	input := &store.AcademicUnitMemberCreation{Member: candidate, Immediate: command.StartAt == 0}
	if validateErr := input.Validate(); validateErr != nil {
		return nil, apperror.DomainInvalid("academic_unit_member.invalid", validateErr)
	}

	recipient := &model.User{ID: userID, Revision: 1}
	var notice *store.PreparedMail
	if !command.Batch.Fields().RetainedOutcome {
		recipient, err = s.users.Get(ctx, userID)
		if err != nil {
			return nil, AcademicUnitMemberStoreErrors.Translate(err)
		}

		notice, err = s.mail.PrepareRelationshipTransition(mail.RelationshipTransitionPreparation{
			Recipient:    recipient,
			OccurrenceID: model.NewMailOccurrenceID(),
			TemplateKey:  model.MailTemplateAcademicUnitAssigned,
			ActionAt:     at,
		})
		if err != nil {
			return nil, apperror.New("mail.unavailable").Wrap(err)
		}
	}

	commandIdempotency, err := idempotency.Prepare(inv, "academic_unit_member.add", command.IdempotencyKey, struct {
		AcademicUnitID string `json:"academic_unit_id"`
		UserID         string `json:"user_id"`
		StartAt        int64  `json:"start_at"`
	}{candidate.AcademicUnitID.String(), candidate.UserID.String(), command.StartAt})
	if err != nil {
		return nil, err
	}

	batchitem.BindOnboardingImport(commandIdempotency, command.Batch.Fields().OnboardingImportID, command.Batch.Fields().OnboardingImportRowNumber)
	batchitem.BindAuthorization(commandIdempotency, command.Batch.Fields().Authorization)
	batchitem.BindBatch(commandIdempotency, command.Batch.Fields().Metadata)
	changed := false
	result, err := access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     model.ActionAcademicUnitMembersManage,
			Resource:   resource,
			Operation:  "create_member",
			Value:      command.Batch.AuditValue(candidate.Auditable()),
			Subject:    candidate.UserID,
			At:         at,
		},
		func(ctx context.Context, reference access.MutationReference) (*model.AcademicUnitMember, error) {
			input.AuditEventID, input.AuditAt, input.Command = reference.ID, reference.MutationAt, commandIdempotency
			input.Recipient, input.Notice = recipient, notice
			value, storeErr := s.academicUnitMembers.Create(ctx, input)
			changed = storeErr == nil && !input.Replayed && !input.NoOp
			if command.Batch.Fields().Replayed != nil {
				*command.Batch.Fields().Replayed = input.Replayed || input.NoOp
			}

			return value, storeErr
		},
		AcademicUnitMemberStoreErrors.Translate,
	)
	if err == nil && changed {
		s.authorization.InvalidateAuthorization(ctx, userID)
		s.publishMemberCountChanged(ctx, command.Batch, command.AcademicUnitID)
		s.publishUserChanged(ctx, userID)
	}

	return result, err
}

// EndAcademicUnitMember needs academic_unit.members.manage.
func (s *Service) EndAcademicUnitMember(
	ctx context.Context,
	inv invocation.Invocation,
	command EndAcademicUnitMemberCommand,
) (*model.AcademicUnitMember, error) {
	id := command.ID
	if !id.IsValid() {
		return nil, apperror.New("request.invalid").WithField("field", "academic_unit_member_id")
	}

	if err := s.authorizer.AuthorizePreflight(
		ctx,
		inv,
		model.ActionAcademicUnitMembersManage,
		model.ResourceAcademicUnit,
	); err != nil {
		return nil, err
	}

	current, err := s.academicUnitMembers.Get(ctx, id)
	if err != nil {
		return nil, AcademicUnitMemberStoreErrors.Translate(err)
	}

	resource, err := s.authorizeUnit(ctx, inv, current.AcademicUnitID, model.ActionAcademicUnitMembersManage)
	if err != nil {
		return nil, concealMembershipAuthorizationError(err, "academic_unit_member")
	}
	if command.BatchScopeID != "" && strings.TrimSpace(command.BatchScopeID) != current.AcademicUnitID.String() {
		return nil, apperror.New("resource.not_found").WithField("resource", "academic_unit_member")
	}

	commandIdempotency, err := idempotency.Prepare(inv, "academic_unit_member.end", command.IdempotencyKey, struct {
		ID      string `json:"id"`
		ScopeID string `json:"scope_id,omitempty"`
	}{id.String(), strings.TrimSpace(command.BatchScopeID)})
	if err != nil {
		return nil, err
	}

	batchitem.BindOnboardingImport(commandIdempotency, command.Batch.Fields().OnboardingImportID, command.Batch.Fields().OnboardingImportRowNumber)
	batchitem.BindAuthorization(commandIdempotency, command.Batch.Fields().Authorization)
	batchitem.BindBatch(commandIdempotency, command.Batch.Fields().Metadata)
	recipient := &model.User{ID: current.UserID, Revision: 1}
	var notice *store.PreparedMail
	at := model.TimeUTC(s.now())
	if !command.Batch.Fields().RetainedOutcome {
		recipient, err = s.users.Get(ctx, current.UserID)
		if err != nil {
			return nil, AcademicUnitMemberStoreErrors.Translate(err)
		}

		notice, err = s.mail.PrepareRelationshipTransition(mail.RelationshipTransitionPreparation{
			Recipient:    recipient,
			OccurrenceID: model.NewMailOccurrenceID(),
			TemplateKey:  model.MailTemplateAcademicUnitAssignmentEnded,
			ActionAt:     at,
		})
		if err != nil {
			return nil, apperror.New("mail.unavailable").Wrap(err)
		}
	}

	changed := false
	result, err := access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     model.ActionAcademicUnitMembersManage,
			Resource:   resource,
			Operation:  "end_member",
			Value:      command.Batch.AuditValue(nil),
			Prior:      current.Auditable(),
			Subject:    current.UserID,
			At:         at,
		},
		func(ctx context.Context, reference access.MutationReference) (*model.AcademicUnitMember, error) {
			input := &store.AcademicUnitMemberEnd{
				ID:               id,
				ExpectedRevision: current.Revision,
				Immediate:        true,
				EndAt:            reference.MutationAt,
				Recipient:        recipient,
				Notice:           notice,
				AuditEventID:     reference.ID,
				AuditAt:          reference.MutationAt,
				Command:          commandIdempotency,
			}
			value, storeErr := s.academicUnitMembers.End(ctx, input)
			changed = storeErr == nil && !input.Replayed && !input.NoOp
			if command.Batch.Fields().Replayed != nil {
				*command.Batch.Fields().Replayed = input.Replayed || input.NoOp
			}

			return value, storeErr
		},
		AcademicUnitMemberStoreErrors.Translate,
	)
	if err == nil && changed {
		s.authorization.InvalidateAuthorization(ctx, current.UserID)
		s.publishMemberCountChanged(ctx, command.Batch, current.AcademicUnitID)
		s.publishUserChanged(ctx, current.UserID)
	}

	return result, err
}

// publishMemberCountChanged tells unit viewers the member count moved. A
// batch item publishes nothing, since the batch owes one event for the whole
// batch.
func (s *Service) publishMemberCountChanged(ctx context.Context, batch batchitem.Item, unitID model.AcademicUnitID) {
	if batch.Fields() != (batchitem.Fields{}) {
		return
	}
	unit, err := s.academicUnits.Get(ctx, unitID)
	if err == nil {
		err = s.publishAcademicUnitUpdated(ctx, unit)
	}
	if err != nil {
		s.publisher.Report(ctx, "academic_unit_updated", err)
	}
}

func concealMembershipAuthorizationError(err error, resource string) error {
	if apperror.Is(err, "authorization.denied") {
		return apperror.New("resource.not_found").WithField("resource", resource)
	}
	return err
}

func (s *Service) authorizeUnit(
	ctx context.Context,
	inv invocation.Invocation,
	unitID model.AcademicUnitID,
	action model.Action,
) (model.Resource, error) {
	if !unitID.IsValid() {
		return model.Resource{}, apperror.New("request.invalid").WithField("field", "academic_unit_id")
	}

	resource := model.Resource{Type: model.ResourceAcademicUnit, ID: unitID.String()}
	if err := s.authorizer.Authorize(ctx, inv, action, resource); err != nil {
		return model.Resource{}, err
	}

	return resource, nil
}

// AcademicUnitMemberStoreErrors maps unit membership store failures;
// onboarding imports use it too.
var AcademicUnitMemberStoreErrors = apperror.AdministrationStoreTable(
	"academic_unit_member",
	"academic_unit_member.conflict",
	"academic_unit_member.invalid",
	map[string]apperror.Code{
		"academic_unit_member_end_time": "resource.not_found",
	},
)

// ListAcademicUnitMembersPageQuery selects one page of a unit's memberships.
// Each page is authorized on its own.
type ListAcademicUnitMembersPageQuery struct {
	AfterStartAt   time.Time
	AfterUserID    model.UserID
	AfterID        model.AcademicUnitMemberID
	AcademicUnitID model.AcademicUnitID
	// Affiliations keeps members holding a current Affiliation of any listed
	// kind, at the page's instant or, for history, now.
	Affiliations []model.AffiliationKind
	MembershipPageQuery
}

// AcademicUnitMemberPage is one page of a unit's memberships. A member's
// Email is set only for a caller with institution-wide user.view. RolesHere
// holds up to academicUnitMemberRolesHere bindings per member scoped exactly
// to the unit, and is nil without role_binding.view on the unit. Only the
// first page is counted.
type AcademicUnitMemberPage struct {
	Members   []*model.AcademicUnitMember
	HasMore   bool
	ActiveAt  int64
	Users     map[model.UserID]store.UserIdentity
	RolesHere map[model.UserID]store.UserRoleBindingSummary
	paging.Total
}

const academicUnitMemberRolesHere = 5

// ListAcademicUnitMembersPage needs academic_unit.members.view.
func (s *Service) ListAcademicUnitMembersPage(
	ctx context.Context,
	inv invocation.Invocation,
	query ListAcademicUnitMembersPageQuery,
) (*AcademicUnitMemberPage, error) {
	resource, err := s.authorizeUnit(ctx, inv, query.AcademicUnitID, model.ActionAcademicUnitMembersView)
	if err != nil {
		return nil, err
	}

	now := model.TimeUTC(s.now())
	activeAt, limit, err := resolveMembershipPage(query.MembershipPageQuery, now)
	if err != nil {
		return nil, err
	}

	if !query.AfterID.IsZero() && !query.AfterID.IsValid() {
		return nil, apperror.New("request.invalid").WithField("field", "cursor")
	}

	keyset, err := membershipPageKeyset(query.MembershipPageQuery, query.AfterID.String(), query.AfterStartAt, query.AfterUserID)
	if err != nil {
		return nil, err
	}

	// Only institution-wide user.view may learn that an account is
	// disabled, as in the user directory: such a caller sees the state, and
	// anyone else doesn't see disabled members at all.
	institutionWide, err := s.authorizer.CanViewInstitutionUsers(ctx, inv)
	if err != nil {
		return nil, err
	}

	options := store.AcademicUnitMemberPageOptions{
		AcademicUnitID:       query.AcademicUnitID,
		ActiveAt:             model.TimeFromMillis(activeAt),
		ExcludeDisabledUsers: !institutionWide,
		MembershipPageKeyset: keyset,
		AfterID:              query.AfterID,
		Limit:                limit,
	}
	if len(query.Affiliations) > 0 {
		for _, kind := range query.Affiliations {
			if !kind.IsValid() {
				return nil, apperror.New("request.invalid").WithField("field", "affiliation")
			}
		}
		options.Affiliations = slices.Compact(slices.Sorted(slices.Values(query.Affiliations)))
		options.AffiliationsAt = now
		if activeAt != 0 {
			options.AffiliationsAt = options.ActiveAt
		}
	}

	page, err := s.academicUnitMembers.ListPageByAcademicUnit(ctx, options)
	if err != nil {
		return nil, AcademicUnitMemberStoreErrors.Translate(err)
	}

	result := &AcademicUnitMemberPage{Members: page.Members, ActiveAt: activeAt, HasMore: page.HasMore}
	if result.Members == nil {
		result.Members = []*model.AcademicUnitMember{}
	}

	total, consistent, err := paging.CountFirst(query.AfterID.IsZero(), len(result.Members), func(maximum int) (int, error) {
		return s.academicUnitMembers.CountPageByAcademicUnit(ctx, options, maximum)
	})
	if err != nil {
		return nil, AcademicUnitMemberStoreErrors.Translate(err)
	}
	if !consistent {
		return nil, apperror.New("administration.unavailable").WithField("resource", "academic_unit_member")
	}

	result.Total = total
	if err := s.describeMembers(ctx, inv, resource, result, now, institutionWide); err != nil {
		return nil, err
	}

	return result, nil
}

// describeMembers keeps email and account state behind institution-wide
// user.view, as the user directory does.
func (s *Service) describeMembers(
	ctx context.Context,
	inv invocation.Invocation,
	unit model.Resource,
	page *AcademicUnitMemberPage,
	now time.Time,
	institutionWide bool,
) error {
	page.Users = map[model.UserID]store.UserIdentity{}
	if len(page.Members) == 0 {
		return nil
	}

	userIDs := make([]model.UserID, 0, len(page.Members))
	for _, member := range page.Members {
		if _, seen := page.Users[member.UserID]; !seen {
			page.Users[member.UserID] = store.UserIdentity{}
			userIDs = append(userIDs, member.UserID)
		}
	}

	identities, err := s.users.ListIdentities(ctx, userIDs)
	if err != nil {
		return AcademicUnitMemberStoreErrors.Translate(err)
	}

	for _, identity := range identities {
		if !institutionWide {
			identity.Email = ""
			identity.DisabledAt = model.OptionalTime{}
		}

		page.Users[identity.ID] = identity
	}

	for _, userID := range userIDs {
		if page.Users[userID].ID != userID {
			return apperror.New("administration.unavailable").WithField("resource", "academic_unit_member")
		}
	}

	showRoles, err := s.authorizer.CanViewRoleBindings(ctx, inv, unit)
	if err != nil || !showRoles {
		return err
	}

	unitID := model.AcademicUnitID(unit.ID)
	roles, err := s.roleBindings.ListVisibleSummariesByUsers(ctx, store.RoleBindingSummaryOptions{
		UserIDs:    userIDs,
		Limit:      academicUnitMemberRolesHere,
		Visibility: store.UserVisibilityScope{AcademicUnitRootIDs: []model.AcademicUnitID{unitID}, ActiveAt: now},
		ScopeType:  model.RoleScopeAcademicUnit,
		ScopeID:    unit.ID,
	})
	if err != nil {
		return AcademicUnitMemberStoreErrors.Translate(err)
	}

	page.RolesHere = make(map[model.UserID]store.UserRoleBindingSummary, len(userIDs))
	for _, userID := range userIDs {
		page.RolesHere[userID] = store.UserRoleBindingSummary{UserID: userID}
	}

	for _, summary := range roles {
		page.RolesHere[summary.UserID] = summary
	}

	return nil
}
