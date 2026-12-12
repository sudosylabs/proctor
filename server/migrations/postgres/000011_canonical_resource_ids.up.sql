-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

ALTER TABLE retired_execution_grants
    ADD CONSTRAINT retired_execution_grants_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE audit_export_members
    ADD CONSTRAINT audit_export_members_export_id_canonical_check
    CHECK (export_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_export_members_event_id_canonical_check
    CHECK (event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE onboarding_import_uploads
    ADD CONSTRAINT onboarding_import_uploads_import_id_canonical_check
    CHECK (import_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_uploads_parse_job_id_canonical_check
    CHECK (parse_job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');
