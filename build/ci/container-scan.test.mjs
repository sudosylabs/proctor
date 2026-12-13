// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { evaluateReport } from "./container-scan.mjs";

const finding = (Severity, FixedVersion) => ({
  VulnerabilityID: `CVE-${Severity}-${FixedVersion ?? "none"}`,
  PkgName: "example", InstalledVersion: "1.0.0", Severity, ...(FixedVersion ? { FixedVersion } : {}),
});

const binary = Target => ({
  Target, Class: "lang-pkgs", Type: "gobinary", Packages: [{ Name: "stdlib", Version: "1.26.12" }],
});
const clean = {
  SchemaVersion: 2,
  ArtifactType: "container_image",
  Metadata: { ImageConfig: { architecture: "amd64", os: "linux" } },
  Results: [
    { Target: "runtime (debian 12)", Class: "os-pkgs", Type: "debian", Packages: [{ Name: "base-files", Version: "12" }] },
    binary("opt/proctor/proctor"),
    binary("/opt/proctor/proctor-healthcheck"),
  ],
};

test("critical findings and fixable high findings block the image", () => {
  const report = structuredClone(clean);
  report.Results[0].Vulnerabilities = [finding("CRITICAL"), finding("CRITICAL", "1.0.1"), finding("HIGH", "1.0.2")];
  report.Results[1].Vulnerabilities = [finding("HIGH"), finding("MEDIUM", "1.0.3"), finding("LOW")];
  const { blocking, reported } = evaluateReport(report, "amd64");
  assert.deepEqual(blocking.map(({ id }) => id), ["CVE-CRITICAL-none", "CVE-CRITICAL-1.0.1", "CVE-HIGH-1.0.2"]);
  assert.deepEqual(reported.map(({ id }) => id), ["CVE-HIGH-none"]);
});

test("clean scans can omit empty vulnerability lists but must cover the image and both Go binaries", () => {
  assert.deepEqual(evaluateReport(clean, "amd64"), { blocking: [], reported: [] });
  assert.throws(() => evaluateReport(clean, "arm64"), /linux\/arm64/);
  const arm = structuredClone(clean);
  arm.Metadata.ImageConfig.architecture = "arm64";
  assert.deepEqual(evaluateReport(arm, "arm64"), { blocking: [], reported: [] });
  for (const value of [null, [], {}, { SchemaVersion: 2 }, { ...clean, SchemaVersion: 3 }, { ...clean, ArtifactType: "filesystem" }]) {
    assert.throws(() => evaluateReport(value, "amd64"), /Trivy JSON report/);
  }
  for (const target of clean.Results) {
    const Results = clean.Results.filter(result => result !== target);
    assert.throws(() => evaluateReport({ ...clean, Results }, "amd64"), /Missing Trivy scan target/);
    Results.push({ ...target, Packages: [] });
    assert.throws(() => evaluateReport({ ...clean, Results }, "amd64"), /Missing package inventory/);
  }
});

test("malformed findings and targets fail the scan", () => {
  for (const Vulnerabilities of [null, {}, [null], [{}], [finding("unrecognized")], [finding("HIGH", true)]]) {
    const report = structuredClone(clean);
    report.Results[1].Vulnerabilities = Vulnerabilities;
    assert.throws(() => evaluateReport(report, "amd64"), /Malformed Trivy/);
  }
});

test("the release and scheduled scans share the pinned make recipe", async () => {
  const config = await readFile(new URL("../make/config.mk", import.meta.url), "utf8");
  const container = await readFile(new URL("../make/container.mk", import.meta.url), "utf8");
  const release = await readFile(new URL("../../.github/workflows/release.yml", import.meta.url), "utf8");
  const scan = await readFile(new URL("../../.github/workflows/container-scan.yml", import.meta.url), "utf8");
  assert.match(config, /^PROCTOR_TRIVY_IMAGE \?=.*build\/scanner\/Dockerfile/m);
  const scanner = await readFile(new URL("../scanner/Dockerfile", import.meta.url), "utf8");
  assert.match(scanner, /^FROM aquasec\/trivy:\d+\.\d+\.\d+@sha256:[a-f0-9]{64}$/m);
  assert.match(container, /--list-all-pkgs/);
  assert.match(container, /build\/ci\/container-scan\.mjs.*"\$\(CONTAINER_ARCH\)"/);
  assert.match(release, /CONTAINER_ARCH="\$arch"/);
  assert.match(scan, /make container\b/);
  assert.match(scan, /make container-scan\b/);
  // The release scans each platform of the locally built image before any
  // registry login, push, or signature exists.
  const scanAt = release.indexOf("PROCTOR_RUNTIME_IMAGE=\"$image\" container-scan");
  assert.ok(scanAt > release.indexOf("outputs: type=oci,dest="));
  assert.ok(scanAt < release.indexOf("docker/login-action@"));
  assert.ok(scanAt < release.indexOf("docker://$RELEASE_IMAGE"));
  assert.ok(scanAt < release.indexOf("cosign sign-blob"));
  assert.doesNotMatch(release, /push: true/);
  assert.match(release, /for arch in amd64 arm64; do\n +image="proctor-release-scan:\$arch"/);
});
