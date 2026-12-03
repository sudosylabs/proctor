// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import eslint from "@eslint/js";
import globals from "globals";
import tseslint from "typescript-eslint";

const licenseHeader = {
  create(context) {
    return {
      Program(node) {
        const header = context.sourceCode.text.split("\n", 12).join("\n");
        if (!/^\s*\/\/ Copyright\b.*\n\s*\/\/ SPDX-License-Identifier: AGPL-3\.0-only\s*$/m.test(header)) {
          context.report({ node, message: "Add the AGPL-3.0-only copyright and SPDX header." });
        }
      },
    };
  },
};

export default tseslint.config(
  { ignores: ["dist", "*.tsbuildinfo"] },
  {
    files: ["**/*.{js,mjs,ts,tsx}"],
    plugins: { proctor: { rules: { "license-header": licenseHeader } } },
    rules: { "proctor/license-header": "error" },
  },
  {
    files: ["src/api/generated/**/*.ts"],
    extends: [tseslint.configs.disableTypeChecked],
    rules: { "@typescript-eslint/no-empty-object-type": "off" },
  },
  eslint.configs.recommended,
  ...tseslint.configs.recommended,
  {
    files: [
      "**/*.{js,mjs}",
      "vite.config.ts",
      "vitest.config.ts",
      "playwright.config.ts",
      "playwright.e2e.config.ts",
      "tests/e2e/**/*.ts",
    ],
    languageOptions: {
      globals: globals.node,
    },
  },
  {
    files: ["**/*.{ts,tsx}"],
    languageOptions: {
      ecmaVersion: 2023,
      globals: globals.browser,
    },
    rules: {
      "no-restricted-imports": [
        "error",
        {
          paths: [
            {
              name: "lucide-react",
              message:
                "Import product icons through components/Icon/Icon instead.",
            },
          ],
        },
      ],
    },
  },
  {
    files: ["src/components/Icon/Icon.tsx"],
    rules: {
      "no-restricted-imports": "off",
    },
  },
);
