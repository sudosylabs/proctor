-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- Earlier code treats any admission time as reusable. Invalidate the
-- temporary reservations before removing their command binding.
UPDATE exam_attempts SET submit_admitted_at = NULL WHERE submit_admitted_at IS NOT NULL;
ALTER TABLE exam_attempts DROP COLUMN submit_admission_digest;
