// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const [directory, go = "go"] = process.argv.slice(2);
if (!directory) throw new Error("Provide the packaged release directory.");

const reusableModules = new Set(
  ["cache", "mail", "vfs"].map((name) => `github.com/sudosylabs/proctor/packages/${name}`),
);
const required = new Set();
for (const binary of ["proctor", "proctor-healthcheck"]) {
  const build = JSON.parse(execFileSync(go, ["version", "-m", "-json", join(directory, binary)], { encoding: "utf8" }));
  required.add(`toolchain:${build.GoVersion}`);
  for (const dependency of build.Deps ?? []) {
    const { Path: path, Version: version } = dependency.Replace ?? dependency;
    required.add(reusableModules.has(path) ? `go:${path}` : `go:${path}@${version}`);
  }
}

const webDependencies = JSON.parse(readFileSync(join(directory, "webapp/dist/webapp-dependencies.json"), "utf8"));
if (!Array.isArray(webDependencies) || webDependencies.length === 0) {
  throw new Error("The packaged webapp lacks its production dependency inventory.");
}
for (const dependency of webDependencies) required.add(`npm:${dependency}`);

const licenses = join(directory, "LICENSES");
const inventory = JSON.parse(readFileSync(join(licenses, "release-dependencies.json"), "utf8"));
const notice = readFileSync(join(directory, "NOTICE"), "utf8");
if (!notice.includes("LICENSES/release-dependencies.json")) {
  throw new Error("NOTICE must point to the shipped dependency inventory.");
}

for (const dependency of [...required].sort()) {
  const records = inventory[dependency];
  if (!Array.isArray(records) || records.length === 0) {
    throw new Error(`Missing release notice for ${dependency}.`);
  }
  for (const { file, sha256 } of records) {
    const content = readFileSync(join(licenses, file));
    if (content.length === 0 || createHash("sha256").update(content).digest("hex") !== sha256) {
      throw new Error(`Incomplete release notice for ${dependency} in ${file}.`);
    }
  }
}

console.log(`Verified release notices for ${required.size} dependencies and toolchain entries.`);
