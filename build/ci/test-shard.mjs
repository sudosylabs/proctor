// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

// test-shard prints the go test flag that selects one shard of a package's
// top-level tests, so CI can run a long package on several machines.
//
//   node build/ci/test-shard.mjs <index>/<total> <package directory>
//
// Tests are dealt out by name in turn, which spreads neighbours that take a
// similar time. Every shard but the last names its tests with -run. The last
// skips the tests the others name, so it also runs anything this scan of the
// source missed: a test is never left out of every shard.

import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

const testFunction = /^func (Test\w*)\(\w+ \*testing\.T\)/gm;

export function testNames(directory) {
  const names = new Set();
  for (const file of readdirSync(directory)) {
    if (!file.endsWith("_test.go")) continue;
    for (const match of readFileSync(join(directory, file), "utf8").matchAll(testFunction)) names.add(match[1]);
  }
  return [...names].sort();
}

export function shardFlag(names, shard) {
  const [, index, total] = (/^(\d+)\/(\d+)$/.exec(shard) ?? []).map(Number);
  if (!(index >= 1 && index <= total)) throw new Error(`invalid shard ${shard}: want <index>/<total>, such as 1/2`);
  // Fewer tests than shards would leave an empty pattern, which matches every test.
  if (names.length < total) throw new Error(`cannot split ${names.length} tests into ${total} shards`);
  const dealt = (keep) => `^(${names.filter((_, position) => keep(position % total)).join("|")})$`;
  if (total === 1) return "-run=.";
  return index < total ? `-run=${dealt((turn) => turn === index - 1)}` : `-skip=${dealt((turn) => turn !== total - 1)}`;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  const [shard, directory] = process.argv.slice(2);
  try {
    if (!shard || !directory) throw new Error("usage: node build/ci/test-shard.mjs <index>/<total> <package directory>");
    console.log(shardFlag(testNames(directory), shard));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 2;
  }
}
