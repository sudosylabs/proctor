-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------


DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM exam_attempt_assistant_sessions WHERE state = 'running' AND stop_requested) THEN
        RAISE EXCEPTION 'wait for pending assistant stops before downgrading';
    END IF;
END $$;

ALTER TABLE exam_attempt_assistant_sessions DROP COLUMN stop_requested;
