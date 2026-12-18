// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the Apache License, Version 2.0.
// See LICENSES/Apache-2.0.txt and NOTICE in the server module root for
// license and attribution information.
// SPDX-License-Identifier: Apache-2.0
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/public/model/permission.go. Proctor keeps
// stable, action-oriented permission identifiers while defining inheritance
// explicitly for its institution and academic hierarchy.

package model

import (
	"slices"
	"sort"
)

// Action is a stable authorization identifier for a domain capability, never
// an HTTP method or route name.
type Action string

const (
	ActionInstitutionManage              Action = "institution.manage"
	ActionSystemActivityView             Action = "system_activity.view"
	ActionSettingsView                   Action = "settings.view"
	ActionServerSettingsManage           Action = "server_settings.manage"
	ActionMetricsSettingsManage          Action = "metrics_settings.manage"
	ActionTracingSettingsManage          Action = "tracing_settings.manage"
	ActionDatabaseSettingsManage         Action = "database_settings.manage"
	ActionCacheSettingsManage            Action = "cache_settings.manage"
	ActionClusterSettingsManage          Action = "cluster_settings.manage"
	ActionMailSettingsManage             Action = "mail_settings.manage"
	ActionFileStorageSettingsManage      Action = "file_storage_settings.manage"
	ActionFileContentSettingsManage      Action = "file_content_settings.manage"
	ActionAuthenticationSettingsManage   Action = "authentication_settings.manage"
	ActionLocalizationSettingsManage     Action = "localization_settings.manage"
	ActionLogSettingsManage              Action = "log_settings.manage"
	ActionExecutionSettingsManage        Action = "execution_settings.manage"
	ActionAssistantSettingsManage        Action = "assistant_settings.manage"
	ActionPluginsSettingsManage          Action = "plugins_settings.manage"
	ActionRoleManage                     Action = "role.manage"
	ActionAuditView                      Action = "audit.view"
	ActionAcademicAuditView              Action = "academic_audit.view"
	ActionUserView                       Action = "user.view"
	ActionUserManage                     Action = "user.manage"
	ActionUserProfilePictureManage       Action = "user.profile_picture.manage"
	ActionSessionView                    Action = "session.view"
	ActionSessionManage                  Action = "session.manage"
	ActionDesktopRegistrationRevoke      Action = "desktop_registration.revoke"
	ActionJobView                        Action = "job.view"
	ActionJobManage                      Action = "job.manage"
	ActionMailView                       Action = "mail.view"
	ActionMailManage                     Action = "mail.manage"
	ActionMailRekey                      Action = "mail.rekey"
	ActionMFARekey                       Action = "mfa.rekey"
	ActionExamCreate                     Action = "exam.create"
	ActionExamCreateOverride             Action = "exam.create.override"
	ActionExamView                       Action = "exam.view"
	ActionExamViewOverride               Action = "exam.view.override"
	ActionExamManage                     Action = "exam.manage"
	ActionExamManageOverride             Action = "exam.manage.override"
	ActionExamPublish                    Action = "exam.publish"
	ActionExamPublishOverride            Action = "exam.publish.override"
	ActionExamSittingCreate              Action = "exam.sitting.create"
	ActionExamSittingCreateOverride      Action = "exam.sitting.create.override"
	ActionExamSittingView                Action = "exam.sitting.view"
	ActionExamSittingViewOverride        Action = "exam.sitting.view.override"
	ActionExamSittingManage              Action = "exam.sitting.manage"
	ActionExamSittingManageOverride      Action = "exam.sitting.manage.override"
	ActionExamSittingParticipate         Action = "exam.sitting.participate"
	ActionExamAttemptBrowserActivityView Action = "exam.attempt.browser_activity.view"
	ActionSubmissionView                 Action = "submission.view"
	ActionSubmissionViewOverride         Action = "submission.view.override"
	ActionSubmissionReview               Action = "submission.review"
	ActionSubmissionReviewOverride       Action = "submission.review.override"
	ActionSubmissionRelease              Action = "submission.release"
	ActionSubmissionReleaseOverride      Action = "submission.release.override"
	ActionExamRecordsComplete            Action = "exam.records.complete"
	ActionExamRecordsCompleteOverride    Action = "exam.records.complete.override"
	ActionExamRecordsExport              Action = "exam.records.export"
	ActionExamRecordsExportOverride      Action = "exam.records.export.override"
	ActionExamRecordsHold                Action = "exam.records.hold"
	ActionExamRecordsHoldOverride        Action = "exam.records.hold.override"
	ActionRetentionHoldRelease           Action = "retention_hold.release"

	ActionAcademicUnitView          Action = "academic_unit.view"
	ActionAcademicUnitManage        Action = "academic_unit.manage"
	ActionAcademicUnitMembersView   Action = "academic_unit.members.view"
	ActionAcademicUnitMembersManage Action = "academic_unit.members.manage"
	ActionAcademicPeriodView        Action = "academic_period.view"
	ActionAcademicPeriodManage      Action = "academic_period.manage"
	ActionProgrammeView             Action = "programme.view"
	ActionProgrammeManage           Action = "programme.manage"
	ActionProgrammeLevelView        Action = "programme_level.view"
	ActionProgrammeLevelManage      Action = "programme_level.manage"

	ActionClassView                 Action = "class.view"
	ActionClassManage               Action = "class.manage"
	ActionClassMembersView          Action = "class.members.view"
	ActionClassMembersManage        Action = "class.members.manage"
	ActionAcademicProgressionManage Action = "academic.progression.manage"

	ActionAccessPolicyView                 Action = "access_policy.view"
	ActionAccessPolicyManage               Action = "access_policy.manage"
	ActionDesktopCompatibilityPolicyManage Action = "desktop_compatibility_policy.manage"
	// ActionPluginManage views and changes the plugins compiled into the
	// server: whether each one runs, and its settings.
	ActionPluginManage Action = "plugin.manage"
	// ActionEnvironmentProfileManage views, creates and retires the profiles
	// exams' execution environments are created from.
	ActionEnvironmentProfileManage Action = "environment_profile.manage"
	ActionAssistantProfileManage   Action = "assistant_profile.manage"
	ActionRetentionPolicyView      Action = "retention_policy.view"
	ActionRetentionPolicyManage    Action = "retention_policy.manage"
	ActionRetentionCleanupManage   Action = "retention_cleanup.manage"
	ActionUserMFAReset             Action = "user.mfa.reset"
	ActionInvitationView           Action = "invitation.view"
	ActionInvitationCreate         Action = "invitation.create"
	ActionInvitationManage         Action = "invitation.manage"
	ActionOnboardingBatchView      Action = "onboarding_batch.view"
	ActionOnboardingBatchManage    Action = "onboarding_batch.manage"
	ActionExternalIdentityManage   Action = "external_identity.manage"
	ActionRoleView                 Action = "role.view"
	ActionRoleBindingView          Action = "role_binding.view"
	ActionRoleBindingManage        Action = "role_binding.manage"
)

// ResourceType identifies an authorization target.
type ResourceType string

const (
	ResourceInstitution    ResourceType = "institution"
	ResourceAcademicUnit   ResourceType = "academic_unit"
	ResourceProgramme      ResourceType = "programme"
	ResourceProgrammeLevel ResourceType = "programme_level"
	ResourceAcademicPeriod ResourceType = "academic_period"
	ResourceClass          ResourceType = "class"
	ResourceUser           ResourceType = "user"
	ResourceExam           ResourceType = "exam"
	ResourceExamAttempt    ResourceType = "exam_attempt"
	ResourceExamSitting    ResourceType = "exam_sitting"
	ResourceSubmission     ResourceType = "submission"
	ResourceMailDelivery   ResourceType = "mail_delivery"
)

// ResourceTypes returns the closed resource catalogue in lexical order.
func ResourceTypes() []ResourceType {
	return slices.Clone(resourceTypes)
}

// The contract's ResourceType enum is kept equal to resourceTypes.
var resourceTypes = []ResourceType{
	ResourceAcademicPeriod,
	ResourceAcademicUnit,
	ResourceClass,
	ResourceExam,
	ResourceExamAttempt,
	ResourceExamSitting,
	ResourceInstitution,
	ResourceMailDelivery,
	ResourceProgramme,
	ResourceProgrammeLevel,
	ResourceSubmission,
	ResourceUser,
}

// Resource is the concrete object an action is checked against.
type Resource struct {
	Type ResourceType
	ID   string
}

// examOverrides pairs each action that an exam's managers take on it with the
// one that lets someone who does not manage the exam take it.
var examOverrides = map[Action]Action{
	ActionExamView:            ActionExamViewOverride,
	ActionExamManage:          ActionExamManageOverride,
	ActionExamPublish:         ActionExamPublishOverride,
	ActionExamSittingCreate:   ActionExamSittingCreateOverride,
	ActionExamSittingView:     ActionExamSittingViewOverride,
	ActionExamSittingManage:   ActionExamSittingManageOverride,
	ActionSubmissionView:      ActionSubmissionViewOverride,
	ActionSubmissionReview:    ActionSubmissionReviewOverride,
	ActionSubmissionRelease:   ActionSubmissionReleaseOverride,
	ActionExamRecordsComplete: ActionExamRecordsCompleteOverride,
	ActionExamRecordsExport:   ActionExamRecordsExportOverride,
	ActionExamRecordsHold:     ActionExamRecordsHoldOverride,
}

// ExamOverride returns the override of an exam manager's action. It reports
// false for every other action, overrides included.
func ExamOverride(action Action) (Action, bool) {
	override, found := examOverrides[action]
	return override, found
}

// IsExamOverride reports whether the action lets someone act on an exam they do
// not manage.
func IsExamOverride(action Action) bool {
	for _, override := range examOverrides {
		if action == override {
			return true
		}
	}
	return false
}

// ActionDefinition says which resources an action accepts and which role
// scopes may grant it. The registry is closed on purpose: an unknown
// permission stored on a role may survive a downgrade, but it authorizes
// nothing until the registry knows it.
//
// A new action also decides whether holding it opens a management area of
// the product: see ExamManagementAreaActions and AdministrationAreaActions.
// Area groups actions for role editing and does not decide that.
type ActionDefinition struct {
	Action    Action
	Area      ActionArea
	AuditKind AuditKind
	// EventOnly records outcomes that cannot be authorized or granted.
	EventOnly                 bool
	ResourceType              ResourceType
	CompatibleResourceTypes   []ResourceType
	InheritInstitutionScope   bool
	InheritAcademicUnitScopes bool
	// RelationshipOnly marks a capability established from current domain
	// state; no role or personal access token scope can ever grant it.
	RelationshipOnly bool
	// PersonalAccessTokenForbidden keeps sensitive administration behind an
	// interactive session, though roles may still grant it.
	PersonalAccessTokenForbidden bool
	// SystemAdministratorOnly keeps the action in the protected built-in role;
	// custom roles and token scopes cannot delegate it.
	SystemAdministratorOnly bool
	// AcademicAudit admits the action's events to academic_audit.view.
	AcademicAudit bool
}

// AcceptsResource reports whether the action may authorize resourceType,
// either its own target or an owning scope used for a create or a bounded
// collection.
func (d ActionDefinition) AcceptsResource(resourceType ResourceType) bool {
	return d.ResourceType == resourceType || slices.Contains(d.CompatibleResourceTypes, resourceType)
}

// SupportsRoleScope reports whether a role binding at scopeType can grant the
// action. It differs from AcceptsResource: a binding at an academic unit may
// grant an action on a descendant exam, sitting, submission, programme or
// class.
func (d ActionDefinition) SupportsRoleScope(scopeType RoleScopeType) bool {
	switch scopeType {
	case RoleScopeInstitution:
		return d.InheritInstitutionScope
	case RoleScopeAcademicUnit:
		return d.InheritAcademicUnitScopes
	case RoleScopeClass:
		return d.AcceptsResource(ResourceClass)
	default:
		return false
	}
}

func settingsActionDefinition(action Action, kind AuditKind) ActionDefinition {
	return ActionDefinition{
		Action: action, Area: ActionAreaOperations, AuditKind: kind,
		ResourceType: ResourceInstitution, InheritInstitutionScope: true,
		PersonalAccessTokenForbidden: true, SystemAdministratorOnly: true,
	}
}

var actionDefinitions = map[Action]ActionDefinition{
	ActionSystemActivityView: {
		Action:                       ActionSystemActivityView,
		Area:                         ActionAreaOperations,
		AuditKind:                    AuditKindRead,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionSettingsView:                 settingsActionDefinition(ActionSettingsView, AuditKindRead),
	ActionServerSettingsManage:         settingsActionDefinition(ActionServerSettingsManage, AuditKindChange),
	ActionMetricsSettingsManage:        settingsActionDefinition(ActionMetricsSettingsManage, AuditKindChange),
	ActionTracingSettingsManage:        settingsActionDefinition(ActionTracingSettingsManage, AuditKindChange),
	ActionDatabaseSettingsManage:       settingsActionDefinition(ActionDatabaseSettingsManage, AuditKindChange),
	ActionCacheSettingsManage:          settingsActionDefinition(ActionCacheSettingsManage, AuditKindChange),
	ActionClusterSettingsManage:        settingsActionDefinition(ActionClusterSettingsManage, AuditKindChange),
	ActionMailSettingsManage:           settingsActionDefinition(ActionMailSettingsManage, AuditKindChange),
	ActionFileStorageSettingsManage:    settingsActionDefinition(ActionFileStorageSettingsManage, AuditKindChange),
	ActionFileContentSettingsManage:    settingsActionDefinition(ActionFileContentSettingsManage, AuditKindChange),
	ActionAuthenticationSettingsManage: settingsActionDefinition(ActionAuthenticationSettingsManage, AuditKindChange),
	ActionLocalizationSettingsManage:   settingsActionDefinition(ActionLocalizationSettingsManage, AuditKindChange),
	ActionLogSettingsManage:            settingsActionDefinition(ActionLogSettingsManage, AuditKindChange),
	ActionExecutionSettingsManage:      settingsActionDefinition(ActionExecutionSettingsManage, AuditKindChange),
	ActionAssistantSettingsManage:      settingsActionDefinition(ActionAssistantSettingsManage, AuditKindChange),
	ActionPluginsSettingsManage:        settingsActionDefinition(ActionPluginsSettingsManage, AuditKindChange),
	ActionInstitutionManage: {
		AuditKind:               AuditKindChange,
		Area:                    ActionAreaStructure,
		Action:                  ActionInstitutionManage,
		ResourceType:            ResourceInstitution,
		InheritInstitutionScope: true,
	},
	ActionRoleManage: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaAccess,
		Action:                       ActionRoleManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionRoleView: {
		AuditKind:                    AuditKindRead,
		Area:                         ActionAreaAccess,
		Action:                       ActionRoleView,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionRoleBindingView: {
		AuditKind:                    AuditKindRead,
		Area:                         ActionAreaAccess,
		Action:                       ActionRoleBindingView,
		ResourceType:                 ResourceInstitution,
		CompatibleResourceTypes:      []ResourceType{ResourceAcademicUnit, ResourceClass},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
		AcademicAudit:                true,
	},
	ActionRoleBindingManage: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaAccess,
		Action:                       ActionRoleBindingManage,
		ResourceType:                 ResourceInstitution,
		CompatibleResourceTypes:      []ResourceType{ResourceAcademicUnit, ResourceClass},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
		AcademicAudit:                true,
	},
	ActionAuditView: {
		AuditKind:               AuditKindRead,
		Area:                    ActionAreaRecords,
		Action:                  ActionAuditView,
		ResourceType:            ResourceInstitution,
		InheritInstitutionScope: true,
	},
	ActionAcademicAuditView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaRecords,
		Action:                    ActionAcademicAuditView,
		ResourceType:              ResourceAcademicUnit,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionUserView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaPeople,
		Action:                    ActionUserView,
		ResourceType:              ResourceUser,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionUserManage: {
		AuditKind:               AuditKindChange,
		Area:                    ActionAreaPeople,
		Action:                  ActionUserManage,
		ResourceType:            ResourceUser,
		InheritInstitutionScope: true,
	},
	ActionUserProfilePictureManage: {
		AuditKind:               AuditKindChange,
		Area:                    ActionAreaPeople,
		Action:                  ActionUserProfilePictureManage,
		ResourceType:            ResourceUser,
		InheritInstitutionScope: true,
	},
	ActionSessionView: {
		AuditKind:               AuditKindRead,
		Area:                    ActionAreaPeople,
		Action:                  ActionSessionView,
		ResourceType:            ResourceUser,
		InheritInstitutionScope: true,
	},
	ActionSessionManage: {
		AuditKind:               AuditKindChange,
		Area:                    ActionAreaPeople,
		Action:                  ActionSessionManage,
		ResourceType:            ResourceUser,
		InheritInstitutionScope: true,
	},
	ActionDesktopRegistrationRevoke: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionDesktopRegistrationRevoke,
		ResourceType:                 ResourceUser,
		RelationshipOnly:             true,
		PersonalAccessTokenForbidden: true,
	},
	ActionJobView: {
		AuditKind:               AuditKindRead,
		Area:                    ActionAreaOperations,
		Action:                  ActionJobView,
		ResourceType:            ResourceInstitution,
		InheritInstitutionScope: true,
	},
	ActionJobManage: {
		AuditKind:               AuditKindChange,
		Area:                    ActionAreaOperations,
		Action:                  ActionJobManage,
		ResourceType:            ResourceInstitution,
		InheritInstitutionScope: true,
	},
	ActionMailView: {
		AuditKind:               AuditKindRead,
		Area:                    ActionAreaOperations,
		Action:                  ActionMailView,
		ResourceType:            ResourceInstitution,
		InheritInstitutionScope: true,
	},
	ActionMailManage: {
		AuditKind:               AuditKindChange,
		Area:                    ActionAreaOperations,
		Action:                  ActionMailManage,
		ResourceType:            ResourceInstitution,
		InheritInstitutionScope: true,
	},
	ActionMailRekey: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaOperations,
		Action:                       ActionMailRekey,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionMFARekey: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaOperations,
		Action:                       ActionMFARekey,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionExamCreate: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaExams,
		Action:                    ActionExamCreate,
		ResourceType:              ResourceAcademicUnit,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamCreateOverride: {
		AuditKind:                 AuditKindChange,
		Action:                    ActionExamCreateOverride,
		ResourceType:              ResourceAcademicUnit,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaExams,
		Action:                    ActionExamView,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamViewOverride: {
		AuditKind:                 AuditKindRead,
		Action:                    ActionExamViewOverride,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaExams,
		Action:                    ActionExamManage,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamManageOverride: {
		AuditKind:                 AuditKindChange,
		Action:                    ActionExamManageOverride,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamPublish: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaExams,
		Action:                    ActionExamPublish,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamPublishOverride: {
		AuditKind:                 AuditKindChange,
		Action:                    ActionExamPublishOverride,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamSittingCreate: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaSittings,
		Action:                    ActionExamSittingCreate,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamSittingCreateOverride: {
		AuditKind:                 AuditKindChange,
		Action:                    ActionExamSittingCreateOverride,
		ResourceType:              ResourceExam,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamSittingView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaSittings,
		Action:                    ActionExamSittingView,
		ResourceType:              ResourceExamSitting,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamSittingViewOverride: {
		AuditKind:                 AuditKindRead,
		Action:                    ActionExamSittingViewOverride,
		ResourceType:              ResourceExamSitting,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamSittingManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaSittings,
		Action:                    ActionExamSittingManage,
		ResourceType:              ResourceExamSitting,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamSittingManageOverride: {
		AuditKind:                 AuditKindChange,
		Action:                    ActionExamSittingManageOverride,
		ResourceType:              ResourceExamSitting,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamSittingParticipate: {
		AuditKind:        AuditKindChange,
		Action:           ActionExamSittingParticipate,
		ResourceType:     ResourceExamSitting,
		RelationshipOnly: true,
	},
	ActionExamAttemptBrowserActivityView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaSittings,
		Action:                    ActionExamAttemptBrowserActivityView,
		ResourceType:              ResourceExamSitting,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},

	ActionSubmissionView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaSubmissions,
		Action:                    ActionSubmissionView,
		ResourceType:              ResourceSubmission,
		CompatibleResourceTypes:   []ResourceType{ResourceExamSitting},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionSubmissionViewOverride: {
		AuditKind:                 AuditKindRead,
		Action:                    ActionSubmissionViewOverride,
		ResourceType:              ResourceSubmission,
		CompatibleResourceTypes:   []ResourceType{ResourceExamSitting},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionSubmissionReview: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaSubmissions,
		Action:                    ActionSubmissionReview,
		ResourceType:              ResourceSubmission,
		CompatibleResourceTypes:   []ResourceType{ResourceExamSitting},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionSubmissionReviewOverride: {
		AuditKind:                 AuditKindChange,
		Action:                    ActionSubmissionReviewOverride,
		ResourceType:              ResourceSubmission,
		CompatibleResourceTypes:   []ResourceType{ResourceExamSitting},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionSubmissionRelease: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaSubmissions,
		Action:                    ActionSubmissionRelease,
		ResourceType:              ResourceSubmission,
		CompatibleResourceTypes:   []ResourceType{ResourceExamSitting},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionSubmissionReleaseOverride: {
		AuditKind:                 AuditKindChange,
		Action:                    ActionSubmissionReleaseOverride,
		ResourceType:              ResourceSubmission,
		CompatibleResourceTypes:   []ResourceType{ResourceExamSitting},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
	},
	ActionExamRecordsComplete: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaRecords,
		Action:                       ActionExamRecordsComplete,
		ResourceType:                 ResourceExam,
		CompatibleResourceTypes:      []ResourceType{ResourceExamSitting, ResourceSubmission},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
	},
	ActionExamRecordsCompleteOverride: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionExamRecordsCompleteOverride,
		ResourceType:                 ResourceExam,
		CompatibleResourceTypes:      []ResourceType{ResourceExamSitting, ResourceSubmission},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
	},
	ActionExamRecordsExport: {
		AuditKind:                    AuditKindRead,
		Area:                         ActionAreaRecords,
		Action:                       ActionExamRecordsExport,
		ResourceType:                 ResourceExam,
		CompatibleResourceTypes:      []ResourceType{ResourceExamSitting, ResourceSubmission},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
	},
	ActionExamRecordsExportOverride: {
		AuditKind:                    AuditKindRead,
		Action:                       ActionExamRecordsExportOverride,
		ResourceType:                 ResourceExam,
		CompatibleResourceTypes:      []ResourceType{ResourceExamSitting, ResourceSubmission},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
	},
	ActionExamRecordsHold: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaRecords,
		Action:                       ActionExamRecordsHold,
		ResourceType:                 ResourceExam,
		CompatibleResourceTypes:      []ResourceType{ResourceExamSitting, ResourceSubmission},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
	},
	ActionExamRecordsHoldOverride: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionExamRecordsHoldOverride,
		ResourceType:                 ResourceExam,
		CompatibleResourceTypes:      []ResourceType{ResourceExamSitting, ResourceSubmission},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
	},
	ActionRetentionHoldRelease: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionRetentionHoldRelease,
		ResourceType:                 ResourceExam,
		CompatibleResourceTypes:      []ResourceType{ResourceExamSitting, ResourceSubmission},
		InheritInstitutionScope:      true,
		InheritAcademicUnitScopes:    true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionAcademicUnitView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaStructure,
		Action:                    ActionAcademicUnitView,
		ResourceType:              ResourceAcademicUnit,
		CompatibleResourceTypes:   []ResourceType{ResourceInstitution},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionAcademicUnitManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionAcademicUnitManage,
		ResourceType:              ResourceAcademicUnit,
		CompatibleResourceTypes:   []ResourceType{ResourceInstitution},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionAcademicUnitMembersView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaStructure,
		Action:                    ActionAcademicUnitMembersView,
		ResourceType:              ResourceAcademicUnit,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionAcademicUnitMembersManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionAcademicUnitMembersManage,
		ResourceType:              ResourceAcademicUnit,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionAcademicPeriodView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaStructure,
		Action:                    ActionAcademicPeriodView,
		ResourceType:              ResourceAcademicPeriod,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionAcademicPeriodManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionAcademicPeriodManage,
		ResourceType:              ResourceAcademicPeriod,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionProgrammeView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaStructure,
		Action:                    ActionProgrammeView,
		ResourceType:              ResourceProgramme,
		CompatibleResourceTypes:   []ResourceType{ResourceAcademicUnit},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionProgrammeManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionProgrammeManage,
		ResourceType:              ResourceProgramme,
		CompatibleResourceTypes:   []ResourceType{ResourceAcademicUnit},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionProgrammeLevelView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaStructure,
		Action:                    ActionProgrammeLevelView,
		ResourceType:              ResourceProgrammeLevel,
		CompatibleResourceTypes:   []ResourceType{ResourceProgramme},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionProgrammeLevelManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionProgrammeLevelManage,
		ResourceType:              ResourceProgrammeLevel,
		CompatibleResourceTypes:   []ResourceType{ResourceProgramme},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionClassView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaStructure,
		Action:                    ActionClassView,
		ResourceType:              ResourceClass,
		CompatibleResourceTypes:   []ResourceType{ResourceProgrammeLevel, ResourceAcademicUnit},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionClassManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionClassManage,
		ResourceType:              ResourceClass,
		CompatibleResourceTypes:   []ResourceType{ResourceProgrammeLevel},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	// Holding class.members.view also lets the holder see those members'
	// profiles: access.Authorizer folds it into the user visibility scope.
	ActionClassMembersView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaStructure,
		Action:                    ActionClassMembersView,
		ResourceType:              ResourceClass,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionClassMembersManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionClassMembersManage,
		ResourceType:              ResourceClass,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionAcademicProgressionManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaStructure,
		Action:                    ActionAcademicProgressionManage,
		ResourceType:              ResourceClass,
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionAccessPolicyView: {
		AuditKind:                    AuditKindRead,
		Area:                         ActionAreaAccess,
		Action:                       ActionAccessPolicyView,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionAccessPolicyManage: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaAccess,
		Action:                       ActionAccessPolicyManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionRetentionPolicyView: {
		AuditKind:                    AuditKindRead,
		Area:                         ActionAreaRecords,
		Action:                       ActionRetentionPolicyView,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionRetentionPolicyManage: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionRetentionPolicyManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionRetentionCleanupManage: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionRetentionCleanupManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionUserMFAReset: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionUserMFAReset,
		ResourceType:                 ResourceUser,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionDesktopCompatibilityPolicyManage: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionDesktopCompatibilityPolicyManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionPluginManage: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionPluginManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionEnvironmentProfileManage: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionEnvironmentProfileManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionAssistantProfileManage: {
		AuditKind:                    AuditKindChange,
		Action:                       ActionAssistantProfileManage,
		ResourceType:                 ResourceInstitution,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
		SystemAdministratorOnly:      true,
	},
	ActionInvitationView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaPeople,
		Action:                    ActionInvitationView,
		ResourceType:              ResourceInstitution,
		CompatibleResourceTypes:   []ResourceType{ResourceAcademicUnit, ResourceClass},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionInvitationCreate: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaPeople,
		Action:                    ActionInvitationCreate,
		ResourceType:              ResourceInstitution,
		CompatibleResourceTypes:   []ResourceType{ResourceAcademicUnit, ResourceClass},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionInvitationManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaPeople,
		Action:                    ActionInvitationManage,
		ResourceType:              ResourceInstitution,
		CompatibleResourceTypes:   []ResourceType{ResourceAcademicUnit, ResourceClass},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionOnboardingBatchView: {
		AuditKind:                 AuditKindRead,
		Area:                      ActionAreaPeople,
		Action:                    ActionOnboardingBatchView,
		ResourceType:              ResourceInstitution,
		CompatibleResourceTypes:   []ResourceType{ResourceAcademicUnit, ResourceClass},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionOnboardingBatchManage: {
		AuditKind:                 AuditKindChange,
		Area:                      ActionAreaPeople,
		Action:                    ActionOnboardingBatchManage,
		ResourceType:              ResourceInstitution,
		CompatibleResourceTypes:   []ResourceType{ResourceAcademicUnit, ResourceClass},
		InheritInstitutionScope:   true,
		InheritAcademicUnitScopes: true,
		AcademicAudit:             true,
	},
	ActionExternalIdentityManage: {
		AuditKind:                    AuditKindChange,
		Area:                         ActionAreaPeople,
		Action:                       ActionExternalIdentityManage,
		ResourceType:                 ResourceUser,
		InheritInstitutionScope:      true,
		PersonalAccessTokenForbidden: true,
	},
	ActionAuthenticationLogin:                     {Action: ActionAuthenticationLogin, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationExternalLogin:             {Action: ActionAuthenticationExternalLogin, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationExternalProvision:         {Action: ActionAuthenticationExternalProvision, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationPublicRegistration:        {Action: ActionAuthenticationPublicRegistration, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationReauthenticate:            {Action: ActionAuthenticationReauthenticate, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationDesktopAuthorization:      {Action: ActionAuthenticationDesktopAuthorization, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationDesktopSessionIssue:       {Action: ActionAuthenticationDesktopSessionIssue, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationEmailVerificationRequest:  {Action: ActionAuthenticationEmailVerificationRequest, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationEmailVerificationComplete: {Action: ActionAuthenticationEmailVerificationComplete, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationPasswordResetRequest:      {Action: ActionAuthenticationPasswordResetRequest, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationPasswordResetComplete:     {Action: ActionAuthenticationPasswordResetComplete, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationEmailChangeUndo:           {Action: ActionAuthenticationEmailChangeUndo, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationAdministratorRecovery:     {Action: ActionAuthenticationAdministratorRecovery, AuditKind: AuditKindChange, EventOnly: true},
	ActionAuthenticationAdministratorMFAReset:     {Action: ActionAuthenticationAdministratorMFAReset, AuditKind: AuditKindChange, EventOnly: true},
	ActionConfigurationChange:                     {Action: ActionConfigurationChange, AuditKind: AuditKindChange, EventOnly: true},
	ActionInstallationBootstrap:                   {Action: ActionInstallationBootstrap, AuditKind: AuditKindChange, EventOnly: true},
	ActionRoleSystemAdminReconcile:                {Action: ActionRoleSystemAdminReconcile, AuditKind: AuditKindChange, EventOnly: true},
	ActionInvitationAccept:                        {Action: ActionInvitationAccept, AuditKind: AuditKindChange, EventOnly: true},
	ActionUserSearch:                              {Action: ActionUserSearch, AuditKind: AuditKindRead, EventOnly: true, AcademicAudit: true},
	ActionSearch:                                  {Action: ActionSearch, AuditKind: AuditKindRead, EventOnly: true},
	ActionUserSettingsReplace:                     {Action: ActionUserSettingsReplace, AuditKind: AuditKindChange, EventOnly: true},
	ActionDesktopRegistrationRename:               {Action: ActionDesktopRegistrationRename, AuditKind: AuditKindChange, EventOnly: true},
	ActionPersonalAccessTokenCreate:               {Action: ActionPersonalAccessTokenCreate, AuditKind: AuditKindChange, EventOnly: true},
	ActionPersonalAccessTokenEnable:               {Action: ActionPersonalAccessTokenEnable, AuditKind: AuditKindChange, EventOnly: true},
	ActionPersonalAccessTokenDisable:              {Action: ActionPersonalAccessTokenDisable, AuditKind: AuditKindChange, EventOnly: true},
	ActionPersonalAccessTokenRevoke:               {Action: ActionPersonalAccessTokenRevoke, AuditKind: AuditKindChange, EventOnly: true},
	ActionMFASetup:                                {Action: ActionMFASetup, AuditKind: AuditKindChange, EventOnly: true},
	ActionMFAActivate:                             {Action: ActionMFAActivate, AuditKind: AuditKindChange, EventOnly: true},
	ActionMFAChallenge:                            {Action: ActionMFAChallenge, AuditKind: AuditKindChange, EventOnly: true},
	ActionMFARecoveryCodesRegenerate:              {Action: ActionMFARecoveryCodesRegenerate, AuditKind: AuditKindChange, EventOnly: true},
	ActionMFADisable:                              {Action: ActionMFADisable, AuditKind: AuditKindChange, EventOnly: true},
}

// ExamManagementAreaActions are the actions whose grant opens exam
// management for the holder, along with the scopes it lists.
func ExamManagementAreaActions() []Action {
	return []Action{
		ActionExamCreate,
		ActionExamView,
		ActionExamManage,
		ActionExamPublish,
		ActionExamSittingCreate,
		ActionExamSittingView,
		ActionExamSittingManage,
		ActionSubmissionView,
	}
}

// AdministrationAreaActions are the actions whose grant opens administration
// for the holder, along with the scopes it lists.
func AdministrationAreaActions() []Action {
	return []Action{
		ActionInstitutionManage,
		ActionRoleManage,
		ActionAuditView,
		ActionAcademicAuditView,
		ActionUserView,
		ActionUserManage,
		ActionJobView,
		ActionJobManage,
		ActionMailView,
		ActionMailManage,
		ActionAcademicUnitView,
		ActionAcademicUnitManage,
		ActionAcademicUnitMembersView,
		ActionAcademicUnitMembersManage,
		ActionAcademicPeriodView,
		ActionAcademicPeriodManage,
		ActionProgrammeView,
		ActionProgrammeManage,
		ActionProgrammeLevelView,
		ActionProgrammeLevelManage,
		ActionClassView,
		ActionClassManage,
		ActionClassMembersView,
		ActionClassMembersManage,
		ActionAcademicProgressionManage,
	}
}

func DefinitionForAction(action Action) (ActionDefinition, bool) {
	definition, ok := actionDefinitions[action]
	if definition.EventOnly {
		return ActionDefinition{}, false
	}
	return definition, ok
}

// AllActions returns, in stable order, every action of the protected system
// administrator role: system-administrator-only actions included,
// relationship-only ones excluded.
func AllActions() []string {
	actions := make([]string, 0, len(actionDefinitions))
	for action, definition := range actionDefinitions {
		if definition.RelationshipOnly || definition.EventOnly {
			continue
		}
		actions = append(actions, string(action))
	}
	sort.Strings(actions)
	return actions
}

// IsSystemAdministratorAction reports whether action belongs to the protected
// built-in role, which excludes relationship-only capabilities.
func IsSystemAdministratorAction(action string) bool {
	definition, ok := DefinitionForAction(Action(action))
	return ok && !definition.RelationshipOnly
}

func IsKnownAction(action string) bool {
	_, ok := DefinitionForAction(Action(action))
	return ok
}

// IsGrantableAction reports whether action may appear in a role or token
// scope. Relationship-only capabilities are known but never transferable.
func IsGrantableAction(action string) bool {
	definition, ok := DefinitionForAction(Action(action))
	return ok && !definition.RelationshipOnly && !definition.SystemAdministratorOnly
}

// IsPersonalAccessTokenAction reports whether a role-grantable action may also
// appear in a personal access token's ceiling.
func IsPersonalAccessTokenAction(action string) bool {
	definition, ok := DefinitionForAction(Action(action))
	return ok &&
		!definition.RelationshipOnly &&
		!definition.SystemAdministratorOnly &&
		!definition.PersonalAccessTokenForbidden
}

// PersonalAccessTokenActions returns, in stable order, every action a personal
// access token scope may hold.
func PersonalAccessTokenActions() []string {
	actions := make([]string, 0, len(actionDefinitions))
	for action := range actionDefinitions {
		if IsPersonalAccessTokenAction(string(action)) {
			actions = append(actions, string(action))
		}
	}
	sort.Strings(actions)
	return actions
}

// ResourceTypes returns, in stable order, the action's own resource type and
// each compatible owning scope.
func (d ActionDefinition) ResourceTypes() []ResourceType {
	types := append([]ResourceType{d.ResourceType}, d.CompatibleResourceTypes...)
	slices.Sort(types)
	return slices.Compact(types)
}

// Validate checks that the resource has a known type and a valid opaque ID.
func (r Resource) Validate() error {
	const where = "Resource.Validate"
	if !IsValidOpaqueID(r.ID) {
		return invalidModelError(where, "resource", "id", "must be a valid identifier", "")
	}
	if !slices.Contains(resourceTypes, r.Type) {
		return invalidModelError(where, "resource", "type", "has an unknown value", "id="+r.ID)
	}
	return nil
}
