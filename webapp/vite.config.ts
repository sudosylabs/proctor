// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { readFileSync } from "node:fs";

import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

const buildVersion = process.env.PROCTOR_BUILD_VERSION?.trim() || "dev";
const buildCommit = process.env.PROCTOR_BUILD_COMMIT?.trim() || "unknown";

function proctorBuildManifest(): Plugin {
  const { packages } = JSON.parse(readFileSync(new URL("./package-lock.json", import.meta.url), "utf8")) as {
    packages: Record<string, { version: string }>;
  };
  return {
    name: "proctor-build-manifest",
    generateBundle(_, bundle) {
      const dependencies = new Set<string>();
      for (const output of Object.values(bundle)) {
        const inputs = output.type === "chunk" ? Object.keys(output.modules) : output.originalFileNames;
        for (const input of inputs) {
          const runtimePackage = /^\0(vite|rolldown)\//.exec(input)?.[1];
          const installed = runtimePackage === undefined
            ? input.replaceAll("\\", "/").match(/(?:^|\/)(node_modules\/.*)/)?.[1]
            : `node_modules/${runtimePackage}`;
          if (installed === undefined) continue;
          const name = installed.split("node_modules/").at(-1)?.match(/^(?:@[^/]+\/)?[^/]+/)?.[0];
          if (name === undefined) continue;
          const key = installed.slice(0, installed.lastIndexOf("node_modules/")) + "node_modules/" + name;
          const locked = packages[key];
          if (locked === undefined) this.error(`No locked version for shipped input ${input}`);
          dependencies.add(`${name}@${locked.version}`);
        }
      }
      this.emitFile({
        type: "asset",
        fileName: "webapp-build.json",
        source: `${JSON.stringify({
          version: buildVersion,
          commit: buildCommit,
        })}\n`,
      });
      this.emitFile({
        type: "asset",
        fileName: "webapp-dependencies.json",
        source: `${JSON.stringify([...dependencies].sort())}\n`,
      });
    },
  };
}

export default defineConfig({
  base: "/",
  plugins: [react(), proctorBuildManifest()],
  build: {
    assetsDir: "assets",
    sourcemap: false,
    target: "baseline-widely-available",
  },
  server: {
    host: "127.0.0.1",
    port: 5173,
    strictPort: true,
    proxy: {
      "/api": {
        target: process.env.PROCTOR_SERVER_DEV_URL || "http://127.0.0.1:8065",
        changeOrigin: false,
        ws: true,
      },
    },
  },
});
