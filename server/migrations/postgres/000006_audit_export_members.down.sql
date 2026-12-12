-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------

-- A queued selection cannot be reconstructed at its original visibility boundary.
UPDATE audit_exports SET state = 'failed', query = NULL WHERE state = 'queued';
DROP TABLE audit_export_members;
