-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- SPDX-License-Identifier: AGPL-3.0-only

ALTER TABLE exam_attempts ADD COLUMN submit_admitted_at timestamptz;
