// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package timerlayer

// aggregateName defines the reviewed grouping for Store metrics. The layer
// generator derives methodName values from the Store contracts.
type aggregateName string
type methodName string

const (
	aggregateStore                      aggregateName = "store"
	aggregateAcademicPeriod             aggregateName = "academic_period"
	aggregateAcademicUnit               aggregateName = "academic_unit"
	aggregateAcademicUnitMember         aggregateName = "academic_unit_member"
	aggregateAffiliation                aggregateName = "affiliation"
	aggregateAccessPolicy               aggregateName = "access_policy"
	aggregateAudit                      aggregateName = "audit"
	aggregateClass                      aggregateName = "class"
	aggregateClassMember                aggregateName = "class_member"
	aggregateClusterDiscovery           aggregateName = "cluster_discovery"
	aggregateCommandOutcome             aggregateName = "command_outcome"
	aggregateSearch                     aggregateName = "search"
	aggregateRecentItem                 aggregateName = "recent_item"
	aggregateBrowserAuthentication      aggregateName = "browser_authentication"
	aggregateDesktopCompatibilityPolicy aggregateName = "desktop_compatibility_policy"
	aggregatePluginSettings             aggregateName = "plugin_settings"
	aggregateEnvironmentProfile         aggregateName = "environment_profile"
	aggregateAssistantProfile           aggregateName = "assistant_profile"
	aggregateAttemptEnvironment         aggregateName = "attempt_environment"
	aggregateAttemptRuntimeLease        aggregateName = "attempt_runtime_lease"
	aggregateRetentionPolicy            aggregateName = "retention_policy"
	aggregateRetention                  aggregateName = "retention"
	aggregateExamExport                 aggregateName = "exam_export"
	aggregateAuditExport                aggregateName = "audit_export"
	aggregateDesktopRegistration        aggregateName = "desktop_registration"
	aggregateDomainEvent                aggregateName = "domain_event"
	aggregateNotification               aggregateName = "notification"
	aggregateExternalIdentity           aggregateName = "external_identity"
	aggregateExternalLoginState         aggregateName = "external_login_state"
	aggregateExamAuthoring              aggregateName = "exam_authoring"
	aggregateExamRevision               aggregateName = "exam_revision"
	aggregateExamSitting                aggregateName = "exam_sitting"
	aggregateExamAttempt                aggregateName = "exam_attempt"
	aggregateExamFocusLoss              aggregateName = "exam_focus_loss"
	aggregateSecurityPreflight          aggregateName = "security_preflight"
	aggregateNativeDelivery             aggregateName = "native_delivery"
	aggregateBrowserDelivery            aggregateName = "browser_delivery"
	aggregateDeliveryBudget             aggregateName = "delivery_budget"
	aggregateExamAttemptWorkspace       aggregateName = "exam_attempt_workspace"
	aggregateExamSubmission             aggregateName = "exam_submission"
	aggregateExamIntegrityReview        aggregateName = "exam_integrity_review"
	aggregateExamRecords                aggregateName = "exam_records"
	aggregateExamResource               aggregateName = "exam_resource"
	aggregateExamCorrection             aggregateName = "exam_correction"
	aggregateExamStarterWorkspace       aggregateName = "exam_starter_workspace"
	aggregateFile                       aggregateName = "file"
	aggregateInstallation               aggregateName = "installation"
	aggregateInstitution                aggregateName = "institution"
	aggregateSystemActivity             aggregateName = "system_activity"
	aggregateSettings                   aggregateName = "settings"
	aggregateInvitation                 aggregateName = "invitation"
	aggregateOnboardingImport           aggregateName = "onboarding_import"
	aggregateJob                        aggregateName = "job"
	aggregateMail                       aggregateName = "mail"
	aggregateMFA                        aggregateName = "mfa"
	aggregatePasswordCredential         aggregateName = "password_credential"
	aggregatePersonalAccessToken        aggregateName = "personal_access_token"
	aggregateProgramme                  aggregateName = "programme"
	aggregateProgrammeLevel             aggregateName = "programme_level"
	aggregateRole                       aggregateName = "role"
	aggregateRoleBinding                aggregateName = "role_binding"
	aggregateServingNodeLease           aggregateName = "serving_node_lease"
	aggregateSession                    aggregateName = "session"
	aggregateSessionCredential          aggregateName = "session_credential"
	aggregateUser                       aggregateName = "user"
	aggregateUserSettings               aggregateName = "user_settings"
	aggregateUserToken                  aggregateName = "user_token"
)

const aggregateAssistantTranscript aggregateName = "assistant_transcript"

func storeOperation(aggregate aggregateName, method methodName) Operation {
	return Operation{name: string(aggregate) + "." + string(method)}
}
