-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- Hold the CSV identity until the parse Job commits or removal succeeds.
CREATE TABLE onboarding_import_uploads (
    import_id varchar(26) PRIMARY KEY,
    parse_job_id varchar(26) NOT NULL UNIQUE,
    cleanup_pending boolean NOT NULL DEFAULT false,
    cleanup_at timestamptz NOT NULL
);
CREATE INDEX onboarding_import_uploads_cleanup_idx ON onboarding_import_uploads (cleanup_at, import_id);
