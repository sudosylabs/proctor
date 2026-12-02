// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package administration

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const (
	accessDiscoveryVersion          = 1
	desktopAuthorizationProtocolMin = 1
	desktopAuthorizationProtocolMax = 1
)

// sessionLengthLimits derives the policy's session length bounds from the
// deployment lifetimes. The idle length must outlast an access credential and
// the activity debounce, and the absolute length must also outlast the
// recent-authentication window. Defaults and ceilings are the configured
// lifetimes, which the policy can only shorten.
func sessionLengthLimits(sessions identity.SessionPolicy, recentAuthentication time.Duration) model.SessionLengthLimits {
	wholeMinutesUp := func(duration time.Duration) int { return int((duration + time.Minute - 1) / time.Minute) }
	idleMinimum := wholeMinutesUp(max(sessions.AccessTTL, sessions.ActivityUpdateInterval+time.Minute))
	idleDefault, absoluteDefault := int(sessions.IdleTTL/time.Minute), int(sessions.AbsoluteTTL/time.Minute)
	return model.SessionLengthLimits{
		IdleMinimumMinutes:     idleMinimum,
		IdleDefaultMinutes:     idleDefault,
		IdleMaximumMinutes:     min(idleDefault, model.AccessPolicySessionMinutesMaximum),
		AbsoluteMinimumMinutes: max(wholeMinutesUp(recentAuthentication), idleMinimum),
		AbsoluteDefaultMinutes: absoluteDefault,
		AbsoluteMaximumMinutes: min(absoluteDefault, model.AccessPolicySessionMinutesMaximum),
	}
}

// AccessPolicyView is the current access policy and its history, with what
// the deployment can actually offer.
type AccessPolicyView struct {
	Policy             *model.AccessPolicy
	History            []*model.AccessPolicyTransition
	AvailableProviders []model.ExternalAuthenticationProvider
	DurableMail        bool
	// RoleHolderMFAEnforced is true only while the policy requires two-step
	// verification of role holders and the deployment enables it.
	RoleHolderMFAEnforced bool
	SessionLimits         model.SessionLengthLimits
}

// AccessPolicyReplacementView is the replaced policy and how many sessions
// the replacement ended. They end in its transaction, so the count is final.
type AccessPolicyReplacementView struct {
	AccessPolicyView
	RevokedSessionCount   int
	SuspendedAttemptCount int
}

type PreflightAccessPolicyCommand struct {
	ExpectedRevision       int64
	Settings               model.AccessPolicySettings
	RevokeExistingSessions bool
}

// AccessPolicyPreflightResult reports the blockers of a proposed replacement
// and the role-holder two-step verification counts an administrator weighs.
type AccessPolicyPreflightResult struct {
	Blockers                           []store.AccessPolicyBlocker
	RoleHoldersWithoutMFACount         int
	RoleHolderSingleFactorSessionCount int
}

type ReplaceAccessPolicyCommand struct {
	ExpectedRevision       int64
	Settings               model.AccessPolicySettings
	RevokeExistingSessions bool
	IdempotencyKey         string
}

// GetAccessPolicy returns the policy, its recent history and the deployment
// capabilities it is weighed against.
func (s *Service) GetAccessPolicy(ctx context.Context, inv invocation.Invocation) (AccessPolicyView, error) {
	institution, resource, err := s.authorizeAccessPolicy(ctx, inv, model.ActionAccessPolicyView)
	_ = institution
	_ = resource
	if err != nil {
		return AccessPolicyView{}, err
	}
	snapshot, err := s.accessPolicies.Get(ctx, model.AccessPolicyTransitionHistoryLimit)
	if err != nil || snapshot == nil || snapshot.Policy == nil {
		return AccessPolicyView{}, accessPolicyError(err)
	}
	return s.view(snapshot), nil
}

// PreflightAccessPolicy reports what would block a proposed replacement. It
// needs a strong, recent session and access_policy.manage.
func (s *Service) PreflightAccessPolicy(
	ctx context.Context,
	inv invocation.Invocation,
	command PreflightAccessPolicyCommand,
) (AccessPolicyPreflightResult, error) {
	if err := s.requireStrongRecent(inv); err != nil {
		return AccessPolicyPreflightResult{}, err
	}
	if _, _, err := s.authorizeAccessPolicy(ctx, inv, model.ActionAccessPolicyManage); err != nil {
		return AccessPolicyPreflightResult{}, err
	}

	input, err := s.preflightInput(command.ExpectedRevision, command.Settings, command.RevokeExistingSessions)
	if err != nil {
		return AccessPolicyPreflightResult{}, err
	}

	preflight, err := s.accessPolicies.Preflight(ctx, input)
	if err != nil || preflight == nil {
		return AccessPolicyPreflightResult{}, accessPolicyError(err)
	}

	return AccessPolicyPreflightResult{Blockers: append([]store.AccessPolicyBlocker(nil), preflight.Blockers...),
		RoleHoldersWithoutMFACount:         preflight.RoleHoldersWithoutMFACount,
		RoleHolderSingleFactorSessionCount: preflight.RoleHolderSingleFactorSessionCount}, nil
}

// ReplaceAccessPolicy replaces the policy behind revision and idempotency
// fences, then propagates the sessions it revoked or shortened.
func (s *Service) ReplaceAccessPolicy(
	ctx context.Context,
	inv invocation.Invocation,
	command ReplaceAccessPolicyCommand,
) (AccessPolicyReplacementView, error) {
	if err := s.requireStrongRecent(inv); err != nil {
		return AccessPolicyReplacementView{}, err
	}

	institution, _, err := s.authorizeAccessPolicy(ctx, inv, model.ActionAccessPolicyManage)
	if err != nil {
		return AccessPolicyReplacementView{}, err
	}
	if command.IdempotencyKey == "" {
		return AccessPolicyReplacementView{}, apperror.New("idempotency.key_required")
	}

	input, err := s.preflightInput(command.ExpectedRevision, command.Settings, command.RevokeExistingSessions)
	if err != nil {
		return AccessPolicyReplacementView{}, err
	}

	idempotency, err := idempotency.Prepare(
		inv,
		"access_policy.replace",
		command.IdempotencyKey,
		struct {
			ExpectedRevision       int64                      `json:"expected_revision"`
			Settings               model.AccessPolicySettings `json:"settings"`
			RevokeExistingSessions bool                       `json:"revoke_existing_sessions"`
		}{command.ExpectedRevision, command.Settings, command.RevokeExistingSessions},
	)
	if err != nil {
		return AccessPolicyReplacementView{}, err
	}

	stored, err := access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     model.ActionAccessPolicyManage,
			Resource:   model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()},
			ScopeType:  model.RoleScopeInstitution,
			ScopeID:    institution.ID.String(),
			Operation:  "replace",
			Value:      accessPolicyReplacementAuditValue(command),
			At:         s.now(),
		},
		func(ctx context.Context, reference access.MutationReference) (*store.AccessPolicyReplacementResult, error) {
			return s.accessPolicies.Replace(ctx, &store.AccessPolicyReplacement{
				Preflight:    *input,
				ActorID:      inv.Principal().UserID,
				AuditEventID: reference.ID,
				AuditAt:      reference.MutationAt,
			}, idempotency)
		},
		accessPolicyError,
	)
	if err != nil {
		return AccessPolicyReplacementView{}, err
	}
	if stored == nil || stored.Snapshot == nil || stored.Snapshot.Policy == nil {
		return AccessPolicyReplacementView{}, apperror.New("access_policy.unavailable")
	}

	// The event is best effort and only follows the commit; the store repeats
	// the blocker and revision checks, so the preflight result is advisory.
	if stored.Changed && !stored.Replayed {
		if effectErr := s.publishAccessPolicyChanged(ctx, institution.ID, stored); effectErr != nil {
			s.publisher.Report(ctx, "access_policy_changed", effectErr)
		}
	}

	return AccessPolicyReplacementView{
		AccessPolicyView:      s.view(stored.Snapshot),
		RevokedSessionCount:   stored.RevokedSessionCount,
		SuspendedAttemptCount: stored.SuspendedAttemptCount,
	}, nil
}

func accessPolicyReplacementAuditValue(command ReplaceAccessPolicyCommand) map[string]any {
	settings := command.Settings
	return map[string]any{
		"expected_revision":                   command.ExpectedRevision,
		"revoke_existing_sessions":            command.RevokeExistingSessions,
		"local_login_enabled":                 settings.LocalLoginEnabled,
		"public_registration_enabled":         settings.PublicRegistrationEnabled,
		"invitation_admission_enabled":        settings.InvitationAdmissionEnabled,
		"invitation_local_credential_enabled": settings.InvitationLocalCredentialEnabled,
		"desktop_authorization_enabled":       settings.DesktopAuthorizationEnabled,
		"provider_admissions":                 settings.ProviderAdmissions,
		"role_holder_mfa_required":            settings.RoleHolderMFARequired,
		"session_idle_minutes":                settings.SessionIdleMinutes,
		"session_absolute_minutes":            settings.SessionAbsoluteMinutes,
	}
}

func (s *Service) authorizeAccessPolicy(
	ctx context.Context,
	inv invocation.Invocation,
	action model.Action,
) (*model.Institution, model.Resource, error) {
	institution, err := s.institutions.GetSingleton(ctx)
	if err != nil || institution == nil || !institution.ID.IsValid() {
		return nil, model.Resource{}, accessPolicyError(err)
	}

	resource := model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}
	if err = s.authorizer.Authorize(ctx, inv, action, resource); err != nil {
		return nil, model.Resource{}, err
	}

	return institution, resource, nil
}

func (s *Service) requireStrongRecent(inv invocation.Invocation) error {
	return access.RequireStrongRecentSession(inv.Principal(), s.now(), s.live.Recent(s.recentAuthenticationTTL))
}

func (s *Service) preflightInput(
	expected int64,
	settings model.AccessPolicySettings,
	revokeExistingSessions bool,
) (*store.AccessPolicyPreflight, error) {
	if expected < 1 {
		return nil, apperror.New("access_policy.invalid")
	}
	if err := settings.Validate(); err != nil {
		return nil, invalidAccessPolicySettings(err)
	}
	if err := settings.ValidateSessionLengths(s.currentSessionLimits()); err != nil {
		return nil, invalidAccessPolicySettings(err)
	}

	capabilities := identity.AccessDeploymentCapabilities(s.capabilities.Snapshot())
	return &store.AccessPolicyPreflight{
		ExpectedRevision:       expected,
		Settings:               settings,
		RevokeExistingSessions: revokeExistingSessions,
		Capabilities:           capabilities,
		SessionLimits:          s.currentSessionLimits(),
		CheckedAt:              model.TimeUTC(s.now()),
	}, nil
}

// invalidAccessPolicySettings names the offending field when the model names
// one.
func invalidAccessPolicySettings(err error) error {
	var invalid *model.ValidationError
	if errors.As(err, &invalid) && invalid.Field != "" {
		return apperror.Invalid("access_policy.invalid", invalid.Field).Wrap(err)
	}
	return apperror.New("access_policy.invalid").Wrap(err)
}

func (s *Service) view(snapshot *store.AccessPolicySnapshot) AccessPolicyView {
	if snapshot == nil || snapshot.Policy == nil {
		return AccessPolicyView{}
	}

	capabilities := s.capabilities.Snapshot()
	providers := make([]model.ExternalAuthenticationProvider, 0, len(capabilities.Providers))
	for _, provider := range capabilities.Providers {
		providers = append(providers, provider.Descriptor)
	}

	return AccessPolicyView{
		Policy:                snapshot.Policy.Clone(),
		History:               cloneAccessPolicyHistory(snapshot.History),
		AvailableProviders:    providers,
		DurableMail:           capabilities.DurableMail,
		RoleHolderMFAEnforced: snapshot.Policy.RoleHolderMFARequired && capabilities.MFA,
		SessionLimits:         s.currentSessionLimits(),
	}
}

// PublicInstitutionPresentation is the institution's name as shown before
// sign-in.
type PublicInstitutionPresentation struct {
	ID                model.InstitutionID
	Name, DisplayName string
}

// PublicAccessCapabilities says which ways into the installation are open
// under the current policy and deployment.
type PublicAccessCapabilities struct {
	LocalLogin, PublicRegistration, InvitationAdmission, DesktopAuthorization bool
}

// DesktopAuthorizationCompatibility is the range of desktop authorization
// protocol versions this server accepts.
type DesktopAuthorizationCompatibility struct {
	Protocol                       string
	MinimumVersion, MaximumVersion int
}

// PublicAccessDiscovery is what an unauthenticated client may learn before
// sign-in.
type PublicAccessDiscovery struct {
	DiscoveryVersion int
	CanonicalOrigin  string
	// SupportAddress is empty when the operator configured none.
	SupportAddress        string
	PasswordMinimumLength int
	InstallationID        string
	Initialized           bool
	Institution           *PublicInstitutionPresentation
	PolicyRevision        int64
	Capabilities          PublicAccessCapabilities
	Providers             []model.ExternalAuthenticationProvider
	DesktopAuthorization  DesktopAuthorizationCompatibility
}

// DiscoverAccess is anonymous and reports an uninitialized installation
// without failing.
func (s *Service) DiscoverAccess(ctx context.Context, _ invocation.Invocation) (PublicAccessDiscovery, error) {
	result := PublicAccessDiscovery{
		DiscoveryVersion:      accessDiscoveryVersion,
		CanonicalOrigin:       s.canonicalOrigin,
		SupportAddress:        s.supportAddress(),
		PasswordMinimumLength: s.currentPasswordMinimum(),
		DesktopAuthorization: DesktopAuthorizationCompatibility{
			Protocol:       "proctor-desktop-authorization",
			MinimumVersion: desktopAuthorizationProtocolMin,
			MaximumVersion: desktopAuthorizationProtocolMax,
		},
	}
	institution, err := s.institutions.GetSingleton(ctx)
	if store.IsNotFound(err) {
		return result, nil
	}
	if err != nil || institution == nil || !institution.ID.IsValid() {
		return PublicAccessDiscovery{}, accessPolicyError(err)
	}

	snapshot, err := s.accessPolicies.Get(ctx, 0)
	if err != nil || snapshot == nil || snapshot.Policy == nil {
		return PublicAccessDiscovery{}, accessPolicyError(err)
	}

	result.Initialized, result.InstallationID = true, institution.ID.String()
	result.Institution = &PublicInstitutionPresentation{ID: institution.ID, Name: institution.Name, DisplayName: institution.DisplayName}
	policy := snapshot.Policy
	result.PolicyRevision = policy.Revision
	result.Capabilities = PublicAccessCapabilities{
		LocalLogin:           policy.LocalLoginEnabled,
		PublicRegistration:   policy.PublicRegistrationEnabled,
		InvitationAdmission:  policy.InvitationAdmissionEnabled,
		DesktopAuthorization: policy.DesktopAuthorizationEnabled,
	}
	for _, provider := range s.capabilities.Snapshot().Providers {
		if _, enabled := policy.ProviderAdmissions[provider.Descriptor.ID]; enabled {
			result.Providers = append(result.Providers, provider.Descriptor)
		}
	}

	sort.Slice(result.Providers, func(i, j int) bool { return result.Providers[i].ID < result.Providers[j].ID })
	return result, nil
}

func cloneAccessPolicyHistory(history []*model.AccessPolicyTransition) []*model.AccessPolicyTransition {
	result := make([]*model.AccessPolicyTransition, 0, len(history))
	for _, item := range history {
		if item != nil {
			clone := *item
			clone.ChangedFields = append([]string(nil), item.ChangedFields...)
			result = append(result, &clone)
		}
	}
	return result
}

func blockedAccessPolicyError(blockers []store.AccessPolicyBlocker, cause error) error {
	failure := apperror.New("access_policy.blocked").Wrap(cause)
	if len(blockers) > 0 {
		failure = failure.WithField("blocker", string(blockers[0].Code))
	}
	return failure
}

func accessPolicyError(err error) error {
	var revision *store.ErrAccessPolicyRevisionConflict
	var blocked *store.ErrAccessPolicyBlocked
	switch {
	case errors.As(err, &revision):
		return apperror.New("access_policy.revision_conflict").WithField(
			"current_revision",
			strconv.FormatInt(revision.CurrentRevision, 10),
		).Wrap(err)
	case errors.As(err, &blocked):
		return blockedAccessPolicyError(blocked.Blockers, err)
	default:
		return apperror.StoreTable{Unavailable: "access_policy.unavailable"}.Translate(err)
	}
}
