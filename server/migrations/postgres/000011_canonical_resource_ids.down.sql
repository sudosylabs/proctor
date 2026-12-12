-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

ALTER TABLE onboarding_import_uploads
    DROP CONSTRAINT onboarding_import_uploads_import_id_canonical_check,
    DROP CONSTRAINT onboarding_import_uploads_parse_job_id_canonical_check;

ALTER TABLE audit_export_members
    DROP CONSTRAINT audit_export_members_export_id_canonical_check,
    DROP CONSTRAINT audit_export_members_event_id_canonical_check;

ALTER TABLE retired_execution_grants
    DROP CONSTRAINT retired_execution_grants_exam_attempt_id_canonical_check;
