// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package access

import (
	"context"
	"errors"
	"slices"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AuthorizedScopeConstraint is where a principal holds an action, for a list
// or search query. AcademicUnitRootIDs mean whole subtrees; apply the
// constraint in the store query, never by filtering loaded rows in memory.
type AuthorizedScopeConstraint struct {
	InstitutionID       model.InstitutionID
	InstitutionWide     bool
	AcademicUnitRootIDs []model.AcademicUnitID
	ClassIDs            []model.ClassID
}

// AuthorizePreflight refuses a principal with no authority for the action's
// resource family before the caller looks up an ID whose owning scope is not
// yet known. It does not replace the exact authorization after the lookup.
func (s *Authorizer) AuthorizePreflight(
	ctx context.Context,
	inv invocation.Invocation,
	action model.Action,
	resourceType model.ResourceType,
) error {
	constraint, err := s.GrantedScopes(ctx, inv.Principal(), action, resourceType)
	if err != nil {
		return err
	}
	if constraint.InstitutionWide || len(constraint.AcademicUnitRootIDs) > 0 || len(constraint.ClassIDs) > 0 {
		return nil
	}

	institution, err := s.deps.Resolver.deps.Institutions.GetSingleton(ctx)
	if err != nil {
		return ResourceError("institution", err)
	}

	resource := model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}
	if err := s.deps.Audit.RecordAuthorizationDecision(
		ctx,
		inv.Principal(),
		action,
		resource,
		model.RoleScopeInstitution,
		institution.ID.String(),
		inv.RequestMetadata(),
		false,
	); err != nil {
		return err
	}

	return DeniedError()
}

func (s *Authorizer) authorizeAcademicPeriodPreflight(
	ctx context.Context,
	inv invocation.Invocation,
	action model.Action,
	resource model.Resource,
) error {
	if resource.Type != model.ResourceAcademicPeriod || resource.Validate() != nil {
		return apperror.New("authorization.request.invalid")
	}

	allowed, resolved, err := s.academicPeriodCoarseAuthority(ctx, inv.Principal(), action)
	if err != nil {
		return err
	}
	if allowed {
		return nil
	}

	if err := s.deps.Audit.RecordAuthorizationDecision(
		ctx,
		inv.Principal(),
		action,
		resource,
		model.RoleScopeInstitution,
		resolved.institutionID.String(),
		inv.RequestMetadata(),
		false,
	); err != nil {
		return err
	}

	return DeniedError()
}

func (s *Authorizer) academicPeriodCoarseAuthority(
	ctx context.Context,
	principal model.Principal,
	action model.Action,
) (bool, resolvedAuthorizationResource, error) {
	resolved := resolvedAuthorizationResource{academicUnitID: make(map[model.AcademicUnitID]struct{})}
	constraint, err := s.GrantedScopes(
		ctx,
		principal,
		action,
		model.ResourceAcademicPeriod,
	)
	if err != nil {
		return false, resolved, err
	}
	if constraint.InstitutionWide || len(constraint.AcademicUnitRootIDs) > 0 {
		return true, resolved, nil
	}
	institution, err := s.deps.Resolver.deps.Institutions.GetSingleton(ctx)
	if err != nil {
		return false, resolved, ResourceError("institution", err)
	}
	resolved.institutionID = institution.ID
	return false, resolved, nil
}

// AuthorizeAcademicPeriodList returns the visibility the listing must apply.
func (s *Authorizer) AuthorizeAcademicPeriodList(
	ctx context.Context,
	inv invocation.Invocation,
) (store.AcademicPeriodVisibilityScope, error) {
	principal := inv.Principal()
	constraint, err := s.GrantedScopes(
		ctx,
		principal,
		model.ActionAcademicPeriodView,
		model.ResourceAcademicPeriod,
	)
	if err != nil {
		return store.AcademicPeriodVisibilityScope{}, err
	}

	institution, err := s.deps.Resolver.deps.Institutions.GetSingleton(ctx)
	if err != nil {
		return store.AcademicPeriodVisibilityScope{}, ResourceError("institution", err)
	}

	visibility := store.AcademicPeriodVisibilityScope{
		InstitutionID:       institution.ID,
		InstitutionWide:     constraint.InstitutionWide,
		AcademicUnitRootIDs: append([]model.AcademicUnitID(nil), constraint.AcademicUnitRootIDs...),
	}
	allowed := visibility.InstitutionWide || len(visibility.AcademicUnitRootIDs) > 0
	resource := model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}
	if err := s.deps.Audit.RecordAuthorizationDecision(
		ctx,
		principal,
		model.ActionAcademicPeriodView,
		resource,
		model.RoleScopeInstitution,
		institution.ID.String(),
		inv.RequestMetadata(),
		allowed,
	); err != nil {
		return store.AcademicPeriodVisibilityScope{}, err
	}

	if !allowed {
		return store.AcademicPeriodVisibilityScope{}, DeniedError()
	}

	return visibility, nil
}

// AuthorizeUserSearch returns the visibility the search must apply.
func (s *Authorizer) AuthorizeUserSearch(
	ctx context.Context,
	inv invocation.Invocation,
) (store.UserVisibilityScope, error) {
	principal := inv.Principal()
	visibility, err := s.userVisibilityScope(ctx, principal)
	if err != nil {
		return store.UserVisibilityScope{}, err
	}

	institution, err := s.deps.Resolver.deps.Institutions.GetSingleton(ctx)
	if err != nil {
		return store.UserVisibilityScope{}, ResourceError("institution", err)
	}

	allowed := visibility.InstitutionWide ||
		visibility.ClassMemberInstitutionWide ||
		len(visibility.ClassIDs) > 0 ||
		len(visibility.AcademicUnitRootIDs) > 0 ||
		len(visibility.ClassMemberAcademicUnitRootIDs) > 0
	resource := model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}
	scopeType, scopeID := model.RoleScopeInstitution, institution.ID.String()
	if len(visibility.AcademicUnitRootIDs) > 0 {
		scopeType, scopeID = model.RoleScopeAcademicUnit, visibility.AcademicUnitRootIDs[0].String()
	} else if len(visibility.ClassMemberAcademicUnitRootIDs) > 0 {
		scopeType, scopeID = model.RoleScopeAcademicUnit, visibility.ClassMemberAcademicUnitRootIDs[0].String()
	} else if len(visibility.ClassIDs) > 0 {
		scopeType, scopeID = model.RoleScopeClass, visibility.ClassIDs[0].String()
	}

	if err := s.deps.Audit.RecordUserSearchDecision(
		ctx,
		principal,
		resource,
		scopeType,
		scopeID,
		inv.RequestMetadata(),
		allowed,
	); err != nil {
		return store.UserVisibilityScope{}, err
	}

	if !allowed {
		return store.UserVisibilityScope{}, DeniedError()
	}

	return visibility, nil
}

// AuthorizeClassSearch returns the visibility the search must apply and
// records the decision at the institution, as the other list authorizations
// do.
func (s *Authorizer) AuthorizeClassSearch(
	ctx context.Context,
	inv invocation.Invocation,
) (store.ClassVisibilityScope, error) {
	principal := inv.Principal()
	constraint, err := s.GrantedScopes(ctx, principal, model.ActionClassView, model.ResourceClass)
	if err != nil {
		return store.ClassVisibilityScope{}, err
	}

	institution, err := s.deps.Resolver.deps.Institutions.GetSingleton(ctx)
	if err != nil {
		return store.ClassVisibilityScope{}, ResourceError("institution", err)
	}

	visibility := store.ClassVisibilityScope{
		InstitutionWide:     constraint.InstitutionWide,
		AcademicUnitRootIDs: append([]model.AcademicUnitID(nil), constraint.AcademicUnitRootIDs...),
		ClassIDs:            append([]model.ClassID(nil), constraint.ClassIDs...),
	}
	allowed := visibility.InstitutionWide || len(visibility.AcademicUnitRootIDs) > 0 || len(visibility.ClassIDs) > 0
	resource := model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}
	if err := s.deps.Audit.RecordAuthorizationDecision(
		ctx,
		principal,
		model.ActionClassView,
		resource,
		model.RoleScopeInstitution,
		institution.ID.String(),
		inv.RequestMetadata(),
		allowed,
	); err != nil {
		return store.ClassVisibilityScope{}, err
	}

	if !allowed {
		return store.ClassVisibilityScope{}, DeniedError()
	}

	return visibility, nil
}

// AuthorizeExamList returns both the exam.view scopes, which the store still
// narrows to exams the caller manages and whose unit they belong to, and the
// exam.view.override scopes, which need neither. The decision is recorded
// once at the institution, under the override action when the caller holds it
// anywhere. Both grants are read at one instant, which the store reuses for
// the membership check.
func (s *Authorizer) AuthorizeExamList(
	ctx context.Context,
	inv invocation.Invocation,
) (store.ExamListVisibility, error) {
	return s.AuthorizeExamManagerList(ctx, inv, model.ActionExamView)
}

// AuthorizeExamManagerList is AuthorizeExamList for any action of an exam's
// managers, such as exam.sitting.view or submission.view, and its override, for
// lists that run across exams. It records one decision at the institution.
func (s *Authorizer) AuthorizeExamManagerList(
	ctx context.Context,
	inv invocation.Invocation,
	managerAction model.Action,
) (store.ExamListVisibility, error) {
	visibility, err := s.ExamManagerScopes(ctx, inv.Principal(), managerAction)
	if err != nil {
		return store.ExamListVisibility{}, err
	}

	hasOrdinary := visibility.OrdinaryInstitutionWide || len(visibility.OrdinaryAcademicUnitRootIDs) > 0
	hasOverride := visibility.OverrideInstitutionWide || len(visibility.OverrideAcademicUnitRootIDs) > 0
	institution, err := s.deps.Resolver.deps.Institutions.GetSingleton(ctx)
	if err != nil {
		return store.ExamListVisibility{}, ResourceError("institution", err)
	}

	action := managerAction
	if hasOverride {
		action, _ = model.ExamOverride(managerAction)
	}

	resource := model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}
	if err := s.deps.Audit.RecordAuthorizationDecision(
		ctx,
		inv.Principal(),
		action,
		resource,
		model.RoleScopeInstitution,
		institution.ID.String(),
		inv.RequestMetadata(),
		hasOrdinary || hasOverride,
	); err != nil {
		return store.ExamListVisibility{}, err
	}

	if !hasOrdinary && !hasOverride {
		return store.ExamListVisibility{}, DeniedError()
	}

	return visibility, nil
}

// ExamManagerScopes shapes an already authorized list without recording a
// decision. Each grant read uses database time. Ordinary membership uses the
// application clock sampled before those reads.
func (s *Authorizer) ExamManagerScopes(
	ctx context.Context,
	principal model.Principal,
	managerAction model.Action,
) (store.ExamListVisibility, error) {
	overrideAction, _ := model.ExamOverride(managerAction)
	ordinaryDefinition, ordinaryOK := model.DefinitionForAction(managerAction)
	overrideDefinition, overrideOK := model.DefinitionForAction(overrideAction)
	if !ordinaryOK || !overrideOK {
		return store.ExamListVisibility{}, errors.New("exam manager list actions are not declared")
	}
	decisionAt := model.TimeUTC(s.now())
	ordinary, err := s.GrantedScopes(ctx, principal, managerAction, ordinaryDefinition.ResourceType)
	if err != nil {
		return store.ExamListVisibility{}, err
	}

	override, err := s.GrantedScopes(ctx, principal, overrideAction, overrideDefinition.ResourceType)
	if err != nil {
		return store.ExamListVisibility{}, err
	}

	return store.ExamListVisibility{
		ActorUserID:                 principal.UserID,
		OrdinaryMembershipAt:        decisionAt,
		OrdinaryInstitutionWide:     ordinary.InstitutionWide,
		OrdinaryAcademicUnitRootIDs: append([]model.AcademicUnitID(nil), ordinary.AcademicUnitRootIDs...),
		OverrideInstitutionWide:     override.InstitutionWide,
		OverrideAcademicUnitRootIDs: append([]model.AcademicUnitID(nil), override.AcademicUnitRootIDs...),
	}, nil
}

// GrantedUserVisibility reports the users the principal can see now, as the
// directory computes it. Grants use database time and membership uses the
// application clock. It records no decision, so use it only to shape an
// already authorized projection, such as naming people on an audit page.
func (s *Authorizer) GrantedUserVisibility(ctx context.Context, principal model.Principal) (store.UserVisibilityScope, error) {
	return s.userVisibilityScope(ctx, principal)
}

func (s *Authorizer) userVisibilityScope(
	ctx context.Context,
	principal model.Principal,
) (store.UserVisibilityScope, error) {
	decisionAt := model.TimeUTC(s.now())
	userScope, err := s.GrantedScopes(ctx, principal, model.ActionUserView, model.ResourceUser)
	if err != nil {
		return store.UserVisibilityScope{}, err
	}
	classScope, err := s.GrantedScopes(ctx, principal, model.ActionClassMembersView, model.ResourceClass)
	if err != nil {
		return store.UserVisibilityScope{}, err
	}
	visibility := store.UserVisibilityScope{
		InstitutionWide:                userScope.InstitutionWide,
		AcademicUnitRootIDs:            append([]model.AcademicUnitID(nil), userScope.AcademicUnitRootIDs...),
		ClassMemberInstitutionWide:     classScope.InstitutionWide,
		ClassMemberAcademicUnitRootIDs: append([]model.AcademicUnitID(nil), classScope.AcademicUnitRootIDs...),
		ClassIDs:                       append([]model.ClassID(nil), classScope.ClassIDs...),
		ActiveAt:                       decisionAt,
	}
	return visibility, nil
}

// GrantedScopes records no decision.
func (s *Authorizer) GrantedScopes(
	ctx context.Context,
	principal model.Principal,
	action model.Action,
	resourceType model.ResourceType,
) (AuthorizedScopeConstraint, error) {
	definition, exercisable, err := authorizedScopeDefinition(principal, action, resourceType)
	if err != nil || !exercisable {
		return AuthorizedScopeConstraint{}, err
	}
	active, err := s.loadActiveRoleBindings(ctx, principal.UserID, []string{string(action)})
	if err != nil {
		return AuthorizedScopeConstraint{}, err
	}
	return s.scopeConstraintFromBindings(ctx, principal, definition, active)
}

// authorizedScopeDefinition reports false for an action a personal access
// token may not exercise, so no role binding can widen a token.
func authorizedScopeDefinition(
	principal model.Principal,
	action model.Action,
	resourceType model.ResourceType,
) (model.ActionDefinition, bool, error) {
	if principal.Validate() != nil {
		return model.ActionDefinition{}, false, InvalidTokenAppError()
	}
	definition, known := model.DefinitionForAction(action)
	if !known || !definition.AcceptsResource(resourceType) {
		return model.ActionDefinition{}, false, apperror.New("authorization.request.invalid")
	}
	if principal.CredentialType == model.CredentialPersonalAccessToken {
		if definition.PersonalAccessTokenForbidden || !slices.Contains(principal.CredentialScopes, string(action)) {
			return definition, false, nil
		}
	}
	return definition, true, nil
}

// activeRoleBindings holds the grants selected at database time on each page.
type activeRoleBindings struct {
	bindings    []*model.RoleBinding
	permissions map[model.RoleID][]string
}

func (a activeRoleBindings) grants(binding *model.RoleBinding, action model.Action) bool {
	return slices.Contains(a.permissions[binding.RoleID], string(action))
}

func (s *Authorizer) scopeConstraintFromBindings(
	ctx context.Context,
	principal model.Principal,
	definition model.ActionDefinition,
	active activeRoleBindings,
) (AuthorizedScopeConstraint, error) {
	var constraint AuthorizedScopeConstraint
	unitRoots := map[model.AcademicUnitID]struct{}{}
	classIDs := map[model.ClassID]struct{}{}
	type scope struct {
		kind model.RoleScopeType
		id   string
	}
	seen := map[scope]bool{}
	for _, binding := range active.bindings {
		if !active.grants(binding, definition.Action) {
			continue
		}
		key := scope{binding.ScopeType, binding.ScopeID}
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := s.accumulateBindingScope(ctx, principal, definition, binding, &constraint, unitRoots, classIDs); err != nil {
			return constraint, err
		}
	}
	for id := range unitRoots {
		constraint.AcademicUnitRootIDs = append(constraint.AcademicUnitRootIDs, id)
	}
	for id := range classIDs {
		constraint.ClassIDs = append(constraint.ClassIDs, id)
	}
	slices.Sort(constraint.AcademicUnitRootIDs)
	slices.Sort(constraint.ClassIDs)
	return constraint, nil
}

// Filter in PostgreSQL before paging. A page is a bound on each read,
// never a limit on the number of grants a principal may exercise.
func (s *Authorizer) loadActiveRoleBindings(
	ctx context.Context,
	userID model.UserID,
	actions []string,
) (activeRoleBindings, error) {
	active := activeRoleBindings{permissions: make(map[model.RoleID][]string)}
	query := store.RoleGrantQuery{Actions: actions}
	for {
		page, err := s.deps.Bindings.ListCurrentGrants(ctx, userID, query)
		if err != nil {
			return activeRoleBindings{}, UnavailableError(err)
		}
		if len(page) > store.RoleGrantPageSize {
			return activeRoleBindings{}, UnavailableError(errors.New("invalid role grant page"))
		}
		roleIDs := make([]model.RoleID, 0, len(page))
		for _, binding := range page {
			if _, seen := active.permissions[binding.RoleID]; !seen {
				active.permissions[binding.RoleID] = nil
				roleIDs = append(roleIDs, binding.RoleID)
			}
		}
		if len(roleIDs) != 0 {
			roles, readErr := s.deps.Roles.GetByIDs(ctx, roleIDs)
			if readErr != nil {
				return activeRoleBindings{}, UnavailableError(readErr)
			}
			for _, role := range roles {
				active.permissions[role.ID] = role.Permissions
			}
		}
		active.bindings = append(active.bindings, page...)
		if len(page) < store.RoleGrantPageSize {
			return active, nil
		}
		last := page[len(page)-1].ID
		if !last.IsValid() || last <= query.AfterID {
			return activeRoleBindings{}, UnavailableError(errors.New("role grant cursor did not advance"))
		}
		query.AfterID = last
	}
}

// accumulateBindingScope drops a binding outside the principal's academic
// unit ceiling.
func (s *Authorizer) accumulateBindingScope(
	ctx context.Context,
	principal model.Principal,
	definition model.ActionDefinition,
	binding *model.RoleBinding,
	constraint *AuthorizedScopeConstraint,
	unitRoots map[model.AcademicUnitID]struct{},
	classIDs map[model.ClassID]struct{},
) error {
	switch binding.ScopeType {
	case model.RoleScopeInstitution:
		if !definition.InheritInstitutionScope {
			return nil
		}

		resolved, resolveErr := s.deps.Resolver.resolve(ctx, model.Resource{Type: model.ResourceInstitution, ID: binding.ScopeID})
		if resolveErr != nil {
			return resolveErr
		}

		constraint.InstitutionID = resolved.institutionID
		if principal.AcademicUnitID.IsZero() {
			constraint.InstitutionWide = true
		} else {
			unitRoots[principal.AcademicUnitID] = struct{}{}
		}
	case model.RoleScopeAcademicUnit:
		if !definition.InheritAcademicUnitScopes {
			return nil
		}

		resolved, resolveErr := s.deps.Resolver.resolve(ctx, model.Resource{Type: model.ResourceAcademicUnit, ID: binding.ScopeID})
		if resolveErr != nil {
			return resolveErr
		}

		root := model.AcademicUnitID(binding.ScopeID)
		if ceiling := principal.AcademicUnitID; !ceiling.IsZero() {
			if _, withinCeiling := resolved.academicUnitID[ceiling]; !withinCeiling {
				narrower, err := s.deps.Resolver.resolve(ctx, model.Resource{Type: model.ResourceAcademicUnit, ID: ceiling.String()})
				if err != nil {
					return err
				}
				if _, withinBinding := narrower.academicUnitID[root]; !withinBinding {
					return nil
				}
				root = ceiling
			}
		}

		constraint.InstitutionID = resolved.institutionID
		unitRoots[root] = struct{}{}
	case model.RoleScopeClass:
		if !definition.AcceptsResource(model.ResourceClass) {
			return nil
		}

		resolved, resolveErr := s.deps.Resolver.resolve(ctx, model.Resource{Type: model.ResourceClass, ID: binding.ScopeID})
		if resolveErr != nil {
			return resolveErr
		}

		if !principal.AcademicUnitID.IsZero() {
			if _, withinCeiling := resolved.academicUnitID[principal.AcademicUnitID]; !withinCeiling {
				return nil
			}
		}

		constraint.InstitutionID = resolved.institutionID
		classIDs[model.ClassID(binding.ScopeID)] = struct{}{}
	}

	return nil
}

// CanViewInstitutionUsers reports institution-wide user.view, exactly as the
// directory derives it, without recording a decision.
func (s *Authorizer) CanViewInstitutionUsers(ctx context.Context, inv invocation.Invocation) (bool, error) {
	constraint, err := s.GrantedScopes(ctx, inv.Principal(), model.ActionUserView, model.ResourceUser)
	return constraint.InstitutionWide, err
}

// CanResetUserMFA reports user.mfa.reset without recording a decision. Only
// the Institution grants it, so it reaches every user; with Institution-wide
// user.view it is what lets a caller see other accounts' two-step
// verification.
func (s *Authorizer) CanResetUserMFA(ctx context.Context, inv invocation.Invocation) (bool, error) {
	constraint, err := s.GrantedScopes(ctx, inv.Principal(), model.ActionUserMFAReset, model.ResourceUser)
	return constraint.InstitutionWide, err
}

// CanViewRoles reports institution-wide role.view without recording a
// decision.
func (s *Authorizer) CanViewRoles(ctx context.Context, inv invocation.Invocation) (bool, error) {
	constraint, err := s.GrantedScopes(ctx, inv.Principal(), model.ActionRoleView, model.ResourceInstitution)
	return constraint.InstitutionWide, err
}

// CanViewClassMembers records no decision.
func (s *Authorizer) CanViewClassMembers(ctx context.Context, inv invocation.Invocation, resource model.Resource) (bool, error) {
	return s.Can(ctx, inv.Principal(), model.ActionClassMembersView, resource)
}

// CanViewRoleBindings records no decision.
func (s *Authorizer) CanViewRoleBindings(ctx context.Context, inv invocation.Invocation, resource model.Resource) (bool, error) {
	return s.Can(ctx, inv.Principal(), model.ActionRoleBindingView, resource)
}
