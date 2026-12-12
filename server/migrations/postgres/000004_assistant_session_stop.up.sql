-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------


-- A stop intent retains the slot and the time reservation until the
-- execution host confirms the exit or submission seals the transcript.
ALTER TABLE exam_attempt_assistant_sessions
    ADD COLUMN stop_requested boolean NOT NULL DEFAULT false;
