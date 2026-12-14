// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import "fmt"

// message is one kind of event the server sends. The list is closed: Publish
// refuses an undeclared name, and each key is an AsyncAPI message in
// server/asyncapi. Two audiences of the same fact may share a wire name with
// different keys, as the candidate's copy of a submission does.
type message struct {
	key  string
	name string
}

var (
	declaredMessages = map[string]message{}
	declaredNames    = map[string]bool{}
)

// declare panics on a repeated key, so the mistake fails before the server
// starts.
func declare(key, name string) message { return declareAudience(key, name, false) }

// declareExcludingSubject marks manager messages whose resource audience
// must exclude their subject. Candidate copies use an explicit user target.
func declareExcludingSubject(key, name string) message { return declareAudience(key, name, true) }

func declareAudience(key, name string, excludeSubject bool) message {
	if _, exists := declaredMessages[key]; exists {
		panic(fmt.Sprintf("realtime message %q is declared twice", key))
	}
	declared := message{key: key, name: name}
	declaredMessages[key] = declared
	declaredNames[name] = declaredNames[name] || excludeSubject
	return declared
}

func isDeclaredName(name string) bool {
	_, declared := declaredNames[name]
	return declared
}

var (
	settingsChangedMessage                    = declare("settings.changed", "settings.changed")
	accessPolicyChangedMessage                = declare("access_policy_changed", "access_policy_changed")
	desktopCompatibilityPolicyChangedMessage  = declare("desktop_compatibility_policy.changed", "desktop_compatibility_policy.changed")
	pluginSettingsChangedMessage              = declare("plugin_settings_changed", "plugin_settings_changed")
	academicUnitCreatedMessage                = declare("academic_unit_created", "academic_unit_created")
	academicUnitUpdatedMessage                = declare("academic_unit_updated", "academic_unit_updated")
	academicUnitArchivedMessage               = declare("academic_unit_archived", "academic_unit_archived")
	candidateExamActivityChangedMessage       = declare("candidate.exam_activity.changed", "candidate.exam_activity.changed")
	currentUserContextChangedMessage          = declare("current_user.context.changed", "current_user.context.changed")
	currentUserSessionsChangedMessage         = declare("current_user.sessions.changed", "current_user.sessions.changed")
	currentUserNotificationsChangedMessage    = declare("current_user.notifications.changed", "current_user.notifications.changed")
	invitationChangedMessage                  = declare("invitation.changed", "invitation.changed")
	userChangedMessage                        = declare("user.changed", "user.changed")
	classChangedMessage                       = declare("class.changed", "class.changed")
	academicPeriodChangedMessage              = declare("academic_period.changed", "academic_period.changed")
	roleChangedMessage                        = declare("role.changed", "role.changed")
	roleBindingChangedMessage                 = declare("role_binding.changed", "role_binding.changed")
	retentionChangedMessage                   = declare("retention.changed", "retention.changed")
	mailDeliveryChangedMessage                = declare("mail_delivery.changed", "mail_delivery.changed")
	jobChangedMessage                         = declare("job.changed", "job.changed")
	onboardingImportChangedMessage            = declare("onboarding_import.changed", "onboarding_import.changed")
	creatorOnboardingImportChangedMessage     = declare("onboarding_import.changed_for_creator", "onboarding_import.changed")
	managerSittingBoardChangedMessage         = declare("manager.sitting_board.changed", "manager.sitting_board.changed")
	userSettingsChangedMessage                = declare("user_settings_changed", "user_settings_changed")
	userProfilePictureChangedMessage          = declare("user_profile_picture_changed", "user_profile_picture_changed")
	examCreatedMessage                        = declare("exam_created", "exam_created")
	examDraftUpdatedMessage                   = declare("exam_draft_updated", "exam_draft_updated")
	examStarterWorkspaceChangedMessage        = declare("exam_starter_workspace_changed", "exam_starter_workspace_changed")
	examArchivedMessage                       = declare("exam_archived", "exam_archived")
	examUnarchivedMessage                     = declare("exam_unarchived", "exam_unarchived")
	examManagerChangedMessage                 = declare("exam_manager_changed", "exam_manager_changed")
	examOwnerTransferredMessage               = declare("exam_owner_transferred", "exam_owner_transferred")
	examRevisionPublishedMessage              = declare("exam_revision_published", "exam_revision_published")
	examSittingScheduledMessage               = declare("exam_sitting_scheduled", "exam_sitting_scheduled")
	examSittingScheduleUpdatedMessage         = declare("exam_sitting_schedule_updated", "exam_sitting_schedule_updated")
	examSittingCanceledMessage                = declare("exam_sitting_canceled", "exam_sitting_canceled")
	examSittingLifecycleChangedMessage        = declare("exam_sitting_lifecycle_changed", "exam_sitting_lifecycle_changed")
	candidateExamSittingLifecycleMessage      = declare("exam_sitting_lifecycle_changed_for_candidate", "exam_sitting_lifecycle_changed")
	examSittingContentCorrectedMessage        = declare("exam_sitting_content_corrected", "exam_sitting_content_corrected")
	candidateExamSittingCorrectionMessage     = declare("exam_sitting_content_corrected_for_candidate", "exam_sitting_content_corrected")
	examAttemptConnectionOpenedMessage        = declareExcludingSubject("exam_attempt_connection_opened", "exam_attempt_connection_opened")
	examAttemptConnectionClosedMessage        = declareExcludingSubject("exam_attempt_connection_closed", "exam_attempt_connection_closed")
	examAttemptSuspendedMessage               = declareExcludingSubject("exam_attempt_suspended", "exam_attempt_suspended")
	examAttemptReallowedMessage               = declareExcludingSubject("exam_attempt_reallowed", "exam_attempt_reallowed")
	examAttemptAccessSuspendedMessage         = declare("exam_attempt_access_suspended", "exam_attempt_access_suspended")
	examAttemptAccessReallowedMessage         = declare("exam_attempt_access_reallowed", "exam_attempt_access_reallowed")
	examAttemptWorkspaceChangedMessage        = declare("exam_attempt_workspace_changed", "exam_attempt_workspace_changed")
	examAttemptFocusWarningMessage            = declare("exam_attempt_focus_warning", "exam_attempt_focus_warning")
	examAttemptScreenClipsRequestedMessage    = declare("exam_attempt_screen_clips_requested", "exam_attempt_screen_clips_requested")
	examAttemptIntegrityFlaggedMessage        = declareExcludingSubject("exam_attempt_integrity_flagged", "exam_attempt_integrity_flagged")
	examAttemptHelpRequestedMessage           = declareExcludingSubject("exam_attempt_help_requested", "exam_attempt_help_requested")
	examAttemptHelpAnsweredMessage            = declareExcludingSubject("exam_attempt_help_answered", "exam_attempt_help_answered")
	candidateExamAttemptHelpAnsweredMessage   = declare("exam_attempt_help_answered_for_candidate", "exam_attempt_help_answered")
	examAttemptSubmittedMessage               = declareExcludingSubject("exam_attempt_submitted", "exam_attempt_submitted")
	candidateExamAttemptSubmittedMessage      = declare("exam_attempt_submitted_for_candidate", "exam_attempt_submitted")
	examAttemptAssistantTurnStartedMessage    = declare("exam_attempt_assistant_turn_started", "exam_attempt_assistant_turn_started")
	examAttemptAssistantTextDeltaMessage      = declare("exam_attempt_assistant_text_delta", "exam_attempt_assistant_text_delta")
	examAttemptAssistantToolCallMessage       = declare("exam_attempt_assistant_tool_call", "exam_attempt_assistant_tool_call")
	examAttemptAssistantApprovalMessage       = declare("exam_attempt_assistant_approval_requested", "exam_attempt_assistant_approval_requested")
	examAttemptAssistantTurnEndedMessage      = declare("exam_attempt_assistant_turn_ended", "exam_attempt_assistant_turn_ended")
	examAttemptAssistantUnavailableMessage    = declare("exam_attempt_assistant_unavailable", "exam_attempt_assistant_unavailable")
	examAttemptAssistantSessionStartedMessage = declare("exam_attempt_assistant_session_started", "exam_attempt_assistant_session_started")
	examAttemptAssistantSessionEndedMessage   = declare("exam_attempt_assistant_session_ended", "exam_attempt_assistant_session_ended")
	examIntegrityDiscrepancyRecordedMessage   = declareExcludingSubject("exam_integrity_discrepancy_recorded", "exam_integrity_discrepancy_recorded")
	examIntegrityReviewChangedMessage         = declareExcludingSubject("exam_integrity_review_changed", "exam_integrity_review_changed")
	examIntegrityReviewFinalizedMessage       = declareExcludingSubject("exam_integrity_review_finalized", "exam_integrity_review_finalized")
	examStudentResultReleasedMessage          = declareExcludingSubject("exam_student_result_released", "exam_student_result_released")
	candidateExamStudentResultReleasedMessage = declare("exam_student_result_released_for_candidate", "exam_student_result_released")
	sittingSubmissionsChangedMessage          = declare("exam_sitting.submissions.changed", "exam_sitting.submissions.changed")
	examCountsChangedMessage                  = declare("exam.counts.changed", "exam.counts.changed")
	screenClipChangedMessage                  = declareExcludingSubject("exam_attempt.screen_clip.changed", "exam_attempt.screen_clip.changed")
	attemptEvidenceChangedMessage             = declareExcludingSubject("exam_attempt.evidence.changed", "exam_attempt.evidence.changed")
)
