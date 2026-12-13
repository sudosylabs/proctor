-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------
--
-- Rolls back the pre-release schema baseline. Development databases should
-- normally be dropped and recreated rather than rolled back.

DROP TABLE IF EXISTS notification_recipients;
DROP SEQUENCE IF EXISTS notification_changes;
DROP TABLE IF EXISTS notifications;

DROP TABLE IF EXISTS certificate_settings;
DROP TABLE IF EXISTS key_rotation_settings;
DROP TABLE IF EXISTS pending_settings;
DROP TABLE IF EXISTS node_settings;
DROP TABLE IF EXISTS key_settings;
DROP TABLE IF EXISTS revision_settings;
DROP TABLE IF EXISTS category_settings;

DROP TABLE IF EXISTS exam_attempt_preview_usage;
DROP TABLE IF EXISTS exam_attempt_assistant_sessions;
DROP TABLE IF EXISTS exam_attempt_assistant_runs;
DROP TABLE IF EXISTS exam_attempt_assistant_proposals;
DROP TABLE IF EXISTS exam_attempt_assistant_calls;
DROP TABLE IF EXISTS exam_attempt_assistant_turns;
DROP TABLE IF EXISTS exam_attempt_assistant_inventories;
DROP TABLE IF EXISTS exam_attempt_assistants;
DROP TABLE IF EXISTS attempt_runtime_leases;
DROP SEQUENCE IF EXISTS attempt_runtime_fences;
DROP TABLE IF EXISTS retired_execution_grants;
DROP TABLE IF EXISTS exam_attempt_environments;
DROP TABLE IF EXISTS exam_attempt_evidence_inventories;
DROP TABLE IF EXISTS exam_attempt_evidence;
DROP TABLE IF EXISTS native_condition_evidence;
DROP TABLE IF EXISTS submission_review_finalizations;
DROP TABLE IF EXISTS browser_integrity_overflow;
DROP TABLE IF EXISTS browser_integrity_groups;
DROP TABLE IF EXISTS browser_delivery_retired_sources;
DROP TABLE IF EXISTS browser_delivery_declarations;
DROP TABLE IF EXISTS exam_native_delivery_records;
DROP TABLE IF EXISTS exam_native_delivery_batches;
DROP TABLE IF EXISTS exam_native_delivery_declarations;
DROP TABLE IF EXISTS exam_attempt_security_owners;
DROP TABLE IF EXISTS exam_attempt_delivery_budgets;
DROP TABLE IF EXISTS exam_security_preflights;

DROP TABLE IF EXISTS user_mfa_recovery;
DROP TABLE IF EXISTS retention_purge_screen_clips;
DROP TABLE IF EXISTS retention_purge_objects;
DROP TABLE IF EXISTS audit_export_artifacts;
DROP TABLE IF EXISTS audit_export_members;
DROP TABLE IF EXISTS audit_exports;
DROP TABLE IF EXISTS academic_topology_revision;
DROP TABLE IF EXISTS exam_export_artifacts;
DROP TABLE IF EXISTS exam_export_submissions;
DROP TABLE IF EXISTS retention_source_protections;
DROP TABLE IF EXISTS exam_exports;
DROP TABLE IF EXISTS retention_notices;
DROP TABLE IF EXISTS retention_expiry_schedules;
DROP TABLE IF EXISTS retention_retirements;
DROP TABLE IF EXISTS retention_controls;
DROP TABLE IF EXISTS retention_previews;
DROP TABLE IF EXISTS retention_holds;
DROP TABLE IF EXISTS submission_review_waivers;
DROP TABLE IF EXISTS exam_sitting_records_completions;

DROP TABLE IF EXISTS cluster_discovery_nodes;
DROP TABLE IF EXISTS serving_node_leases;
DROP TABLE IF EXISTS mail_send_rate_limit;
DROP TABLE IF EXISTS mfa_key_state;
DROP TABLE IF EXISTS mail_key_state;
DROP TABLE IF EXISTS exam_sitting_mail_recipients;
DROP TABLE IF EXISTS exam_sitting_mail_fanouts;
DROP TABLE IF EXISTS mail_fanout_bundles;
DROP TABLE IF EXISTS mail_payload_keys;
DROP TABLE IF EXISTS mail_deliveries;
DROP TABLE IF EXISTS mail_occurrences;
ALTER TABLE IF EXISTS role_bindings
    DROP CONSTRAINT IF EXISTS role_bindings_origin_invitation_id_fkey;
DROP TABLE IF EXISTS external_second_factor_states;
DROP TABLE IF EXISTS external_login_states;
DROP TABLE IF EXISTS onboarding_import_rows;
DROP TABLE IF EXISTS onboarding_import_uploads;
DROP TABLE IF EXISTS onboarding_imports;
DROP TABLE IF EXISTS browser_authentication_transactions;
DROP TABLE IF EXISTS invitations;
DROP TABLE IF EXISTS job_attempts;
DROP TABLE IF EXISTS job_permanent_occurrences;
DROP TABLE IF EXISTS domain_events;
DROP TABLE IF EXISTS jobs;
DROP TABLE IF EXISTS administrator_recovery_records;
DROP TABLE IF EXISTS installation_states;
DROP TABLE IF EXISTS retention_policies;
DROP TABLE IF EXISTS assistant_profiles;
DROP TABLE IF EXISTS environment_profiles;
DROP TABLE IF EXISTS plugin_settings;
DROP TABLE IF EXISTS desktop_compatibility_policies;
DROP TABLE IF EXISTS access_policy_transitions;
DROP TABLE IF EXISTS access_policies;
DROP TABLE IF EXISTS command_outcomes;
DROP TABLE IF EXISTS exam_attempt_correction_acknowledgements;
DROP TABLE IF EXISTS exam_sitting_live_corrections;
DROP TABLE IF EXISTS exam_sitting_private_actions;
DROP TABLE IF EXISTS exam_attempt_manager_end_actions;
ALTER TABLE IF EXISTS exam_starter_workspace_objects
    DROP CONSTRAINT IF EXISTS exam_starter_workspace_objects_retirement_fkey;
ALTER TABLE IF EXISTS exam_attempt_workspace_objects
    DROP CONSTRAINT IF EXISTS exam_attempt_workspace_objects_retirement_fkey;
DROP TABLE IF EXISTS audit_events;
DROP TABLE IF EXISTS mfa_recovery_codes;
DROP TABLE IF EXISTS mfa_credentials;
DROP TABLE IF EXISTS user_tokens;
DROP TABLE IF EXISTS personal_access_token_mutation_preparations;
DROP TABLE IF EXISTS personal_access_tokens;
DROP TABLE IF EXISTS session_credentials;
DROP TABLE IF EXISTS submission_review_inventory_discrepancies;
DROP TABLE IF EXISTS submission_review_inventory_evidence;
DROP TABLE IF EXISTS submission_review_inventory_flags;
DROP TABLE IF EXISTS integrity_review_decisions;
DROP TABLE IF EXISTS submission_review_release_preparations;
DROP TABLE IF EXISTS submission_review_reopenings;
DROP TABLE IF EXISTS submission_reviews;
DROP TABLE IF EXISTS integrity_discrepancies;
DROP TABLE IF EXISTS exam_submission_manifest_entries;
DROP TABLE IF EXISTS exam_submissions;
DROP TABLE IF EXISTS exam_attempt_focus_loss_pending;
DROP TABLE IF EXISTS exam_attempt_focus_loss_evaluations;
DROP TABLE IF EXISTS exam_attempt_screen_clip_chunks;
DROP TABLE IF EXISTS exam_attempt_screen_clips;
DROP TABLE IF EXISTS exam_attempt_help_requests;
DROP TABLE IF EXISTS exam_attempt_suspensions;
DROP TABLE IF EXISTS integrity_evidence;
DROP TABLE IF EXISTS integrity_flags;
DROP TABLE IF EXISTS browser_activity_events;
DROP TABLE IF EXISTS browser_activity_sources;
DROP TABLE IF EXISTS exam_attempt_connections;
DROP TABLE IF EXISTS exam_attempt_participations;
DROP TABLE IF EXISTS exam_attempt_workspace_journal;
DROP TABLE IF EXISTS exam_attempt_workspace_entries;
DROP TABLE IF EXISTS exam_attempt_workspace_objects;
ALTER TABLE IF EXISTS exam_revision_starter_workspace_entries
    DROP CONSTRAINT IF EXISTS exam_revision_workspace_entry_object_key;
DROP TABLE IF EXISTS exam_attempt_workspaces;
DROP TABLE IF EXISTS exam_attempts;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS desktop_registrations;
DROP TABLE IF EXISTS role_bindings;
DROP TABLE IF EXISTS roles;
DROP TABLE IF EXISTS class_members;
DROP TABLE IF EXISTS exam_correction_resource_stages;
DROP TABLE IF EXISTS exam_sittings;
ALTER TABLE IF EXISTS exams DROP CONSTRAINT IF EXISTS exams_owner_manager_fkey;
ALTER TABLE IF EXISTS exams DROP CONSTRAINT IF EXISTS exams_default_revision_fkey;
ALTER TABLE IF EXISTS exam_drafts DROP CONSTRAINT IF EXISTS exam_drafts_base_revision_fkey;
DROP TABLE IF EXISTS exam_revision_starter_workspace_entries;
DROP TABLE IF EXISTS exam_revision_resources;
DROP TABLE IF EXISTS exam_revisions;
DROP TABLE IF EXISTS exam_starter_workspace_entries;
DROP TABLE IF EXISTS exam_starter_workspace_objects;
DROP TABLE IF EXISTS exam_resources;
DROP TABLE IF EXISTS exam_resource_identities;
DROP TABLE IF EXISTS exam_managers;
DROP TABLE IF EXISTS exam_drafts;
DROP TABLE IF EXISTS exams;
DROP TABLE IF EXISTS academic_unit_members;
DROP TABLE IF EXISTS affiliations;
DROP TABLE IF EXISTS password_history_entries;
DROP TABLE IF EXISTS password_credentials;
DROP TABLE IF EXISTS external_identities;
DROP TABLE IF EXISTS file_legal_holds;
DROP TABLE IF EXISTS upload_leases;
DROP TABLE IF EXISTS user_recent_items;
DROP TABLE IF EXISTS user_settings_documents;
DROP TABLE IF EXISTS users;
DROP TABLE IF EXISTS mail_audience_states;
DROP TABLE IF EXISTS file_renditions;
ALTER TABLE IF EXISTS file_entries DROP CONSTRAINT IF EXISTS file_entries_current_revision_fkey;
DROP TABLE IF EXISTS file_revisions;
DROP TABLE IF EXISTS file_entries;
DROP TABLE IF EXISTS classes;
DROP TABLE IF EXISTS academic_periods;
DROP TABLE IF EXISTS programme_levels;
DROP TABLE IF EXISTS programmes;
DROP TABLE IF EXISTS academic_units;
DROP TABLE IF EXISTS institutions;

DROP FUNCTION IF EXISTS cancel_referenced_audit_expiry();
DROP FUNCTION IF EXISTS reject_change();
DROP FUNCTION IF EXISTS proctor_fold(text);
