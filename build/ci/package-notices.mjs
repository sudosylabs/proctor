// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

// Checks that each packaged release directory carries a notice for every
// dependency it ships. With --update, rewrites server/LICENSES for the union
// of the given packages, so a dependency bump needs one command: new versions
// get the licence files their own source carries, and entries no package
// ships any more are dropped.
//
// Usage: package-notices.mjs [--update] [--go=GO] PACKAGE_DIR...

import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const args = process.argv.slice(2);
const update = args.includes("--update");
const go = args.find((arg) => arg.startsWith("--go="))?.slice("--go=".length) || "go";
const directories = args.filter((arg) => !arg.startsWith("--"));
if (directories.length === 0) throw new Error("Provide the packaged release directories.");

const reusableModules = new Set(
  ["cache", "mail", "vfs"].map((name) => `github.com/sudosylabs/proctor/packages/${name}`),
);
const sha256 = (content) => createHash("sha256").update(content).digest("hex");

if (update) {
  updateInventory(fileURLToPath(new URL("../..", import.meta.url)),
    new Set(directories.flatMap((directory) => [...shipped(directory)])));
} else {
  for (const directory of directories) verify(directory, shipped(directory));
}

// The inventory keys of everything one package ships.
function shipped(directory) {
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
  return required;
}

function verify(directory, required) {
  const licenses = join(directory, "LICENSES");
  const inventory = JSON.parse(readFileSync(join(licenses, "release-dependencies.json"), "utf8"));
  const notice = readFileSync(join(directory, "NOTICE"), "utf8");
  if (!notice.includes("LICENSES/release-dependencies.json")) {
    throw new Error("NOTICE must point to the shipped dependency inventory.");
  }
  for (const dependency of [...required].sort()) {
    const records = inventory[dependency];
    if (!Array.isArray(records) || records.length === 0) {
      throw new Error(`Missing release notice for ${dependency}. Run make package-notices-update.`);
    }
    for (const { file, sha256: expected, source } of records) {
      const content = readFileSync(join(licenses, file));
      if (content.length === 0 || sha256(content) !== expected) {
        throw new Error(`Incomplete release notice for ${dependency} in ${file}.`);
      }
      const expectedSource = correspondingSource(dependency);
      if (isMPL(content) && (!source || (expectedSource && source !== expectedSource))) {
        throw new Error(`Missing exact corresponding source for ${dependency} in ${file}.`);
      }
    }
  }
  console.log(`Verified release notices for ${required.size} dependencies and toolchain entries.`);
}

function correspondingSource(dependency) {
  const match = /^go:(github\.com\/[^/@]+\/[^/@]+)(?:\/[^@]+)?@(.+)$/.exec(dependency);
  if (!match) return undefined;
  const revision = /-[0-9]{14}-([0-9a-f]{12})(?:\+incompatible)?$/.exec(match[2])?.[1];
  return `https://${match[1]}/tree/${revision ?? match[2].replace(/\+incompatible$/, "")}`;
}

function isMPL(content) {
  return /Mozilla Public License,? version 2\.0/i.test(content.subarray(0, 600).toString());
}

function updateInventory(root, required) {
  const licenses = join(root, "server/LICENSES");
  const inventoryPath = join(licenses, "release-dependencies.json");
  const inventory = JSON.parse(readFileSync(inventoryPath, "utf8"));
  // Identical texts share one file, whichever dependency brought it first.
  const byHash = new Map();
  for (const name of readdirSync(join(licenses, "release"))) {
    byHash.set(sha256(readFileSync(join(licenses, "release", name))), `release/${name}`);
  }

  const added = [];
  const carried = [];
  const missing = [];
  for (const dependency of [...required].sort()) {
    if (inventory[dependency]) continue;
    const texts = licenceTexts(root, dependency);
    if (texts.length === 0) {
      // Some upstreams ship no licence file at their root, so their entry was
      // written by hand. Carry it forward, and ask for a look.
      const previous = Object.keys(inventory).find((key) => sameDependency(key, dependency));
      if (previous === undefined) {
        missing.push(dependency);
        continue;
      }
      inventory[dependency] = inventory[previous];
      carried.push(`${dependency} (from ${previous})`);
      continue;
    }
    inventory[dependency] = texts.map(({ name, content }) => {
      const hash = sha256(content);
      let file = byHash.get(hash);
      if (file === undefined) {
        file = `release/${slug(dependency)}-${name}-${hash.slice(0, 8)}.txt`;
        writeFileSync(join(licenses, file), content);
        byHash.set(hash, file);
      }
      return { file, sha256: hash };
    });
    added.push(dependency);
  }
  if (missing.length !== 0) {
    throw new Error(`No licence file found for ${missing.join(", ")}. Add their entries by hand.`);
  }

  const removed = Object.keys(inventory).filter((key) => !required.has(key));
  for (const key of removed) delete inventory[key];
  for (const [dependency, records] of Object.entries(inventory)) {
    const source = correspondingSource(dependency);
    if (!source) continue;
    for (const record of records) {
      if (isMPL(readFileSync(join(licenses, record.file)))) record.source = source;
    }
  }
  const sorted = Object.fromEntries(Object.keys(inventory).sort().map((key) => [key, inventory[key]]));
  writeFileSync(inventoryPath, `${JSON.stringify(sorted, null, 2)}\n`);

  const referenced = new Set(Object.values(sorted).flat().map(({ file }) => file));
  for (const name of readdirSync(join(licenses, "release"))) {
    if (!referenced.has(`release/${name}`)) rmSync(join(licenses, "release", name));
  }

  for (const key of added) console.log(`added    ${key}`);
  for (const key of carried) console.log(`carried  ${key}; check that its notice still applies`);
  for (const key of removed) console.log(`removed  ${key}`);
  if (added.length + carried.length + removed.length === 0) console.log("Release notices are current.");
}

// The key without its version: "npm:@scope/name@1.0.0" is "npm:@scope/name".
function unversioned(key) {
  const at = key.lastIndexOf("@");
  return at > key.indexOf(":") + 1 ? key.slice(0, at) : key;
}

function sameDependency(a, b) {
  return a !== b && unversioned(a) === unversioned(b);
}

function slug(dependency) {
  const name = unversioned(dependency);
  return name.slice(name.indexOf(":") + 1).replace(/^@/, "").replaceAll("/", "-");
}

// The licence and notice files at the root of the dependency's own source.
function licenceTexts(root, dependency) {
  const [kind, rest] = [dependency.slice(0, dependency.indexOf(":")), dependency.slice(dependency.indexOf(":") + 1)];
  let directories;
  if (kind === "toolchain") {
    const goRoot = execFileSync(go, ["env", "GOROOT"], { encoding: "utf8" }).trim();
    const goVersion = execFileSync(go, ["env", "GOVERSION"], { encoding: "utf8" }).trim();
    if (goVersion !== rest) throw new Error(`${dependency} needs the ${rest} toolchain; ${go} is ${goVersion}.`);
    directories = [goRoot];
  } else if (kind === "go") {
    // Outside any module, so downloading changes no go.mod or go.sum.
    const module = JSON.parse(execFileSync(go, ["mod", "download", "-json", rest], {
      cwd: tmpdir(), encoding: "utf8", env: { ...process.env, GOWORK: "off", GOFLAGS: "-mod=mod" },
    }));
    if (!module.Dir) throw new Error(`Could not download ${rest}: ${module.Error ?? "no directory"}.`);
    directories = [module.Dir];
  } else {
    const at = rest.lastIndexOf("@");
    const [name, version] = [rest.slice(0, at), rest.slice(at + 1)];
    const { packages } = JSON.parse(readFileSync(join(root, "webapp/package-lock.json"), "utf8"));
    directories = Object.entries(packages)
      .filter(([key, entry]) => key.endsWith(`node_modules/${name}`) && entry.version === version)
      .map(([key]) => join(root, "webapp", key))
      .filter((path) => existsSync(path))
      .slice(0, 1);
    if (directories.length === 0) throw new Error(`${rest} is not installed; run npm ci in webapp.`);
  }
  const pattern = /^(?:licen[cs]e|copying|notice|copyright)(?:[-._][a-z0-9-]+)?$/i;
  const code = /\.(?:go|[cm]?js|ts|json)$/i;
  return directories.flatMap((path) => readdirSync(path)
    .filter((name) => pattern.test(name) && !code.test(name) && statSync(join(path, name)).isFile())
    .sort()
    .map((name) => ({ name: name.replace(/\.(?:txt|md)$/i, ""), content: readFileSync(join(path, name)) }))
    .filter(({ content }) => content.length !== 0));
}
