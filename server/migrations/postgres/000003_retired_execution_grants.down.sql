-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------


-- Do not strand execution machines on downgrade.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM retired_execution_grants) THEN
        RAISE EXCEPTION 'wait for execution grant cleanup before downgrading';
    END IF;
END $$;

DROP TABLE retired_execution_grants;
