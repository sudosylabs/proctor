// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package main

type idSpec struct {
	typeName           string
	fieldName          string
	constructorSubject string
}

// entityIDs drives the generated ID functions. The type declarations stay
// handwritten in model/id.go so adding an ID remains a deliberate choice.
var entityIDs = []idSpec{
	{typeName: "InstitutionID", fieldName: "institution_id", constructorSubject: "institution"},
	{typeName: "AccessPolicyID", fieldName: "access_policy_id", constructorSubject: "access-policy"},
	{typeName: "AcademicUnitID", fieldName: "academic_unit_id", constructorSubject: "academic-unit"},
	{typeName: "ProgrammeID", fieldName: "programme_id", constructorSubject: "programme"},
	{typeName: "ProgrammeLevelID", fieldName: "programme_level_id", constructorSubject: "programme-level"},
	{typeName: "ClassID", fieldName: "class_id", constructorSubject: "class"},
	{typeName: "AcademicPeriodID", fieldName: "academic_period_id", constructorSubject: "academic-period"},
	{typeName: "ExamID", fieldName: "exam_id", constructorSubject: "exam"},
	{typeName: "ExamRevisionID", fieldName: "exam_revision_id", constructorSubject: "exam-revision"},
	{typeName: "ExamSittingID", fieldName: "exam_sitting_id", constructorSubject: "exam-sitting"},
	{typeName: "ExamResourceID", fieldName: "exam_resource_id", constructorSubject: "exam-resource"},
	{
		typeName:           "ExamCorrectionResourceStageID",
		fieldName:          "exam_correction_resource_stage_id",
		constructorSubject: "exam-correction-resource-stage",
	},
	{typeName: "ExamAttemptID", fieldName: "exam_attempt_id", constructorSubject: "exam-attempt"},
	{typeName: "ExamAttemptWorkspaceID", fieldName: "exam_attempt_workspace_id", constructorSubject: "exam-attempt-workspace"},
	{typeName: "SubmissionID", fieldName: "submission_id", constructorSubject: "submission"},
	{typeName: "RetentionHoldID", fieldName: "retention_hold_id", constructorSubject: "retention hold"},
	{typeName: "RetentionPreviewID", fieldName: "retention_preview_id", constructorSubject: "retention preview"},
	{typeName: "RetentionRetirementID", fieldName: "retention_retirement_id", constructorSubject: "retention retirement"},
	{typeName: "ExamExportID", fieldName: "exam_export_id", constructorSubject: "examination export"},
	{typeName: "AuditExportID", fieldName: "audit_export_id", constructorSubject: "audit export"},
	{typeName: "AttemptParticipationID", fieldName: "attempt_participation_id", constructorSubject: "attempt-participation"},
	{typeName: "AttemptConnectionID", fieldName: "attempt_connection_id", constructorSubject: "attempt-connection"},
	{typeName: "AssistantProfileID", fieldName: "assistant_profile_id", constructorSubject: "assistant-profile"},
	{typeName: "AssistantConversationID", fieldName: "assistant_conversation_id", constructorSubject: "assistant-conversation"},
	{typeName: "AssistantTurnID", fieldName: "assistant_turn_id", constructorSubject: "assistant-turn"},
	{typeName: "AssistantCallID", fieldName: "assistant_call_id", constructorSubject: "assistant-call"},
	{typeName: "EnvironmentProfileID", fieldName: "environment_profile_id", constructorSubject: "environment-profile"},
	{typeName: "FocusLossSignalID", fieldName: "focus_loss_signal_id", constructorSubject: "focus-loss-signal"},
	{typeName: "IntegrityEvidenceID", fieldName: "integrity_evidence_id", constructorSubject: "integrity-evidence"},
	{typeName: "IntegrityFlagID", fieldName: "integrity_flag_id", constructorSubject: "integrity-flag"},
	{typeName: "IntegrityReviewDecisionID", fieldName: "integrity_review_decision_id", constructorSubject: "integrity-review-decision"},
	{typeName: "SubmissionReviewID", fieldName: "submission_review_id", constructorSubject: "submission-review"},
	{typeName: "IntegrityDiscrepancyID", fieldName: "integrity_discrepancy_id", constructorSubject: "integrity-discrepancy"},
	{typeName: "AttemptSuspensionID", fieldName: "attempt_suspension_id", constructorSubject: "attempt-suspension"},
	{typeName: "ScreenClipID", fieldName: "screen_clip_id", constructorSubject: "screen-clip"},
	{typeName: "HelpRequestID", fieldName: "help_request_id", constructorSubject: "help-request"},
	{typeName: "AttemptWorkspaceEntryID", fieldName: "attempt_workspace_entry_id", constructorSubject: "attempt-workspace-entry"},
	{typeName: "AttemptWorkspaceObjectID", fieldName: "attempt_workspace_object_id", constructorSubject: "attempt-workspace-object"},
	{typeName: "StarterWorkspaceEntryID", fieldName: "starter_workspace_entry_id", constructorSubject: "starter-workspace-entry"},
	{typeName: "StarterWorkspaceObjectID", fieldName: "starter_workspace_object_id", constructorSubject: "starter-workspace-object"},
	{typeName: "UserID", fieldName: "user_id", constructorSubject: "user"},
	{typeName: "SessionID", fieldName: "session_id", constructorSubject: "session"},
	{typeName: "DesktopRegistrationID", fieldName: "desktop_registration_id", constructorSubject: "desktop-registration"},
	{typeName: "SessionCredentialID", fieldName: "session_credential_id", constructorSubject: "session-credential"},
	{typeName: "RoleID", fieldName: "role_id", constructorSubject: "role"},
	{typeName: "RoleBindingID", fieldName: "role_binding_id", constructorSubject: "role-binding"},
	{typeName: "AffiliationID", fieldName: "affiliation_id", constructorSubject: "affiliation"},
	{typeName: "AcademicUnitMemberID", fieldName: "academic_unit_member_id", constructorSubject: "academic-unit-member"},
	{typeName: "ClassMemberID", fieldName: "class_member_id", constructorSubject: "class-member"},
	{typeName: "ExternalIdentityID", fieldName: "external_identity_id", constructorSubject: "external-identity"},
	{typeName: "PasswordCredentialID", fieldName: "password_credential_id", constructorSubject: "password-credential"},
	{typeName: "PersonalAccessTokenID", fieldName: "personal_access_token_id", constructorSubject: "personal-access-token"},
	{
		typeName:           "PersonalAccessTokenPreparationID",
		fieldName:          "personal_access_token_preparation_id",
		constructorSubject: "personal-access-token-preparation",
	},
	{typeName: "UserTokenID", fieldName: "user_token_id", constructorSubject: "user-token"},
	{typeName: "InvitationID", fieldName: "invitation_id", constructorSubject: "invitation"},
	{typeName: "MFACredentialID", fieldName: "mfa_credential_id", constructorSubject: "MFA credential"},
	{typeName: "MFARecoveryCodeID", fieldName: "mfa_recovery_code_id", constructorSubject: "MFA recovery-code"},
	{typeName: "AuditEventID", fieldName: "audit_event_id", constructorSubject: "audit-event"},
	{typeName: "MailOccurrenceID", fieldName: "mail_occurrence_id", constructorSubject: "mail-occurrence"},
	{typeName: "MailDeliveryID", fieldName: "mail_delivery_id", constructorSubject: "mail-delivery"},
	{typeName: "DomainEventID", fieldName: "domain_event_id", constructorSubject: "domain-event"},
	{typeName: "NotificationID", fieldName: "notification_id", constructorSubject: "notification"},
	{typeName: "ExternalLoginStateID", fieldName: "external_login_state_id", constructorSubject: "external-login-state"},
	{typeName: "ExternalSecondFactorStateID", fieldName: "external_second_factor_state_id", constructorSubject: "external-second-factor-state"},
	{
		typeName:           "BrowserAuthenticationTransactionID",
		fieldName:          "browser_authentication_transaction_id",
		constructorSubject: "browser-authentication-transaction",
	},
	{typeName: "FileEntryID", fieldName: "file_entry_id", constructorSubject: "file-entry"},
	{typeName: "FileRevisionID", fieldName: "file_revision_id", constructorSubject: "file-revision"},
	{typeName: "FileRenditionID", fieldName: "file_rendition_id", constructorSubject: "file-rendition"},
	{typeName: "UploadLeaseID", fieldName: "upload_lease_id", constructorSubject: "upload-lease"},
	{
		typeName:           "AdministratorRecoveryRecordID",
		fieldName:          "administrator_recovery_record_id",
		constructorSubject: "administrator-recovery-record",
	},
}
