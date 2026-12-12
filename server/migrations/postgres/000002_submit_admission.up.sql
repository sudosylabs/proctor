-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- Existing admissions have no provable command identity. Leave their digest
-- NULL. A new resolve can replace them only while the sitting is still open.
ALTER TABLE exam_attempts
    ADD COLUMN submit_admission_digest bytea
        CHECK (submit_admission_digest IS NULL OR
               (submit_admitted_at IS NOT NULL AND octet_length(submit_admission_digest) = 32));
