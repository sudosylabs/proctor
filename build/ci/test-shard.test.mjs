// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { shardFlag, testNames } from "./test-shard.mjs";

// selects reports whether go test would run name under a shard's flag.
const selects = (flag, name) => {
  const [, kind, pattern] = /^-(run|skip)=(.*)$/.exec(flag);
  return new RegExp(pattern).test(name) === (kind === "run");
};

test("every test runs in exactly one shard, including one the scan missed", () => {
  const names = ["TestA", "TestAB", "TestB", "TestC", "TestD"];
  for (const total of [1, 2, 3]) {
    const flags = Array.from({ length: total }, (_, index) => shardFlag(names, `${index + 1}/${total}`));
    for (const name of [...names, "TestTheScanMissed"]) {
      assert.equal(flags.filter((flag) => selects(flag, name)).length, 1, `${name} across ${total} shards`);
    }
  }
});

test("a shard that would select the wrong tests is refused", () => {
  for (const shard of ["0/2", "3/2", "1", "a/b", "1/0"]) assert.throws(() => shardFlag(["TestA", "TestB"], shard), /invalid shard/);
  assert.throws(() => shardFlag(["TestA"], "1/2"), /cannot split 1 tests into 2 shards/);
});

test("only top-level tests in test files are named", async (t) => {
  const directory = await mkdtemp(join(tmpdir(), "proctor-test-shard-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  await writeFile(join(directory, "a_test.go"), "func TestTwo(t *testing.T) {\n}\nfunc TestMain(m *testing.M) {\n}\nfunc helper(t *testing.T) {\n}\n");
  await writeFile(join(directory, "b_test.go"), "//go:build integration\n\nfunc TestOne(t *testing.T) {\n");
  await writeFile(join(directory, "a.go"), "func TestNot(t *testing.T) {\n");
  assert.deepEqual(testNames(directory), ["TestOne", "TestTwo"]);
});
