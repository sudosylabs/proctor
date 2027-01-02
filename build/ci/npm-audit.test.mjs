// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { evaluateReport } from "./npm-audit.mjs";

const advisory = (id, severity, name) => ({
  source: 1, name, title: `${name} advisory`, severity, range: "<1.0.1", url: `https://github.com/advisories/${id}`,
});

const clean = {
  auditReportVersion: 2,
  vulnerabilities: {},
  metadata: {
    dependencies: { total: 5 },
    vulnerabilities: { info: 0, low: 0, moderate: 0, high: 0, critical: 0, total: 0 },
  },
};
const report = {
  metadata: {
    dependencies: { total: 5 },
    vulnerabilities: { info: 0, low: 0, moderate: 1, high: 3, critical: 1, total: 5 },
  },
  auditReportVersion: 2,
  vulnerabilities: {
    accepted: { name: "accepted", severity: "high", via: [advisory("GHSA-qxc2-j82w-r537", "high", "accepted")] },
    dependent: { name: "dependent", severity: "high", via: ["accepted"] },
    fixable: { name: "fixable", severity: "high", via: [advisory("GHSA-4528-x5fx-h6hg", "high", "fixable")] },
    critical: { name: "critical", severity: "critical", via: [advisory("GHSA-mrwp-f3q8-3g9p", "critical", "critical")] },
    moderate: { name: "moderate", severity: "moderate", via: [advisory("GHSA-gcqx-w48m-w2h4", "moderate", "moderate")] },
  },
};

test("high and critical advisories block unless accepted by ID", () => {
  const { blocking, allowed } = evaluateReport(report, 1, ["GHSA-qxc2-j82w-r537"]);
  assert.deepEqual(blocking.map(({ id }) => id), ["GHSA-4528-x5fx-h6hg", "GHSA-mrwp-f3q8-3g9p"]);
  assert.deepEqual(allowed.map(({ id }) => id), ["GHSA-qxc2-j82w-r537"]);
  assert.deepEqual(evaluateReport(report, 1, ["GHSA-qxc2-j82w-r537", "GHSA-4528-x5fx-h6hg", "GHSA-mrwp-f3q8-3g9p"]).blocking, []);
});

test("clean scans require the correct schema, totals and scanner status", () => {
  assert.deepEqual(evaluateReport(clean, 0), { blocking: [], allowed: [] });
  for (const value of [null, [], {}, { ...clean, vulnerabilities: [] }, { ...clean, auditReportVersion: 3 },
    { ...clean, error: { code: "ENOAUDIT" } }, { ...clean, metadata: {} }]) {
    assert.throws(() => evaluateReport(value, 0), /npm audit JSON report/);
  }
  assert.throws(() => evaluateReport(clean, 0, ["CVE-2026-1"]), /Invalid accepted advisory ID/);
  const omitted = { ...report, metadata: { ...report.metadata, dependencies: { total: 17 } } };
  assert.deepEqual(evaluateReport(omitted, 1), evaluateReport(report, 1));
  assert.throws(() => evaluateReport({ ...clean, metadata: { ...clean.metadata, dependencies: {} } }, 0), /npm audit JSON report/);
  assert.throws(() => evaluateReport({ ...clean, metadata: report.metadata }, 0), /totals/);
  for (const status of [1, 2, 127, null]) assert.throws(() => evaluateReport(clean, status), /exit status/);
  for (const status of [0, 2, 127]) assert.throws(() => evaluateReport(report, status), /exit status/);
});

test("high findings need valid advisory evidence, including indirect dependencies", () => {
  const valid = report.vulnerabilities.accepted.via[0];
  for (const via of [undefined, [], {}, [null], ["missing"], ["dependent"], ["moderate"],
    [{ ...valid, severity: "unknown" }], [{ ...valid, range: "" }], [{ ...valid, url: `https://invalid/${valid.url}` }]]) {
    const malformed = structuredClone(report);
    malformed.vulnerabilities.accepted.via = via;
    assert.throws(() => evaluateReport(malformed, 1), /Malformed|Missing/);
  }
  const cycle = structuredClone(report);
  cycle.vulnerabilities.accepted.via.push("dependent");
  assert.deepEqual(evaluateReport(cycle, 1), evaluateReport(report, 1));
});

test("all npm audit jobs retain their scanner status and accept only documented advisories", async () => {
  const workflow = await readFile(new URL("../../.github/workflows/security.yml", import.meta.url), "utf8");
  assert.equal(workflow.match(/npm audit (?:--omit=dev )?--audit-level=high --json .* \|\| audit_status=\$\?/g)?.length, 3);
  assert.equal(workflow.match(/node .*npm-audit\.mjs .* "\$audit_status"/g)?.length, 3);
  assert.doesNotMatch(workflow, /npm audit .*\|\| true/);
  assert.doesNotMatch(workflow, /--audit-level=(?:info|low|moderate|critical|none)/);
  const domutils = ["GHSA-42h4-gpjh-8xhf", "GHSA-67qx-9g9r-35qr"];
  const htmlMinifier = ["GHSA-8hjf-fpv2-qp3w", "GHSA-fqqw-8w82-9whr"];
  for (const [report, directory, expected] of [
    ["webapp-audit", "webapp", []],
    ["docs-audit", "docs/site", [...domutils, ...htmlMinifier]],
    ["templates-audit", "server/templates", domutils],
  ]) {
    const command = workflow.match(new RegExp(`node .*npm-audit\\.mjs "\\$RUNNER_TEMP/${report}\\.json" [^\\n]+`))?.[0];
    assert.ok(command, `the ${directory} audit step runs build/ci/npm-audit.mjs`);
    const accepted = command.match(/GHSA(?:-[a-z0-9]{4}){3}/g) ?? [];
    assert.deepEqual(accepted, expected);
    if (accepted.length === 0) continue;
    const readme = await readFile(new URL(`../../${directory}/README.md`, import.meta.url), "utf8");
    for (const id of accepted) assert.match(readme, new RegExp(id));
  }
});
