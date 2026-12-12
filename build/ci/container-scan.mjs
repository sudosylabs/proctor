// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

// Applies the runtime image vulnerability policy to a Trivy JSON report:
// every critical finding fails, and a high finding fails once a fixed
// version exists. Unfixed high findings are reported but cannot block a
// release that no upgrade could repair.

import { readFile } from "node:fs/promises";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const severities = new Set(["UNKNOWN", "LOW", "MEDIUM", "HIGH", "CRITICAL"]);
const nonempty = value => typeof value === "string" && value.trim().length > 0;

// The release Dockerfile ships a Debian base and two Go executables. An
// omitted Vulnerabilities list can mean a clean target, but only a package
// inventory proves that the target itself was actually analyzed.
function checkTargets(report, architecture) {
  if (report?.SchemaVersion !== 2 || report.ArtifactType !== "container_image" || !Array.isArray(report.Results)) {
    throw new Error("Expected a Trivy JSON report for a container image (schema 2)");
  }
  const platform = report.Metadata?.ImageConfig;
  if (!["amd64", "arm64"].includes(architecture) || platform?.os !== "linux" || platform.architecture !== architecture) {
    throw new Error(`Expected a Trivy scan for linux/${architecture}`);
  }
  const missing = new Set(["debian", "opt/proctor/proctor", "opt/proctor/proctor-healthcheck"]);
  for (const result of report.Results) {
    if (!nonempty(result?.Target) || !nonempty(result.Class) || !nonempty(result.Type) ||
        (result.Vulnerabilities !== undefined && !Array.isArray(result.Vulnerabilities))) {
      throw new Error("Malformed Trivy scan target");
    }
    const os = result.Class === "os-pkgs" && result.Type === "debian";
    const binary = result.Class === "lang-pkgs" && result.Type === "gobinary";
    if (!os && !binary) continue;
    if (!Array.isArray(result.Packages) || !result.Packages.some(pkg => nonempty(pkg?.Name) && nonempty(pkg.Version))) {
      throw new Error(`Missing package inventory for ${result.Target}`);
    }
    if (os) missing.delete("debian");
    if (binary) missing.delete(result.Target.replace(/^\//, ""));
  }
  if (missing.size) throw new Error(`Missing Trivy scan target(s): ${[...missing].join(", ")}`);
}

export function evaluateReport(report, architecture) {
  checkTargets(report, architecture);
  const blocking = [];
  const reported = [];
  for (const result of report.Results) {
    for (const finding of result.Vulnerabilities ?? []) {
      if (!severities.has(finding?.Severity) || !nonempty(finding.VulnerabilityID) ||
          !nonempty(finding.PkgName) || !nonempty(finding.InstalledVersion) ||
          (finding.FixedVersion !== undefined && !nonempty(finding.FixedVersion))) {
        throw new Error(`Malformed Trivy vulnerability for ${result.Target}`);
      }
      const severity = finding.Severity;
      if (severity !== "CRITICAL" && severity !== "HIGH") continue;
      const fixed = Boolean(finding.FixedVersion);
      const entry = {
        id: finding.VulnerabilityID,
        severity,
        target: result.Target,
        package: finding.PkgName,
        installed: finding.InstalledVersion,
        fixed: finding.FixedVersion ?? "",
      };
      (severity === "CRITICAL" || fixed ? blocking : reported).push(entry);
    }
  }
  return { blocking, reported };
}

function describe({ id, severity, target, package: name, installed, fixed }) {
  return `${severity} ${id} ${name} ${installed} -> ${fixed || "no fix"} (${target})`;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    if (process.argv.length !== 4) throw new Error("usage: node build/ci/container-scan.mjs REPORT.json ARCH");
    const { blocking, reported } = evaluateReport(JSON.parse(await readFile(resolve(process.argv[2]), "utf8")), process.argv[3]);
    for (const entry of reported) console.log(`allowed: ${describe(entry)}`);
    for (const entry of blocking) console.error(`blocking: ${describe(entry)}`);
    if (blocking.length > 0) {
      throw new Error(`${blocking.length} critical or fixable high vulnerabilities in the runtime image`);
    }
    console.log(`No critical or fixable high vulnerabilities (${reported.length} unfixed high reported)`);
  } catch (error) { console.error(error.message); process.exitCode = 1; }
}
