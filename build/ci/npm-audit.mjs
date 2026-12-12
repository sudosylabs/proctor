// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

// Applies the npm dependency advisory policy to an `npm audit --json` report:
// every high or critical advisory fails unless its GitHub advisory ID is
// explicitly accepted. Packages that are vulnerable only through an accepted
// advisory therefore pass, while any other high advisory still blocks.

import { readFile } from "node:fs/promises";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const blockingSeverities = new Set(["high", "critical"]);
const advisoryID = /^GHSA(?:-[23456789cfghjmpqrvwx]{4}){3}$/;

const severities = ["info", "low", "moderate", "high", "critical"];
const object = value => value !== null && typeof value === "object" && !Array.isArray(value);
const nonempty = value => typeof value === "string" && value.trim().length > 0;

// npm can link an affected package to another package instead of repeating
// the advisory. Walk back from verified advisories so a cycle or dangling
// reference cannot turn an unexplained high severity into a clean report.
function readAdvisories(vulnerabilities, counts) {
  const advisories = new Map();
  const dependents = new Map();
  const pending = [];
  for (const [name, entry] of Object.entries(vulnerabilities)) {
    if (!nonempty(name) || entry?.name !== name || !severities.includes(entry.severity) ||
        !Array.isArray(entry.via) || entry.via.length === 0) {
      throw new Error(`Malformed npm vulnerability for ${name}`);
    }
    counts[entry.severity]++;
    for (const via of entry.via) {
      if (typeof via === "string") {
        if (!Object.hasOwn(vulnerabilities, via)) throw new Error(`Missing npm dependency advisory for ${via}`);
        if (!dependents.has(via)) dependents.set(via, []);
        dependents.get(via).push(name);
        continue;
      }
      const id = typeof via?.url === "string" ? via.url.split("/").pop() : "";
      if (!advisoryID.test(id) || via.url !== `https://github.com/advisories/${id}` ||
          via.name !== name || !nonempty(via.range) || !nonempty(via.title) || !severities.includes(via.severity)) {
        throw new Error(`Malformed npm advisory for ${name}`);
      }
      const previous = advisories.get(id);
      if (previous && previous.severity !== via.severity) throw new Error(`Inconsistent severity for ${id}`);
      advisories.set(id, { id, severity: via.severity, package: name, range: via.range });
      pending.push([name, severities.indexOf(via.severity)]);
    }
  }
  const explained = new Map();
  for (const [name, level] of pending) {
    if ((explained.get(name) ?? -1) >= level) continue;
    explained.set(name, level);
    for (const parent of dependents.get(name) ?? []) pending.push([parent, level]);
  }
  for (const [name, entry] of Object.entries(vulnerabilities)) {
    if ((explained.get(name) ?? -1) < severities.indexOf(entry.severity)) {
      throw new Error(`Missing ${entry.severity} advisory evidence for ${name}`);
    }
  }
  return advisories;
}

export function evaluateReport(report, status, lock, accepted = []) {
  if (report?.auditReportVersion !== 2 || report.error || !object(report.vulnerabilities) ||
      !object(report.metadata?.vulnerabilities)) {
    throw new Error("Expected an npm audit JSON report version 2");
  }
  // npm counts the entire locked tree (without the root) even with --omit=dev.
  const total = report.metadata.dependencies?.total;
  if (lock?.lockfileVersion !== 3 || !object(lock.packages?.[""]) || !Number.isSafeInteger(total) ||
      total <= 0 || total !== Object.keys(lock.packages).length - 1) {
    throw new Error("npm audit coverage does not match the target lockfile");
  }
  for (const id of accepted) if (!advisoryID.test(id)) throw new Error(`Invalid accepted advisory ID: ${id}`);
  const acceptedIDs = new Set(accepted);
  const counts = Object.fromEntries(severities.map(severity => [severity, 0]));
  const advisories = readAdvisories(report.vulnerabilities, counts);
  counts.total = Object.keys(report.vulnerabilities).length;
  if (Object.entries(counts).some(([severity, count]) => count !== report.metadata.vulnerabilities[severity])) {
    throw new Error("Inconsistent npm audit vulnerability totals");
  }
  // npm audit --audit-level=high exits 1 on policy findings. A different
  // status, including 1 on an apparently clean report, is a scanner failure.
  if (status !== (counts.high || counts.critical ? 1 : 0)) throw new Error(`Unexpected npm audit exit status ${status}`);
  const blocking = [];
  const allowed = [];
  for (const advisory of advisories.values()) {
    if (!blockingSeverities.has(advisory.severity)) continue;
    (acceptedIDs.has(advisory.id) ? allowed : blocking).push(advisory);
  }
  return { blocking, allowed };
}

function describe({ id, severity, package: name, range }) {
  return `${severity} ${id} ${name} ${range}`;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    if (process.argv.length < 4) throw new Error("usage: node build/ci/npm-audit.mjs REPORT.json STATUS [ACCEPTED_GHSA_ID...]");
    const report = JSON.parse(await readFile(resolve(process.argv[2]), "utf8"));
    const lock = JSON.parse(await readFile("package-lock.json", "utf8"));
    const { blocking, allowed } = evaluateReport(report, Number(process.argv[3]), lock, process.argv.slice(4));
    for (const entry of allowed) console.log(`accepted: ${describe(entry)}`);
    for (const entry of blocking) console.error(`blocking: ${describe(entry)}`);
    if (blocking.length > 0) throw new Error(`${blocking.length} high or critical npm advisories are not accepted`);
    console.log(`No unaccepted high or critical npm advisories (${allowed.length} accepted)`);
  } catch (error) { console.error(error.message); process.exitCode = 1; }
}
