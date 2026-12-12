-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- Existing settings documents are encrypted. The first Mail save binds
-- new writes to the configured key. An empty value disables new payloads.
ALTER TABLE mail_key_state ADD COLUMN settings_primary_key_id varchar(32)
    CHECK (settings_primary_key_id = '' OR settings_primary_key_id ~ '^[0-9a-f]{32}$');
