-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- Older receipts omitted the immutable review date. Restore only that fact.
-- Copying current release state would change the original creation result.
UPDATE command_outcomes AS c
SET outcome = c.outcome || jsonb_build_object('until', h.until)
FROM retention_holds AS h
WHERE c.operation IN ('exam.records.hold.create', 'exam.records.hold.release')
    AND c.outcome->>'id' = h.id
    AND h.until IS NOT NULL
    AND NOT jsonb_exists(c.outcome, 'until');
