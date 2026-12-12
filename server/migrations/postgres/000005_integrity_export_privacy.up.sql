-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- Already-built ZIPs cannot be safely edited. Withdraw older projections and
-- release construction fences. Normal artifact cleanup owns any stored bytes.
WITH withdrawn AS (
    UPDATE exam_exports
    SET state = 'failed', snapshot = NULL, archive_attempt_id = NULL,
        archive_size_bytes = NULL, archive_sha256 = NULL, ready_at = NULL
    WHERE 'integrity' = ANY(categories) AND state IN ('queued', 'ready')
    RETURNING id
)
DELETE FROM retention_source_protections WHERE export_id IN (SELECT id FROM withdrawn);
