-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- The previous strict decoder does not recognize this field.
-- The authoritative date remains on the hold.
UPDATE command_outcomes
SET outcome = outcome - 'until'
WHERE operation IN ('exam.records.hold.create', 'exam.records.hold.release')
    AND jsonb_exists(outcome, 'until');
