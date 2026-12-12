-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------


-- A replacement commits the old placement here before releasing its lease.
-- Cleanup outlives the Attempt and any retention of its Workspace.
CREATE TABLE retired_execution_grants (
    exam_attempt_id varchar(26) NOT NULL,
    incarnation bigint NOT NULL CHECK (incarnation >= 0),
    host varchar(63) NOT NULL,
    host_revision bigint NOT NULL CHECK (host_revision >= 0),
    grant_id varchar(128) NOT NULL,
    retry_at timestamptz NOT NULL,
    PRIMARY KEY (exam_attempt_id, incarnation)
);

CREATE INDEX retired_execution_grants_due_idx
    ON retired_execution_grants (retry_at, exam_attempt_id, incarnation);
