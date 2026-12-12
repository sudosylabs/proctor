-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- A queued selection cannot be reconstructed at its original visibility boundary.
UPDATE audit_exports SET state = 'failed', query = NULL WHERE state = 'queued';

-- Keep only identities during construction. A selection must never prevent
-- the audit retention policy from deleting an event.
CREATE TABLE audit_export_members (
    export_id varchar(26) NOT NULL REFERENCES audit_exports(id) ON DELETE CASCADE,
    event_id varchar(26) NOT NULL,
    PRIMARY KEY (export_id, event_id)
);
