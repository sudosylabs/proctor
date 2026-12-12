// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";

test("the Compose TLS example matches the command the standalone healthcheck tests exercise", async () => {
  const compose = await readFile(new URL("../../deploy/compose/compose.yaml", import.meta.url), "utf8");
  const fixture = await readFile(new URL("../../server/cmd/proctor-healthcheck/testdata/compose-tls.json", import.meta.url), "utf8");
  const example = compose.match(/^\s*# test: (\[.*proctor-healthcheck.*\])\s*$/m);
  assert.ok(example, "Compose must provide a TLS healthcheck command");
  assert.deepEqual(JSON.parse(example[1]), JSON.parse(fixture));
});
