-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- Existing heads are sealed and cannot be inspected by the migrator.
-- NULL means no edit has occurred since migration. An empty ID records
-- an explicitly unconfigured ring and prevents new seals by stale nodes.
ALTER TABLE mfa_key_state ADD COLUMN settings_primary_key_id varchar(32)
    CHECK (settings_primary_key_id = '' OR settings_primary_key_id ~ '^[0-9a-f]{32}$');
